package syncer

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/masker"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

const (
	DefaultDataDiffMaxRowsPerTable = 500
	maxDisplayCellRunes            = 240
)

type DataDiffOptions struct {
	ChunkSize       int64
	MaxRowsPerTable int
	MaskRules       []model.MaskRule
}

// DataDiffRow 表示单条数据记录的差异明细。
// RawChange 仅保留在后端内存中（json:"-"），用于写入目标库时保持原始无损强类型精度。
type DataDiffRow struct {
	ID             string            `json:"id"`
	Op             string            `json:"op"` // INSERT | UPDATE | DELETE
	PKDisplay      string            `json:"pk_display"`
	ChangedColumns []string          `json:"changed_columns,omitempty"`
	SourceValues   map[string]string `json:"source_values,omitempty"`
	TargetValues   map[string]string `json:"target_values,omitempty"`
	Checked        bool              `json:"checked"`
	RawChange      model.RowChange   `json:"-"`
}

// DataDiffTable 表示单张表的数据差异统计与展开的行级差异列表。
type DataDiffTable struct {
	TableName     string        `json:"table_name"`
	Status        string        `json:"status"` // DIFF | SAME | NO_PK | MISSING_IN_DST | COLUMN_MISMATCH | ERROR
	PrimaryKey    []string      `json:"primary_key,omitempty"`
	Columns       []string      `json:"columns,omitempty"`
	SrcRowCount   int64         `json:"src_row_count"`
	DstRowCount   int64         `json:"dst_row_count"`
	InsertCount   int64         `json:"insert_count"`
	UpdateCount   int64         `json:"update_count"`
	DeleteCount   int64         `json:"delete_count"`
	RowsTruncated bool          `json:"rows_truncated"`
	Reason        string        `json:"reason,omitempty"`
	Rows          []DataDiffRow `json:"rows,omitempty"`
}

