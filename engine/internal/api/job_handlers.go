package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
	"github.com/HarmonyChang/harmony-parity/engine/internal/syncer"
)

func (s *Server) openSyncSession(ctx context.Context, conn *model.Connection) (syncer.SyncSession, func(), error) {
	sess, cleanup, err := s.openSession(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	ss, ok := sess.(syncer.SyncSession)
	if !ok {
		cleanup()
		return nil, nil, fmt.Errorf("驱动 %s 不支持关系型数据同步（已支持 MySQL、PostgreSQL 与 Oracle；Redis 请使用 Redis 专项同步）", conn.Dialect)
	}
	return ss, cleanup, nil
}

type syncTablePreviewItem struct {
	TableName      string          `json:"table_name"`
	InTarget       bool            `json:"in_target"`
	HasPrimaryKey  bool            `json:"has_primary_key"`
	ColumnMismatch bool            `json:"column_mismatch"`
	ColumnCount    int             `json:"column_count"`
	RiskLevel      model.RiskLevel `json:"risk_level"` // SAFE | WARN | DANGEROUS
	Reason         string          `json:"reason"`
	Checked        bool            `json:"checked"`
}

func classifySyncTables(srcIR, dstIR *model.SchemaIR) []syncTablePreviewItem {
	dstMap := make(map[string]model.TableIR, len(dstIR.Tables))
	for _, t := range dstIR.Tables {
		dstMap[t.Name] = t
	}

	items := make([]syncTablePreviewItem, 0, len(srcIR.Tables))
	for _, st := range srcIR.Tables {
		item := syncTablePreviewItem{
			TableName:     st.Name,
			HasPrimaryKey: len(st.PrimaryKey) > 0,
			ColumnCount:   len(st.Columns),
		}
		dt, exists := dstMap[st.Name]
		item.InTarget = exists
		if !exists {
			item.RiskLevel = model.RiskDangerous
			item.Reason = "目标库缺失该表，直接同步将被跳过或失败，建议先执行结构对比建表"
			item.Checked = false
			items = append(items, item)
			continue
		}

		dstCols := make(map[string]bool, len(dt.Columns))
		for _, c := range dt.Columns {
			dstCols[strings.ToLower(c.Name)] = true
		}
		var missingCols []string
		for _, c := range st.Columns {
			if c.Generated {
				continue
			}
			if !dstCols[strings.ToLower(c.Name)] {
				missingCols = append(missingCols, c.Name)
			}
		}
		if len(missingCols) > 0 {
			item.ColumnMismatch = true
			item.RiskLevel = model.RiskDangerous
			previewCols := missingCols
			if len(previewCols) > 3 {
				previewCols = previewCols[:3]
			}
			item.Reason = fmt.Sprintf("目标表缺少源列（%s 等 %d 列），建议先做结构同步", strings.Join(previewCols, ", "), len(missingCols))
			item.Checked = false
		} else if !item.HasPrimaryKey {
			item.RiskLevel = model.RiskWarn
			item.Reason = "无主键表：无法按主键做行级差异归并，将走流式直灌写入"
			item.Checked = true
		} else {
			item.RiskLevel = model.RiskSafe
			item.Reason = "共有表且具备主键，支持高速分片校验与幂等差异同步"
			item.Checked = true
		}
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].TableName < items[j].TableName
	})
	return items
}

