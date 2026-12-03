package oracle

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	go_ora "github.com/sijms/go-ora/v2"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type Connector struct{}

func NewConnector() *Connector {
	return &Connector{}
}

func (c *Connector) Dialect() model.Dialect {
	return model.DialectOracle
}

func (c *Connector) Open(ctx context.Context, cfg driver.ResolvedConnConfig) (driver.Session, error) {
	port := cfg.Port
	if port <= 0 {
		port = 1521
	}

	urlOpts := map[string]string{
		"CONNECTION TIMEOUT": "10",
	}
	service := cfg.DatabaseName
	if strings.EqualFold(cfg.OracleMode, "sid") {
		urlOpts["SID"] = cfg.DatabaseName
		service = ""
	}
	if cfg.TLS != nil && cfg.TLS.Enabled {
		urlOpts["SSL"] = "true"
		if cfg.TLS.SkipVerify {
			urlOpts["SSL Verify"] = "false"
		}
	}

	dsn := go_ora.BuildUrl(cfg.Host, port, service, cfg.Username, cfg.Password, urlOpts)
	db, err := sql.Open("oracle", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 Oracle 连接失败: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("Oracle 连接探测失败: %w", err)
	}
	return &Session{db: db}, nil
}

type Session struct {
	db *sql.DB
}

func (s *Session) Dialect() model.Dialect {
	return model.DialectOracle
}

func (s *Session) Ping(ctx context.Context) (*driver.ServerInfo, error) {
	var version string
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT BANNER FROM V$VERSION WHERE ROWNUM = 1`,
	).Scan(&version); err != nil {
		// 权限受限账户回退到基础连通性验证
		var dummy int
		if fallbackErr := s.db.QueryRowContext(ctx, `SELECT 1 FROM DUAL`).Scan(&dummy); fallbackErr != nil {
			return nil, fmt.Errorf("Oracle 连通性查询失败: %w", fallbackErr)
		}
		version = "Oracle (limited privileges)"
	}

	var charset string
	_ = s.db.QueryRowContext(
		ctx,
		`SELECT VALUE FROM NLS_DATABASE_PARAMETERS WHERE PARAMETER = 'NLS_CHARACTERSET'`,
	).Scan(&charset)

	return &driver.ServerInfo{
		Version: version,
		Charset: charset,
		Role:    "primary",
	}, nil
}

func (s *Session) Close() error {
	return s.db.Close()
}
