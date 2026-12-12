package syncer

import (
	"context"
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type fakeDataDiffSession struct {
	dialect       model.Dialect
	schema        *model.SchemaIR
	rowsByTable   map[string][][]any
	appliedBatches []model.RowChange
}

func (f *fakeDataDiffSession) Dialect() model.Dialect                         { return f.dialect }
func (f *fakeDataDiffSession) Ping(context.Context) (*driver.ServerInfo, error) { return &driver.ServerInfo{}, nil }
func (f *fakeDataDiffSession) Close() error                                   { return nil }
func (f *fakeDataDiffSession) InspectSchema(context.Context, string, driver.InspectOpts) (*model.SchemaIR, error) {
	return f.schema, nil
}
func (f *fakeDataDiffSession) EstimateTable(_ context.Context, ref driver.TableRef) (*driver.TableStats, error) {
	return &driver.TableStats{EstimatedRows: int64(len(f.rowsByTable[ref.Table]))}, nil
}
func (f *fakeDataDiffSession) PlanChunks(context.Context, driver.TableRef, int64) ([]model.ChunkRange, error) {
	return []model.ChunkRange{{Index: 0}}, nil
}
func (f *fakeDataDiffSession) ChunkChecksum(_ context.Context, _ *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	rows := f.rowsByTable[req.Table.Table]
	var xorH, sumH uint64
	for _, r := range rows {
		h := HashRow(r)
		xorH ^= h
		sumH += h
	}
	return &driver.ChecksumResult{
		RowCount: int64(len(rows)),
		HashXOR:  FormatDigest(int64(len(rows)), xorH, 0),
		HashSum:  FormatDigest(int64(len(rows)), 0, sumH),
	}, nil
}
type memRowIter struct {
	rows [][]any
	idx  int
}

func (m *memRowIter) Next() bool {
	if m.idx >= len(m.rows) {
		return false
	}
	m.idx++
	return true
}
func (m *memRowIter) Values() ([]any, error) { return m.rows[m.idx-1], nil }
func (m *memRowIter) Err() error             { return nil }
func (m *memRowIter) Close() error           { return nil }

func (f *fakeDataDiffSession) StreamChunk(_ context.Context, _ *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	return &memRowIter{rows: f.rowsByTable[req.Table.Table]}, nil
}
func (f *fakeDataDiffSession) ApplyChanges(_ context.Context, _ driver.TableRef, _, _ []string, batch []model.RowChange, _ driver.WriteOpts) error {
	f.appliedBatches = append(f.appliedBatches, batch...)
	return nil
}
func (f *fakeDataDiffSession) BulkCopy(context.Context, driver.TableRef, []string, driver.RowIterator, int) (int64, error) {
	return 0, nil
}

func TestCompareTableDataAndSelectiveApply(t *testing.T) {
	usersTable := model.TableIR{
		Name:       "users",
		PrimaryKey: []string{"id"},
		Columns: []model.ColumnIR{
			{Name: "id", DataType: "bigint"},
			{Name: "name", DataType: "varchar"},
			{Name: "status", DataType: "varchar"},
		},
	}

	srcSess := &fakeDataDiffSession{
		dialect: model.DialectMySQL,
		rowsByTable: map[string][][]any{
			"users": {
				{int64(1), "Alice", "active"},
				{int64(2), "Bob-Updated", "active"},
				{int64(4), "David", "new"},
			},
		},
	}
	dstSess := &fakeDataDiffSession{
		dialect: model.DialectMySQL,
		rowsByTable: map[string][][]any{
			"users": {
				{int64(1), "Alice", "active"},
				{int64(2), "Bob", "active"},
				{int64(3), "Charlie-OnlyDst", "inactive"},
			},
		},
	}

	diff, err := CompareTableData(
		context.Background(),
		srcSess, dstSess,
		driver.TableRef{Schema: "app", Table: "users"},
		driver.TableRef{Schema: "app", Table: "users"},
		usersTable, &usersTable,
		nil,
		DataDiffOptions{MaxRowsPerTable: 100},
	)
	if err != nil {
		t.Fatalf("CompareTableData failed: %v", err)
	}
	if diff.Status != "DIFF" || diff.InsertCount != 1 || diff.UpdateCount != 1 || diff.DeleteCount != 1 {
		t.Fatalf("unexpected diff stats: %+v", diff)
	}
	if len(diff.Rows) != 3 {
		t.Fatalf("expected 3 diff rows, got %d", len(diff.Rows))
	}

	// 验证 UPDATE 行精确定位变化列 name，且默认勾选；DELETE 行默认不勾选
	var updRow, delRow, insRow DataDiffRow
	for _, r := range diff.Rows {
		switch r.Op {
		case "UPDATE":
			updRow = r
		case "DELETE":
			delRow = r
		case "INSERT":
			insRow = r
		}
	}
	if !updRow.Checked || len(updRow.ChangedColumns) != 1 || updRow.ChangedColumns[0] != "name" {
		t.Fatalf("unexpected UPDATE row: %+v", updRow)
	}
	if delRow.Checked {
		t.Fatalf("expected DELETE row unchecked by default: %+v", delRow)
	}
	if !insRow.Checked || insRow.RawChange.Values["id"] != int64(4) {
		t.Fatalf("expected INSERT row to preserve typed int64 pk: %+v", insRow)
	}

	// 仅选择 UPDATE 这一条精准写入目标库
	ins, upd, del, err := ApplySelectedRows(
		context.Background(),
		dstSess,
		driver.TableRef{Schema: "app", Table: "users"},
		usersTable.PrimaryKey,
		diff.Columns,
		[]model.RowChange{updRow.RawChange},
		100,
		nil,
	)
	if err != nil {
		t.Fatalf("ApplySelectedRows failed: %v", err)
	}
	if ins != 0 || upd != 1 || del != 0 || len(dstSess.appliedBatches) != 1 {
		t.Fatalf("expected exactly 1 UPDATE applied, got ins=%d upd=%d del=%d batches=%d", ins, upd, del, len(dstSess.appliedBatches))
	}
}

func TestCompareTableDataTruncatesLargeDiffSafely(t *testing.T) {
	tbl := model.TableIR{
		Name:       "events",
		PrimaryKey: []string{"id"},
		Columns:    []model.ColumnIR{{Name: "id"}, {Name: "payload"}},
	}
	srcRows := make([][]any, 0, 15)
	for i := 1; i <= 15; i++ {
		srcRows = append(srcRows, []any{int64(i), "v"})
	}
	srcSess := &fakeDataDiffSession{dialect: model.DialectMySQL, rowsByTable: map[string][][]any{"events": srcRows}}
	dstSess := &fakeDataDiffSession{dialect: model.DialectMySQL, rowsByTable: map[string][][]any{"events": nil}}

	diff, err := CompareTableData(
		context.Background(),
		srcSess, dstSess,
		driver.TableRef{Schema: "app", Table: "events"},
		driver.TableRef{Schema: "app", Table: "events"},
		tbl, &tbl,
		nil,
		DataDiffOptions{MaxRowsPerTable: 5},
	)
	if err != nil {
		t.Fatalf("CompareTableData failed: %v", err)
	}
	if !diff.RowsTruncated || diff.InsertCount != 15 || len(diff.Rows) != 5 {
		t.Fatalf("expected truncated=true, InsertCount=15, len(Rows)=5, got truncated=%v ins=%d len=%d",
			diff.RowsTruncated, diff.InsertCount, len(diff.Rows))
	}
}
