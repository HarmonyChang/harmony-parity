package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/schema"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

// schemaSession 统一由 MySQL / PostgreSQL（及后续 Oracle）驱动实现
type schemaSession interface {
	driver.Session
	ListSchemas(ctx context.Context) ([]string, error)
	InspectSchema(ctx context.Context, schemaName string, opts driver.InspectOpts) (*model.SchemaIR, error)
	ExecDDL(ctx context.Context, schemaName, ddl string) error
}

type cachedSchemaDiff struct {
	ID         string
	Dialect    model.Dialect
	SrcConnID  string
	DstConnID  string
	SrcSchema  string
	DstSchema  string
	Diff       *model.SchemaDiff
	CreatedAt  time.Time
}

type schemaDiffCache struct {
	mu    sync.RWMutex
	items map[string]*cachedSchemaDiff
}

func newSchemaDiffCache() *schemaDiffCache {
	return &schemaDiffCache{items: make(map[string]*cachedSchemaDiff)}
}

func (c *schemaDiffCache) Put(item *cachedSchemaDiff) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// 简单防内存增长：保留最近 32 份对比快照
	if len(c.items) >= 32 {
		var oldestID string
		var oldestTime time.Time
		for id, v := range c.items {
			if oldestID == "" || v.CreatedAt.Before(oldestTime) {
				oldestID = id
				oldestTime = v.CreatedAt
			}
		}
		if oldestID != "" {
			delete(c.items, oldestID)
		}
	}
	c.items[item.ID] = item
}

func (c *schemaDiffCache) Get(id string) (*cachedSchemaDiff, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.items[id]
	return v, ok
}

func (s *Server) handleListConnectionSchemas(w http.ResponseWriter, r *http.Request) {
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

	sess, cleanup, err := s.openSession(ctx, conn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer cleanup()

	inspector, ok := sess.(schemaSession)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("数据库类型 %s 暂未接入结构元数据抽取", conn.Dialect))
		return
	}

	schemas, err := inspector.ListSchemas(ctx)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connection_id": conn.ID,
		"dialect":       conn.Dialect,
		"default":       conn.DatabaseName,
		"schemas":       schemas,
	})
}

func (s *Server) handleSchemaDiffAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID           string `json:"src_conn_id"`
		DstConnID           string `json:"dst_conn_id"`
		SrcSchema           string `json:"src_schema"`
		DstSchema           string `json:"dst_schema"`
		IgnoreAutoIncrement bool   `json:"ignore_auto_increment"`
		IgnoreComments      bool   `json:"ignore_comments"`
		IgnoreCollation     bool   `json:"ignore_collation"`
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
		writeJSONError(w, http.StatusBadRequest, "仅支持同构数据库结构对比，源库与目标库类型必须一致")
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

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	srcSessRaw, srcCleanup, err := s.openSession(ctx, srcConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接源库失败: %v", err))
		return
	}
	defer srcCleanup()

	dstSessRaw, dstCleanup, err := s.openSession(ctx, dstConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接目标库失败: %v", err))
		return
	}
	defer dstCleanup()

	srcInsp, ok1 := srcSessRaw.(schemaSession)
	dstInsp, ok2 := dstSessRaw.(schemaSession)
	if !ok1 || !ok2 {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("驱动 %s 不支持关系型结构对比（已支持 MySQL、PostgreSQL 与 Oracle）", srcConn.Dialect))
		return
	}

	var srcIR, dstIR *model.SchemaIR
	var srcErr, dstErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		srcIR, srcErr = srcInsp.InspectSchema(ctx, srcSchema, driver.InspectOpts{})
	}()
	go func() {
		defer wg.Done()
		dstIR, dstErr = dstInsp.InspectSchema(ctx, dstSchema, driver.InspectOpts{})
	}()
	wg.Wait()

	if srcErr != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("读取源库元数据失败: %v", srcErr))
		return
	}
	if dstErr != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("读取目标库元数据失败: %v", dstErr))
		return
	}

	diff := schema.DiffSchemas(srcIR, dstIR, schema.DiffOptions{
		IgnoreAutoIncrement: req.IgnoreAutoIncrement,
		IgnoreComments:      req.IgnoreComments,
		IgnoreCollation:     req.IgnoreCollation,
	})

	diffID := uuid.NewString()
	s.diffCache.Put(&cachedSchemaDiff{
		ID:        diffID,
		Dialect:   srcConn.Dialect,
		SrcConnID: srcConn.ID,
		DstConnID: dstConn.ID,
		SrcSchema: srcSchema,
		DstSchema: dstSchema,
		Diff:      diff,
		CreatedAt: time.Now().UTC(),
	})

	safeCnt, warnCnt, dangerCnt := 0, 0, 0
	for _, st := range diff.Statements {
		switch st.RiskLevel {
		case model.RiskSafe:
			safeCnt++
		case model.RiskWarn:
			warnCnt++
		case model.RiskDangerous:
			dangerCnt++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"diff_id":          diffID,
		"dialect":          diff.Dialect,
		"src_schema":       srcSchema,
		"dst_schema":       dstSchema,
		"src_table_count":  len(srcIR.Tables),
		"dst_table_count":  len(dstIR.Tables),
		"safe_count":       safeCnt,
		"warn_count":       warnCnt,
		"dangerous_count":  dangerCnt,
		"statements":       diff.Statements,
		"tables":           diff.Tables,
	})
}

