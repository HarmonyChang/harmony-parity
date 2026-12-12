package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/importer"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
	"github.com/HarmonyChang/harmony-parity/engine/internal/syncer"
	"github.com/HarmonyChang/harmony-parity/engine/internal/tunnel"
)

type ServerOptions struct {
	Version      string
	Mode         string // local | agent
	SessionToken string
	LocalOnly    bool
}

type Server struct {
	opts            ServerOptions
	store           *store.Store
	secrets         secret.Store
	registry        *driver.Registry
	diffCache       *schemaDiffCache
	schemaApplyRuns *schemaApplyStore
	dataDiffRuns    *dataDiffStore
	dataApplyRuns   *dataApplyStore
	redisSyncRuns   *redisSyncStore
	prodUnlocks     *prodUnlockStore
	syncMgr         *syncer.Manager
	ephemeralMu     sync.RWMutex
	ephemeralConns  map[string]driver.ResolvedConnConfig
	remoteJobMu     sync.RWMutex
	remoteJobs      map[string]remoteJobRoute
	handler         http.Handler
}

func NewServer(opts ServerOptions, st *store.Store, sec secret.Store, reg *driver.Registry) *Server {
	if opts.Version == "" {
		opts.Version = "0.5.0"
	}
	if opts.Mode == "" {
		opts.Mode = "local"
	}

	s := &Server{
		opts:            opts,
		store:           st,
		secrets:         sec,
		registry:        reg,
		diffCache:       newSchemaDiffCache(),
		schemaApplyRuns: newSchemaApplyStore(),
		dataDiffRuns:    newDataDiffStore(),
		dataApplyRuns:   newDataApplyStore(),
		redisSyncRuns:   newRedisSyncStore(),
		prodUnlocks:     newProdUnlockStore(),
		ephemeralConns:  make(map[string]driver.ResolvedConnConfig),
		remoteJobs:      make(map[string]remoteJobRoute),
	}
	s.syncMgr = syncer.NewManager(st, s.openSyncSession)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	mux.HandleFunc("GET /api/v1/security/prod-guard", s.handleGetProdGuardStatus)
	mux.HandleFunc("POST /api/v1/security/prod-guard/configure", s.handleConfigureProdGuard)
	mux.HandleFunc("POST /api/v1/security/prod-guard/unlock", s.handleUnlockProdGuard)

	mux.HandleFunc("GET /api/v1/connections", s.handleListConnections)
	mux.HandleFunc("POST /api/v1/connections", s.handleCreateConnection)
	mux.HandleFunc("PUT /api/v1/connections/{id}", s.handleUpdateConnection)
	mux.HandleFunc("DELETE /api/v1/connections/{id}", s.handleDeleteConnection)
	mux.HandleFunc("POST /api/v1/connections/{id}/test", s.handleTestConnection)
	mux.HandleFunc("POST /api/v1/connections/test-draft", s.handleTestDraftConnection)
	mux.HandleFunc("GET /api/v1/connections/{id}/schemas", s.handleListConnectionSchemas)
	mux.HandleFunc("POST /api/v1/connections/import/navicat/preview", s.handleImportNavicatPreview)
	mux.HandleFunc("POST /api/v1/connections/import/navicat/commit", s.handleImportNavicatCommit)

	mux.HandleFunc("POST /api/v1/schema-diff/analyze", s.handleSchemaDiffAnalyze)
	mux.HandleFunc("POST /api/v1/schema-diff/{id}/apply", s.handleSchemaDiffApply)
	mux.HandleFunc("POST /api/v1/schema-diff/{id}/apply-async", s.handleSchemaDiffApplyAsync)
	mux.HandleFunc("GET /api/v1/schema-apply/{runId}", s.handleGetSchemaApplyRun)
	mux.HandleFunc("GET /api/v1/schema-apply/{runId}/events", s.handleSchemaApplyEventsStream)
	mux.HandleFunc("POST /api/v1/schema-apply/{runId}/cancel", s.handleCancelSchemaApplyRun)

	mux.HandleFunc("POST /api/v1/data-diff/analyze", s.handleDataDiffAnalyze)
	mux.HandleFunc("GET /api/v1/data-diff/{diffId}", s.handleGetDataDiffResult)
	mux.HandleFunc("GET /api/v1/data-diff/{diffId}/events", s.handleDataDiffEventsStream)
	mux.HandleFunc("POST /api/v1/data-diff/{diffId}/cancel", s.handleCancelDataDiff)
	mux.HandleFunc("POST /api/v1/data-diff/{diffId}/apply-async", s.handleDataDiffApplyAsync)
	mux.HandleFunc("GET /api/v1/data-apply/{runId}/events", s.handleDataApplyEventsStream)
	mux.HandleFunc("POST /api/v1/data-apply/{runId}/cancel", s.handleCancelDataApplyRun)

	mux.HandleFunc("POST /api/v1/redis-sync/preview", s.handleRedisSyncPreview)
	mux.HandleFunc("POST /api/v1/redis-sync/execute", s.handleRedisSyncExecute)
	mux.HandleFunc("POST /api/v1/redis-sync/execute-async", s.handleRedisSyncExecuteAsync)
	mux.HandleFunc("GET /api/v1/redis-sync/{runId}/events", s.handleRedisSyncEventsStream)
	mux.HandleFunc("POST /api/v1/redis-sync/{runId}/cancel", s.handleCancelRedisSyncRun)

	mux.HandleFunc("GET /api/v1/agents", s.handleListAgents)
	mux.HandleFunc("POST /api/v1/agents", s.handleCreateAgent)
	mux.HandleFunc("DELETE /api/v1/agents/{id}", s.handleDeleteAgent)
	mux.HandleFunc("POST /api/v1/agents/{id}/ping", s.handlePingAgent)
	mux.HandleFunc("POST /api/v1/agent/dispatch/job", s.handleAgentDispatchJob)

	mux.HandleFunc("GET /api/v1/profiles", s.handleListProfiles)
	mux.HandleFunc("POST /api/v1/profiles", s.handleCreateProfile)
	mux.HandleFunc("POST /api/v1/profiles/import", s.handleImportProfileYAML)
	mux.HandleFunc("GET /api/v1/profiles/{id}/export", s.handleExportProfileYAML)
	mux.HandleFunc("DELETE /api/v1/profiles/{id}", s.handleDeleteProfile)

	mux.HandleFunc("GET /api/v1/jobs", s.handleListJobs)
	mux.HandleFunc("POST /api/v1/jobs", s.handleCreateJob)
	mux.HandleFunc("POST /api/v1/jobs/preview-tables", s.handlePreviewSyncTables)
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/pause", s.handlePauseJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/resume", s.handleResumeJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/retry-failed", s.handleRetryFailedJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.handleCancelJob)
	mux.HandleFunc("PATCH /api/v1/jobs/{id}/throttle", s.handleThrottleJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}/events", s.handleJobEventsStream)

	mux.HandleFunc("GET /api/v1/audit-logs", s.handleListAuditLogs)

	s.handler = SecurityMiddleware(SecurityConfig{
		SessionToken: opts.SessionToken,
		LocalOnly:    opts.LocalOnly,
	}, mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": s.opts.Version,
		"mode":    s.opts.Mode,
		"drivers": s.registry.Dialects(),
	})
}

