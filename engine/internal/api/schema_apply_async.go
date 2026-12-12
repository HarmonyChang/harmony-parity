package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type schemaApplyItemState struct {
	ID         string          `json:"id"`
	TableName  string          `json:"table_name,omitempty"`
	ObjectName string          `json:"object_name"`
	Action     string          `json:"action"`
	RiskLevel  model.RiskLevel `json:"risk_level"`
	SQL        string          `json:"sql"`
	Reason     string          `json:"reason"`
	Status     string          `json:"status"` // PENDING | RUNNING | SUCCESS | FAILED | SKIPPED | CANCELLED
	ElapsedMS  int64           `json:"elapsed_ms"`
	Error      string          `json:"error,omitempty"`
}

type schemaApplySnapshot struct {
	RunID         string                 `json:"run_id"`
	DiffID        string                 `json:"diff_id"`
	TargetName    string                 `json:"target_name"`
	TargetSchema  string                 `json:"target_schema"`
	Status        string                 `json:"status"` // RUNNING | DONE | FAILED | CANCELLED
	TotalCount    int                    `json:"total_count"`
	AppliedCount  int                    `json:"applied_count"`
	FailedCount   int                    `json:"failed_count"`
	SkippedCount  int                    `json:"skipped_count"`
	CurrentIndex  int                    `json:"current_index"` // 1-based 当前正在执行序号，0 表示尚未开始或已结束
	ElapsedMS     int64                  `json:"elapsed_ms"`
	ProgressPct   float64                `json:"progress_pct"`
	ErrorSummary  string                 `json:"error_summary,omitempty"`
	Items         []schemaApplyItemState `json:"items"`
}

type schemaApplyRun struct {
	mu        sync.Mutex
	snapshot  schemaApplySnapshot
	startedAt time.Time
	cancel    context.CancelFunc
	closed    bool
	subs      map[chan schemaApplySnapshot]struct{}
}

func (r *schemaApplyRun) cloneLocked() schemaApplySnapshot {
	cp := r.snapshot
	cp.Items = make([]schemaApplyItemState, len(r.snapshot.Items))
	copy(cp.Items, r.snapshot.Items)
	return cp
}

func (r *schemaApplyRun) Snapshot() schemaApplySnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cloneLocked()
}

