package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	mysqldrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/mysql"
	oracledrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/oracle"
	pgdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/postgres"
	redisdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/redis"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

func newTestServer(t *testing.T, token string) (*Server, *secret.MemoryStore) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sec := secret.NewMemoryStore()
	reg := driver.NewRegistry()
	reg.Register(mysqldrv.NewConnector())
	reg.Register(pgdrv.NewConnector())
	reg.Register(oracledrv.NewConnector())
	reg.Register(redisdrv.NewConnector())

	srv := NewServer(ServerOptions{
		Version:      "test",
		Mode:         "local",
		SessionToken: token,
		LocalOnly:    true,
	}, st, sec, reg)
	return srv, sec
}

func TestSecurityMiddlewareGuards(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, _ := newTestServer(t, token)

	// 1. 缺少令牌返回 401
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 2. 非法 Host（DNS Rebinding）返回 403
	req = httptest.NewRequest(http.MethodGet, "http://evil.attacker.test:18420/api/v1/health", nil)
	req.Host = "evil.attacker.test:18420"
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid host, got %d", rec.Code)
	}

	// 3. 跨站 Origin（CSRF）返回 403
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/health", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d", rec.Code)
	}

	// 3.5 本地回环 Origin 的 CORS 预检放行（返回 204 并回写 CORS 头）
	req = httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:18420/api/v1/connections", nil)
	req.Header.Set("Origin", "http://127.0.0.1:18420")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for loopback CORS preflight, got %d", rec.Code)
	}
	if gotOrigin := rec.Header().Get("Access-Control-Allow-Origin"); gotOrigin != "http://127.0.0.1:18420" {
		t.Fatalf("expected Access-Control-Allow-Origin http://127.0.0.1:18420, got %q", gotOrigin)
	}

	// 4. 合法本地请求 + 令牌返回 200 且包含 4 个驱动
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/health", nil)
	req.Header.Set("X-HarmonyParity-Token", token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, d := range []string{"mysql", "oracle", "postgres", "redis"} {
		if !strings.Contains(rec.Body.String(), d) {
			t.Fatalf("expected driver %s in health response: %s", d, rec.Body.String())
		}
	}
}

func TestConnectionCRUDAndSecretIsolation(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, sec := newTestServer(t, token)

	payload := model.ConnectionPayload{
		Name:         "prod-oracle-core",
		Dialect:      model.DialectOracle,
		EnvTag:       model.EnvProd,
		ReadOnlyLock: false, // 生产环境创建时后端强制默认开启只读锁
		Host:         "10.20.0.8",
		Port:         1521,
		DatabaseName: "ORCLPDB1",
		OracleMode:   "service_name",
		Username:     "app_ro",
		Password:     "SuperSecretOraclePass!",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections", bytes.NewReader(body))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// 响应体中绝对不能泄漏明文密码或 secret_ref
	rawResp := rec.Body.String()
	if strings.Contains(rawResp, "SuperSecretOraclePass!") || strings.Contains(rawResp, "secret_ref") {
		t.Fatalf("password or secret_ref leaked in response: %s", rawResp)
	}

	var created model.Connection
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if !created.ReadOnlyLock {
		t.Fatalf("expected prod connection to enforce read_only_lock=true on creation")
	}

	storedPw, err := sec.Get(connPasswordRef(created.ID))
	if err != nil || storedPw != "SuperSecretOraclePass!" {
		t.Fatalf("expected password in secret store, got %q err=%v", storedPw, err)
	}

	// 删除连接后钥匙串中的密码必须一并清理
	delReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:18420/api/v1/connections/"+created.ID, nil)
	delReq.Header.Set("X-HarmonyParity-Token", token)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", delRec.Code)
	}
	if _, err := sec.Get(connPasswordRef(created.ID)); err != secret.ErrNotFound {
		t.Fatalf("expected secret deleted after connection removal, got err=%v", err)
	}
}

func TestValidateWriteTargetProdGuard(t *testing.T) {
	lockedProd := &model.Connection{Name: "core-prod", EnvTag: model.EnvProd, ReadOnlyLock: true}
	if err := ValidateWriteTarget(lockedProd, "core-prod"); err == nil {
		t.Fatal("expected error when target has read_only_lock=true")
	}

	unlockedProd := &model.Connection{Name: "core-prod", EnvTag: model.EnvProd, ReadOnlyLock: false}
	if err := ValidateWriteTarget(unlockedProd, ""); err == nil {
		t.Fatal("expected error when prod confirm_target_name is empty")
	}
	if err := ValidateWriteTarget(unlockedProd, "wrong-name"); err == nil {
		t.Fatal("expected error when prod confirm_target_name mismatches")
	}
	if err := ValidateWriteTarget(unlockedProd, "core-prod"); err != nil {
		t.Fatalf("expected allowed when prod confirm_target_name matches, got %v", err)
	}

	devConn := &model.Connection{Name: "core-dev", EnvTag: model.EnvDev, ReadOnlyLock: false}
	if err := ValidateWriteTarget(devConn, ""); err != nil {
		t.Fatalf("expected dev target allowed without confirm, got %v", err)
	}
}