// ---------------- Connections ----------------

func (s *Server) handleListConnections(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListConnections(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("查询连接列表失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreateConnection(w http.ResponseWriter, r *http.Request) {
	var payload model.ConnectionPayload
	if err := decodeJSON(r, &payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateConnectionPayload(&payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	id := uuid.NewString()
	secretRef := connPasswordRef(id)
	cloneSrcID := strings.TrimSpace(payload.CloneSecretsFromID)

	dbPassword := payload.Password
	if dbPassword == "" && cloneSrcID != "" {
		if pw, err := s.secrets.Get(connPasswordRef(cloneSrcID)); err == nil && pw != "" {
			dbPassword = pw
		}
	}

	hasSecret := false
	if dbPassword != "" {
		if err := s.secrets.Set(secretRef, dbPassword); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("写入系统钥匙串失败: %v", err))
			return
		}
		hasSecret = true
	}

	var sshCfg *model.SSHConfig
	if payload.SSH != nil && payload.SSH.Enabled {
		c := payload.SSH.SSHConfig
		sshCfg = &c
		sshPassword := payload.SSH.Password
		if sshPassword == "" && cloneSrcID != "" {
			sshPassword, _ = s.secrets.Get(connSSHPasswordRef(cloneSrcID))
		}
		if sshPassword != "" {
			if err := s.secrets.Set(connSSHPasswordRef(id), sshPassword); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("保存 SSH 密码至钥匙串失败: %v", err))
				return
			}
		}
		sshPassphrase := payload.SSH.Passphrase
		if sshPassphrase == "" && cloneSrcID != "" {
			sshPassphrase, _ = s.secrets.Get(connSSHPassphraseRef(cloneSrcID))
		}
		if sshPassphrase != "" {
			if err := s.secrets.Set(connSSHPassphraseRef(id), sshPassphrase); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("保存 SSH 私钥口令至钥匙串失败: %v", err))
				return
			}
		}
	}

	conn := &model.Connection{
		ID:           id,
		Name:         strings.TrimSpace(payload.Name),
		Dialect:      payload.Dialect,
		EnvTag:       payload.EnvTag,
		ReadOnlyLock: payload.ReadOnlyLock || payload.EnvTag == model.EnvProd,
		Host:         strings.TrimSpace(payload.Host),
		Port:         payload.Port,
		DatabaseName: strings.TrimSpace(payload.DatabaseName),
		OracleMode:   payload.OracleMode,
		RedisDB:      payload.RedisDB,
		Username:     strings.TrimSpace(payload.Username),
		SecretRef:    secretRef,
		HasSecret:    hasSecret,
		SSH:          sshCfg,
		TLS:          payload.TLS,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	if err := s.store.CreateConnection(r.Context(), conn); err != nil {
		// 写入失败时回滚已写入的钥匙串项
		_ = s.deleteConnectionSecrets(id)
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("保存连接失败: %v", err))
		return
	}

	s.recordAudit(r.Context(), "", "connection.create", model.RiskSafe, fmt.Sprintf("创建 %s 连接: %s (%s)", conn.Dialect, conn.Name, conn.EnvTag), 0, "SUCCESS")
	writeJSON(w, http.StatusCreated, conn)
}

