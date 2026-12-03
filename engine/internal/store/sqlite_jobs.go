package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Store) GetJob(ctx context.Context, id string) (*model.Job, error) {
	var j model.Job
	var startedAt, finishedAt sql.NullString
	var createdAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, COALESCE(profile_id, ''), mode, status, snapshot_meta_json, total_tables, total_chunks,
	done_chunks, failed_chunks, inserted_rows, updated_rows, deleted_rows,
	bytes_transferred, error_summary, started_at, finished_at, created_at
FROM jobs WHERE id = ?`, id).Scan(
		&j.ID, &j.ProfileID, &j.Mode, &j.Status, &j.SnapshotMetaJSON,
		&j.TotalTables, &j.TotalChunks, &j.DoneChunks, &j.FailedChunks,
		&j.InsertedRows, &j.UpdatedRows, &j.DeletedRows, &j.BytesTransferred,
		&j.ErrorSummary, &startedAt, &finishedAt, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		j.CreatedAt = t
	}
	if startedAt.Valid && startedAt.String != "" {
		if t, err := time.Parse(time.RFC3339Nano, startedAt.String); err == nil {
			j.StartedAt = &t
		}
	}
	if finishedAt.Valid && finishedAt.String != "" {
		if t, err := time.Parse(time.RFC3339Nano, finishedAt.String); err == nil {
			j.FinishedAt = &t
		}
	}
	return &j, nil
}

func (s *Store) UpdateJobProgress(ctx context.Context, j *model.Job) error {
	var startedAt, finishedAt any
	if j.StartedAt != nil {
		startedAt = j.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	if j.FinishedAt != nil {
		finishedAt = j.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE jobs SET
	status = ?, total_tables = ?, total_chunks = ?, done_chunks = ?, failed_chunks = ?,
	inserted_rows = ?, updated_rows = ?, deleted_rows = ?, bytes_transferred = ?,
	error_summary = ?, started_at = ?, finished_at = ?
WHERE id = ?`,
		j.Status, j.TotalTables, j.TotalChunks, j.DoneChunks, j.FailedChunks,
		j.InsertedRows, j.UpdatedRows, j.DeletedRows, j.BytesTransferred,
		j.ErrorSummary, startedAt, finishedAt, j.ID,
	)
	return err
}

func (s *Store) CreateJobTable(ctx context.Context, jt *model.JobTable) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO job_tables (id, job_id, schema_name, table_name, strategy, estimated_rows, status, ddl_executed, elapsed_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		jt.ID, jt.JobID, jt.SchemaName, jt.TableName, jt.Strategy, jt.EstimatedRows,
		jt.Status, boolToInt(jt.DDLExecuted), jt.ElapsedMS,
	)
	return err
}

func (s *Store) UpdateJobTableStatus(ctx context.Context, id, status string, elapsedMS int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE job_tables SET status = ?, elapsed_ms = ? WHERE id = ?`, status, elapsedMS, id)
	return err
}

func (s *Store) ListJobTables(ctx context.Context, jobID string) ([]model.JobTable, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, schema_name, table_name, strategy, estimated_rows, status, ddl_executed, elapsed_ms
FROM job_tables WHERE job_id = ? ORDER BY table_name`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.JobTable, 0)
	for rows.Next() {
		var jt model.JobTable
		var ddlExec int
		if err := rows.Scan(&jt.ID, &jt.JobID, &jt.SchemaName, &jt.TableName, &jt.Strategy, &jt.EstimatedRows, &jt.Status, &ddlExec, &jt.ElapsedMS); err != nil {
			return nil, err
		}
		jt.DDLExecuted = ddlExec == 1
		out = append(out, jt)
	}
	return out, rows.Err()
}

func (s *Store) CreateJobChunksBatch(ctx context.Context, chunks []model.JobChunk) error {
	if len(chunks) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO job_chunks (
	id, job_id, table_id, chunk_index, lower_bound_json, upper_bound_json,
	last_cursor_json, src_checksum, dst_checksum, status, retry_count, rows_affected, error_message
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, c := range chunks {
		if _, err := stmt.ExecContext(ctx,
			c.ID, c.JobID, c.TableID, c.ChunkIndex, c.LowerBoundJSON, c.UpperBoundJSON,
			c.LastCursorJSON, c.SrcChecksum, c.DstChecksum, c.Status, c.RetryCount, c.RowsAffected, c.ErrorMessage,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpdateJobChunk(ctx context.Context, c *model.JobChunk) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE job_chunks SET
	last_cursor_json = ?, src_checksum = ?, dst_checksum = ?,
	status = ?, retry_count = ?, rows_affected = ?, error_message = ?
WHERE id = ?`,
		c.LastCursorJSON, c.SrcChecksum, c.DstChecksum,
		c.Status, c.RetryCount, c.RowsAffected, c.ErrorMessage, c.ID,
	)
	return err
}

func (s *Store) ListJobChunks(ctx context.Context, jobID string, onlyStatuses ...string) ([]model.JobChunk, error) {
	query := `
SELECT id, job_id, table_id, chunk_index, lower_bound_json, upper_bound_json,
	last_cursor_json, src_checksum, dst_checksum, status, retry_count, rows_affected, error_message
FROM job_chunks WHERE job_id = ?`
	args := []any{jobID}
	if len(onlyStatuses) > 0 {
		query += " AND status IN ("
		for i, st := range onlyStatuses {
			if i > 0 {
				query += ","
			}
			query += "?"
			args = append(args, st)
		}
		query += ")"
	}
	query += " ORDER BY table_id, chunk_index"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.JobChunk, 0)
	for rows.Next() {
		var c model.JobChunk
		if err := rows.Scan(
			&c.ID, &c.JobID, &c.TableID, &c.ChunkIndex, &c.LowerBoundJSON, &c.UpperBoundJSON,
			&c.LastCursorJSON, &c.SrcChecksum, &c.DstChecksum, &c.Status, &c.RetryCount, &c.RowsAffected, &c.ErrorMessage,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ResetFailedChunksToPending(ctx context.Context, jobID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE job_chunks SET status = 'PENDING', error_message = '' WHERE job_id = ? AND status = 'FAILED'`, jobID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