func TestNavicatImportPreviewAndCommit(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, _ := newTestServer(t, token)

	ncx := `<?xml version="1.0" encoding="UTF-8"?>
<Connections Ver="1.1">
  <Connection ConnectionName="billing-prod" ConnType="MYSQL" Host="10.0.1.9" Port="3306" Database="billing" UserName="ro" />
  <Connection ConnectionName="pg-local" ConnType="PGSQL" Host="127.0.0.1" Port="5432" Database="dev" UserName="postgres" />
</Connections>`

	previewReqBody, _ := json.Marshal(map[string]string{"xml": ncx})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections/import/navicat/preview", bytes.NewReader(previewReqBody))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var preview struct {
		Items []struct {
			Payload model.ConnectionPayload `json:"payload"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || len(preview.Items) != 2 {
		t.Fatalf("expected 2 preview items, got %d err=%v", len(preview.Items), err)
	}

	commitItems := []model.ConnectionPayload{preview.Items[0].Payload, preview.Items[1].Payload}
	commitBody, _ := json.Marshal(map[string]any{"items": commitItems, "skip_duplicate": true})
	cReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections/import/navicat/commit", bytes.NewReader(commitBody))
	cReq.Header.Set("X-HarmonyParity-Token", token)
	cRec := httptest.NewRecorder()
	srv.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusCreated {
		t.Fatalf("commit expected 201, got %d: %s", cRec.Code, cRec.Body.String())
	}

	// 再次导入同名应自动跳过 2 个
	cReq2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections/import/navicat/commit", bytes.NewReader(commitBody))
	cReq2.Header.Set("X-HarmonyParity-Token", token)
	cRec2 := httptest.NewRecorder()
	srv.ServeHTTP(cRec2, cReq2)
	if !strings.Contains(cRec2.Body.String(), `"skipped_duplicates":2`) {
		t.Fatalf("expected skipped_duplicates:2, got %s", cRec2.Body.String())
	}
}

func TestDraftConnectionValidation(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, _ := newTestServer(t, token)

	badBody, _ := json.Marshal(map[string]any{"dialect": "unknown", "host": "127.0.0.1", "port": 3306})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections/test-draft", bytes.NewReader(badBody))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid draft dialect, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestProfilesCRUDAndYAMLSecurityGuard(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, _ := newTestServer(t, token)

	createConn := func(name string, env model.EnvTag) model.Connection {
		t.Helper()
		b, _ := json.Marshal(model.ConnectionPayload{
			Name: name, Dialect: model.DialectMySQL, EnvTag: env,
			Host: "127.0.0.1", Port: 3306, DatabaseName: "app", Username: "root", Password: "pw",
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections", bytes.NewReader(b))
		req.Header.Set("X-HarmonyParity-Token", token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create conn %s failed: %d %s", name, rec.Code, rec.Body.String())
		}
		var c model.Connection
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return c
	}

	src := createConn("src-mysql", model.EnvProd)
	dst := createConn("dst-mysql", model.EnvDev)

	// 1. 创建带脱敏规则的模板
	profBody, _ := json.Marshal(map[string]any{
		"name":        "daily-orders-sync",
		"kind":        "data_sync",
		"src_conn_id": src.ID,
		"dst_conn_id": dst.ID,
		"src_schema":  "app",
		"dst_schema":  "app_dev",
		"mask_rules": []model.MaskRule{
			{Table: "users", Column: "mobile", Strategy: "phone"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/profiles", bytes.NewReader(profBody))
	req.Header.Set("X-HarmonyParity-Token", token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created model.Profile
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// 2. 导出 YAML 必须包含脱敏策略且绝无密码
	expReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/profiles/"+created.ID+"/export", nil)
	expReq.Header.Set("X-HarmonyParity-Token", token)
	expRec := httptest.NewRecorder()
	srv.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Body.String(), "strategy: phone") {
		t.Fatalf("export YAML failed: %d %s", expRec.Code, expRec.Body.String())
	}

	// 3. 拦截含明文 password 的 YAML 导入
	badImport, _ := json.Marshal(map[string]string{
		"yaml": "version: 1\nname: bad\nkind: data_sync\nsource:\n  connection: src-mysql\n  password: leak\ntarget:\n  connection: dst-mysql\n",
	})
	impBadReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/profiles/import", bytes.NewReader(badImport))
	impBadReq.Header.Set("X-HarmonyParity-Token", token)
	impBadRec := httptest.NewRecorder()
	srv.ServeHTTP(impBadRec, impBadReq)
	if impBadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when importing YAML with plaintext password, got %d", impBadRec.Code)
	}

	// 4. 导入合法 YAML 模板
	validYAML := strings.Replace(expRec.Body.String(), "daily-orders-sync", "imported-orders-sync", 1)
	goodImport, _ := json.Marshal(map[string]string{"yaml": validYAML})
	impReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/profiles/import", bytes.NewReader(goodImport))
	impReq.Header.Set("X-HarmonyParity-Token", token)
	impRec := httptest.NewRecorder()
	srv.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusCreated {
		t.Fatalf("import valid YAML expected 201, got %d: %s", impRec.Code, impRec.Body.String())
	}
}

func TestRemoteAgentPingAndDispatchProxy(t *testing.T) {
	const localToken = "local-token-1234567890abcdef"
	const agentToken = "agent-token-1234567890abcdef"

	// 启动真实 HTTP Remote Agent 实例
	agentStore, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open agent store: %v", err)
	}
	t.Cleanup(func() { _ = agentStore.Close() })

	reg := driver.NewRegistry()
	reg.Register(mysqldrv.NewConnector())
	reg.Register(pgdrv.NewConnector())
	reg.Register(oracledrv.NewConnector())
	reg.Register(redisdrv.NewConnector())

	agentSrv := NewServer(ServerOptions{
		Version:      "0.4.0-test",
		Mode:         "agent",
		SessionToken: agentToken,
		LocalOnly:    false,
	}, agentStore, secret.NewMemoryStore(), reg)
	agentHTTP := httptest.NewServer(agentSrv)
	t.Cleanup(agentHTTP.Close)

	localSrv, _ := newTestServer(t, localToken)

	// 1. 注册 Agent 节点
	regBody, _ := json.Marshal(model.AgentPayload{
		Name:        "idc-jump-01",
		EndpointURL: agentHTTP.URL,
		Token:       agentToken,
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/agents", bytes.NewReader(regBody))
	req.Header.Set("X-HarmonyParity-Token", localToken)
	rec := httptest.NewRecorder()
	localSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register agent expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var node model.AgentNode
	_ = json.Unmarshal(rec.Body.Bytes(), &node)

	// 2. Ping 探测并核对状态更新为 online
	pingReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/agents/"+node.ID+"/ping", nil)
	pingReq.Header.Set("X-HarmonyParity-Token", localToken)
	pingRec := httptest.NewRecorder()
	localSrv.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK || !strings.Contains(pingRec.Body.String(), `"ok":true`) {
		t.Fatalf("agent ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18420/api/v1/agents", nil)
	listReq.Header.Set("X-HarmonyParity-Token", localToken)
	listRec := httptest.NewRecorder()
	localSrv.ServeHTTP(listRec, listReq)
	if !strings.Contains(listRec.Body.String(), `"status":"online"`) {
		t.Fatalf("expected agent status updated to online, got: %s", listRec.Body.String())
	}

	// 3. 在 Local 模式节点上调用 /api/v1/agent/dispatch/job 必须被 403 拦截
	localDispReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/agent/dispatch/job", strings.NewReader("{}"))
	localDispReq.Header.Set("X-HarmonyParity-Token", localToken)
	localDispRec := httptest.NewRecorder()
	localSrv.ServeHTTP(localDispRec, localDispReq)
	if localDispRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on local server dispatch endpoint, got %d", localDispRec.Code)
	}

	// 4. 核验 Agent SQLite 内 connections 始终为 0（零明文凭证落盘）
	agentConns, err := agentStore.ListConnections(t.Context())
	if err != nil || len(agentConns) != 0 {
		t.Fatalf("agent store must not persist connections, got %d err=%v", len(agentConns), err)
	}
}

func TestDuplicateConnectionClonesSecretsWithoutLeak(t *testing.T) {
	const token = "test-secret-session-token-123456"
	srv, sec := newTestServer(t, token)

	origPayload := model.ConnectionPayload{
		Name:         "mysql-staging",
		Dialect:      model.DialectMySQL,
		EnvTag:       model.EnvStaging,
		Host:         "10.0.1.5",
		Port:         3306,
		DatabaseName: "app",
		Username:     "app_ro",
		Password:     "OriginalSecret123!",
		SSH: &model.SSHConfigInput{
			SSHConfig: model.SSHConfig{
				Enabled:  true,
				Host:     "bastion.local",
				Port:     22,
				Username: "ops",
				AuthType: "password",
			},
			Password: "SSHSecret456!",
		},
	}
	b1, _ := json.Marshal(origPayload)
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections", bytes.NewReader(b1))
	req1.Header.Set("X-HarmonyParity-Token", token)
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("create original expected 201, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var orig model.Connection
	_ = json.Unmarshal(rec1.Body.Bytes(), &orig)

	// 复制连接：切换用户名与端口，密码留空并指定 clone_secrets_from_id
	dupPayload := model.ConnectionPayload{
		Name:               "mysql-staging-rw",
		Dialect:            model.DialectMySQL,
		EnvTag:             model.EnvStaging,
		Host:               "10.0.1.5",
		Port:               3307,
		DatabaseName:       "app",
		Username:           "app_rw",
		CloneSecretsFromID: orig.ID,
		SSH: &model.SSHConfigInput{
			SSHConfig: model.SSHConfig{
				Enabled:  true,
				Host:     "bastion.local",
				Port:     22,
				Username: "ops",
				AuthType: "password",
			},
		},
	}
	b2, _ := json.Marshal(dupPayload)
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/v1/connections", bytes.NewReader(b2))
	req2.Header.Set("X-HarmonyParity-Token", token)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create duplicate expected 201, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if strings.Contains(rec2.Body.String(), "OriginalSecret123!") || strings.Contains(rec2.Body.String(), "SSHSecret456!") {
		t.Fatalf("secrets leaked in response: %s", rec2.Body.String())
	}
	var dup model.Connection
	_ = json.Unmarshal(rec2.Body.Bytes(), &dup)
	if !dup.HasSecret {
		t.Fatal("expected cloned connection to have has_secret=true")
	}

	gotDBPw, err := sec.Get(connPasswordRef(dup.ID))
	if err != nil || gotDBPw != "OriginalSecret123!" {
		t.Fatalf("expected cloned DB password in keychain, got %q err=%v", gotDBPw, err)
	}
	gotSSHPw, err := sec.Get(connSSHPasswordRef(dup.ID))
	if err != nil || gotSSHPw != "SSHSecret456!" {
		t.Fatalf("expected cloned SSH password in keychain, got %q err=%v", gotSSHPw, err)
	}
}

func TestClassifySyncTablesRiskLevels(t *testing.T) {
	src := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			{Name: "users", PrimaryKey: []string{"id"}, Columns: []model.ColumnIR{{Name: "id"}, {Name: "name"}}},
			{Name: "logs_nopk", Columns: []model.ColumnIR{{Name: "msg"}}},
			{Name: "orders", PrimaryKey: []string{"id"}, Columns: []model.ColumnIR{{Name: "id"}, {Name: "extra_col"}}},
			{Name: "new_only_src", PrimaryKey: []string{"id"}, Columns: []model.ColumnIR{{Name: "id"}}},
		},
	}
	dst := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			{Name: "users", PrimaryKey: []string{"id"}, Columns: []model.ColumnIR{{Name: "id"}, {Name: "name"}}},
			{Name: "logs_nopk", Columns: []model.ColumnIR{{Name: "msg"}}},
			{Name: "orders", PrimaryKey: []string{"id"}, Columns: []model.ColumnIR{{Name: "id"}}},
		},
	}

	got := classifySyncTables(src, dst)
	byName := make(map[string]syncTablePreviewItem, len(got))
	for _, it := range got {
		byName[it.TableName] = it
	}
	if byName["users"].RiskLevel != model.RiskSafe || !byName["users"].Checked {
		t.Fatalf("users should be SAFE & checked: %+v", byName["users"])
	}
	if byName["logs_nopk"].RiskLevel != model.RiskWarn || !byName["logs_nopk"].Checked {
		t.Fatalf("logs_nopk should be WARN & checked: %+v", byName["logs_nopk"])
	}
	if byName["orders"].RiskLevel != model.RiskDangerous || byName["orders"].Checked || !byName["orders"].ColumnMismatch {
		t.Fatalf("orders with missing target col should be DANGEROUS & unchecked: %+v", byName["orders"])
	}
	if byName["new_only_src"].RiskLevel != model.RiskDangerous || byName["new_only_src"].Checked || byName["new_only_src"].InTarget {
		t.Fatalf("new_only_src missing in target should be DANGEROUS & unchecked: %+v", byName["new_only_src"])
	}
}