func (s *Server) handleUpdateConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "连接不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var payload model.ConnectionPayload
	if err := decodeJSON(r, &payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateConnectionPayload(&payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	hasSecret := existing.HasSecret
	if payload.Password != "" {
		if err := s.secrets.Set(existing.SecretRef, payload.Password); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("更新钥匙串密码失败: %v", err))
			return
		}
		hasSecret = true
	}

	var sshCfg *model.SSHConfig
	if payload.SSH != nil && payload.SSH.Enabled {
		c := payload.SSH.SSHConfig
		sshCfg = &c
		if payload.SSH.Password != "" {
			if err := s.secrets.Set(connSSHPasswordRef(id), payload.SSH.Password); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("更新 SSH 密码失败: %v", err))
				return
			}
		}
		if payload.SSH.Passphrase != "" {
			if err := s.secrets.Set(connSSHPassphraseRef(id), payload.SSH.Passphrase); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("更新 SSH 私钥口令失败: %v", err))
				return
			}
		}
	}

	existing.Name = strings.TrimSpace(payload.Name)
	existing.Dialect = payload.Dialect
	existing.EnvTag = payload.EnvTag
	existing.ReadOnlyLock = payload.ReadOnlyLock
	existing.Host = strings.TrimSpace(payload.Host)
	existing.Port = payload.Port
	existing.DatabaseName = strings.TrimSpace(payload.DatabaseName)
	existing.OracleMode = payload.OracleMode
	existing.RedisDB = payload.RedisDB
	existing.Username = strings.TrimSpace(payload.Username)
	existing.HasSecret = hasSecret
	existing.SSH = sshCfg
	existing.TLS = payload.TLS
	existing.UpdatedAt = time.Now().UTC()

	if err := s.store.UpdateConnection(r.Context(), existing); err != nil {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("更新连接失败: %v", err))
		return
	}

	s.recordAudit(r.Context(), "", "connection.update", model.RiskSafe, fmt.Sprintf("更新连接: %s (read_only_lock=%v)", existing.Name, existing.ReadOnlyLock), 0, "SUCCESS")
	writeJSON(w, http.StatusOK, existing)
}

