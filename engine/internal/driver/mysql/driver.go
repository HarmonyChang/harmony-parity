package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type Connector struct{}

func NewConnector() *Connector {
	return &Connector{}
}

func (c *Connector) Dialect() model.Dialect {
	return model.DialectMySQL
}

func buildMySQLConfig(cfg driver.ResolvedConnConfig, forcePlaintext bool) *mysqldrv.Config {
	port := cfg.Port
	if port <= 0 {
		port = 3306
	}

	mysqlCfg := mysqldrv.NewConfig()
	mysqlCfg.User = cfg.Username
	mysqlCfg.Passwd = cfg.Password
	mysqlCfg.Net = "tcp"
	mysqlCfg.Addr = net.JoinHostPort(cfg.Host, fmt.Sprintf("%d", port))
	mysqlCfg.DBName = cfg.DatabaseName
	mysqlCfg.Timeout = 10 * time.Second
	mysqlCfg.ReadTimeout = 30 * time.Second
	mysqlCfg.WriteTimeout = 30 * time.Second
	mysqlCfg.ParseTime = true
	// 对齐 Navicat 默认认证兼容性（支持 native、cleartext 代理/PAM/LDAP 与老版密码插件）
	mysqlCfg.AllowNativePasswords = true
	mysqlCfg.AllowCleartextPasswords = true
	mysqlCfg.AllowOldPasswords = true

	if cfg.TLS != nil && cfg.TLS.Enabled {
		if cfg.TLS.SkipVerify {
			mysqlCfg.TLSConfig = "skip-verify"
		} else {
			mysqlCfg.TLSConfig = "true"
		}
	} else if !forcePlaintext {
		// 对齐 Navicat 默认 SSL_MODE_PREFERRED：支持/要求 TLS 时自动加密（兼容自签证书），不支持时回退明文
		mysqlCfg.TLSConfig = "preferred"
	} else {
		mysqlCfg.TLSConfig = "false"
	}
	return mysqlCfg
}

func openAndPing(ctx context.Context, mysqlCfg *mysqldrv.Config) (*sql.DB, error) {
	connector, err := mysqldrv.NewConnector(mysqlCfg)
	if err != nil {
		return nil, fmt.Errorf("构建 MySQL 连接器失败: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func isTLSOrHandshakeError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{"tls:", "x509:", "handshake", "remote error:", "protocol version", "invalid connection", "bad connection", "eof"} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

func (c *Connector) Open(ctx context.Context, cfg driver.ResolvedConnConfig) (driver.Session, error) {
	explicitTLS := cfg.TLS != nil && cfg.TLS.Enabled
	db, err := openAndPing(ctx, buildMySQLConfig(cfg, false))
	if err != nil && !explicitTLS && isTLSOrHandshakeError(err) {
		// 部分旧版 MySQL 5.6/5.7 仅支持 TLS 1.0/1.1 或代理不兼容 SSLRequest，在未显式强制 TLS 时自动回退明文重试
		fallbackDB, fbErr := openAndPing(ctx, buildMySQLConfig(cfg, true))
		if fbErr == nil {
			return &Session{db: fallbackDB}, nil
		}
		// 若明文连接拿到了服务端明确的 MySQL 错误码（如 1045 密码错误 / 1049 库不存在），优先返回该精准错误
		if strings.Contains(fbErr.Error(), "Error ") {
			return nil, fmt.Errorf("MySQL 连接探测失败: %w", fbErr)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("MySQL 连接探测失败: %w", err)
	}
	return &Session{db: db}, nil
}

type Session struct {
	db *sql.DB
}

func (s *Session) Dialect() model.Dialect {
	return model.DialectMySQL
}

func (s *Session) Ping(ctx context.Context) (*driver.ServerInfo, error) {
	var version, charset sql.NullString
	var readOnly sql.NullInt64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT VERSION(), @@character_set_server, @@read_only`,
	).Scan(&version, &charset, &readOnly)
	if err != nil {
		// 兼容部分 MySQL 代理/分布式协议不支持 @@read_only 等系统变量的情况
		if vErr := s.db.QueryRowContext(ctx, `SELECT VERSION()`).Scan(&version); vErr != nil {
			return nil, fmt.Errorf("查询 MySQL 实例信息失败: %w", err)
		}
	}
	isRO := readOnly.Valid && readOnly.Int64 == 1
	role := "primary"
	if isRO {
		role = "replica/read_only"
	}
	return &driver.ServerInfo{
		Version:  version.String,
		Charset:  charset.String,
		ReadOnly: isRO,
		Role:     role,
	}, nil
}

func (s *Session) Close() error {
	return s.db.Close()
}
