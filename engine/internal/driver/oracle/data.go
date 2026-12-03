package oracle

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Session) EstimateTable(ctx context.Context, ref driver.TableRef) (*driver.TableStats, error) {
	owner := strings.ToUpper(strings.TrimSpace(ref.Schema))
	if owner == "" {
		_ = s.db.QueryRowContext(ctx, `SELECT USER FROM DUAL`).Scan(&owner)
	}

	var numRows sql.NullInt64
	_ = s.db.QueryRowContext(ctx, `
SELECT NUM_ROWS FROM ALL_TABLES WHERE OWNER = :1 AND TABLE_NAME = :2`,
		owner, ref.Table).Scan(&numRows)

	pkRows, err := s.db.QueryContext(ctx, `
SELECT cc.COLUMN_NAME
FROM ALL_CONSTRAINTS c
JOIN ALL_CONS_COLUMNS cc
  ON cc.OWNER = c.OWNER AND cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME AND cc.TABLE_NAME = c.TABLE_NAME
WHERE c.OWNER = :1 AND c.TABLE_NAME = :2 AND c.CONSTRAINT_TYPE = 'P'
ORDER BY cc.POSITION`, owner, ref.Table)
	if err != nil {
		return nil, err
	}
	defer pkRows.Close()

	pkCols := make([]string, 0)
	for pkRows.Next() {
		var col string
		if err := pkRows.Scan(&col); err != nil {
			return nil, err
		}
		pkCols = append(pkCols, col)
	}
	return &driver.TableStats{
		EstimatedRows: numRows.Int64,
		PrimaryKey:    pkCols,
	}, pkRows.Err()
}

func (s *Session) PlanChunks(ctx context.Context, ref driver.TableRef, targetRows int64) ([]model.ChunkRange, error) {
	if targetRows <= 0 {
		targetRows = 30000
	}
	stats, err := s.EstimateTable(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(stats.PrimaryKey) != 1 || stats.EstimatedRows <= targetRows {
		return []model.ChunkRange{{Index: 0}}, nil
	}

	pkCol := quoteOracle(stats.PrimaryKey[0])
	tbl := qualifiedOracleTable(ref)

	var minVal any
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf("SELECT MIN(%s) FROM %s", pkCol, tbl)).Scan(&minVal); err != nil || minVal == nil {
		return []model.ChunkRange{{Index: 0}}, nil
	}

	chunks := make([]model.ChunkRange, 0)
	curLower := minVal
	idx := 0
	const maxChunksPerTable = 20000

	for idx < maxChunksPerTable {
		var nextBound any
		q := fmt.Sprintf(
			"SELECT %s FROM %s WHERE %s >= :1 ORDER BY %s ASC OFFSET %d ROWS FETCH NEXT 1 ROWS ONLY",
			pkCol, tbl, pkCol, pkCol, targetRows,
		)
		err := s.db.QueryRowContext(ctx, q, curLower).Scan(&nextBound)
		if err == sql.ErrNoRows || nextBound == nil {
			chunks = append(chunks, model.ChunkRange{
				Index:      idx,
				LowerBound: []any{curLower},
			})
			break
		}
		if err != nil {
			// 兼容 Oracle 11g（不支持 OFFSET/FETCH）：优雅退回单分片同步
			return []model.ChunkRange{{Index: 0}}, nil
		}
		chunks = append(chunks, model.ChunkRange{
			Index:      idx,
			LowerBound: []any{curLower},
			UpperBound: []any{nextBound},
		})
		curLower = nextBound
		idx++
	}
	if len(chunks) == 0 {
		return []model.ChunkRange{{Index: 0}}, nil
	}
	return chunks, nil
}