func (s *Server) handleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "连接不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.store.DeleteConnection(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("删除连接失败: %v", err))
		return
	}
	_ = s.deleteConnectionSecrets(id)
	s.recordAudit(r.Context(), "", "connection.delete", model.RiskWarn, fmt.Sprintf("删除连接: %s", existing.Name), 0, "SUCCESS")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTestConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, err := s.store.GetConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "连接不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	start := time.Now()
	resolved, tun, err := s.resolveConn(ctx, conn)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}
	if tun != nil {
		defer tun.Close()
	}

	connector, err := s.registry.Get(conn.Dialect)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}

	sess, err := connector.Open(ctx, resolved)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}
	defer sess.Close()

	info, err := sess.Ping(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, model.TestConnectionResult{
		OK:            true,
		LatencyMS:     time.Since(start).Milliseconds(),
		ServerVersion: info.Version,
		Charset:       info.Charset,
		ReadOnly:      info.ReadOnly,
		Role:          info.Role,
	})
}

func (s *Server) handleTestDraftConnection(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ExistingID string `json:"existing_id,omitempty"`
		model.ConnectionPayload
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Name == "" {
		body.Name = "draft"
	}
	if body.EnvTag == "" {
		body.EnvTag = model.EnvDev
	}
	if err := validateConnectionPayload(&body.ConnectionPayload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	start := time.Now()

	secretSourceID := strings.TrimSpace(body.ExistingID)
	if secretSourceID == "" {
		secretSourceID = strings.TrimSpace(body.CloneSecretsFromID)
	}

	password := body.Password
	if password == "" && secretSourceID != "" {
		if pw, err := s.secrets.Get(connPasswordRef(secretSourceID)); err == nil {
			password = pw
		}
	}

	resolved := driver.ResolvedConnConfig{
		Dialect:      body.Dialect,
		Host:         strings.TrimSpace(body.Host),
		Port:         body.Port,
		DatabaseName: strings.TrimSpace(body.DatabaseName),
		OracleMode:   body.OracleMode,
		RedisDB:      body.RedisDB,
		Username:     strings.TrimSpace(body.Username),
		Password:     password,
		TLS:          body.TLS,
	}

	var tun *tunnel.Tunnel
	if body.SSH != nil && body.SSH.Enabled {
		sshPw := body.SSH.Password
		if sshPw == "" && secretSourceID != "" {
			sshPw, _ = s.secrets.Get(connSSHPasswordRef(secretSourceID))
		}
		sshPassphrase := body.SSH.Passphrase
		if sshPassphrase == "" && secretSourceID != "" {
			sshPassphrase, _ = s.secrets.Get(connSSHPassphraseRef(secretSourceID))
		}
		var err error
		tun, err = tunnel.Open(ctx, tunnel.Config{
			Host:           body.SSH.Host,
			Port:           body.SSH.Port,
			Username:       body.SSH.Username,
			AuthType:       body.SSH.AuthType,
			Password:       sshPw,
			PrivateKeyPath: body.SSH.PrivateKeyPath,
			Passphrase:     sshPassphrase,
			TargetHost:     resolved.Host,
			TargetPort:     resolved.Port,
		})
		if err != nil {
			writeJSON(w, http.StatusOK, model.TestConnectionResult{
				OK:        false,
				LatencyMS: time.Since(start).Milliseconds(),
				Error:     err.Error(),
			})
			return
		}
		defer tun.Close()
		resolved.Host = tun.LocalHost()
		resolved.Port = tun.LocalPort()
	}

	connector, err := s.registry.Get(body.Dialect)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}

	sess, err := connector.Open(ctx, resolved)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}
	defer sess.Close()

	info, err := sess.Ping(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, model.TestConnectionResult{
			OK:        false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, model.TestConnectionResult{
		OK:            true,
		LatencyMS:     time.Since(start).Milliseconds(),
		ServerVersion: info.Version,
		Charset:       info.Charset,
		ReadOnly:      info.ReadOnly,
		Role:          info.Role,
	})
}

