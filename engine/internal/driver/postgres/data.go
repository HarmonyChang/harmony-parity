package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func quotePG(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func qualifiedPGTable(ref driver.TableRef) string {
	schema := ref.Schema
	if schema == "" {
		schema = "public"
	}
	return quotePG(schema) + "." + quotePG(ref.Table)
}

func (s *Session) EstimateTable(ctx context.Context, ref driver.TableRef) (*driver.TableStats, error) {
	schema := ref.Schema
	if schema == "" {
		schema = "public"
	}
	var estRows float64
	var dataBytes int64
	err := s.pool.QueryRow(ctx, `
SELECT GREATEST(c.reltuples, 0), pg_relation_size(c.oid)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname = $2`, schema, ref.Table).Scan(&estRows, &dataBytes)
	if err != nil {
		return nil, fmt.Errorf("估算 PostgreSQL 表统计失败 (%s.%s): %w", schema, ref.Table, err)
	}

	rows, err := s.pool.Query(ctx, `
SELECT a.attname
FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class t ON t.oid = i.indrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
WHERE n.nspname = $1 AND t.relname = $2 AND i.indisprimary
ORDER BY k.ord`, schema, ref.Table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	pkCols := make([]string, 0)
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return nil, err
		}
		pkCols = append(pkCols, col)
	}
	return &driver.TableStats{
		EstimatedRows: int64(estRows),
		DataBytes:     dataBytes,
		PrimaryKey:    pkCols,
	}, rows.Err()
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

	pkCol := quotePG(stats.PrimaryKey[0])
	tbl := qualifiedPGTable(ref)

	var minVal any
	if err := s.pool.QueryRow(ctx, fmt.Sprintf("SELECT MIN(%s) FROM %s", pkCol, tbl)).Scan(&minVal); err != nil || minVal == nil {
		return []model.ChunkRange{{Index: 0}}, nil
	}

	chunks := make([]model.ChunkRange, 0)
	curLower := minVal
	idx := 0
	const maxChunksPerTable = 20000

	for idx < maxChunksPerTable {
		var nextBound any
		q := fmt.Sprintf("SELECT %s FROM %s WHERE %s >= $1 ORDER BY %s ASC LIMIT 1 OFFSET %d", pkCol, tbl, pkCol, pkCol, targetRows)
		err := s.pool.QueryRow(ctx, q, curLower).Scan(&nextBound)
		if err == pgx.ErrNoRows || nextBound == nil {
			chunks = append(chunks, model.ChunkRange{
				Index:      idx,
				LowerBound: []any{curLower},
			})
			break
		}
		if err != nil {
			return nil, fmt.Errorf("PostgreSQL 主键游标切分失败 (%s): %w", ref.Table, err)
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

// ChunkChecksum 在 PostgreSQL 侧计算 COUNT(*) + 顺序无关 BIT_XOR(hashtextextended) + SUM 双摘要
func (s *Session) ChunkChecksum(ctx context.Context, _ *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error) {
	tbl := qualifiedPGTable(req.Table)
	parts := make([]string, 0, len(req.Columns)*2)
	for _, col := range req.Columns {
		q := quotePG(col)
		parts = append(parts, fmt.Sprintf("CASE WHEN %s IS NULL THEN '0' ELSE '1' END", q), fmt.Sprintf("COALESCE(%s::text, '')", q))
	}
	hashExpr := fmt.Sprintf("hashtextextended(concat_ws('#', %s), 0)", strings.Join(parts, ", "))
	whereSQL, args := buildPGChunkWhere(req.Chunk, req.PKCols)

	q := fmt.Sprintf(
		"SELECT COUNT(*), COALESCE(bit_xor(%s), 0)::text, COALESCE(SUM(%s), 0)::text FROM %s%s",
		hashExpr, hashExpr, tbl, whereSQL,
	)
	var count int64
	var xorVal, sumVal string
	if err := s.pool.QueryRow(ctx, q, args...).Scan(&count, &xorVal, &sumVal); err != nil {
		return nil, fmt.Errorf("PostgreSQL 分片校验和计算失败 (%s): %w", req.Table.Table, err)
	}
	return &driver.ChecksumResult{
		RowCount: count,
		HashXOR:  xorVal,
		HashSum:  sumVal,
	}, nil
}

func (s *Session) StreamChunk(ctx context.Context, _ *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error) {
	tbl := qualifiedPGTable(req.Table)
	quotedCols := make([]string, len(req.Columns))
	for i, c := range req.Columns {
		quotedCols[i] = quotePG(c)
	}
	whereSQL, args := buildPGChunkWhere(req.Chunk, req.PKCols)

	orderSQL := ""
	if len(req.PKCols) > 0 {
		orderCols := make([]string, len(req.PKCols))
		for i, c := range req.PKCols {
			orderCols[i] = quotePG(c) + " ASC"
		}
		orderSQL = " ORDER BY " + strings.Join(orderCols, ", ")
	}

	q := fmt.Sprintf("SELECT %s FROM %s%s%s", strings.Join(quotedCols, ", "), tbl, whereSQL, orderSQL)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL 流式读取分片失败 (%s): %w", req.Table.Table, err)
	}
	return &pgxRowIterator{rows: rows}, nil
}

func (s *Session) ApplyChanges(ctx context.Context, ref driver.TableRef, pkCols, allCols []string, batch []model.RowChange, opts driver.WriteOpts) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tbl := qualifiedPGTable(ref)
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
		if err := execPGUpsertBatch(ctx, tx, tbl, pkCols, allCols, upserts); err != nil {
			return err
		}
	}
	if len(deletes) > 0 && len(pkCols) > 0 {
		if err := execPGDeleteBatch(ctx, tx, tbl, pkCols, deletes); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// BulkCopy 直接使用 pgx.CopyFrom 原生 COPY FROM STDIN 协议，百万行灌数比普通 INSERT 快一个数量级
func (s *Session) BulkCopy(ctx context.Context, ref driver.TableRef, cols []string, iter driver.RowIterator, _ int) (int64, error) {
	schema := ref.Schema
	if schema == "" {
		schema = "public"
	}
	return s.pool.CopyFrom(
		ctx,
		pgx.Identifier{schema, ref.Table},
		cols,
		&pgxCopySource{iter: iter},
	)
}

// PostSyncTable 在 PostgreSQL 表数据同步或克隆完成后自动推进关联自增 Sequence，防止后续业务插入报主键冲突
func (s *Session) PostSyncTable(ctx context.Context, ref driver.TableRef) error {
	schema := ref.Schema
	if schema == "" {
		schema = "public"
	}
	tbl := qualifiedPGTable(ref)

	rows, err := s.pool.Query(ctx, `
SELECT a.attname, pg_catalog.pg_get_serial_sequence($1, a.attname)
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $2 AND c.relname = $3 AND a.attnum > 0 AND NOT a.attisdropped`,
		tbl, schema, ref.Table)
	if err != nil {
		return err
	}
	defer rows.Close()

	type seqCol struct {
		col string
		seq string
	}
	targets := make([]seqCol, 0)
	for rows.Next() {
		var col string
		var seq *string
		if err := rows.Scan(&col, &seq); err != nil {
			return err
		}
		if seq != nil && *seq != "" {
			targets = append(targets, seqCol{col: col, seq: *seq})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, t := range targets {
		// 若表为空则置为 1 且 is_called=false，否则推进至当前 MAX(col)
		q := fmt.Sprintf(
			`SELECT setval($1, COALESCE((SELECT MAX(%s) FROM %s), 1), (SELECT COUNT(*) > 0 FROM %s))`,
			quotePG(t.col), tbl, tbl,
		)
		if _, err := s.pool.Exec(ctx, q, t.seq); err != nil {
			return fmt.Errorf("推进 PostgreSQL 序列 %s 失败: %w", t.seq, err)
		}
	}
	return nil
}

func execPGUpsertBatch(ctx context.Context, tx pgx.Tx, tbl string, pkCols, cols []string, rows []model.RowChange) error {
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quotePG(c)
	}
	pkSet := make(map[string]bool, len(pkCols))
	quotedPK := make([]string, len(pkCols))
	for i, c := range pkCols {
		pkSet[c] = true
		quotedPK[i] = quotePG(c)
	}

	setClauses := make([]string, 0, len(cols))
	for _, c := range cols {
		if pkSet[c] {
			continue
		}
		q := quotePG(c)
		setClauses = append(setClauses, fmt.Sprintf("%s = EXCLUDED.%s", q, q))
	}

	placeholders := make([]string, len(rows))
	args := make([]any, 0, len(rows)*len(cols))
	argIdx := 1
	for i, rc := range rows {
		ph := make([]string, len(cols))
		for j, c := range cols {
			ph[j] = fmt.Sprintf("$%d", argIdx)
			argIdx++
			args = append(args, rc.Values[c])
		}
		placeholders[i] = "(" + strings.Join(ph, ",") + ")"
	}

	conflictClause := ""
	if len(pkCols) > 0 {
		if len(setClauses) > 0 {
			conflictClause = fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s", strings.Join(quotedPK, ", "), strings.Join(setClauses, ", "))
		} else {
			conflictClause = fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING", strings.Join(quotedPK, ", "))
		}
	}

	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES %s%s", tbl, strings.Join(quotedCols, ", "), strings.Join(placeholders, ","), conflictClause)
	_, err := tx.Exec(ctx, q, args...)
	return err
}

func execPGDeleteBatch(ctx context.Context, tx pgx.Tx, tbl string, pkCols []string, rows []model.RowChange) error {
	conds := make([]string, len(pkCols))
	for i, c := range pkCols {
		conds[i] = fmt.Sprintf("%s = $%d", quotePG(c), i+1)
	}
	q := fmt.Sprintf("DELETE FROM %s WHERE %s", tbl, strings.Join(conds, " AND "))
	for _, rc := range rows {
		if _, err := tx.Exec(ctx, q, rc.PK...); err != nil {
			return err
		}
	}
	return nil
}

func buildPGChunkWhere(chunk model.ChunkRange, pkCols []string) (string, []any) {
	if len(pkCols) == 0 || (len(chunk.LowerBound) == 0 && len(chunk.UpperBound) == 0) {
		return "", nil
	}
	pk := quotePG(pkCols[0])
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	idx := 1
	if len(chunk.LowerBound) > 0 {
		conds = append(conds, fmt.Sprintf("%s >= $%d", pk, idx))
		args = append(args, chunk.LowerBound[0])
		idx++
	}
	if len(chunk.UpperBound) > 0 {
		conds = append(conds, fmt.Sprintf("%s < $%d", pk, idx))
		args = append(args, chunk.UpperBound[0])
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

type pgxRowIterator struct {
	rows pgx.Rows
}

func (it *pgxRowIterator) Next() bool               { return it.rows.Next() }
func (it *pgxRowIterator) Values() ([]any, error)   { return it.rows.Values() }
func (it *pgxRowIterator) Err() error               { return it.rows.Err() }
func (it *pgxRowIterator) Close() error             { it.rows.Close(); return nil }

type pgxCopySource struct {
	iter driver.RowIterator
}

func (c *pgxCopySource) Next() bool             { return c.iter.Next() }
func (c *pgxCopySource) Values() ([]any, error) { return c.iter.Values() }
func (c *pgxCopySource) Err() error             { return c.iter.Err() }
