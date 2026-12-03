package postgres

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type Connector struct{}

func NewConnector() *Connector {
	return &Connector{}
}

func (c *Connector) Dialect() model.Dialect {
	return model.DialectPostgres
}

func (c *Connector) Open(ctx context.Context, cfg driver.ResolvedConnConfig) (driver.Session, error) {
	port := cfg.Port
	if port <= 0 {
		port = 5432
	}
	dbName := cfg.DatabaseName
	if dbName == "" {
		dbName = "postgres"
	}

	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.Username, cfg.Password),
		Host:   fmt.Sprintf("%s:%d", cfg.Host, port),
		Path:   "/" + dbName,
	}
	q := u.Query()
	q.Set("connect_timeout", "10")
	if cfg.TLS != nil && cfg.TLS.Enabled {
		if cfg.TLS.SkipVerify {
			q.Set("sslmode", "require")
		} else {
			q.Set("sslmode", "verify-full")
		}
	} else {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()

	poolCfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("解析 PostgreSQL 连接串失败: %w", err)
	}
	if cfg.TLS != nil && cfg.TLS.Enabled && cfg.TLS.SkipVerify {
		poolCfg.ConnConfig.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}
	poolCfg.MaxConns = 4
	poolCfg.ConnConfig.ConnectTimeout = 10 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("创建 PostgreSQL 连接池失败: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("PostgreSQL 连接探测失败: %w", err)
	}
	return &Session{pool: pool}, nil
}

type Session struct {
	pool *pgxpool.Pool
}

func (s *Session) Dialect() model.Dialect {
	return model.DialectPostgres
}

func (s *Session) Ping(ctx context.Context) (*driver.ServerInfo, error) {
	var version, encoding string
	var inRecovery bool
	err := s.pool.QueryRow(
		ctx,
		`SELECT current_setting('server_version'), current_setting('server_encoding'), pg_is_in_recovery()`,
	).Scan(&version, &encoding, &inRecovery)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL 实例信息失败: %w", err)
	}
	role := "primary"
	if inRecovery {
		role = "standby"
	}
	return &driver.ServerInfo{
		Version:  version,
		Charset:  encoding,
		ReadOnly: inRecovery,
		Role:     role,
	}, nil
}

func (s *Session) Close() error {
	s.pool.Close()
	return nil
}