func (s *Server) handleImportNavicatPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		XML string `json:"xml"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	existing, err := s.store.ListConnections(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("查询已有连接失败: %v", err))
		return
	}
	existingNames := make(map[string]bool, len(existing))
	for _, c := range existing {
		existingNames[c.Name] = true
	}

	preview, err := importer.ParseNavicatNCX([]byte(body.XML), existingNames)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleImportNavicatCommit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items         []model.ConnectionPayload `json:"items"`
		SkipDuplicate bool                      `json:"skip_duplicate"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.Items) == 0 {
		writeJSONError(w, http.StatusBadRequest, "待导入连接列表不能为空")
		return
	}

	existing, err := s.store.ListConnections(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	existingNames := make(map[string]bool, len(existing))
	for _, c := range existing {
		existingNames[c.Name] = true
	}

	imported := make([]model.Connection, 0, len(body.Items))
	skippedDuplicates := 0
	now := time.Now().UTC()

	for _, payload := range body.Items {
		if err := validateConnectionPayload(&payload); err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("连接「%s」校验失败: %v", payload.Name, err))
			return
		}
		name := strings.TrimSpace(payload.Name)
		if existingNames[name] {
			if body.SkipDuplicate {
				skippedDuplicates++
				continue
			}
			// 自动追加不重复后缀
			base := name
			for i := 2; existingNames[name]; i++ {
				name = fmt.Sprintf("%s (%d)", base, i)
			}
		}

		id := uuid.NewString()
		secretRef := connPasswordRef(id)
		hasSecret := false
		if payload.Password != "" {
			if err := s.secrets.Set(secretRef, payload.Password); err != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("写入钥匙串失败: %v", err))
				return
			}
			hasSecret = true
		}

		var sshCfg *model.SSHConfig
		if payload.SSH != nil && payload.SSH.Enabled {
			c := payload.SSH.SSHConfig
			sshCfg = &c
		}

		conn := &model.Connection{
			ID:           id,
			Name:         name,
			Dialect:      payload.Dialect,
			EnvTag:       payload.EnvTag,
			ReadOnlyLock: payload.ReadOnlyLock || payload.EnvTag == model.EnvProd,
			Host:         strings.TrimSpace(payload.Host),
			Port:         payload.Port,
			DatabaseName: strings.TrimSpace(payload.DatabaseName),
			OracleMode:   payload.OracleMode,
			RedisDB:      payload.RedisDB,
			Username:     strings.TrimSpace(payload.Username),
			SecretRef:    secretRef,
			HasSecret:    hasSecret,
			SSH:          sshCfg,
			TLS:          payload.TLS,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := s.store.CreateConnection(r.Context(), conn); err != nil {
			_ = s.deleteConnectionSecrets(id)
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("导入连接「%s」失败: %v", name, err))
			return
		}
		existingNames[name] = true
		imported = append(imported, *conn)
	}

	s.recordAudit(r.Context(), "", "connection.import_navicat", model.RiskSafe,
		fmt.Sprintf("从 Navicat (.ncx) 批量导入 %d 个连接（跳过重名 %d 个）", len(imported), skippedDuplicates),
		int64(len(imported)), "SUCCESS")

	writeJSON(w, http.StatusCreated, map[string]any{
		"imported":           len(imported),
		"skipped_duplicates": skippedDuplicates,
		"connections":        imported,
	})
}