// ChunkChecksum 在 Oracle 侧使用 ORA_HASH 计算顺序无关双摘要，并处理 Oracle 空串等价 NULL 语义
func (s *Session) ChunkChecksum(ctx context.Context, _ *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	tbl := qualifiedOracleTable(req.Table)
	parts := make([]string, 0, len(req.Columns))
	for _, col := range req.Columns {
		q := quoteOracle(col)
		parts = append(parts, fmt.Sprintf("NVL(TO_CHAR(%s), '<NULL>')", q))
	}
	concatExpr := strings.Join(parts, " || '#' || ")
	h1 := fmt.Sprintf("ORA_HASH(%s)", concatExpr)
	h2 := fmt.Sprintf("ORA_HASH(%s, 4294967295, 1315423911)", concatExpr)

	whereSQL, args := buildOracleChunkWhere(req.Chunk, req.PKCols)
	q := fmt.Sprintf(
		"SELECT COUNT(*), NVL(TO_CHAR(SUM(%s)), '0'), NVL(TO_CHAR(SUM(%s)), '0') FROM %s%s",
		h1, h2, tbl, whereSQL,
	)

	var count int64
	var hash1, hash2 string
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&count, &hash1, &hash2); err != nil {
		return nil, fmt.Errorf("Oracle 分片校验和计算失败 (%s): %w", req.Table.Table, err)
	}
	return &driver.ChecksumResult{
		RowCount: count,
		HashXOR:  hash1,
		HashSum:  hash2,
	}, nil
}

func (s *Session) StreamChunk(ctx context.Context, _ *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	tbl := qualifiedOracleTable(req.Table)
	quotedCols := make([]string, len(req.Columns))
	for i, c := range req.Columns {
		quotedCols[i] = quoteOracle(c)
	}
	whereSQL, args := buildOracleChunkWhere(req.Chunk, req.PKCols)

	orderSQL := ""
	if len(req.PKCols) > 0 {
		orderCols := make([]string, len(req.PKCols))
		for i, c := range req.PKCols {
			orderCols[i] = quoteOracle(c) + " ASC"
		}
		orderSQL = " ORDER BY " + strings.Join(orderCols, ", ")
	}

	q := fmt.Sprintf("SELECT %s FROM %s%s%s", strings.Join(quotedCols, ", "), tbl, whereSQL, orderSQL)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("Oracle 流式读取分片失败 (%s): %w", req.Table.Table, err)
	}
	return &oracleRowIterator{rows: rows, colCount: len(req.Columns)}, nil
}

// ApplyChanges 在每批独立事务内使用 Oracle 原生幂等 MERGE INTO 与 DELETE 回放变更
func (s *Session) ApplyChanges(ctx context.Context, ref driver.TableRef, pkCols, allCols []string, batch []model.RowChange, opts driver.WriteOpts) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	tbl := qualifiedOracleTable(ref)
	mergeSQL := buildOracleMergeSQL(tbl, pkCols, allCols)

	var mergeStmt *sql.Stmt
	var delStmt *sql.Stmt
	defer func() {
		if mergeStmt != nil {
			_ = mergeStmt.Close()
		}
		if delStmt != nil {
			_ = delStmt.Close()
		}
	}()

	for _, ch := range batch {
		if ch.Op == "DELETE" {
			if !opts.AllowDelete || len(pkCols) == 0 {
				continue
			}
			if delStmt == nil {
				conds := make([]string, len(pkCols))
				for i, c := range pkCols {
					conds[i] = fmt.Sprintf("%s = :%d", quoteOracle(c), i+1)
				}
				delStmt, err = tx.PrepareContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE %s", tbl, strings.Join(conds, " AND ")))
				if err != nil {
					return err
				}
			}
			if _, err := delStmt.ExecContext(ctx, ch.PK...); err != nil {
				return err
			}
			continue
		}

		if mergeStmt == nil {
			mergeStmt, err = tx.PrepareContext(ctx, mergeSQL)
			if err != nil {
				return err
			}
		}
		args := make([]any, len(allCols))
		for i, c := range allCols {
			args[i] = ch.Values[c]
		}
		if _, err := mergeStmt.ExecContext(ctx, args...); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Session) BulkCopy(ctx context.Context, ref driver.TableRef, cols []string, iter driver.RowIterator, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = 1000
	}
	tbl := qualifiedOracleTable(ref)
	quotedCols := make([]string, len(cols))
	binds := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteOracle(c)
		binds[i] = fmt.Sprintf(":%d", i+1)
	}
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tbl, strings.Join(quotedCols, ", "), strings.Join(binds, ", "))

	var total int64
	buf := make([][]any, 0, batchSize)

	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		stmt, err := tx.PrepareContext(ctx, insertSQL)
		if err != nil {
			return err
		}
		defer stmt.Close()

		for _, row := range buf {
			if _, err := stmt.ExecContext(ctx, row...); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		total += int64(len(buf))
		buf = buf[:0]
		return nil
	}

	for iter.Next() {
		vals, err := iter.Values()
		if err != nil {
			return total, err
		}
		cp := make([]any, len(vals))
		copy(cp, vals)
		buf = append(buf, cp)
		if len(buf) >= batchSize {
			if err := flush(); err != nil {
				return total, err
			}
		}
	}
	if err := iter.Err(); err != nil {
		return total, err
	}
	if err := flush(); err != nil {
		return total, err
	}
	return total, nil
}

