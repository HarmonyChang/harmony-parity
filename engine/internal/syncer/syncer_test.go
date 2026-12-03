package syncer

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

type sliceIterator struct {
	rows [][]any
	idx  int
}

func (s *sliceIterator) Next() bool {
	if s.idx >= len(s.rows) {
		return false
	}
	s.idx++
	return true
}

func (s *sliceIterator) Values() ([]any, error) {
	return s.rows[s.idx-1], nil
}

func (s *sliceIterator) Err() error   { return nil }
func (s *sliceIterator) Close() error { return nil }

func TestHashRowNoNullOrBoundaryCollision(t *testing.T) {
	// 1. NULL 与空字符串严禁碰撞
	hNull := HashRow([]any{"a", nil})
	hEmpty := HashRow([]any{"a", ""})
	if hNull == hEmpty {
		t.Fatal("NULL and empty string must produce different hashes")
	}

	// 2. 跨列拼接边界严禁碰撞 ("ab","c") vs ("a","bc")
	h1 := HashRow([]any{"ab", "c"})
	h2 := HashRow([]any{"a", "bc"})
	if h1 == h2 {
		t.Fatal("adjacent column boundaries must not collide")
	}

	// 3. 同一时间点不同时区应产生相同规范化哈希
	locPlus8 := time.FixedZone("CST", 8*3600)
	tUTC := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	tCST := tUTC.In(locPlus8)
	if HashRow([]any{tUTC}) != HashRow([]any{tCST}) {
		t.Fatal("equivalent timestamps across timezones must hash equally")
	}
}

func TestMergeDiffChunkInsertUpdateDeleteAndBatching(t *testing.T) {
	cols := []string{"id", "name", "amount"}
	src := &sliceIterator{rows: [][]any{
		{int64(1), "alice", "100.00"},   // unchanged
		{int64(2), "bob-new", "250.00"}, // updated
		{int64(4), "dave", "400.00"},    // inserted
		{int64(5), "erin", nil},         // inserted with NULL
	}}
	dst := &sliceIterator{rows: [][]any{
		{int64(1), "alice", "100.00"},
		{int64(2), "bob", "200.00"},
		{int64(3), "charlie", "300.00"}, // extra in dst -> deleted when allowDelete=true
	}}

	batches := 0
	var all []model.RowChange
	stats, err := MergeDiffChunk(src, dst, []int{0}, cols, true, 2, func(batch []model.RowChange) error {
		batches++
		all = append(all, batch...)
		return nil
	})
	if err != nil {
		t.Fatalf("MergeDiffChunk failed: %v", err)
	}
	if stats.Inserted != 2 || stats.Updated != 1 || stats.Deleted != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(all) != 4 || batches != 2 {
		t.Fatalf("expected 4 changes across 2 batches (size=2), got %d changes in %d batches", len(all), batches)
	}

	// 测试安全模式 allowDelete=false 不应产出 DELETE
	src2 := &sliceIterator{rows: [][]any{{int64(1), "alice", "100.00"}}}
	dst2 := &sliceIterator{rows: [][]any{{int64(1), "alice", "100.00"}, {int64(2), "extra", "9.99"}}}
	var noDelChanges []model.RowChange
	stats2, err := MergeDiffChunk(src2, dst2, []int{0}, cols, false, 10, func(batch []model.RowChange) error {
		noDelChanges = append(noDelChanges, batch...)
		return nil
	})
	if err != nil {
		t.Fatalf("MergeDiffChunk noDelete failed: %v", err)
	}
	if stats2.Deleted != 0 || len(noDelChanges) != 0 {
		t.Fatalf("expected 0 deletes in safe mode, got stats=%+v changes=%d", stats2, len(noDelChanges))
	}
}

type mockSyncSession struct {
	dialect    model.Dialect
	schema     *model.SchemaIR
	chunks     []model.ChunkRange
	checksums  map[int]*driver.ChecksumResult
	chunkRows  map[int][][]any
	mu         sync.Mutex
	appliedOps []model.RowChange
}

