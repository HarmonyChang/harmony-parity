package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	redisdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/redis"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type redisSyncSnapshot struct {
	RunID           string `json:"run_id"`
	SrcName         string `json:"src_name"`
	DstName         string `json:"dst_name"`
	Pattern         string `json:"pattern"`
	Status          string `json:"status"` // RUNNING | DONE | FAILED | CANCELLED
	ScannedKeys     int64  `json:"scanned_keys"`
	SyncedKeys      int64  `json:"synced_keys"`
	BigKeysSplit    int64  `json:"big_keys_split"`
	SkippedExisting int64  `json:"skipped_existing"`
	SkippedExpired  int64  `json:"skipped_expired"`
	FailedKeys      int64  `json:"failed_keys"`
	ElapsedMS       int64  `json:"elapsed_ms"`
	Error           string `json:"error,omitempty"`
}

type redisSyncRun struct {
	mu        sync.Mutex
	snapshot  redisSyncSnapshot
	startedAt time.Time
	cancel    context.CancelFunc
	closed    bool
	subs      map[chan redisSyncSnapshot]struct{}
}

func (r *redisSyncRun) Snapshot() redisSyncSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot
}

func (r *redisSyncRun) Subscribe() (<-chan redisSyncSnapshot, func()) {
	ch := make(chan redisSyncSnapshot, 32)
	r.mu.Lock()
	ch <- r.snapshot
	if r.closed {
		close(ch)
		r.mu.Unlock()
		return ch, func() {}
	}
	if r.subs == nil {
		r.subs = make(map[chan redisSyncSnapshot]struct{})
	}
	r.subs[ch] = struct{}{}
	r.mu.Unlock()

	unsub := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.subs[ch]; ok {
			delete(r.subs, ch)
			close(ch)
		}
	}
	return ch, unsub
}

func (r *redisSyncRun) broadcastLocked(finish bool) {
	snap := r.snapshot
	for ch := range r.subs {
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
		if finish {
			delete(r.subs, ch)
			close(ch)
		}
	}
	if finish {
		r.closed = true
	}
}

type redisSyncStore struct {
	mu   sync.RWMutex
	runs map[string]*redisSyncRun
}

func newRedisSyncStore() *redisSyncStore {
	return &redisSyncStore{runs: make(map[string]*redisSyncRun)}
}

func (st *redisSyncStore) Put(run *redisSyncRun) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.runs) >= 32 {
		var oldestID string
		var oldestTime time.Time
		for id, v := range st.runs {
			if v.closed && (oldestID == "" || v.startedAt.Before(oldestTime)) {
				oldestID = id
				oldestTime = v.startedAt
			}
		}
		if oldestID != "" {
			delete(st.runs, oldestID)
		}
	}
	st.runs[run.snapshot.RunID] = run
}

func (st *redisSyncStore) Get(id string) (*redisSyncRun, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	v, ok := st.runs[id]
	return v, ok
}

