package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func quoteMySQL(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func qualifiedMySQLTable(ref driver.TableRef) string {
	if ref.Schema != "" {
		return quoteMySQL(ref.Schema) + "." + quoteMySQL(ref.Table)
	}
	return quoteMySQL(ref.Table)
}

func (s *Session) EstimateTable(ctx context.Context, ref driver.TableRef) (*driver.TableStats, error) {
	var rowsEst, dataLen sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT TABLE_ROWS, DATA_LENGTH
FROM INFORMATION_SCHEMA.TABLES
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`, ref.Schema, ref.Table).Scan(&rowsEst, &dataLen)
	if err != nil {
		return nil, fmt.Errorf("估算 MySQL 表统计失败 (%s.%s): %w", ref.Schema, ref.Table, err)
	}

	pkRows, err := s.db.QueryContext(ctx, `
SELECT COLUMN_NAME
FROM INFORMATION_SCHEMA.STATISTICS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND INDEX_NAME = 'PRIMARY'
ORDER BY SEQ_IN_INDEX`, ref.Schema, ref.Table)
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
		EstimatedRows: rowsEst.Int64,
		DataBytes:     dataLen.Int64,
		PrimaryKey:    pkCols,
	}, pkRows.Err()
}

// PlanChunks 使用主键有序游标步进采样生成均匀 [lower, upper) 闭开区间，避免稀疏 ID 空洞倾斜。
func (s *Session) PlanChunks(ctx context.Context, ref driver.TableRef, targetRows int64) ([]model.ChunkRange, error) {
	if targetRows <= 0 {
		targetRows = 30000
	}
	stats, err := s.EstimateTable(ctx, ref)
	if err != nil {
		return nil, err
	}
	// 无主键或小表直接单分片处理
	if len(stats.PrimaryKey) != 1 || stats.EstimatedRows <= targetRows {
		return []model.ChunkRange{{Index: 0}}, nil
	}

	pkCol := quoteMySQL(stats.PrimaryKey[0])
	tbl := qualifiedMySQLTable(ref)

	var minVal any
	err = s.db.QueryRowContext(ctx, fmt.Sprintf("SELECT MIN(%s) FROM %s", pkCol, tbl)).Scan(&minVal)
	if err != nil || minVal == nil {
		return []model.ChunkRange{{Index: 0}}, nil
	}
	minVal = normalizeBoundValue(minVal)

	chunks := make([]model.ChunkRange, 0)
	curLower := minVal
	idx := 0
	const maxChunksPerTable = 20000

	for idx < maxChunksPerTable {
		var nextBound any
		query := fmt.Sprintf("SELECT %s FROM %s WHERE %s >= ? ORDER BY %s ASC LIMIT 1 OFFSET %d", pkCol, tbl, pkCol, pkCol, targetRows)
		err := s.db.QueryRowContext(ctx, query, curLower).Scan(&nextBound)
		if err == sql.ErrNoRows || nextBound == nil {
			chunks = append(chunks, model.ChunkRange{
				Index:      idx,
				LowerBound: []any{curLower},
			})
			break
		}
		if err != nil {
			return nil, fmt.Errorf("MySQL 主键游标切分失败 (%s): %w", ref.Table, err)
		}
		nextBound = normalizeBoundValue(nextBound)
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

// ChunkChecksum 在 MySQL 侧计算分片 COUNT(*) + 顺序无关 BIT_XOR + SUM 双摘要，并显式编入 ISNULL 位图防空串碰撞。
func (s *Session) ChunkChecksum(ctx context.Context, _ *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	tbl := qualifiedMySQLTable(req.Table)
	parts := make([]string, 0, len(req.Columns)*2)
	for _, col := range req.Columns {
		q := quoteMySQL(col)
		parts = append(parts, fmt.Sprintf("IF(%s IS NULL, '0', '1')", q), fmt.Sprintf("COALESCE(CAST(%s AS CHAR), '')", q))
	}
	rowExpr := fmt.Sprintf("CRC32(CONCAT_WS('#', %s))", strings.Join(parts, ", "))

	whereSQL, args := buildMySQLChunkWhere(req.Chunk, req.PKCols)
	query := fmt.Sprintf(
		"SELECT COUNT(*), COALESCE(BIT_XOR(%s), 0), COALESCE(SUM(%s), 0) FROM %s%s",
		rowExpr, rowExpr, tbl, whereSQL,
	)

	var count int64
	var xorVal, sumVal string
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count, &xorVal, &sumVal); err != nil {
		return nil, fmt.Errorf("MySQL 分片校验和计算失败 (%s): %w", req.Table.Table, err)
	}
	return &driver.ChecksumResult{
		RowCount: count,
		HashXOR:  xorVal,
		HashSum:  sumVal,
	}, nil
}

func (s *Session) StreamChunk(ctx context.Context, _ *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	tbl := qualifiedMySQLTable(req.Table)
	quotedCols := make([]string, len(req.Columns))
	for i, c := range req.Columns {
		quotedCols[i] = quoteMySQL(c)
	}
	whereSQL, args := buildMySQLChunkWhere(req.Chunk, req.PKCols)

	orderSQL := ""
	if len(req.PKCols) > 0 {
		orderCols := make([]string, len(req.PKCols))
		for i, c := range req.PKCols {
			orderCols[i] = quoteMySQL(c) + " ASC"
		}
		orderSQL = " ORDER BY " + strings.Join(orderCols, ", ")
	}

	query := fmt.Sprintf("SELECT %s FROM %s%s%s", strings.Join(quotedCols, ", "), tbl, whereSQL, orderSQL)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("MySQL 流式读取分片失败 (%s): %w", req.Table.Table, err)
	}
	return &sqlRowIterator{rows: rows, colCount: len(req.Columns)}, nil
}

func (s *Session) ApplyChanges(ctx context.Context, ref driver.TableRef, pkCols, allCols []string, batch []model.RowChange, opts driver.WriteOpts) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	tbl := qualifiedMySQLTable(ref)
	upserts := make([]model.RowChange, 0, len(batch))
	deletes := make([]model.RowChange, 0)
	for _, ch := range batch {
		if ch.Op == "DELETE" {
			if opts.AllowDelete {
				deletes = append(deletes, ch)
			}
		} else {
			upserts = append(upserts, ch)
		}
	}

	if len(upserts) > 0 {
		if err := execMySQLUpsertBatch(ctx, tx, tbl, allCols, upserts); err != nil {
			return err
		}
	}
	if len(deletes) > 0 && len(pkCols) > 0 {
		if err := execMySQLDeleteBatch(ctx, tx, tbl, pkCols, deletes); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Session) BulkCopy(ctx context.Context, ref driver.TableRef, cols []string, iter driver.RowIterator, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = 1000
	}
	tbl := qualifiedMySQLTable(ref)
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	_, _ = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0")
	_, _ = conn.ExecContext(ctx, "SET UNIQUE_CHECKS = 0")
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SET UNIQUE_CHECKS = 1")
		_, _ = conn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS = 1")
	}()

	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteMySQL(c)
	}
	colHeader := strings.Join(quotedCols, ", ")
	rowPlaceholder := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"

	var total int64
	bufRows := make([][]any, 0, batchSize)

	flush := func() error {
		if len(bufRows) == 0 {
			return nil
		}
		placeholders := make([]string, len(bufRows))
		args := make([]any, 0, len(bufRows)*len(cols))
		for i, r := range bufRows {
			placeholders[i] = rowPlaceholder
			args = append(args, r...)
		}
		q := fmt.Sprintf("INSERT IGNORE INTO %s (%s) VALUES %s", tbl, colHeader, strings.Join(placeholders, ","))
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			return err
		}
		total += int64(len(bufRows))
		bufRows = bufRows[:0]
		return nil
	}

	for iter.Next() {
		vals, err := iter.Values()
		if err != nil {
			return total, err
		}
		cp := make([]any, len(vals))
		copy(cp, vals)
		bufRows = append(bufRows, cp)
		if len(bufRows) >= batchSize {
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

func execMySQLUpsertBatch(ctx context.Context, tx *sql.Tx, tbl string, cols []string, rows []model.RowChange) error {
	quotedCols := make([]string, len(cols))
	updates := make([]string, len(cols))
	for i, c := range cols {
		q := quoteMySQL(c)
		quotedCols[i] = q
		updates[i] = fmt.Sprintf("%s = VALUES(%s)", q, q)
	}
	rowPlaceholder := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"
	placeholders := make([]string, len(rows))
	args := make([]any, 0, len(rows)*len(cols))
	for i, rc := range rows {
		placeholders[i] = rowPlaceholder
		for _, c := range cols {
			args = append(args, rc.Values[c])
		}
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES %s ON DUPLICATE KEY UPDATE %s",
		tbl, strings.Join(quotedCols, ", "), strings.Join(placeholders, ","), strings.Join(updates, ", "))
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

func execMySQLDeleteBatch(ctx context.Context, tx *sql.Tx, tbl string, pkCols []string, rows []model.RowChange) error {
	if len(pkCols) == 1 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(rows)), ",")
		args := make([]any, len(rows))
		for i, rc := range rows {
			args[i] = rc.PK[0]
		}
		q := fmt.Sprintf("DELETE FROM %s WHERE %s IN (%s)", tbl, quoteMySQL(pkCols[0]), ph)
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	conds := make([]string, len(pkCols))
	for i, c := range pkCols {
		conds[i] = quoteMySQL(c) + " = ?"
	}
	q := fmt.Sprintf("DELETE FROM %s WHERE %s", tbl, strings.Join(conds, " AND "))
	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, rc := range rows {
		if _, err := stmt.ExecContext(ctx, rc.PK...); err != nil {
			return err
		}
	}
	return nil
}

func buildMySQLChunkWhere(chunk model.ChunkRange, pkCols []string) (string, []any) {
	if len(pkCols) == 0 || (len(chunk.LowerBound) == 0 && len(chunk.UpperBound) == 0) {
		return "", nil
	}
	pk := quoteMySQL(pkCols[0])
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if len(chunk.LowerBound) > 0 {
		conds = append(conds, pk+" >= ?")
		args = append(args, chunk.LowerBound[0])
	}
	if len(chunk.UpperBound) > 0 {
		conds = append(conds, pk+" < ?")
		args = append(args, chunk.UpperBound[0])
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func normalizeBoundValue(v any) any {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

type sqlRowIterator struct {
	rows     *sql.Rows
	colCount int
	vals     []any
	ptrs     []any
	scanErr  error
}

func (it *sqlRowIterator) Next() bool {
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

func (it *sqlRowIterator) Values() ([]any, error) {
	if it.scanErr != nil {
		return nil, it.scanErr
	}
	return it.vals, nil
}

func (it *sqlRowIterator) Err() error {
	if it.scanErr != nil {
		return it.scanErr
	}
	return it.rows.Err()
}

func (it *sqlRowIterator) Close() error {
	return it.rows.Close()
}
