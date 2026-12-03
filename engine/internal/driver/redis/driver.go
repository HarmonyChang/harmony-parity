package redis

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type Connector struct{}

func NewConnector() *Connector {
	return &Connector{}
}

func (c *Connector) Dialect() model.Dialect {
	return model.DialectRedis
}

func (c *Connector) Open(ctx context.Context, cfg driver.ResolvedConnConfig) (driver.Session, error) {
	port := cfg.Port
	if port <= 0 {
		port = 6379
	}

	opts := &goredis.Options{
		Addr:         net.JoinHostPort(cfg.Host, fmt.Sprintf("%d", port)),
		Username:     cfg.Username,
		Password:     cfg.Password,
		DB:           cfg.RedisDB,
		DialTimeout:  10 * time.Second,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}
	if cfg.TLS != nil && cfg.TLS.Enabled {
		opts.TLSConfig = &tls.Config{
			InsecureSkipVerify: cfg.TLS.SkipVerify,
			ServerName:         cfg.Host,
		}
	}

	client := goredis.NewClient(opts)
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("Redis 连接探测失败: %w", err)
	}
	return &Session{client: client}, nil
}

type Session struct {
	client *goredis.Client
}

func (s *Session) Dialect() model.Dialect {
	return model.DialectRedis
}

func (s *Session) Ping(ctx context.Context) (*driver.ServerInfo, error) {
	infoText, err := s.client.Info(ctx, "server", "replication").Result()
	if err != nil {
		return nil, fmt.Errorf("读取 Redis INFO 失败: %w", err)
	}

	info := &driver.ServerInfo{Role: "master"}
	for _, line := range strings.Split(infoText, "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, ":"); ok {
			switch k {
			case "redis_version":
				info.Version = v
			case "role":
				info.Role = v
				if v == "slave" || v == "replica" {
					info.ReadOnly = true
				}
			}
		}
	}
	return info, nil
}

func (s *Session) Close() error {
	return s.client.Close()
}