func (s *Server) handleRedisSyncPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID         string `json:"src_conn_id"`
		DstConnID         string `json:"dst_conn_id"`
		Pattern           string `json:"pattern"`
		ScanCount         int64  `json:"scan_count"`
		BigKeyThresholdMB int64  `json:"big_key_threshold_mb"`
		MaxPreviewKeys    int    `json:"max_preview_keys"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnection(r.Context(), req.SrcConnID)
	if err != nil || srcConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "源连接不存在或不是 Redis 连接")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), req.DstConnID)
	if err != nil || dstConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "目标连接不存在或不是 Redis 连接")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	srcRaw, srcCleanup, err := s.openSession(ctx, srcConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接 Redis 源库失败: %v", err))
		return
	}
	defer srcCleanup()

	dstRaw, dstCleanup, err := s.openSession(ctx, dstConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接 Redis 目标库失败: %v", err))
		return
	}
	defer dstCleanup()

	srcSess, ok1 := srcRaw.(*redisdrv.Session)
	dstSess, ok2 := dstRaw.(*redisdrv.Session)
	if !ok1 || !ok2 {
		writeJSONError(w, http.StatusInternalServerError, "Redis 驱动会话类型不匹配")
		return
	}

	thresholdBytes := req.BigKeyThresholdMB * 1024 * 1024
	if thresholdBytes <= 0 {
		thresholdBytes = 10 * 1024 * 1024
	}

	res, err := srcSess.PreviewDiff(ctx, dstSess, redisdrv.SyncOptions{
		Pattern:              req.Pattern,
		ScanCount:            req.ScanCount,
		BigKeyThresholdBytes: thresholdBytes,
		MaxPreviewKeys:       req.MaxPreviewKeys,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type redisSyncExecReq struct {
	SrcConnID           string `json:"src_conn_id"`
	DstConnID           string `json:"dst_conn_id"`
	Pattern             string `json:"pattern"`
	ScanCount           int64  `json:"scan_count"`
	BigKeyThresholdMB   int64  `json:"big_key_threshold_mb"`
	PreserveTTL         bool   `json:"preserve_ttl"`
	SkipExpiringUnderMS int64  `json:"skip_expiring_under_ms"`
	ReplaceExisting     bool   `json:"replace_existing"`
	ConfirmTargetName   string `json:"confirm_target_name"`
	ProdUnlockToken     string `json:"prod_unlock_token"`
}

func (s *Server) handleRedisSyncExecute(w http.ResponseWriter, r *http.Request) {
	var req redisSyncExecReq
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnection(r.Context(), req.SrcConnID)
	if err != nil || srcConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "源连接不存在或不是 Redis 连接")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), req.DstConnID)
	if err != nil || dstConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "目标连接不存在或不是 Redis 连接")
		return
	}

	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()

	srcRaw, srcCleanup, err := s.openSession(ctx, srcConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接 Redis 源库失败: %v", err))
		return
	}
	defer srcCleanup()

	dstRaw, dstCleanup, err := s.openSession(ctx, dstConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接 Redis 目标库失败: %v", err))
		return
	}
	defer dstCleanup()

	srcSess, ok1 := srcRaw.(*redisdrv.Session)
	dstSess, ok2 := dstRaw.(*redisdrv.Session)
	if !ok1 || !ok2 {
		writeJSONError(w, http.StatusInternalServerError, "Redis 驱动会话类型不匹配")
		return
	}

	thresholdBytes := req.BigKeyThresholdMB * 1024 * 1024
	if thresholdBytes <= 0 {
		thresholdBytes = 10 * 1024 * 1024
	}

	res, err := srcSess.ExecuteSync(ctx, dstSess, redisdrv.SyncOptions{
		Pattern:              req.Pattern,
		ScanCount:            req.ScanCount,
		BigKeyThresholdBytes: thresholdBytes,
		PreserveTTL:          req.PreserveTTL,
		SkipExpiringUnderMS:  req.SkipExpiringUnderMS,
		ReplaceExisting:      req.ReplaceExisting,
	})
	if err != nil {
		s.recordAudit(r.Context(), "", "redis_sync.execute", model.RiskWarn,
			fmt.Sprintf("Redis 迁移失败: %s -> %s (%v)", srcConn.Name, dstConn.Name, err), 0, "FAILED")
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	s.recordAudit(r.Context(), "", "redis_sync.execute", model.RiskSafe,
		fmt.Sprintf("Redis 迁移完成: %s -> %s (模式=%s, 同步=%d 键, 大键拆分=%d, 跳过=%d, 失败=%d)",
			srcConn.Name, dstConn.Name, req.Pattern, res.SyncedKeys, res.BigKeysSplit, res.SkippedExisting+res.SkippedExpired, res.FailedKeys),
		res.SyncedKeys, "SUCCESS")

	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRedisSyncExecuteAsync(w http.ResponseWriter, r *http.Request) {
	var req redisSyncExecReq
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnection(r.Context(), req.SrcConnID)
	if err != nil || srcConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "源连接不存在或不是 Redis 连接")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), req.DstConnID)
	if err != nil || dstConn.Dialect != model.DialectRedis {
		writeJSONError(w, http.StatusBadRequest, "目标连接不存在或不是 Redis 连接")
		return
	}

	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	thresholdBytes := req.BigKeyThresholdMB * 1024 * 1024
	if thresholdBytes <= 0 {
		thresholdBytes = 10 * 1024 * 1024
	}
	pattern := req.Pattern
	if pattern == "" {
		pattern = "*"
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	runID := uuid.NewString()
	run := &redisSyncRun{
		startedAt: time.Now(),
		cancel:    cancel,
		snapshot: redisSyncSnapshot{
			RunID:   runID,
			SrcName: srcConn.Name,
			DstName: dstConn.Name,
			Pattern: pattern,
			Status:  "RUNNING",
		},
	}
	s.redisSyncRuns.Put(run)

	go func() {
		defer cancel()

		srcRaw, srcCleanup, err := s.openSession(runCtx, srcConn)
		if err != nil {
			run.mu.Lock()
			run.snapshot.Status = "FAILED"
			run.snapshot.Error = fmt.Sprintf("连接 Redis 源库失败: %v", err)
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}
		defer srcCleanup()

		dstRaw, dstCleanup, err := s.openSession(runCtx, dstConn)
		if err != nil {
			run.mu.Lock()
			run.snapshot.Status = "FAILED"
			run.snapshot.Error = fmt.Sprintf("连接 Redis 目标库失败: %v", err)
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}
		defer dstCleanup()

		srcSess, ok1 := srcRaw.(*redisdrv.Session)
		dstSess, ok2 := dstRaw.(*redisdrv.Session)
		if !ok1 || !ok2 {
			run.mu.Lock()
			run.snapshot.Status = "FAILED"
			run.snapshot.Error = "Redis 驱动会话类型不匹配"
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}

		res, err := srcSess.ExecuteSyncWithProgress(runCtx, dstSess, redisdrv.SyncOptions{
			Pattern:              pattern,
			ScanCount:            req.ScanCount,
			BigKeyThresholdBytes: thresholdBytes,
			PreserveTTL:          req.PreserveTTL,
			SkipExpiringUnderMS:  req.SkipExpiringUnderMS,
			ReplaceExisting:      req.ReplaceExisting,
		}, func(p redisdrv.SyncResult) {
			run.mu.Lock()
			run.snapshot.ScannedKeys = p.ScannedKeys
			run.snapshot.SyncedKeys = p.SyncedKeys
			run.snapshot.BigKeysSplit = p.BigKeysSplit
			run.snapshot.SkippedExisting = p.SkippedExisting
			run.snapshot.SkippedExpired = p.SkippedExpired
			run.snapshot.FailedKeys = p.FailedKeys
			run.snapshot.ElapsedMS = p.ElapsedMS
			run.broadcastLocked(false)
			run.mu.Unlock()
		})

		run.mu.Lock()
		if res != nil {
			run.snapshot.ScannedKeys = res.ScannedKeys
			run.snapshot.SyncedKeys = res.SyncedKeys
			run.snapshot.BigKeysSplit = res.BigKeysSplit
			run.snapshot.SkippedExisting = res.SkippedExisting
			run.snapshot.SkippedExpired = res.SkippedExpired
			run.snapshot.FailedKeys = res.FailedKeys
			run.snapshot.ElapsedMS = res.ElapsedMS
		} else {
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				run.snapshot.Status = "CANCELLED"
				run.snapshot.Error = "用户主动中止了 Redis 迁移"
				s.recordAudit(context.Background(), runID, "redis_sync.execute", model.RiskWarn,
					fmt.Sprintf("Redis 迁移已中止: %s -> %s (已同步=%d 键)", srcConn.Name, dstConn.Name, run.snapshot.SyncedKeys),
					run.snapshot.SyncedKeys, "CANCELLED")
			} else {
				run.snapshot.Status = "FAILED"
				run.snapshot.Error = err.Error()
				s.recordAudit(context.Background(), runID, "redis_sync.execute", model.RiskWarn,
					fmt.Sprintf("Redis 迁移失败: %s -> %s (%v)", srcConn.Name, dstConn.Name, err), 0, "FAILED")
			}
		} else {
			run.snapshot.Status = "DONE"
			s.recordAudit(context.Background(), runID, "redis_sync.execute", model.RiskSafe,
				fmt.Sprintf("Redis 迁移完成: %s -> %s (模式=%s, 同步=%d 键, 大键拆分=%d, 跳过=%d, 失败=%d)",
					srcConn.Name, dstConn.Name, pattern, run.snapshot.SyncedKeys, run.snapshot.BigKeysSplit,
					run.snapshot.SkippedExisting+run.snapshot.SkippedExpired, run.snapshot.FailedKeys),
				run.snapshot.SyncedKeys, "SUCCESS")
		}
		run.broadcastLocked(true)
		run.mu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, run.Snapshot())
}

func (s *Server) handleCancelRedisSyncRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.redisSyncRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "Redis 迁移执行记录不存在")
		return
	}
	run.cancel()
	writeJSON(w, http.StatusOK, map[string]string{"status": "CANCELLING"})
}

func (s *Server) handleRedisSyncEventsStream(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.redisSyncRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "Redis 迁移执行记录不存在")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "当前连接不支持 SSE")
		return
	}

	ch, unsub := run.Subscribe()
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	for {
		select {
		case <-r.Context().Done():
			return
		case snap, open := <-ch:
			if !open {
				return
			}
			b, _ := json.Marshal(snap)
			fmt.Fprintf(w, "event: progress\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}