func (m *mockSyncSession) Dialect() model.Dialect                         { return m.dialect }
func (m *mockSyncSession) Ping(context.Context) (*driver.ServerInfo, error) { return &driver.ServerInfo{}, nil }
func (m *mockSyncSession) Close() error                                   { return nil }
func (m *mockSyncSession) InspectSchema(context.Context, string, driver.InspectOpts) (*model.SchemaIR, error) {
	return m.schema, nil
}
func (m *mockSyncSession) EstimateTable(context.Context, driver.TableRef) (*driver.TableStats, error) {
	return &driver.TableStats{EstimatedRows: 4, PrimaryKey: []string{"id"}}, nil
}
func (m *mockSyncSession) PlanChunks(context.Context, driver.TableRef, int64) ([]model.ChunkRange, error) {
	return m.chunks, nil
}
func (m *mockSyncSession) ChunkChecksum(_ context.Context, _ *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	return m.checksums[req.Chunk.Index], nil
}
func (m *mockSyncSession) StreamChunk(_ context.Context, _ *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	return &sliceIterator{rows: m.chunkRows[req.Chunk.Index]}, nil
}
func (m *mockSyncSession) ApplyChanges(_ context.Context, _ driver.TableRef, _, _ []string, batch []model.RowChange, _ driver.WriteOpts) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appliedOps = append(m.appliedOps, batch...)
	return nil
}
func (m *mockSyncSession) BulkCopy(_ context.Context, _ driver.TableRef, _ []string, iter driver.RowIterator, _ int) (int64, error) {
	var n int64
	for iter.Next() {
		n++
	}
	return n, iter.Err()
}