func (s *Server) handleSchemaDiffApply(w http.ResponseWriter, r *http.Request) {
	diffID := r.PathValue("id")
	cached, ok := s.diffCache.Get(diffID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "结构对比快照已过期或不存在，请重新执行对比")
		return
	}

	var req struct {
		StatementIDs      []string `json:"statement_ids"`
		ConfirmTargetName string   `json:"confirm_target_name"`
		ProdUnlockToken   string   `json:"prod_unlock_token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.StatementIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "未勾选任何待执行 DDL 语句")
		return
	}

	dstConn, err := s.store.GetConnection(r.Context(), cached.DstConnID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "目标连接不存在")
		return
	}

	// 强制执行生产库写入防呆校验，禁止任何绕过
	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	selected := make(map[string]bool, len(req.StatementIDs))
	for _, id := range req.StatementIDs {
		selected[id] = true
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	dstSessRaw, cleanup, err := s.openSession(ctx, dstConn)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("连接目标库失败: %v", err))
		return
	}
	defer cleanup()

	execSess, ok := dstSessRaw.(schemaSession)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "目标驱动不支持 DDL 执行")
		return
	}

	type execResult struct {
		ID         string          `json:"id"`
		ObjectName string          `json:"object_name"`
		RiskLevel  model.RiskLevel `json:"risk_level"`
		Status     string          `json:"status"`
		Error      string          `json:"error,omitempty"`
	}

	results := make([]execResult, 0, len(req.StatementIDs))
	applied, failed := 0, 0

	// 严格按 DAG 拓扑序执行用户勾选的语句，遇错即停防止破坏后续依赖
	for _, stmt := range cached.Diff.Statements {
		if !selected[stmt.ID] {
			continue
		}
		if err := execSess.ExecDDL(ctx, cached.DstSchema, stmt.SQL); err != nil {
			failed++
			results = append(results, execResult{
				ID:         stmt.ID,
				ObjectName: stmt.ObjectName,
				RiskLevel:  stmt.RiskLevel,
				Status:     "FAILED",
				Error:      err.Error(),
			})
			s.recordAudit(r.Context(), diffID, "schema_diff.apply", stmt.RiskLevel,
				fmt.Sprintf("[%s.%s] FAILED: %s (%v)", dstConn.Name, cached.DstSchema, stmt.SQL, err), 0, "FAILED")
			break
		}
		applied++
		results = append(results, execResult{
			ID:         stmt.ID,
			ObjectName: stmt.ObjectName,
			RiskLevel:  stmt.RiskLevel,
			Status:     "SUCCESS",
		})
		s.recordAudit(r.Context(), diffID, "schema_diff.apply", stmt.RiskLevel,
			fmt.Sprintf("[%s.%s] %s", dstConn.Name, cached.DstSchema, stmt.SQL), 0, "SUCCESS")
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"diff_id": diffID,
		"applied": applied,
		"failed":  failed,
		"results": results,
	})
}

func (s *Server) openSession(ctx context.Context, conn *model.Connection) (driver.Session, func(), error) {
	resolved, tun, err := s.resolveConn(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	connector, err := s.registry.Get(conn.Dialect)
	if err != nil {
		if tun != nil {
			_ = tun.Close()
		}
		return nil, nil, err
	}
	sess, err := connector.Open(ctx, resolved)
	if err != nil {
		if tun != nil {
			_ = tun.Close()
		}
		return nil, nil, err
	}
	cleanup := func() {
		_ = sess.Close()
		if tun != nil {
			_ = tun.Close()
		}
	}
	return sess, cleanup, nil
}
