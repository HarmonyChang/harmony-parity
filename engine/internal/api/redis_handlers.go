package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	redisdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/redis"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Server) handleRedisSyncPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID          string `json:"src_conn_id"`
		DstConnID          string `json:"dst_conn_id"`
		Pattern            string `json:"pattern"`
		ScanCount          int64  `json:"scan_count"`
		BigKeyThresholdMB  int64  `json:"big_key_threshold_mb"`
		MaxPreviewKeys     int    `json:"max_preview_keys"`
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

func (s *Server) handleRedisSyncExecute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID           string `json:"src_conn_id"`
		DstConnID           string `json:"dst_conn_id"`
		Pattern             string `json:"pattern"`
		ScanCount           int64  `json:"scan_count"`
		BigKeyThresholdMB   int64  `json:"big_key_threshold_mb"`
		PreserveTTL         bool   `json:"preserve_ttl"`
		SkipExpiringUnderMS int64  `json:"skip_expiring_under_ms"`
		ReplaceExisting     bool   `json:"replace_existing"`
		ConfirmTargetName   string `json:"confirm_target_name"`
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

	if err := ValidateWriteTarget(dstConn, req.ConfirmTargetName); err != nil {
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