func buildOracleMergeSQL(tbl string, pkCols, allCols []string) string {
	pkSet := make(map[string]bool, len(pkCols))
	for _, pk := range pkCols {
		pkSet[pk] = true
	}

	dualSelects := make([]string, len(allCols))
	insertCols := make([]string, len(allCols))
	insertVals := make([]string, len(allCols))
	updateSets := make([]string, 0, len(allCols))

	for i, c := range allCols {
		q := quoteOracle(c)
		dualSelects[i] = fmt.Sprintf(":%d AS %s", i+1, q)
		insertCols[i] = q
		insertVals[i] = "s." + q
		if !pkSet[c] {
			updateSets = append(updateSets, fmt.Sprintf("t.%s = s.%s", q, q))
		}
	}

	onConds := make([]string, len(pkCols))
	for i, pk := range pkCols {
		q := quoteOracle(pk)
		onConds[i] = fmt.Sprintf("t.%s = s.%s", q, q)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("MERGE INTO %s t USING (SELECT %s FROM DUAL) s ON (%s)",
		tbl, strings.Join(dualSelects, ", "), strings.Join(onConds, " AND ")))
	if len(updateSets) > 0 {
		b.WriteString(" WHEN MATCHED THEN UPDATE SET ")
		b.WriteString(strings.Join(updateSets, ", "))
	}
	b.WriteString(fmt.Sprintf(" WHEN NOT MATCHED THEN INSERT (%s) VALUES (%s)",
		strings.Join(insertCols, ", "), strings.Join(insertVals, ", ")))
	return b.String()
}

func buildOracleChunkWhere(chunk model.ChunkRange, pkCols []string) (string, []any) {
	if len(pkCols) == 0 || (len(chunk.LowerBound) == 0 && len(chunk.UpperBound) == 0) {
		return "", nil
	}
	pk := quoteOracle(pkCols[0])
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	idx := 1
	if len(chunk.LowerBound) > 0 {
		conds = append(conds, fmt.Sprintf("%s >= :%d", pk, idx))
		args = append(args, chunk.LowerBound[0])
		idx++
	}
	if len(chunk.UpperBound) > 0 {
		conds = append(conds, fmt.Sprintf("%s < :%d", pk, idx))
		args = append(args, chunk.UpperBound[0])
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

type oracleRowIterator struct {
	rows     *sql.Rows
	colCount int
	vals     []any
	ptrs     []any
	scanErr  error
}

func (it *oracleRowIterator) Next() bool {
	if it.scanErr != nil || !it.rows.Next() {
		return false
	}
	if it.vals == nil {
		it.vals = make([]any, it.colCount)
		it.ptrs = make([]any, it.colCount)
		for i := range it.vals {
			it.ptrs[i] = &it.vals[i]
		}
	}
	it.scanErr = it.rows.Scan(it.ptrs...)
	return it.scanErr == nil
}

func (it *oracleRowIterator) Values() ([]any, error) {
	if it.scanErr != nil {
		return nil, it.scanErr
	}
	return it.vals, nil
}

func (it *oracleRowIterator) Err() error {
	if it.scanErr != nil {
		return it.scanErr
	}
	return it.rows.Err()
}

func (it *oracleRowIterator) Close() error {
	return it.rows.Close()
}
