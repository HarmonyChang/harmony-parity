package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Store) GetConnectionByName(ctx context.Context, name string) (*model.Connection, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, dialect, env_tag, read_only_lock, host, port, database_name,
	oracle_mode, redis_db, username, secret_ref, has_secret,
	ssh_config_json, tls_config_json, created_at, updated_at
FROM connections WHERE name = ?`, name)
	return scanConnection(row)
}

func (s *Store) GetAgentByName(ctx context.Context, name string) (*model.AgentNode, error) {
	var a model.AgentNode
	var lastSeen sql.NullString
	var createdAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, endpoint_url, auth_secret_ref, status, last_seen_at, created_at
FROM agents WHERE name = ?`, name).Scan(&a.ID, &a.Name, &a.EndpointURL, &a.AuthSecretRef, &a.Status, &lastSeen, &createdAt)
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

func (s *Store) UpdateAgentStatus(ctx context.Context, id, status string, lastSeen *time.Time) error {
	var ls any
	if lastSeen != nil {
		ls = lastSeen.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET status = ?, last_seen_at = ? WHERE id = ?`, status, ls, id)
	return err
}

// ---------------- Profiles ----------------

func (s *Store) CreateProfile(ctx context.Context, p *model.Profile) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO profiles (id, name, kind, src_conn_id, dst_conn_id, agent_id, config_yaml, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Kind, p.SrcConnID, p.DstConnID, p.AgentID, p.ConfigYAML,
		p.CreatedAt.UTC().Format(time.RFC3339Nano),
		p.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) UpdateProfile(ctx context.Context, p *model.Profile) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE profiles SET name = ?, kind = ?, src_conn_id = ?, dst_conn_id = ?, agent_id = ?, config_yaml = ?, updated_at = ?
WHERE id = ?`,
		p.Name, p.Kind, p.SrcConnID, p.DstConnID, p.AgentID, p.ConfigYAML,
		p.UpdatedAt.UTC().Format(time.RFC3339Nano), p.ID,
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

func (s *Store) GetProfile(ctx context.Context, id string) (*model.Profile, error) {
	var p model.Profile
	var createdAt, updatedAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, kind, src_conn_id, dst_conn_id, agent_id, config_yaml, created_at, updated_at
FROM profiles WHERE id = ?`, id).Scan(
		&p.ID, &p.Name, &p.Kind, &p.SrcConnID, &p.DstConnID, &p.AgentID, &p.ConfigYAML, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		p.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedAt); err == nil {
		p.UpdatedAt = t
	}
	return &p, nil
}

func (s *Store) ListProfiles(ctx context.Context) ([]model.Profile, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, kind, src_conn_id, dst_conn_id, agent_id, config_yaml, created_at, updated_at
FROM profiles ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Profile, 0)
	for rows.Next() {
		var p model.Profile
		var createdAt, updatedAt string
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Kind, &p.SrcConnID, &p.DstConnID, &p.AgentID, &p.ConfigYAML, &createdAt, &updatedAt,
		); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			p.CreatedAt = t
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedAt); err == nil {
			p.UpdatedAt = t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM profiles WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}
