package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func GenerateSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成会话令牌失败: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ValidateWriteTarget 是生产库写入的强制防呆护栏，严禁绕过
func ValidateWriteTarget(dst *model.Connection, confirmTargetName string) error {
	if dst == nil {
		return errors.New("目标连接不能为空")
	}
	if dst.ReadOnlyLock {
		return fmt.Errorf("目标连接「%s」已启用只读锁，禁止作为写入目标端", dst.Name)
	}
	if dst.EnvTag == model.EnvProd && strings.TrimSpace(confirmTargetName) != dst.Name {
		return fmt.Errorf("目标连接「%s」为生产环境，必须传入完全匹配的 confirm_target_name 才允许写入", dst.Name)
	}
	return nil
}

type SecurityConfig struct {
	SessionToken string
	LocalOnly    bool
}

func SecurityMiddleware(cfg SecurityConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if cfg.LocalOnly {
			if !isAllowedLocalHost(r.Host) {
				writeJSONError(w, http.StatusForbidden, "非法 Host 请求头，已拦截（DNS Rebinding 防护）")
				return
			}
			if origin != "" {
				if !isAllowedLocalOrigin(origin) {
					writeJSONError(w, http.StatusForbidden, "非法跨域 Origin，已拦截（CSRF 防护）")
					return
				}
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-HarmonyParity-Token")
				w.Header().Set("Vary", "Origin")
			}
		}

		// CORS 预检请求在已通过 Origin 白名单校验后直接放行
		if r.Method == http.MethodOptions && strings.HasPrefix(r.URL.Path, "/api/") {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// API 路径强制校验 SessionToken（支持 Header 或 SSE 查询参数）
		if strings.HasPrefix(r.URL.Path, "/api/") && cfg.SessionToken != "" {
			got := r.Header.Get("X-HarmonyParity-Token")
			if got == "" {
				got = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(cfg.SessionToken)) != 1 {
				writeJSONError(w, http.StatusUnauthorized, "缺少或无效的会话令牌 (X-HarmonyParity-Token)")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func isAllowedLocalHost(hostHeader string) bool {
	if hostHeader == "" {
		return false
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isAllowedLocalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return isAllowedLocalHost(u.Host)
}
