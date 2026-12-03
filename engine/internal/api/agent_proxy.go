package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
	"github.com/HarmonyChang/harmony-parity/engine/internal/syncer"
)

type remoteJobRoute struct {
	AgentID     string
	AgentName   string
	EndpointURL string
	Token       string
}

type remoteDispatchJobReq struct {
	SrcResolved   driver.ResolvedConnConfig `json:"src_resolved"`
	DstResolved   driver.ResolvedConnConfig `json:"dst_resolved"`
	SrcName       string                    `json:"src_name"`
	DstName       string                    `json:"dst_name"`
	DstEnvTag     model.EnvTag              `json:"dst_env_tag"`
	DstReadOnly   bool                      `json:"dst_read_only"`
	ConfirmTarget string                    `json:"confirm_target_name"`
	SrcSchema     string                    `json:"src_schema"`
	DstSchema     string                    `json:"dst_schema"`
	Tables        []string                  `json:"tables"`
	Mode          string                    `json:"mode"`
	ChecksumMode  string                    `json:"checksum_mode"`
	AllowDelete   bool                      `json:"allow_delete"`
	Workers       int                       `json:"workers"`
	ChunkSize     int64                     `json:"chunk_size"`
	MaxRowsPerSec int64                     `json:"max_rows_per_sec"`
	MaskRules     []model.MaskRule          `json:"mask_rules"`
}