// CompareTableData 使用「分片双摘要毫秒短路 + O(1) 内存流式归并」对比单张表的数据差异。
// 差异超过 MaxRowsPerTable 时自动截断内存行缓存（保持 O(1) 内存），同时继续准确统计增/改/删总数。
func CompareTableData(
	ctx context.Context,
	srcSess, dstSess SyncSession,
	srcRef, dstRef driver.TableRef,
	srcTable model.TableIR,
	dstTable *model.TableIR,
	maskPipe *masker.Pipeline,
	opts DataDiffOptions,
) (*DataDiffTable, error) {
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = 30000
	}
	if opts.MaxRowsPerTable <= 0 {
		opts.MaxRowsPerTable = DefaultDataDiffMaxRowsPerTable
	}

	res := &DataDiffTable{
		TableName:  srcTable.Name,
		PrimaryKey: append([]string(nil), srcTable.PrimaryKey...),
	}

	if dstTable == nil {
		res.Status = "MISSING_IN_DST"
		res.Reason = "目标库缺失该表，请先通过「结构对比」建表后再做数据对比"
		return res, nil
	}

	syncCols := writableColumns(srcTable)
	res.Columns = syncCols

	dstColSet := make(map[string]bool, len(dstTable.Columns))
	for _, c := range dstTable.Columns {
		dstColSet[strings.ToLower(c.Name)] = true
	}
	var missingCols []string
	for _, c := range syncCols {
		if !dstColSet[strings.ToLower(c)] {
			missingCols = append(missingCols, c)
		}
	}
	if len(missingCols) > 0 {
		res.Status = "COLUMN_MISMATCH"
		preview := missingCols
		if len(preview) > 3 {
			preview = preview[:3]
		}
		res.Reason = fmt.Sprintf("目标表缺少源列（%s 等 %d 列），请先完成结构同步", strings.Join(preview, ", "), len(missingCols))
		return res, nil
	}

	pkIdx := resolvePKIndices(syncCols, srcTable.PrimaryKey)
	if len(pkIdx) == 0 {
		res.Status = "NO_PK"
		res.Reason = "无主键表：不支持按主键行级精确对比，如需迁移可在「整库分片 / 高速克隆」模式下直灌"
		return res, nil
	}

	var tableMasker *masker.TableMasker
	if maskPipe != nil {
		tableMasker = maskPipe.ForTable(srcTable.Name, syncCols)
	}
	wrapSrc := func(it driver.RowIterator) driver.RowIterator {
		if tableMasker != nil {
			return &maskingRowIterator{base: it, tm: tableMasker}
		}
		return it
	}

	chunks, err := srcSess.PlanChunks(ctx, srcRef, opts.ChunkSize)
	if err != nil {
		return nil, fmt.Errorf("规划表 %s 对比分片失败: %w", srcTable.Name, err)
	}
	// 如果源表为空，PlanChunks 可能返回空切片，但目标表仍可能有多余记录（DELETE），因此强制补一个全区间分片
	if len(chunks) == 0 {
		chunks = []model.ChunkRange{{Index: 0}}
	}

	rowSeq := 0
	for _, cr := range chunks {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}

		// 无脱敏规则时优先走数据库侧双摘要短路，未变更分片毫秒级跳过
		if tableMasker == nil {
			srcCS, sErr := srcSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{
				Table:   srcRef,
				Chunk:   cr,
				Columns: syncCols,
				PKCols:  srcTable.PrimaryKey,
			})
			dstCS, dErr := dstSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{
				Table:   dstRef,
				Chunk:   cr,
				Columns: syncCols,
				PKCols:  srcTable.PrimaryKey,
			})
			if sErr == nil && dErr == nil &&
				srcCS.RowCount == dstCS.RowCount &&
				srcCS.HashXOR == dstCS.HashXOR &&
				srcCS.HashSum == dstCS.HashSum {
				res.SrcRowCount += srcCS.RowCount
				res.DstRowCount += dstCS.RowCount
				continue
			}
		}

		srcIter, err := srcSess.StreamChunk(ctx, nil, driver.StreamReq{
			Table:   srcRef,
			Chunk:   cr,
			Columns: syncCols,
			PKCols:  srcTable.PrimaryKey,
		})
		if err != nil {
			return nil, fmt.Errorf("读取源表 %s 分片失败: %w", srcTable.Name, err)
		}

		dstIter, err := dstSess.StreamChunk(ctx, nil, driver.StreamReq{
			Table:   dstRef,
			Chunk:   cr,
			Columns: syncCols,
			PKCols:  srcTable.PrimaryKey,
		})
		if err != nil {
			_ = srcIter.Close()
			return nil, fmt.Errorf("读取目标表 %s 分片失败: %w", srcTable.Name, err)
		}

		err = collectChunkDiffs(
			ctx,
			srcTable.Name,
			wrapSrc(srcIter),
			dstIter,
			pkIdx,
			srcTable.PrimaryKey,
			syncCols,
			opts.MaxRowsPerTable,
			&rowSeq,
			res,
		)
		_ = srcIter.Close()
		_ = dstIter.Close()
		if err != nil {
			return res, err
		}
	}

	if res.InsertCount > 0 || res.UpdateCount > 0 || res.DeleteCount > 0 {
		res.Status = "DIFF"
		if res.RowsTruncated {
			res.Reason = fmt.Sprintf("该表差异超过 %d 行，已展开前 %d 条样本；可勾选样本行精准同步，或切换为整表分片同步全部差异", opts.MaxRowsPerTable, opts.MaxRowsPerTable)
		}
	} else {
		res.Status = "SAME"
		res.Reason = "源库与目标库数据完全一致"
	}
	return res, nil
}