func (s *Server) handlePreviewSyncTables(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID string `json:"src_conn_id"`
		DstConnID string `json:"dst_conn_id"`
		SrcSchema string `json:"src_schema"`
		DstSchema string `json:"dst_schema"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnection(r.Context(), req.SrcConnID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "源连接不存在")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), req.DstConnID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "目标连接不存在")
		return
	}
	if srcConn.Dialect != dstConn.Dialect {
		writeJSONError(w, http.StatusBadRequest, "仅支持同构数据库同步，源库与目标库类型必须一致")
		return
	}

	srcSchema := req.SrcSchema
	if srcSchema == "" {
		srcSchema = srcConn.DatabaseName
		if srcSchema == "" && srcConn.Dialect == model.DialectPostgres {
			srcSchema = "public"
		}
	}
	dstSchema := req.DstSchema
	if dstSchema == "" {
		dstSchema = dstConn.DatabaseName
		if dstSchema == "" && dstConn.Dialect == model.DialectPostgres {
			dstSchema = "public"
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()

	srcSess, srcClose, err := s.openSyncSession(ctx, srcConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接源库失败: %v", err))
		return
	}
	defer srcClose()

	dstSess, dstClose, err := s.openSyncSession(ctx, dstConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接目标库失败: %v", err))
		return
	}
	defer dstClose()

	var srcIR, dstIR *model.SchemaIR
	var srcErr, dstErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		srcIR, srcErr = srcSess.InspectSchema(ctx, srcSchema, driver.InspectOpts{})
	}()
	go func() {
		defer wg.Done()
		dstIR, dstErr = dstSess.InspectSchema(ctx, dstSchema, driver.InspectOpts{})
	}()
	wg.Wait()

	if srcErr != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("读取源库表清单失败: %v", srcErr))
		return
	}
	if dstErr != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("读取目标库表清单失败: %v", dstErr))
		return
	}

	items := classifySyncTables(srcIR, dstIR)
	safeCnt, warnCnt, dangerCnt := 0, 0, 0
	for _, it := range items {
		switch it.RiskLevel {
		case model.RiskSafe:
			safeCnt++
		case model.RiskWarn:
			warnCnt++
		case model.RiskDangerous:
			dangerCnt++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"src_schema":      srcSchema,
		"dst_schema":      dstSchema,
		"total_count":     len(items),
		"safe_count":      safeCnt,
		"warn_count":      warnCnt,
		"dangerous_count": dangerCnt,
		"tables":          items,
	})
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID         string           `json:"src_conn_id"`
		DstConnID         string           `json:"dst_conn_id"`
		SrcSchema         string           `json:"src_schema"`
		DstSchema         string           `json:"dst_schema"`
		Tables            []string         `json:"tables"`
		Mode              string           `json:"mode"`          // diff_sync | fast_clone
		ChecksumMode      string           `json:"checksum_mode"` // db_side | engine_stream
		AllowDelete       bool             `json:"allow_delete"`
		Workers           int              `json:"workers"`
		ChunkSize         int64            `json:"chunk_size"`
		MaxRowsPerSec     int64            `json:"max_rows_per_sec"`
		MaskRules         []model.MaskRule `json:"mask_rules"`
		AgentID           string           `json:"agent_id"`
		ConfirmTargetName string           `json:"confirm_target_name"`
		ProdUnlockToken   string           `json:"prod_unlock_token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnection(r.Context(), req.SrcConnID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "源连接不存在")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), req.DstConnID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "目标连接不存在")
		return
	}
	if srcConn.Dialect != dstConn.Dialect {
		writeJSONError(w, http.StatusBadRequest, "仅支持同构数据库同步，源库与目标库类型必须一致")
		return
	}

	// 强制执行生产库写入防呆校验（支持一次性解锁票据或 CLI 目标名确认）
	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	srcSchema := req.SrcSchema
	if srcSchema == "" {
		srcSchema = srcConn.DatabaseName
		if srcSchema == "" && srcConn.Dialect == model.DialectPostgres {
			srcSchema = "public"
		}
	}
	dstSchema := req.DstSchema
	if dstSchema == "" {
		dstSchema = dstConn.DatabaseName
		if dstSchema == "" && dstConn.Dialect == model.DialectPostgres {
			dstSchema = "public"
		}
	}

	if strings.TrimSpace(req.AgentID) != "" {
		// 本地已完成防呆鉴权，向 Remote Agent 透传已核验的目标名称作为纵深防线
		agentConfirm := req.ConfirmTargetName
		if dstConn.EnvTag == model.EnvProd {
			agentConfirm = dstConn.Name
		}
		job, agentNode, err := s.dispatchJobToAgent(
			r.Context(),
			strings.TrimSpace(req.AgentID),
			srcConn, dstConn,
			srcSchema, dstSchema,
			req.Tables,
			req.Mode, req.ChecksumMode,
			req.AllowDelete, req.Workers, req.ChunkSize, req.MaxRowsPerSec,
			req.MaskRules, agentConfirm,
		)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		risk := model.RiskSafe
		if req.AllowDelete || dstConn.EnvTag == model.EnvProd {
			risk = model.RiskWarn
		}
		s.recordAudit(r.Context(), job.ID, "data_sync.remote_dispatch", risk,
			fmt.Sprintf("向 Remote Agent「%s」下发任务 [%s]: %s.%s -> %s.%s (mask_rules=%d)",
				agentNode.Name, job.Mode, srcConn.Name, srcSchema, dstConn.Name, dstSchema, len(req.MaskRules)),
			0, "SUCCESS")
		writeJSON(w, http.StatusCreated, job)
		return
	}

	job, err := s.syncMgr.StartJob(syncer.JobRequest{
		SrcConn:       srcConn,
		DstConn:       dstConn,
		SrcSchema:     srcSchema,
		DstSchema:     dstSchema,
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
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	risk := model.RiskSafe
	if req.AllowDelete || dstConn.EnvTag == model.EnvProd {
		risk = model.RiskWarn
	}
	s.recordAudit(r.Context(), job.ID, "data_sync.start", risk,
		fmt.Sprintf("启动数据任务 [%s]: %s.%s -> %s.%s (allow_delete=%v, mask_rules=%d)", job.Mode, srcConn.Name, srcSchema, dstConn.Name, dstSchema, req.AllowDelete, len(req.MaskRules)),
		0, "SUCCESS")

	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if route, ok := s.getRemoteJobRoute(id); ok {
		s.proxyRemoteJSON(w, r, route, http.MethodGet, "/api/v1/jobs/"+id, nil)
		return
	}
	job, err := s.store.GetJob(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "任务不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tables, _ := s.store.ListJobTables(r.Context(), id)
	chunks, _ := s.store.ListJobChunks(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{
		"job":    job,
		"tables": tables,
		"chunks": chunks,
	})
}

func (s *Server) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if route, ok := s.getRemoteJobRoute(id); ok {
		s.proxyRemoteJSON(w, r, route, http.MethodPost, "/api/v1/jobs/"+id+"/pause", nil)
		return
	}
	if err := s.syncMgr.PauseJob(id); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "PAUSING"})
}