// handleAgentDispatchJob 运行在 Remote Agent 节点上：接收一次性任务凭据（仅驻留内存，绝不落盘），
// 启动内网高速同步任务，任务结束后立即销毁内存中的临时连接配置。
func (s *Server) handleAgentDispatchJob(w http.ResponseWriter, r *http.Request) {
	if s.opts.Mode != "agent" {
		writeJSONError(w, http.StatusForbidden, "仅 Remote Agent 模式支持接收远程下发任务")
		return
	}

	var req remoteDispatchJobReq
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !req.SrcResolved.Dialect.Valid() || req.SrcResolved.Dialect != req.DstResolved.Dialect {
		writeJSONError(w, http.StatusBadRequest, "仅支持同构数据库远程同步")
		return
	}

	// Agent 端再次校验生产防呆护栏（纵深防御）
	dstGuard := &model.Connection{
		Name:         req.DstName,
		EnvTag:       req.DstEnvTag,
		ReadOnlyLock: req.DstReadOnly,
	}
	if err := ValidateWriteTarget(dstGuard, req.ConfirmTarget); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	srcEphID := "eph-src-" + uuid.NewString()
	dstEphID := "eph-dst-" + uuid.NewString()

	s.ephemeralMu.Lock()
	s.ephemeralConns[srcEphID] = req.SrcResolved
	s.ephemeralConns[dstEphID] = req.DstResolved
	s.ephemeralMu.Unlock()

	srcConn := &model.Connection{
		ID:           srcEphID,
		Name:         req.SrcName,
		Dialect:      req.SrcResolved.Dialect,
		Host:         req.SrcResolved.Host,
		Port:         req.SrcResolved.Port,
		DatabaseName: req.SrcResolved.DatabaseName,
	}
	dstConn := &model.Connection{
		ID:           dstEphID,
		Name:         req.DstName,
		Dialect:      req.DstResolved.Dialect,
		EnvTag:       req.DstEnvTag,
		ReadOnlyLock: req.DstReadOnly,
		Host:         req.DstResolved.Host,
		Port:         req.DstResolved.Port,
		DatabaseName: req.DstResolved.DatabaseName,
	}

	job, err := s.syncMgr.StartJob(syncer.JobRequest{
		SrcConn:       srcConn,
		DstConn:       dstConn,
		SrcSchema:     req.SrcSchema,
		DstSchema:     req.DstSchema,
		Tables:        req.Tables,
		Mode:          req.Mode,
		ChecksumMode:  req.ChecksumMode,
		AllowDelete:   req.AllowDelete,
		Workers:       req.Workers,
		ChunkSize:     req.ChunkSize,
		MaxRowsPerSec: req.MaxRowsPerSec,
		MaskRules:     req.MaskRules,
	})
	if err != nil {
		s.purgeEphemeralConns(srcEphID, dstEphID)
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// 任务结束后自动擦除内存中的一次性连接凭据，确保零残留
	go func(jobID, sID, dID string) {
		_, _ = s.syncMgr.WaitJob(context.Background(), jobID, nil)
		s.purgeEphemeralConns(sID, dID)
	}(job.ID, srcEphID, dstEphID)

	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) purgeEphemeralConns(ids ...string) {
	s.ephemeralMu.Lock()
	defer s.ephemeralMu.Unlock()
	for _, id := range ids {
		delete(s.ephemeralConns, id)
	}
}

func (s *Server) lookupEphemeralConn(id string) (driver.ResolvedConnConfig, bool) {
	s.ephemeralMu.RLock()
	defer s.ephemeralMu.RUnlock()
	v, ok := s.ephemeralConns[id]
	return v, ok
}

func (s *Server) setRemoteJobRoute(jobID string, route remoteJobRoute) {
	s.remoteJobMu.Lock()
	defer s.remoteJobMu.Unlock()
	s.remoteJobs[jobID] = route
}

func (s *Server) getRemoteJobRoute(jobID string) (remoteJobRoute, bool) {
	s.remoteJobMu.RLock()
	defer s.remoteJobMu.RUnlock()
	r, ok := s.remoteJobs[jobID]
	return r, ok
}

// resolveConnDirect 仅从系统钥匙串读取连接凭据，不在本机建 SSH 隧道（供远端内网 Agent 直连）
func (s *Server) resolveConnDirect(conn *model.Connection) (driver.ResolvedConnConfig, error) {
	password := ""
	if conn.HasSecret && conn.SecretRef != "" {
		pw, err := s.secrets.Get(conn.SecretRef)
		if err != nil && !errors.Is(err, secret.ErrNotFound) {
			return driver.ResolvedConnConfig{}, fmt.Errorf("读取钥匙串密码失败: %w", err)
		}
		password = pw
	}
	return driver.ResolvedConnConfig{
		Dialect:      conn.Dialect,
		Host:         conn.Host,
		Port:         conn.Port,
		DatabaseName: conn.DatabaseName,
		OracleMode:   conn.OracleMode,
		RedisDB:      conn.RedisDB,
		Username:     conn.Username,
		Password:     password,
		TLS:          conn.TLS,
	}, nil
}

// dispatchJobToAgent 由 Local Engine 调用，把任务派发给远程跳板机 Agent 执行，并建立透明代理路由
func (s *Server) dispatchJobToAgent(
	ctx context.Context,
	agentID string,
	srcConn, dstConn *model.Connection,
	srcSchema, dstSchema string,
	tables []string,
	mode, checksumMode string,
	allowDelete bool,
	workers int,
	chunkSize, maxRowsPerSec int64,
	maskRules []model.MaskRule,
	confirmTargetName string,
) (*model.Job, *model.AgentNode, error) {
	node, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return nil, nil, fmt.Errorf("未找到指定的 Remote Agent 节点: %w", err)
	}
	token, _ := s.secrets.Get(node.AuthSecretRef)

	srcResolved, err := s.resolveConnDirect(srcConn)
	if err != nil {
		return nil, nil, err
	}
	dstResolved, err := s.resolveConnDirect(dstConn)
	if err != nil {
		return nil, nil, err
	}

	payload := remoteDispatchJobReq{
		SrcResolved:   srcResolved,
		DstResolved:   dstResolved,
		SrcName:       srcConn.Name,
		DstName:       dstConn.Name,
		DstEnvTag:     dstConn.EnvTag,
		DstReadOnly:   dstConn.ReadOnlyLock,
		ConfirmTarget: confirmTargetName,
		SrcSchema:     srcSchema,
		DstSchema:     dstSchema,
		Tables:        tables,
		Mode:          mode,
		ChecksumMode:  checksumMode,
		AllowDelete:   allowDelete,
		Workers:       workers,
		ChunkSize:     chunkSize,
		MaxRowsPerSec: maxRowsPerSec,
		MaskRules:     maskRules,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, node.EndpointURL+"/api/v1/agent/dispatch/job", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-HarmonyParity-Token", token)
	}

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("连接 Remote Agent「%s」失败: %w", node.Name, err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Error != "" {
			return nil, nil, fmt.Errorf("Remote Agent「%s」拒绝任务: %s", node.Name, apiErr.Error)
		}
		return nil, nil, fmt.Errorf("Remote Agent「%s」返回 HTTP %d: %s", node.Name, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var remoteJob model.Job
	if err := json.Unmarshal(respBody, &remoteJob); err != nil {
		return nil, nil, fmt.Errorf("解析 Remote Agent 响应失败: %w", err)
	}

	s.setRemoteJobRoute(remoteJob.ID, remoteJobRoute{
		AgentID:     node.ID,
		AgentName:   node.Name,
		EndpointURL: node.EndpointURL,
		Token:       token,
	})
	return &remoteJob, node, nil
}

// proxyRemoteJSON 透明转发 pause / cancel / throttle / detail 请求至对应 Remote Agent
func (s *Server) proxyRemoteJSON(w http.ResponseWriter, r *http.Request, route remoteJobRoute, method, path string, body []byte) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, route.EndpointURL+path, bodyReader)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if route.Token != "" {
		req.Header.Set("X-HarmonyParity-Token", route.Token)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("转发至 Remote Agent「%s」失败: %v", route.AgentName, err))
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 4<<20))
}

// proxyRemoteSSE 透明中继 Remote Agent 的 SSE 实时进度流到桌面 UI
func (s *Server) proxyRemoteSSE(w http.ResponseWriter, r *http.Request, route remoteJobRoute, jobID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "当前连接不支持 SSE")
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, route.EndpointURL+"/api/v1/jobs/"+jobID+"/events", nil)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if route.Token != "" {
		req.Header.Set("X-HarmonyParity-Token", route.Token)
	}

	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("订阅 Remote Agent「%s」SSE 失败: %v", route.AgentName, err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		_, _ = fmt.Fprintf(w, "%s\n", line)
		if line == "" {
			flusher.Flush()
		}
	}
}
