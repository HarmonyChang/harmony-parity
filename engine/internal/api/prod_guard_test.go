package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestProdGuardPasscodeAndSingleUseUnlockToken(t *testing.T) {
	const token = "test-prod-guard-token-123456"
	srv, sec := newTestServer(t, token)

	// 创建两个生产连接（均先解除只读锁，用于测试目标连接绑定与一次性消费）
	createProd := func(name string) model.Connection {
		t.Helper()
		b, _ := json.Marshal(model.ConnectionPayload{
			Name: name, Dialect: model.DialectMySQL, EnvTag: model.EnvProd,
			Host: "10.0.0.1", Port: 3306, DatabaseName: "app", Username: "root", Password: "pw",
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections", bytes.NewReader(b))
		req.Header.Set("X-HarmonyParity-Token", token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create prod conn %s failed: %d %s", name, rec.Code, rec.Body.String())
		}
		var c model.Connection
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		c.ReadOnlyLock = false
		return c
	}

	prodA := createProd("prod-orders")
	prodB := createProd("prod-billing")

	// 1. 初始状态未配置
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/security/prod-guard", nil)
	req.Header.Set("X-HarmonyParity-Token", token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("expected unconfigured prod guard, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. 密码过短应拒绝
	shortBody, _ := json.Marshal(map[string]any{"new_passcode": "12345", "biometric_enabled": true})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/security/prod-guard/configure", bytes.NewReader(shortBody))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for short passcode, got %d", rec.Code)
	}

	// 3. 首次配置 8 位专用密码 + 启用指纹
	cfgBody, _ := json.Marshal(map[string]any{"new_passcode": "Prod#2026", "biometric_enabled": true})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/security/prod-guard/configure", bytes.NewReader(cfgBody))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("configure prod guard expected 200, got %d %s", rec.Code, rec.Body.String())
	}

	// 钥匙串中必须存 scrypt 哈希，绝不能包含明文密码
	storedHash, err := sec.Get(prodPasscodeHashRef)
	if err != nil || !strings.HasPrefix(storedHash, "v1$") || strings.Contains(storedHash, "Prod#2026") {
		t.Fatalf("expected scrypt hash without plaintext, got %q err=%v", storedHash, err)
	}

	// 4. 错误密码解锁被拒绝
	badUnlock, _ := json.Marshal(map[string]any{
		"target_conn_id": prodA.ID,
		"action":         "schema_apply",
		"passcode":       "WrongPass",
	})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/security/prod-guard/unlock", bytes.NewReader(badUnlock))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong passcode, got %d", rec.Code)
	}

	// 5. 正确专用密码签发一次性解锁票据
	goodUnlock, _ := json.Marshal(map[string]any{
		"target_conn_id": prodA.ID,
		"action":         "schema_apply",
		"passcode":       "Prod#2026",
	})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/security/prod-guard/unlock", bytes.NewReader(goodUnlock))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unlock with valid passcode expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var unlockResp struct {
		UnlockToken string `json:"unlock_token"`
		Method      string `json:"method"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &unlockResp)
	if unlockResp.UnlockToken == "" || unlockResp.Method != "passcode" {
		t.Fatalf("unexpected unlock response: %+v", unlockResp)
	}

	// 5.1 跨目标连接使用必须被拦截
	if err := srv.validateWriteAccess(&prodB, "", unlockResp.UnlockToken); err == nil {
		t.Fatal("expected unlock token bound to prodA to be rejected for prodB")
	}
	// 5.2 正确目标连接校验通过（并消费该一次性票据）
	if err := srv.validateWriteAccess(&prodA, "", unlockResp.UnlockToken); err != nil {
		t.Fatalf("expected unlock token valid for prodA, got %v", err)
	}
	// 5.3 重放同一票据必须被拦截
	if err := srv.validateWriteAccess(&prodA, "", unlockResp.UnlockToken); err == nil {
		t.Fatal("expected replayed unlock token to be rejected")
	}

	// 6. 指纹解锁签发一次性票据
	bioUnlock, _ := json.Marshal(map[string]any{
		"target_conn_id":     prodA.ID,
		"action":             "data_sync",
		"biometric_verified": true,
	})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/security/prod-guard/unlock", bytes.NewReader(bioUnlock))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"method":"biometric"`) {
		t.Fatalf("expected biometric unlock 200, got %d %s", rec.Code, rec.Body.String())
	}

	// 7. 仍然兼容 CLI confirm_target_name
	if err := srv.validateWriteAccess(&prodA, prodA.Name, ""); err != nil {
		t.Fatalf("expected CLI confirm_target_name backward compatibility, got %v", err)
	}
}

func TestSchemaApplyRunBroadcastLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	run := &schemaApplyRun{
		startedAt: time.Now(),
		cancel:    cancel,
		snapshot: schemaApplySnapshot{
			RunID:        "run-1",
			DiffID:       "diff-1",
			TargetName:   "dev-mysql",
			TargetSchema: "app",
			Status:       "RUNNING",
			TotalCount:   2,
			Items: []schemaApplyItemState{
				{ID: "s1", ObjectName: "users", Action: "ADD_COLUMN", RiskLevel: model.RiskSafe, Status: "PENDING"},
				{ID: "s2", ObjectName: "orders", Action: "ADD_INDEX", RiskLevel: model.RiskSafe, Status: "PENDING"},
			},
		},
	}

	ch, unsub := run.Subscribe()
	defer unsub()

	// 订阅立即收到初始快照
	first := <-ch
	if first.Status != "RUNNING" || len(first.Items) != 2 {
		t.Fatalf("unexpected initial snapshot: %+v", first)
	}

	// 模拟第 1 条完成、第 2 条完成并关闭流
	run.mu.Lock()
	run.snapshot.Items[0].Status = "SUCCESS"
	run.snapshot.AppliedCount = 1
	run.snapshot.ProgressPct = 50
	run.broadcastLocked(false)
	run.mu.Unlock()

	mid := <-ch
	if mid.AppliedCount != 1 || mid.ProgressPct != 50 {
		t.Fatalf("unexpected mid snapshot: %+v", mid)
	}

	run.mu.Lock()
	run.snapshot.Items[1].Status = "SUCCESS"
	run.snapshot.AppliedCount = 2
	run.snapshot.ProgressPct = 100
	run.snapshot.Status = "DONE"
	run.broadcastLocked(true)
	run.mu.Unlock()

	done := <-ch
	if done.Status != "DONE" || done.AppliedCount != 2 {
		t.Fatalf("unexpected done snapshot: %+v", done)
	}
	if _, stillOpen := <-ch; stillOpen {
		t.Fatal("expected SSE subscriber channel closed after terminal broadcast")
	}
	_ = ctx
}