func TestManagerMultiChunkSkipAndSQLiteCheckpoint(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	ir := &model.SchemaIR{
		Dialect: model.DialectPostgres,
		Name:    "public",
		Tables: []model.TableIR{{
			Schema:     "public",
			Name:       "orders",
			PrimaryKey: []string{"id"},
			Columns: []model.ColumnIR{
				{Name: "id", ColumnType: "bigint", Nullable: false},
				{Name: "status", ColumnType: "text", Nullable: false},
			},
		}},
	}
	chunks := []model.ChunkRange{
		{Index: 0, LowerBound: []any{int64(1)}, UpperBound: []any{int64(3)}},
		{Index: 1, LowerBound: []any{int64(3)}},
	}

	srcMock := &mockSyncSession{
		dialect: model.DialectPostgres,
		schema:  ir,
		chunks:  chunks,
		checksums: map[int]*driver.ChecksumResult{
			0: {RowCount: 2, HashXOR: "same", HashSum: "same"}, // 分片 0 一致 -> 应直接 SKIPPED
			1: {RowCount: 2, HashXOR: "diff-a", HashSum: "100"},
		},
		chunkRows: map[int][][]any{
			1: {{int64(3), "paid"}, {int64(4), "created"}},
		},
	}
	dstMock := &mockSyncSession{
		dialect: model.DialectPostgres,
		schema:  ir,
		chunks:  chunks,
		checksums: map[int]*driver.ChecksumResult{
			0: {RowCount: 2, HashXOR: "same", HashSum: "same"},
			1: {RowCount: 1, HashXOR: "diff-b", HashSum: "50"},
		},
		chunkRows: map[int][][]any{
			1: {{int64(3), "pending"}},
		},
	}

	mgr := NewManager(st, func(_ context.Context, conn *model.Connection) (SyncSession, func(), error) {
		if conn.ID == "src" {
			return srcMock, func() {}, nil
		}
		return dstMock, func() {}, nil
	})

	job, err := mgr.StartJob(JobRequest{
		SrcConn:       &model.Connection{ID: "src", Dialect: model.DialectPostgres},
		DstConn:       &model.Connection{ID: "dst", Dialect: model.DialectPostgres},
		SrcSchema:     "public",
		DstSchema:     "public",
		Mode:          "diff_sync",
		ChecksumMode:  "db_side",
		Workers:       2,
		ChunkSize:     2,
		MaxRowsPerSec: 10000,
	})
	if err != nil {
		t.Fatalf("StartJob failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := st.GetJob(context.Background(), job.ID)
		if err == nil && (j.Status == "DONE" || j.Status == "FAILED") {
			if j.Status != "DONE" {
				t.Fatalf("expected DONE, got %s (%s)", j.Status, j.ErrorSummary)
			}
			if j.TotalChunks != 2 || j.DoneChunks != 2 || j.InsertedRows != 1 || j.UpdatedRows != 1 {
				t.Fatalf("unexpected job counters: %+v", j)
			}
			persistedChunks, _ := st.ListJobChunks(context.Background(), job.ID)
			if len(persistedChunks) != 2 || persistedChunks[0].Status != "SKIPPED" || persistedChunks[1].Status != "DONE" {
				t.Fatalf("expected chunk[0]=SKIPPED & chunk[1]=DONE, got %+v", persistedChunks)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for sync job completion")
}

func TestManagerRetryFailedOnlyReplaysFailedChunk(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	ir := &model.SchemaIR{
		Dialect: model.DialectPostgres,
		Name:    "public",
		Tables: []model.TableIR{{
			Schema:     "public",
			Name:       "items",
			PrimaryKey: []string{"id"},
			Columns: []model.ColumnIR{
				{Name: "id", ColumnType: "bigint", Nullable: false},
				{Name: "val", ColumnType: "text", Nullable: false},
			},
		}},
	}
	chunks := []model.ChunkRange{
		{Index: 0, LowerBound: []any{int64(1)}, UpperBound: []any{int64(2)}},
		{Index: 1, LowerBound: []any{int64(2)}},
	}

	failChunk1 := true
	var mu sync.Mutex
	var chunk0Calls int

	srcMock := &flakySyncSession{
		base: &mockSyncSession{
			dialect: model.DialectPostgres,
			schema:  ir,
			chunks:  chunks,
			checksums: map[int]*driver.ChecksumResult{
				0: {RowCount: 1, HashXOR: "same0", HashSum: "1"},
				1: {RowCount: 1, HashXOR: "diff1", HashSum: "2"},
			},
			chunkRows: map[int][][]any{
				1: {{int64(2), "fixed"}},
			},
		},
		onChecksum: func(idx int) error {
			mu.Lock()
			defer mu.Unlock()
			if idx == 0 {
				chunk0Calls++
			}
			if idx == 1 && failChunk1 {
				return context.DeadlineExceeded
			}
			return nil
		},
	}
	dstMock := &mockSyncSession{
		dialect: model.DialectPostgres,
		schema:  ir,
		chunks:  chunks,
		checksums: map[int]*driver.ChecksumResult{
			0: {RowCount: 1, HashXOR: "same0", HashSum: "1"},
			1: {RowCount: 0, HashXOR: "0", HashSum: "0"},
		},
		chunkRows: map[int][][]any{1: {}},
	}

	mgr := NewManager(st, func(_ context.Context, conn *model.Connection) (SyncSession, func(), error) {
		if conn.ID == "src" {
			return srcMock, func() {}, nil
		}
		return dstMock, func() {}, nil
	})

	job, err := mgr.StartJob(JobRequest{
		SrcConn:      &model.Connection{ID: "src", Dialect: model.DialectPostgres},
		DstConn:      &model.Connection{ID: "dst", Dialect: model.DialectPostgres},
		SrcSchema:    "public",
		DstSchema:    "public",
		Mode:         "diff_sync",
		ChecksumMode: "db_side",
		Workers:      2,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}

	waitStatus := func(want string) *model.Job {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			j, err := st.GetJob(context.Background(), job.ID)
			if err == nil && j.Status == want {
				return j
			}
			time.Sleep(30 * time.Millisecond)
		}
		j, _ := st.GetJob(context.Background(), job.ID)
		t.Fatalf("timeout waiting for status %s, last=%+v", want, j)
		return nil
	}

	failedJob := waitStatus("FAILED")
	if failedJob.FailedChunks != 1 || failedJob.DoneChunks != 1 {
		t.Fatalf("expected 1 done + 1 failed chunk, got %+v", failedJob)
	}

	// 修复故障后一键重试失败分片：分片 0 绝不重复执行，仅重跑分片 1
	mu.Lock()
	failChunk1 = false
	beforeChunk0Calls := chunk0Calls
	mu.Unlock()

	_, err = mgr.ResumeJob(context.Background(), job.ID, true, func(_ context.Context, id string) (*model.Connection, error) {
		return &model.Connection{ID: id, Dialect: model.DialectPostgres}, nil
	})
	if err != nil {
		t.Fatalf("ResumeJob retry-failed: %v", err)
	}

	doneJob := waitStatus("DONE")
	if doneJob.DoneChunks != 2 || doneJob.FailedChunks != 0 {
		t.Fatalf("expected 2 done / 0 failed after retry, got %+v", doneJob)
	}
	mu.Lock()
	afterChunk0Calls := chunk0Calls
	mu.Unlock()
	if afterChunk0Calls != beforeChunk0Calls {
		t.Fatalf("completed chunk 0 should NOT be re-executed on resume (before=%d after=%d)", beforeChunk0Calls, afterChunk0Calls)
	}
}

type flakySyncSession struct {
	base       *mockSyncSession
	onChecksum func(chunkIdx int) error
}

func (f *flakySyncSession) Dialect() model.Dialect                         { return f.base.Dialect() }
func (f *flakySyncSession) Ping(ctx context.Context) (*driver.ServerInfo, error) { return f.base.Ping(ctx) }
func (f *flakySyncSession) Close() error                                   { return f.base.Close() }
func (f *flakySyncSession) InspectSchema(ctx context.Context, s string, o driver.InspectOpts) (*model.SchemaIR, error) {
	return f.base.InspectSchema(ctx, s, o)
}
func (f *flakySyncSession) EstimateTable(ctx context.Context, r driver.TableRef) (*driver.TableStats, error) {
	return f.base.EstimateTable(ctx, r)
}
func (f *flakySyncSession) PlanChunks(ctx context.Context, r driver.TableRef, n int64) ([]model.ChunkRange, error) {
	return f.base.PlanChunks(ctx, r, n)
}
func (f *flakySyncSession) ChunkChecksum(ctx context.Context, snap *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	if err := f.onChecksum(req.Chunk.Index); err != nil {
		return nil, err
	}
	return f.base.ChunkChecksum(ctx, snap, req)
}
func (f *flakySyncSession) StreamChunk(ctx context.Context, snap *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	return f.base.StreamChunk(ctx, snap, req)
}
func (f *flakySyncSession) ApplyChanges(ctx context.Context, ref driver.TableRef, pk, cols []string, b []model.RowChange, o driver.WriteOpts) error {
	return f.base.ApplyChanges(ctx, ref, pk, cols, b, o)
}
func (f *flakySyncSession) BulkCopy(ctx context.Context, ref driver.TableRef, cols []string, it driver.RowIterator, bs int) (int64, error) {
	return f.base.BulkCopy(ctx, ref, cols, it, bs)
}

func TestManagerMaskingPipelineAndIdempotency(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	ir := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{{
			Schema:     "app",
			Name:       "users",
			PrimaryKey: []string{"id"},
			Columns: []model.ColumnIR{
				{Name: "id", ColumnType: "bigint", Nullable: false},
				{Name: "mobile", ColumnType: "varchar(32)", Nullable: false},
				{Name: "email", ColumnType: "varchar(64)", Nullable: false},
			},
		}},
	}
	chunks := []model.ChunkRange{{Index: 0}}

	srcMock := &mockSyncSession{
		dialect: model.DialectMySQL,
		schema:  ir,
		chunks:  chunks,
		checksums: map[int]*driver.ChecksumResult{
			// 即使故意构造相同的 DB 侧摘要，配置了脱敏规则的表也必须跳过 DB 摘要短路
			0: {RowCount: 2, HashXOR: "same", HashSum: "same"},
		},
		chunkRows: map[int][][]any{
			0: {
				{int64(1), "13812345678", "alice@example.com"},
				{int64(2), "13987654321", "bob@example.com"},
			},
		},
	}
	dstMock := &mockSyncSession{
		dialect: model.DialectMySQL,
		schema:  ir,
		chunks:  chunks,
		checksums: map[int]*driver.ChecksumResult{
			0: {RowCount: 2, HashXOR: "same", HashSum: "same"},
		},
		chunkRows: map[int][][]any{
			// 第 1 行在目标库已脱敏，二次比对不应产出多余 UPDATE；第 2 行缺失，应产出已脱敏 INSERT
			0: {
				{int64(1), "138****5678", "a***@example.com"},
			},
		},
	}

	mgr := NewManager(st, func(_ context.Context, conn *model.Connection) (SyncSession, func(), error) {
		if conn.ID == "src" {
			return srcMock, func() {}, nil
		}
		return dstMock, func() {}, nil
	})

	job, err := mgr.StartJob(JobRequest{
		SrcConn:      &model.Connection{ID: "src", Dialect: model.DialectMySQL},
		DstConn:      &model.Connection{ID: "dst", Dialect: model.DialectMySQL},
		SrcSchema:    "app",
		DstSchema:    "app",
		Mode:         "diff_sync",
		ChecksumMode: "db_side",
		Workers:      1,
		MaskRules: []model.MaskRule{
			{Table: "users", Column: "mobile", Strategy: "phone"},
			{Table: "*", Column: "email", Strategy: "email"},
		},
	})
	if err != nil {
		t.Fatalf("StartJob with masking: %v", err)
	}

	finalJob, err := mgr.WaitJob(context.Background(), job.ID, nil)
	if err != nil {
		t.Fatalf("WaitJob: %v", err)
	}
	if finalJob.Status != "DONE" {
		t.Fatalf("expected DONE, got %s (%s)", finalJob.Status, finalJob.ErrorSummary)
	}
	if finalJob.InsertedRows != 1 || finalJob.UpdatedRows != 0 {
		t.Fatalf("expected 1 masked insert and 0 redundant updates, got ins=%d upd=%d", finalJob.InsertedRows, finalJob.UpdatedRows)
	}
	if len(dstMock.appliedOps) != 1 {
		t.Fatalf("expected 1 applied op, got %d", len(dstMock.appliedOps))
	}
	gotVals := dstMock.appliedOps[0].Values
	if gotVals["mobile"] != "139****4321" || gotVals["email"] != "b***@example.com" {
		t.Fatalf("masked row values mismatch: %+v", gotVals)
	}
}
