package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("record not found")

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("创建状态库目录失败: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 状态库失败: %w", err)
	}
	// SQLite 单写多读场景下限制连接池上限避免 SQLITE_BUSY 争用
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("初始化 SQLite PRAGMA 失败 (%s): %w", p, err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS connections (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	dialect TEXT NOT NULL,
	env_tag TEXT NOT NULL,
	read_only_lock INTEGER NOT NULL DEFAULT 0,
	host TEXT NOT NULL,
	port INTEGER NOT NULL,
	database_name TEXT NOT NULL DEFAULT '',
	oracle_mode TEXT NOT NULL DEFAULT '',
	redis_db INTEGER NOT NULL DEFAULT 0,
	username TEXT NOT NULL DEFAULT '',
	secret_ref TEXT NOT NULL DEFAULT '',
	has_secret INTEGER NOT NULL DEFAULT 0,
	ssh_config_json TEXT NOT NULL DEFAULT '',
	tls_config_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agents (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	endpoint_url TEXT NOT NULL,
	auth_secret_ref TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'unknown',
	last_seen_at TEXT,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS profiles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL,
	src_conn_id TEXT NOT NULL,
	dst_conn_id TEXT NOT NULL,
	agent_id TEXT NOT NULL DEFAULT '',
	config_yaml TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY (src_conn_id) REFERENCES connections(id) ON DELETE RESTRICT,
	FOREIGN KEY (dst_conn_id) REFERENCES connections(id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY,
	profile_id TEXT,
	mode TEXT NOT NULL,
	status TEXT NOT NULL,
	snapshot_meta_json TEXT NOT NULL DEFAULT '',
	total_tables INTEGER NOT NULL DEFAULT 0,
	total_chunks INTEGER NOT NULL DEFAULT 0,
	done_chunks INTEGER NOT NULL DEFAULT 0,
	failed_chunks INTEGER NOT NULL DEFAULT 0,
	inserted_rows INTEGER NOT NULL DEFAULT 0,
	updated_rows INTEGER NOT NULL DEFAULT 0,
	deleted_rows INTEGER NOT NULL DEFAULT 0,
	bytes_transferred INTEGER NOT NULL DEFAULT 0,
	error_summary TEXT NOT NULL DEFAULT '',
	started_at TEXT,
	finished_at TEXT,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS job_tables (
	id TEXT PRIMARY KEY,
	job_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	table_name TEXT NOT NULL,
	strategy TEXT NOT NULL,
	estimated_rows INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	ddl_executed INTEGER NOT NULL DEFAULT 0,
	elapsed_ms INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS job_chunks (
	id TEXT PRIMARY KEY,
	job_id TEXT NOT NULL,
	table_id TEXT NOT NULL,
	chunk_index INTEGER NOT NULL,
	lower_bound_json TEXT NOT NULL DEFAULT '',
	upper_bound_json TEXT NOT NULL DEFAULT '',
	last_cursor_json TEXT NOT NULL DEFAULT '',
	src_checksum TEXT NOT NULL DEFAULT '',
	dst_checksum TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	retry_count INTEGER NOT NULL DEFAULT 0,
	rows_affected INTEGER NOT NULL DEFAULT 0,
	error_message TEXT NOT NULL DEFAULT '',
	FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE,
	FOREIGN KEY (table_id) REFERENCES job_tables(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_job_chunks_job_status ON job_chunks(job_id, status);

CREATE TABLE IF NOT EXISTS audit_logs (
	id TEXT PRIMARY KEY,
	job_id TEXT NOT NULL DEFAULT '',
	phase TEXT NOT NULL,
	risk_level TEXT NOT NULL,
	statement_or_summary TEXT NOT NULL,
	affected_rows INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	executed_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_logs_executed_at ON audit_logs(executed_at DESC);
`
	_, err := s.db.Exec(ddl)
	if err != nil {
		return fmt.Errorf("迁移 SQLite 表结构失败: %w", err)
	}
	return nil
}

// ---------------- Connections ----------------

func (s *Store) CreateConnection(ctx context.Context, c *model.Connection) error {
	sshJSON, err := marshalOptional(c.SSH)
	if err != nil {
		return err
	}
	tlsJSON, err := marshalOptional(c.TLS)
	if err != nil {
		return err
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO connections (
	id, name, dialect, env_tag, read_only_lock, host, port, database_name,
	oracle_mode, redis_db, username, secret_ref, has_secret,
	ssh_config_json, tls_config_json, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, string(c.Dialect), string(c.EnvTag), boolToInt(c.ReadOnlyLock),
		c.Host, c.Port, c.DatabaseName, c.OracleMode, c.RedisDB, c.Username,
		c.SecretRef, boolToInt(c.HasSecret), sshJSON, tlsJSON,
		c.CreatedAt.UTC().Format(time.RFC3339Nano),
		c.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) UpdateConnection(ctx context.Context, c *model.Connection) error {
	sshJSON, err := marshalOptional(c.SSH)
	if err != nil {
		return err
	}
	tlsJSON, err := marshalOptional(c.TLS)
	if err != nil {
		return err
	}

	res, err := s.db.ExecContext(ctx, `
UPDATE connections SET
	name = ?, dialect = ?, env_tag = ?, read_only_lock = ?, host = ?, port = ?,
	database_name = ?, oracle_mode = ?, redis_db = ?, username = ?,
	secret_ref = ?, has_secret = ?, ssh_config_json = ?, tls_config_json = ?, updated_at = ?
WHERE id = ?`,
		c.Name, string(c.Dialect), string(c.EnvTag), boolToInt(c.ReadOnlyLock),
		c.Host, c.Port, c.DatabaseName, c.OracleMode, c.RedisDB, c.Username,
		c.SecretRef, boolToInt(c.HasSecret), sshJSON, tlsJSON,
		c.UpdatedAt.UTC().Format(time.RFC3339Nano), c.ID,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetConnection(ctx context.Context, id string) (*model.Connection, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, dialect, env_tag, read_only_lock, host, port, database_name,
	oracle_mode, redis_db, username, secret_ref, has_secret,
	ssh_config_json, tls_config_json, created_at, updated_at
FROM connections WHERE id = ?`, id)
	return scanConnection(row)
}

func (s *Store) ListConnections(ctx context.Context) ([]model.Connection, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, dialect, env_tag, read_only_lock, host, port, database_name,
	oracle_mode, redis_db, username, secret_ref, has_secret,
	ssh_config_json, tls_config_json, created_at, updated_at
FROM connections ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Connection, 0)
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteConnection(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM connections WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Agents ----------------

func (s *Store) CreateAgent(ctx context.Context, a *model.AgentNode) error {
	var lastSeen any
	if a.LastSeenAt != nil {
		lastSeen = a.LastSeenAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO agents (id, name, endpoint_url, auth_secret_ref, status, last_seen_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Name, a.EndpointURL, a.AuthSecretRef, a.Status, lastSeen,
		a.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListAgents(ctx context.Context) ([]model.AgentNode, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, endpoint_url, auth_secret_ref, status, last_seen_at, created_at
FROM agents ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.AgentNode, 0)
	for rows.Next() {
		var a model.AgentNode
		var lastSeen sql.NullString
		var createdAt string
		if err := rows.Scan(&a.ID, &a.Name, &a.EndpointURL, &a.AuthSecretRef, &a.Status, &lastSeen, &createdAt); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			a.CreatedAt = t
		}
		if lastSeen.Valid && lastSeen.String != "" {
			if t, err := time.Parse(time.RFC3339Nano, lastSeen.String); err == nil {
				a.LastSeenAt = &t
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAgent(ctx context.Context, id string) (*model.AgentNode, error) {
	var a model.AgentNode
	var lastSeen sql.NullString
	var createdAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, endpoint_url, auth_secret_ref, status, last_seen_at, created_at
FROM agents WHERE id = ?`, id).Scan(&a.ID, &a.Name, &a.EndpointURL, &a.AuthSecretRef, &a.Status, &lastSeen, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		a.CreatedAt = t
	}
	if lastSeen.Valid && lastSeen.String != "" {
		if t, err := time.Parse(time.RFC3339Nano, lastSeen.String); err == nil {
			a.LastSeenAt = &t
		}
	}
	return &a, nil
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Audit Logs ----------------

func (s *Store) AppendAuditLog(ctx context.Context, entry *model.AuditLog) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO audit_logs (id, job_id, phase, risk_level, statement_or_summary, affected_rows, status, executed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.JobID, entry.Phase, string(entry.RiskLevel),
		entry.StatementOrSummary, entry.AffectedRows, entry.Status,
		entry.ExecutedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListAuditLogs(ctx context.Context, limit int) ([]model.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, job_id, phase, risk_level, statement_or_summary, affected_rows, status, executed_at
FROM audit_logs ORDER BY executed_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.AuditLog, 0)
	for rows.Next() {
		var l model.AuditLog
		var risk, executedAt string
		if err := rows.Scan(&l.ID, &l.JobID, &l.Phase, &risk, &l.StatementOrSummary, &l.AffectedRows, &l.Status, &executedAt); err != nil {
			return nil, err
		}
		l.RiskLevel = model.RiskLevel(risk)
		if t, err := time.Parse(time.RFC3339Nano, executedAt); err == nil {
			l.ExecutedAt = t
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---------------- Jobs & Chunks Checkpoint ----------------

func (s *Store) CreateJob(ctx context.Context, j *model.Job) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO jobs (
	id, profile_id, mode, status, snapshot_meta_json, total_tables, total_chunks,
	done_chunks, failed_chunks, inserted_rows, updated_rows, deleted_rows,
	bytes_transferred, error_summary, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.ProfileID, j.Mode, j.Status, j.SnapshotMetaJSON, j.TotalTables, j.TotalChunks,
		j.DoneChunks, j.FailedChunks, j.InsertedRows, j.UpdatedRows, j.DeletedRows,
		j.BytesTransferred, j.ErrorSummary, j.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListJobs(ctx context.Context, limit int) ([]model.Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, COALESCE(profile_id, ''), mode, status, snapshot_meta_json, total_tables, total_chunks,
	done_chunks, failed_chunks, inserted_rows, updated_rows, deleted_rows,
	bytes_transferred, error_summary, started_at, finished_at, created_at
FROM jobs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Job, 0)
	for rows.Next() {
		var j model.Job
		var startedAt, finishedAt sql.NullString
		var createdAt string
		if err := rows.Scan(
			&j.ID, &j.ProfileID, &j.Mode, &j.Status, &j.SnapshotMetaJSON,
			&j.TotalTables, &j.TotalChunks, &j.DoneChunks, &j.FailedChunks,
			&j.InsertedRows, &j.UpdatedRows, &j.DeletedRows, &j.BytesTransferred,
			&j.ErrorSummary, &startedAt, &finishedAt, &createdAt,
		); err != nil {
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
		out = append(out, j)
	}
	return out, rows.Err()
}

// ---------------- Helpers ----------------

type rowScanner interface {
	Scan(dest ...any) error
}

func scanConnection(r rowScanner) (*model.Connection, error) {
	var c model.Connection
	var dialect, envTag, sshJSON, tlsJSON, createdAt, updatedAt string
	var readOnly, hasSecret int

	err := r.Scan(
		&c.ID, &c.Name, &dialect, &envTag, &readOnly, &c.Host, &c.Port, &c.DatabaseName,
		&c.OracleMode, &c.RedisDB, &c.Username, &c.SecretRef, &hasSecret,
		&sshJSON, &tlsJSON, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	c.Dialect = model.Dialect(dialect)
	c.EnvTag = model.EnvTag(envTag)
	c.ReadOnlyLock = readOnly == 1
	c.HasSecret = hasSecret == 1

	if sshJSON != "" {
		var sshCfg model.SSHConfig
		if err := json.Unmarshal([]byte(sshJSON), &sshCfg); err == nil {
			c.SSH = &sshCfg
		}
	}
	if tlsJSON != "" {
		var tlsCfg model.TLSConfig
		if err := json.Unmarshal([]byte(tlsJSON), &tlsCfg); err == nil {
			c.TLS = &tlsCfg
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		c.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedAt); err == nil {
		c.UpdatedAt = t
	}
	return &c, nil
}

func marshalOptional(v any) (string, error) {
	if v == nil {
		return "", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return "", nil
	}
	return string(b), nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