func collectChunkDiffs(
	ctx context.Context,
	tableName string,
	srcIter, dstIter driver.RowIterator,
	pkIndices []int,
	pkCols, colNames []string,
	maxRows int,
	rowSeq *int,
	out *DataDiffTable,
) error {
	readRow := func(it driver.RowIterator) ([]any, bool, error) {
		if !it.Next() {
			if err := it.Err(); err != nil {
				return nil, false, err
			}
			return nil, false, nil
		}
		vals, err := it.Values()
		if err != nil {
			return nil, false, err
		}
		cp := make([]any, len(vals))
		copy(cp, vals)
		return cp, true, nil
	}

	recordRow := func(op string, srcRow, dstRow []any) {
		if len(out.Rows) >= maxRows {
			out.RowsTruncated = true
			return
		}
		id := fmt.Sprintf("%s#%d", tableName, *rowSeq)
		*rowSeq++

		var pkVals []any
		var raw model.RowChange
		if op == "DELETE" {
			pkVals = extractPK(dstRow, pkIndices)
			raw = buildRowChange("DELETE", dstRow, pkIndices, colNames)
		} else {
			pkVals = extractPK(srcRow, pkIndices)
			raw = buildRowChange(op, srcRow, pkIndices, colNames)
		}

		item := DataDiffRow{
			ID:        id,
			Op:        op,
			PKDisplay: formatPKDisplay(pkCols, pkVals),
			Checked:   op != "DELETE", // 默认勾选新增与修改，删除默认不勾选防误删
			RawChange: raw,
		}
		if srcRow != nil {
			item.SourceValues = formatRowDisplayMap(colNames, srcRow)
		}
		if dstRow != nil {
			item.TargetValues = formatRowDisplayMap(colNames, dstRow)
		}
		if op == "UPDATE" && srcRow != nil && dstRow != nil {
			item.ChangedColumns = diffChangedColumnNames(colNames, srcRow, dstRow)
		}
		out.Rows = append(out.Rows, item)
	}

	srcRow, hasSrc, err := readRow(srcIter)
	if err != nil {
		return fmt.Errorf("读取源表数据失败: %w", err)
	}
	dstRow, hasDst, err := readRow(dstIter)
	if err != nil {
		return fmt.Errorf("读取目标表数据失败: %w", err)
	}

	for hasSrc || hasDst {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case hasSrc && !hasDst:
			out.SrcRowCount++
			out.InsertCount++
			recordRow("INSERT", srcRow, nil)
			srcRow, hasSrc, err = readRow(srcIter)
			if err != nil {
				return err
			}
		case !hasSrc && hasDst:
			out.DstRowCount++
			out.DeleteCount++
			recordRow("DELETE", nil, dstRow)
			dstRow, hasDst, err = readRow(dstIter)
			if err != nil {
				return err
			}
		default:
			cmp := ComparePK(extractPK(srcRow, pkIndices), extractPK(dstRow, pkIndices))
			switch {
			case cmp < 0:
				out.SrcRowCount++
				out.InsertCount++
				recordRow("INSERT", srcRow, nil)
				srcRow, hasSrc, err = readRow(srcIter)
				if err != nil {
					return err
				}
			case cmp > 0:
				out.DstRowCount++
				out.DeleteCount++
				recordRow("DELETE", nil, dstRow)
				dstRow, hasDst, err = readRow(dstIter)
				if err != nil {
					return err
				}
			default:
				out.SrcRowCount++
				out.DstRowCount++
				if !RowsEqual(srcRow, dstRow) {
					out.UpdateCount++
					recordRow("UPDATE", srcRow, dstRow)
				}
				srcRow, hasSrc, err = readRow(srcIter)
				if err != nil {
					return err
				}
				dstRow, hasDst, err = readRow(dstIter)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ApplySelectedRows 将用户勾选的无损强类型 RowChange 分批精准写入目标表。
func ApplySelectedRows(
	ctx context.Context,
	dstSess SyncSession,
	dstRef driver.TableRef,
	pkCols, allCols []string,
	changes []model.RowChange,
	batchSize int,
	onBatchApplied func(inserted, updated, deleted int64),
) (inserted, updated, deleted int64, err error) {
	if len(changes) == 0 {
		return 0, 0, 0, nil
	}
	if batchSize <= 0 {
		batchSize = 200
	}

	for start := 0; start < len(changes); start += batchSize {
		if ctx.Err() != nil {
			return inserted, updated, deleted, ctx.Err()
		}
		end := start + batchSize
		if end > len(changes) {
			end = len(changes)
		}
		chunk := changes[start:end]

		var bIns, bUpd, bDel int64
		hasDelete := false
		for _, rc := range chunk {
			switch rc.Op {
			case "INSERT":
				bIns++
			case "UPDATE":
				bUpd++
			case "DELETE":
				bDel++
				hasDelete = true
			}
		}

		if err := dstSess.ApplyChanges(ctx, dstRef, pkCols, allCols, chunk, driver.WriteOpts{
			BatchSize:   batchSize,
			AllowDelete: hasDelete,
		}); err != nil {
			return inserted, updated, deleted, err
		}

		inserted += bIns
		updated += bUpd
		deleted += bDel
		if onBatchApplied != nil {
			onBatchApplied(bIns, bUpd, bDel)
		}
	}

	if hook, ok := dstSess.(PostSyncHook); ok {
		_ = hook.PostSyncTable(ctx, dstRef)
	}
	return inserted, updated, deleted, nil
}

// ApplyFullTableDiff 对差异截断的大表执行完整分片流式差异同步（与主引擎同算法）。
func ApplyFullTableDiff(
	ctx context.Context,
	srcSess, dstSess SyncSession,
	srcRef, dstRef driver.TableRef,
	pkCols, allCols []string,
	maskPipe *masker.Pipeline,
	allowDelete bool,
	chunkSize int64,
	batchSize int,
	onBatchApplied func(inserted, updated, deleted int64),
) (inserted, updated, deleted int64, err error) {
	if chunkSize <= 0 {
		chunkSize = 30000
	}
	if batchSize <= 0 {
		batchSize = 500
	}
	pkIdx := resolvePKIndices(allCols, pkCols)
	if len(pkIdx) == 0 {
		return 0, 0, 0, fmt.Errorf("表 %s 无有效主键，不支持按主键差异同步", srcRef.Table)
	}

	var tableMasker *masker.TableMasker
	if maskPipe != nil {
		tableMasker = maskPipe.ForTable(srcRef.Table, allCols)
	}
	wrapSrc := func(it driver.RowIterator) driver.RowIterator {
		if tableMasker != nil {
			return &maskingRowIterator{base: it, tm: tableMasker}
		}
		return it
	}

	chunks, err := srcSess.PlanChunks(ctx, srcRef, chunkSize)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(chunks) == 0 {
		chunks = []model.ChunkRange{{Index: 0}}
	}

	for _, cr := range chunks {
		if ctx.Err() != nil {
			return inserted, updated, deleted, ctx.Err()
		}
		if tableMasker == nil {
			srcCS, sErr := srcSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{Table: srcRef, Chunk: cr, Columns: allCols, PKCols: pkCols})
			dstCS, dErr := dstSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{Table: dstRef, Chunk: cr, Columns: allCols, PKCols: pkCols})
			if sErr == nil && dErr == nil &&
				srcCS.RowCount == dstCS.RowCount &&
				srcCS.HashXOR == dstCS.HashXOR &&
				srcCS.HashSum == dstCS.HashSum {
				continue
			}
		}

		srcIter, err := srcSess.StreamChunk(ctx, nil, driver.StreamReq{Table: srcRef, Chunk: cr, Columns: allCols, PKCols: pkCols})
		if err != nil {
			return inserted, updated, deleted, err
		}
		dstIter, err := dstSess.StreamChunk(ctx, nil, driver.StreamReq{Table: dstRef, Chunk: cr, Columns: allCols, PKCols: pkCols})
		if err != nil {
			_ = srcIter.Close()
			return inserted, updated, deleted, err
		}

		_, err = MergeDiffChunk(wrapSrc(srcIter), dstIter, pkIdx, allCols, allowDelete, batchSize, func(batch []model.RowChange) error {
			if err := dstSess.ApplyChanges(ctx, dstRef, pkCols, allCols, batch, driver.WriteOpts{
				BatchSize:   batchSize,
				AllowDelete: allowDelete,
			}); err != nil {
				return err
			}
			var bIns, bUpd, bDel int64
			for _, rc := range batch {
				switch rc.Op {
				case "INSERT":
					bIns++
				case "UPDATE":
					bUpd++
				case "DELETE":
					bDel++
				}
			}
			inserted += bIns
			updated += bUpd
			deleted += bDel
			if onBatchApplied != nil {
				onBatchApplied(bIns, bUpd, bDel)
			}
			return nil
		})
		_ = srcIter.Close()
		_ = dstIter.Close()
		if err != nil {
			return inserted, updated, deleted, err
		}
	}

	if hook, ok := dstSess.(PostSyncHook); ok {
		_ = hook.PostSyncTable(ctx, dstRef)
	}
	return inserted, updated, deleted, nil
}

func diffChangedColumnNames(colNames []string, srcRow, dstRow []any) []string {
	var changed []string
	for i, name := range colNames {
		if i >= len(srcRow) || i >= len(dstRow) {
			continue
		}
		nullA, bytesA := CanonicalBytes(srcRow[i])
		nullB, bytesB := CanonicalBytes(dstRow[i])
		if nullA != nullB || (!nullA && !bytes.Equal(bytesA, bytesB)) {
			changed = append(changed, name)
		}
	}
	return changed
}

func formatPKDisplay(pkCols []string, pkVals []any) string {
	parts := make([]string, 0, len(pkCols))
	for i, col := range pkCols {
		var val any
		if i < len(pkVals) {
			val = pkVals[i]
		}
		parts = append(parts, fmt.Sprintf("%s=%s", col, formatDisplayCell(val)))
	}
	return strings.Join(parts, ", ")
}

func formatRowDisplayMap(colNames []string, row []any) map[string]string {
	out := make(map[string]string, len(colNames))
	for i, name := range colNames {
		if i < len(row) {
			out[name] = formatDisplayCell(row[i])
		}
	}
	return out
}

func formatDisplayCell(v any) string {
	if v == nil {
		return "NULL"
	}
	switch x := v.(type) {
	case time.Time:
		return x.Format("2006-01-02 15:04:05")
	case []byte:
		if !utf8.Valid(x) {
			return fmt.Sprintf("<BLOB %d B>", len(x))
		}
		return truncateRunes(string(x), maxDisplayCellRunes)
	case string:
		return truncateRunes(x, maxDisplayCellRunes)
	default:
		_, b := CanonicalBytes(v)
		return truncateRunes(string(b), maxDisplayCellRunes)
	}
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}