// ---------------- Agents ----------------

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAgents(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	var payload model.AgentPayload
	if err := decodeJSON(r, &payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(payload.Name) == "" || strings.TrimSpace(payload.EndpointURL) == "" {
		writeJSONError(w, http.StatusBadRequest, "节点名称与地址不能为空")
		return
	}

	id := uuid.NewString()
	ref := agentTokenRef(id)
	if payload.Token != "" {
		if err := s.secrets.Set(ref, payload.Token); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("保存 Agent 令牌失败: %v", err))
			return
		}
	}

	node := &model.AgentNode{
		ID:            id,
		Name:          strings.TrimSpace(payload.Name),
		EndpointURL:   strings.TrimRight(strings.TrimSpace(payload.EndpointURL), "/"),
		AuthSecretRef: ref,
		Status:        "unknown",
		CreatedAt:     time.Now().UTC(),
	}
	if err := s.store.CreateAgent(r.Context(), node); err != nil {
		_ = s.secrets.Delete(ref)
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("注册 Agent 失败: %v", err))
		return
	}
	s.recordAudit(r.Context(), "", "agent.create", model.RiskSafe, fmt.Sprintf("注册 Remote Agent 节点: %s (%s)", node.Name, node.EndpointURL), 0, "SUCCESS")
	writeJSON(w, http.StatusCreated, node)
}