func (r *schemaApplyRun) Subscribe() (<-chan schemaApplySnapshot, func()) {
	ch := make(chan schemaApplySnapshot, 32)
	r.mu.Lock()
	snap := r.cloneLocked()
	ch <- snap
	if r.closed {
		close(ch)
		r.mu.Unlock()
		return ch, func() {}
	}
	if r.subs == nil {
		r.subs = make(map[chan schemaApplySnapshot]struct{})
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

func (r *schemaApplyRun) broadcastLocked(finish bool) {
	snap := r.cloneLocked()
	for ch := range r.subs {
		select {
		case ch <- snap:
		default:
			// 队列满时丢弃较旧一帧，保证最新状态送达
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

type schemaApplyStore struct {
	mu   sync.RWMutex
	runs map[string]*schemaApplyRun
}

func newSchemaApplyStore() *schemaApplyStore {
	return &schemaApplyStore{runs: make(map[string]*schemaApplyRun)}
}

func (st *schemaApplyStore) Put(run *schemaApplyRun) {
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

func (st *schemaApplyStore) Get(id string) (*schemaApplyRun, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	v, ok := st.runs[id]
	return v, ok
}

func (s *Server) handleSchemaDiffApplyAsync(w http.ResponseWriter, r *http.Request) {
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

	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	selected := make(map[string]bool, len(req.StatementIDs))
	for _, id := range req.StatementIDs {
		selected[id] = true
	}

	items := make([]schemaApplyItemState, 0, len(req.StatementIDs))
	orderedStmts := make([]model.DDLStatement, 0, len(req.StatementIDs))
	for _, stmt := range cached.Diff.Statements {
		if !selected[stmt.ID] {
			continue
		}
		orderedStmts = append(orderedStmts, stmt)
		items = append(items, schemaApplyItemState{
			ID:         stmt.ID,
			TableName:  stmt.TableName,
			ObjectName: stmt.ObjectName,
			Action:     stmt.Action,
			RiskLevel:  stmt.RiskLevel,
			SQL:        stmt.SQL,
			Reason:     stmt.Reason,
			Status:     "PENDING",
		})
	}
	if len(orderedStmts) == 0 {
		writeJSONError(w, http.StatusBadRequest, "勾选的 DDL 语句在当前快照中不存在，请重新执行对比")
		return
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	runID := uuid.NewString()
	now := time.Now()
	run := &schemaApplyRun{
		startedAt: now,
		cancel:    cancel,
		snapshot: schemaApplySnapshot{
			RunID:        runID,
			DiffID:       diffID,
			TargetName:   dstConn.Name,
			TargetSchema: cached.DstSchema,
			Status:       "RUNNING",
			TotalCount:   len(orderedStmts),
			Items:        items,
		},
	}
	s.schemaApplyRuns.Put(run)

	go s.executeSchemaApplyRun(runCtx, run, dstConn, cached.DstSchema, diffID, orderedStmts)

	writeJSON(w, http.StatusAccepted, run.Snapshot())
}

func (s *Server) executeSchemaApplyRun(
	ctx context.Context,
	run *schemaApplyRun,
	dstConn *model.Connection,
	dstSchema string,
	diffID string,
	stmts []model.DDLStatement,
) {
	defer run.cancel()

	dstSessRaw, cleanup, err := s.openSession(ctx, dstConn)
	if err != nil {
		run.mu.Lock()
		run.snapshot.Status = "FAILED"
		run.snapshot.ErrorSummary = fmt.Sprintf("连接目标库失败: %v", err)
		run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		for i := range run.snapshot.Items {
			run.snapshot.Items[i].Status = "SKIPPED"
		}
		run.snapshot.SkippedCount = len(run.snapshot.Items)
		run.broadcastLocked(true)
		run.mu.Unlock()
		return
	}
	defer cleanup()

	execSess, ok := dstSessRaw.(schemaSession)
	if !ok {
		run.mu.Lock()
		run.snapshot.Status = "FAILED"
		run.snapshot.ErrorSummary = "目标驱动不支持 DDL 执行"
		run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		for i := range run.snapshot.Items {
			run.snapshot.Items[i].Status = "SKIPPED"
		}
		run.snapshot.SkippedCount = len(run.snapshot.Items)
		run.broadcastLocked(true)
		run.mu.Unlock()
		return
	}

	total := len(stmts)
	for i, stmt := range stmts {
		if ctx.Err() != nil {
			run.mu.Lock()
			run.snapshot.Status = "CANCELLED"
			run.snapshot.CurrentIndex = 0
			run.snapshot.ErrorSummary = "用户主动中止了后续语句执行"
			for j := i; j < total; j++ {
				run.snapshot.Items[j].Status = "CANCELLED"
				run.snapshot.SkippedCount++
			}
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}

		run.mu.Lock()
		run.snapshot.CurrentIndex = i + 1
		run.snapshot.Items[i].Status = "RUNNING"
		run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		run.broadcastLocked(false)
		run.mu.Unlock()

		stmtStart := time.Now()
		execErr := execSess.ExecDDL(ctx, dstSchema, stmt.SQL)
		stmtElapsed := time.Since(stmtStart).Milliseconds()

		if execErr != nil {
			s.recordAudit(context.Background(), diffID, "schema_diff.apply", stmt.RiskLevel,
				fmt.Sprintf("[%s.%s] FAILED: %s (%v)", dstConn.Name, dstSchema, stmt.SQL, execErr), 0, "FAILED")

			run.mu.Lock()
			run.snapshot.Items[i].Status = "FAILED"
			run.snapshot.Items[i].ElapsedMS = stmtElapsed
			run.snapshot.Items[i].Error = execErr.Error()
			run.snapshot.FailedCount++
			for j := i + 1; j < total; j++ {
				run.snapshot.Items[j].Status = "SKIPPED"
				run.snapshot.SkippedCount++
			}
			run.snapshot.CurrentIndex = 0
			run.snapshot.Status = "FAILED"
			run.snapshot.ErrorSummary = fmt.Sprintf("第 %d 条语句（%s）执行失败，已中止后续语句：%v", i+1, stmt.ObjectName, execErr)
			run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.snapshot.ProgressPct = float64(run.snapshot.AppliedCount+run.snapshot.FailedCount) * 100.0 / float64(total)
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}

		s.recordAudit(context.Background(), diffID, "schema_diff.apply", stmt.RiskLevel,
			fmt.Sprintf("[%s.%s] %s", dstConn.Name, dstSchema, stmt.SQL), 0, "SUCCESS")

		run.mu.Lock()
		run.snapshot.Items[i].Status = "SUCCESS"
		run.snapshot.Items[i].ElapsedMS = stmtElapsed
		run.snapshot.AppliedCount++
		run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		run.snapshot.ProgressPct = float64(run.snapshot.AppliedCount) * 100.0 / float64(total)
		run.broadcastLocked(false)
		run.mu.Unlock()
	}

	run.mu.Lock()
	run.snapshot.CurrentIndex = 0
	run.snapshot.Status = "DONE"
	run.snapshot.ProgressPct = 100
	run.snapshot.ElapsedMS = time.Since(run.startedAt).Milliseconds()
	run.broadcastLocked(true)
	run.mu.Unlock()
}

func (s *Server) handleGetSchemaApplyRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.schemaApplyRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "结构变更执行记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, run.Snapshot())
}

func (s *Server) handleCancelSchemaApplyRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.schemaApplyRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "结构变更执行记录不存在")
		return
	}
	run.cancel()
	writeJSON(w, http.StatusOK, map[string]string{"status": "CANCELLING"})
}

func (s *Server) handleSchemaApplyEventsStream(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.schemaApplyRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "结构变更执行记录不存在")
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