func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.syncMgr.ResumeJob(r.Context(), jobID, false, s.store.GetConnection)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	s.recordAudit(r.Context(), job.ID, "data_sync.resume", model.RiskSafe, "从断点恢复同步任务", 0, "SUCCESS")
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleRetryFailedJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.syncMgr.ResumeJob(r.Context(), jobID, true, s.store.GetConnection)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	s.recordAudit(r.Context(), job.ID, "data_sync.retry_failed", model.RiskWarn, "重置并重试失败分片", 0, "SUCCESS")
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if route, ok := s.getRemoteJobRoute(id); ok {
		s.proxyRemoteJSON(w, r, route, http.MethodPost, "/api/v1/jobs/"+id+"/cancel", nil)
		return
	}
	if err := s.syncMgr.CancelJob(id); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "CANCELLING"})
}

func (s *Server) handleThrottleJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		MaxRowsPerSec int64 `json:"max_rows_per_sec"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if route, ok := s.getRemoteJobRoute(id); ok {
		b, _ := json.Marshal(body)
		s.proxyRemoteJSON(w, r, route, http.MethodPatch, "/api/v1/jobs/"+id+"/throttle", b)
		return
	}
	if err := s.syncMgr.UpdateThrottle(id, body.MaxRowsPerSec); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"max_rows_per_sec": body.MaxRowsPerSec})
}

func (s *Server) handleJobEventsStream(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	if route, ok := s.getRemoteJobRoute(jobID); ok {
		s.proxyRemoteSSE(w, r, route, jobID)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "当前连接不支持 SSE")
		return
	}
	ch, unsub := s.syncMgr.Subscribe(jobID)
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: progress\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}
