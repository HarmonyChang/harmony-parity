package mysql

import (
	"errors"
	"io"
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestBuildMySQLConfigTLSAndAuthDefaults(t *testing.T) {
	base := driver.ResolvedConnConfig{
		Dialect:  model.DialectMySQL,
		Host:     "10.0.0.8",
		Port:     3306,
		Username: "root",
		Password: "pw",
	}

	// 1. 默认未显式启用 TLS 时走 preferred（对齐 Navicat SSL_MODE_PREFERRED）并开启通用认证兼容
	cfgPreferred := buildMySQLConfig(base, false)
	if cfgPreferred.TLSConfig != "preferred" {
		t.Fatalf("expected default TLSConfig=preferred, got %q", cfgPreferred.TLSConfig)
	}
	if !cfgPreferred.AllowNativePasswords || !cfgPreferred.AllowCleartextPasswords || !cfgPreferred.AllowOldPasswords {
		t.Fatalf("expected auth plugin compatibility flags enabled: %+v", cfgPreferred)
	}

	// 2. 老库回退明文模式应明确设置 TLSConfig=false
	cfgPlain := buildMySQLConfig(base, true)
	if cfgPlain.TLSConfig != "false" {
		t.Fatalf("expected fallback plaintext TLSConfig=false, got %q", cfgPlain.TLSConfig)
	}

	// 3. 显式开启 TLS + SkipVerify
	withSkip := base
	withSkip.TLS = &model.TLSConfig{Enabled: true, SkipVerify: true}
	if got := buildMySQLConfig(withSkip, true).TLSConfig; got != "skip-verify" {
		t.Fatalf("expected skip-verify when explicit TLS skip_verify=true, got %q", got)
	}

	// 4. 显式开启严格 TLS 校验
	withStrict := base
	withStrict.TLS = &model.TLSConfig{Enabled: true, SkipVerify: false}
	if got := buildMySQLConfig(withStrict, true).TLSConfig; got != "true" {
		t.Fatalf("expected true when explicit TLS strict verify, got %q", got)
	}
}

func TestIsTLSOrHandshakeError(t *testing.T) {
	if !isTLSOrHandshakeError(io.EOF) {
		t.Fatal("expected io.EOF to trigger fallback")
	}
	if !isTLSOrHandshakeError(errors.New("tls: server selected unsupported protocol version 301")) {
		t.Fatal("expected tls version error to trigger fallback")
	}
	if isTLSOrHandshakeError(errors.New("Error 1045 (28000): Access denied for user")) {
		t.Fatal("access denied should NOT be treated as TLS handshake error")
	}
}