func (s *Server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "Agent 节点不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.store.DeleteAgent(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.secrets.Delete(agentTokenRef(id))
	s.recordAudit(r.Context(), "", "agent.delete", model.RiskWarn, fmt.Sprintf("移除 Remote Agent 节点: %s", existing.Name), 0, "SUCCESS")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePingAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	node, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "Agent 节点不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	token, _ := s.secrets.Get(node.AuthSecretRef)
	start := time.Now()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, node.EndpointURL+"/api/v1/health", nil)
	if err != nil {
		_ = s.store.UpdateAgentStatus(r.Context(), id, "offline", nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "latency_ms": 0, "error": err.Error()})
		return
	}
	if token != "" {
		req.Header.Set("X-HarmonyParity-Token", token)
	}
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		_ = s.store.UpdateAgentStatus(r.Context(), id, "offline", nil)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"latency_ms": time.Since(start).Milliseconds(),
			"error":      err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	ok := resp.StatusCode == http.StatusOK
	now := time.Now().UTC()
	var health map[string]any
	if ok {
		_ = json.NewDecoder(resp.Body).Decode(&health)
		_ = s.store.UpdateAgentStatus(r.Context(), id, "online", &now)
	} else {
		_ = s.store.UpdateAgentStatus(r.Context(), id, "offline", nil)
	}

	out := map[string]any{
		"ok":         ok,
		"latency_ms": time.Since(start).Milliseconds(),
	}
	if v, exists := health["version"]; exists {
		out["version"] = v
	}
	if m, exists := health["mode"]; exists {
		out["mode"] = m
	}
	if !ok {
		out["error"] = fmt.Sprintf("HTTP %d（请检查 Agent 令牌是否匹配）", resp.StatusCode)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------- Jobs, SSE & Audit ----------------

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListJobs(r.Context(), 50)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAuditLogs(r.Context(), 100)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// ---------------- Internal Helpers ----------------

func (s *Server) resolveConn(ctx context.Context, conn *model.Connection) (driver.ResolvedConnConfig, *tunnel.Tunnel, error) {
	if eph, ok := s.lookupEphemeralConn(conn.ID); ok {
		return eph, nil, nil
	}
	password := ""
	if conn.HasSecret && conn.SecretRef != "" {
		pw, err := s.secrets.Get(conn.SecretRef)
		if err != nil && !errors.Is(err, secret.ErrNotFound) {
			return driver.ResolvedConnConfig{}, nil, fmt.Errorf("读取钥匙串密码失败: %w", err)
		}
		password = pw
	}

	resolved := driver.ResolvedConnConfig{
		Dialect:      conn.Dialect,
		Host:         conn.Host,
		Port:         conn.Port,
		DatabaseName: conn.DatabaseName,
		OracleMode:   conn.OracleMode,
		RedisDB:      conn.RedisDB,
		Username:     conn.Username,
		Password:     password,
		TLS:          conn.TLS,
	}

	if conn.SSH != nil && conn.SSH.Enabled {
		sshPw, _ := s.secrets.Get(connSSHPasswordRef(conn.ID))
		sshPassphrase, _ := s.secrets.Get(connSSHPassphraseRef(conn.ID))
		tun, err := tunnel.Open(ctx, tunnel.Config{
			Host:           conn.SSH.Host,
			Port:           conn.SSH.Port,
			Username:       conn.SSH.Username,
			AuthType:       conn.SSH.AuthType,
			Password:       sshPw,
			PrivateKeyPath: conn.SSH.PrivateKeyPath,
			Passphrase:     sshPassphrase,
			TargetHost:     conn.Host,
			TargetPort:     conn.Port,
		})
		if err != nil {
			return driver.ResolvedConnConfig{}, nil, err
		}
		resolved.Host = tun.LocalHost()
		resolved.Port = tun.LocalPort()
		return resolved, tun, nil
	}

	return resolved, nil, nil
}

func (s *Server) deleteConnectionSecrets(id string) error {
	_ = s.secrets.Delete(connPasswordRef(id))
	_ = s.secrets.Delete(connSSHPasswordRef(id))
	_ = s.secrets.Delete(connSSHPassphraseRef(id))
	return nil
}

func (s *Server) recordAudit(ctx context.Context, jobID, phase string, risk model.RiskLevel, summary string, rows int64, status string) {
	_ = s.store.AppendAuditLog(ctx, &model.AuditLog{
		ID:                 uuid.NewString(),
		JobID:              jobID,
		Phase:              phase,
		RiskLevel:          risk,
		StatementOrSummary: summary,
		AffectedRows:       rows,
		Status:             status,
		ExecutedAt:         time.Now().UTC(),
	})
}

func validateConnectionPayload(p *model.ConnectionPayload) error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("连接名称不能为空")
	}
	if !p.Dialect.Valid() {
		return fmt.Errorf("不支持的数据库类型: %s", p.Dialect)
	}
	if !p.EnvTag.Valid() {
		return fmt.Errorf("不支持的环境标签: %s", p.EnvTag)
	}
	if strings.TrimSpace(p.Host) == "" {
		return errors.New("主机地址不能为空")
	}
	if p.Port <= 0 || p.Port > 65535 {
		return errors.New("端口必须在 1--65535 之间")
	}
	return nil
}

func connPasswordRef(id string) string      { return "conn:" + id + ":password" }
func connSSHPasswordRef(id string) string   { return "conn:" + id + ":ssh_password" }
func connSSHPassphraseRef(id string) string { return "conn:" + id + ":ssh_passphrase" }
func agentTokenRef(id string) string        { return "agent:" + id + ":token" }

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("JSON 请求体解析失败: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
