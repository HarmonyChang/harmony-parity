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

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/masker"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/syncer"
)

// ---------------- 数据对比快照与进度流 ----------------

type dataDiffProgressSnapshot struct {
	DiffID         string  `json:"diff_id"`
	SrcConnID      string  `json:"src_conn_id"`
	DstConnID      string  `json:"dst_conn_id"`
	SrcName        string  `json:"src_name"`
	DstName        string  `json:"dst_name"`
	SrcSchema      string  `json:"src_schema"`
	DstSchema      string  `json:"dst_schema"`
	Status         string  `json:"status"` // RUNNING | DONE | FAILED | CANCELLED
	TotalTables    int     `json:"total_tables"`
	ScannedTables  int     `json:"scanned_tables"`
	DiffTableCount int     `json:"diff_table_count"`
	SameTableCount int     `json:"same_table_count"`
	TotalInserts   int64   `json:"total_inserts"`
	TotalUpdates   int64   `json:"total_updates"`
	TotalDeletes   int64   `json:"total_deletes"`
	CurrentTable   string  `json:"current_table,omitempty"`
	ProgressPct    float64 `json:"progress_pct"`
	ElapsedMS      int64   `json:"elapsed_ms"`
	Error          string  `json:"error,omitempty"`
}

type dataDiffFullResponse struct {
	dataDiffProgressSnapshot
	Tables []syncer.DataDiffTable `json:"tables"`
}

type dataDiffRun struct {
	mu          sync.Mutex
	progress    dataDiffProgressSnapshot
	tables      []syncer.DataDiffTable
	tablesByKey map[string]*syncer.DataDiffTable
	maskRules   []model.MaskRule
	startedAt   time.Time
	cancel      context.CancelFunc
	closed      bool
	subs        map[chan dataDiffProgressSnapshot]struct{}
}

func (r *dataDiffRun) Progress() dataDiffProgressSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.progress
}

func (r *dataDiffRun) FullResult() dataDiffFullResponse {
	r.mu.Lock()
	defer r.mu.Unlock()
	cpTables := make([]syncer.DataDiffTable, len(r.tables))
	copy(cpTables, r.tables)
	return dataDiffFullResponse{
		dataDiffProgressSnapshot: r.progress,
		Tables:                   cpTables,
	}
}

func (r *dataDiffRun) Subscribe() (<-chan dataDiffProgressSnapshot, func()) {
	ch := make(chan dataDiffProgressSnapshot, 32)
	r.mu.Lock()
	ch <- r.progress
	if r.closed {
		close(ch)
		r.mu.Unlock()
		return ch, func() {}
	}
	if r.subs == nil {
		r.subs = make(map[chan dataDiffProgressSnapshot]struct{})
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

func (r *dataDiffRun) broadcastLocked(finish bool) {
	snap := r.progress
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

type dataDiffStore struct {
	mu   sync.RWMutex
	runs map[string]*dataDiffRun
}

func newDataDiffStore() *dataDiffStore {
	return &dataDiffStore{runs: make(map[string]*dataDiffRun)}
}

func (st *dataDiffStore) Put(run *dataDiffRun) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.runs) >= 16 {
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
	st.runs[run.progress.DiffID] = run
}

func (st *dataDiffStore) Get(id string) (*dataDiffRun, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	v, ok := st.runs[id]
	return v, ok
}

// ---------------- 精准数据同步执行任务与进度流 ----------------

type dataApplyTableState struct {
	TableName    string `json:"table_name"`
	Mode         string `json:"mode"` // rows | full_table
	PlannedRows  int64  `json:"planned_rows"`
	InsertedRows int64  `json:"inserted_rows"`
	UpdatedRows  int64  `json:"updated_rows"`
	DeletedRows  int64  `json:"deleted_rows"`
	Status       string `json:"status"` // PENDING | RUNNING | DONE | FAILED | SKIPPED | CANCELLED
	ElapsedMS    int64  `json:"elapsed_ms"`
	Error        string `json:"error,omitempty"`
}

type dataApplySnapshot struct {
	RunID         string                `json:"run_id"`
	DiffID        string                `json:"diff_id"`
	SrcName       string                `json:"src_name"`
	DstName       string                `json:"dst_name"`
	DstSchema     string                `json:"dst_schema"`
	Status        string                `json:"status"` // RUNNING | DONE | FAILED | CANCELLED
	TotalTables   int                   `json:"total_tables"`
	DoneTables    int                   `json:"done_tables"`
	FailedTables  int                   `json:"failed_tables"`
	SkippedTables int                   `json:"skipped_tables"`
	InsertedRows  int64                 `json:"inserted_rows"`
	UpdatedRows   int64                 `json:"updated_rows"`
	DeletedRows   int64                 `json:"deleted_rows"`
	CurrentTable  string                `json:"current_table,omitempty"`
	ProgressPct   float64               `json:"progress_pct"`
	ElapsedMS     int64                 `json:"elapsed_ms"`
	ErrorSummary  string                `json:"error_summary,omitempty"`
	Tables        []dataApplyTableState `json:"tables"`
}

type dataApplyRun struct {
	mu        sync.Mutex
	snapshot  dataApplySnapshot
	startedAt time.Time
	cancel    context.CancelFunc
	closed    bool
	subs      map[chan dataApplySnapshot]struct{}
}

func (r *dataApplyRun) cloneLocked() dataApplySnapshot {
	cp := r.snapshot
	cp.Tables = make([]dataApplyTableState, len(r.snapshot.Tables))
	copy(cp.Tables, r.snapshot.Tables)
	return cp
}

func (r *dataApplyRun) Snapshot() dataApplySnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cloneLocked()
}

func (r *dataApplyRun) Subscribe() (<-chan dataApplySnapshot, func()) {
	ch := make(chan dataApplySnapshot, 32)
	r.mu.Lock()
	ch <- r.cloneLocked()
	if r.closed {
		close(ch)
		r.mu.Unlock()
		return ch, func() {}
	}
	if r.subs == nil {
		r.subs = make(map[chan dataApplySnapshot]struct{})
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

func (r *dataApplyRun) broadcastLocked(finish bool) {
	snap := r.cloneLocked()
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

type dataApplyStore struct {
	mu   sync.RWMutex
	runs map[string]*dataApplyRun
}

func newDataApplyStore() *dataApplyStore {
	return &dataApplyStore{runs: make(map[string]*dataApplyRun)}
}

func (st *dataApplyStore) Put(run *dataApplyRun) {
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

func (st *dataApplyStore) Get(id string) (*dataApplyRun, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	v, ok := st.runs[id]
	return v, ok
}

// ---------------- HTTP Handlers ----------------

func (s *Server) handleDataDiffAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcConnID       string           `json:"src_conn_id"`
		DstConnID       string           `json:"dst_conn_id"`
		SrcSchema       string           `json:"src_schema"`
		DstSchema       string           `json:"dst_schema"`
		Tables          []string         `json:"tables"`
		MaxRowsPerTable int              `json:"max_rows_per_table"`
		MaskRules       []model.MaskRule `json:"mask_rules"`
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
		writeJSONError(w, http.StatusBadRequest, "仅支持同构数据库数据对比，源库与目标库类型必须一致")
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

	maskPipe, err := masker.NewPipeline(req.MaskRules)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("脱敏规则校验失败: %v", err))
		return
	}

	maxRows := req.MaxRowsPerTable
	if maxRows <= 0 {
		maxRows = syncer.DefaultDataDiffMaxRowsPerTable
	}
	if maxRows > 2000 {
		maxRows = 2000
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	diffID := uuid.NewString()
	run := &dataDiffRun{
		startedAt:   time.Now(),
		cancel:      cancel,
		maskRules:   req.MaskRules,
		tablesByKey: make(map[string]*syncer.DataDiffTable),
		progress: dataDiffProgressSnapshot{
			DiffID:    diffID,
			SrcConnID: srcConn.ID,
			DstConnID: dstConn.ID,
			SrcName:   srcConn.Name,
			DstName:   dstConn.Name,
			SrcSchema: srcSchema,
			DstSchema: dstSchema,
			Status:    "RUNNING",
		},
	}
	s.dataDiffRuns.Put(run)

	go s.executeDataDiffRun(runCtx, run, srcConn, dstConn, srcSchema, dstSchema, req.Tables, maxRows, maskPipe)

	writeJSON(w, http.StatusAccepted, run.Progress())
}

func (s *Server) executeDataDiffRun(
	ctx context.Context,
	run *dataDiffRun,
	srcConn, dstConn *model.Connection,
	srcSchema, dstSchema string,
	selectedTables []string,
	maxRowsPerTable int,
	maskPipe *masker.Pipeline,
) {
	defer run.cancel()

	failRun := func(msg string) {
		run.mu.Lock()
		run.progress.Status = "FAILED"
		run.progress.CurrentTable = ""
		run.progress.Error = msg
		run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		run.broadcastLocked(true)
		run.mu.Unlock()
	}

	srcSess, srcClose, err := s.openSyncSession(ctx, srcConn)
	if err != nil {
		failRun(fmt.Sprintf("连接源库失败: %v", err))
		return
	}
	defer srcClose()

	dstSess, dstClose, err := s.openSyncSession(ctx, dstConn)
	if err != nil {
		failRun(fmt.Sprintf("连接目标库失败: %v", err))
		return
	}
	defer dstClose()

	var srcIR, dstIR *model.SchemaIR
	var srcErr, dstErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		srcIR, srcErr = srcSess.InspectSchema(ctx, srcSchema, driver.InspectOpts{IncludeTables: selectedTables})
	}()
	go func() {
		defer wg.Done()
		dstIR, dstErr = dstSess.InspectSchema(ctx, dstSchema, driver.InspectOpts{IncludeTables: selectedTables})
	}()
	wg.Wait()

	if srcErr != nil {
		failRun(fmt.Sprintf("读取源库元数据失败: %v", srcErr))
		return
	}
	if dstErr != nil {
		failRun(fmt.Sprintf("读取目标库元数据失败: %v", dstErr))
		return
	}

	dstMap := make(map[string]model.TableIR, len(dstIR.Tables))
	for _, t := range dstIR.Tables {
		dstMap[t.Name] = t
	}

	srcTables := append([]model.TableIR(nil), srcIR.Tables...)
	sort.Slice(srcTables, func(i, j int) bool { return srcTables[i].Name < srcTables[j].Name })

	total := len(srcTables)
	run.mu.Lock()
	run.progress.TotalTables = total
	run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
	run.broadcastLocked(false)
	run.mu.Unlock()

	for i, srcTbl := range srcTables {
		if ctx.Err() != nil {
			run.mu.Lock()
			run.progress.Status = "CANCELLED"
			run.progress.CurrentTable = ""
			run.progress.Error = "用户已取消数据对比"
			run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
			run.broadcastLocked(true)
			run.mu.Unlock()
			return
		}

		run.mu.Lock()
		run.progress.CurrentTable = srcTbl.Name
		run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		run.broadcastLocked(false)
		run.mu.Unlock()

		var dstTblPtr *model.TableIR
		if dt, exists := dstMap[srcTbl.Name]; exists {
			cp := dt
			dstTblPtr = &cp
		}

		tblDiff, err := syncer.CompareTableData(
			ctx,
			srcSess, dstSess,
			driver.TableRef{Schema: srcSchema, Table: srcTbl.Name},
			driver.TableRef{Schema: dstSchema, Table: srcTbl.Name},
			srcTbl, dstTblPtr,
			maskPipe,
			syncer.DataDiffOptions{
				ChunkSize:       30000,
				MaxRowsPerTable: maxRowsPerTable,
			},
		)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				run.mu.Lock()
				run.progress.Status = "CANCELLED"
				run.progress.CurrentTable = ""
				run.progress.Error = "用户已取消数据对比"
				run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
				run.broadcastLocked(true)
				run.mu.Unlock()
				return
			}
			tblDiff = &syncer.DataDiffTable{
				TableName: srcTbl.Name,
				Status:    "ERROR",
				Reason:    err.Error(),
			}
		}

		run.mu.Lock()
		run.tables = append(run.tables, *tblDiff)
		run.tablesByKey[tblDiff.TableName] = &run.tables[len(run.tables)-1]
		run.progress.ScannedTables = i + 1
		if tblDiff.Status == "DIFF" {
			run.progress.DiffTableCount++
		} else if tblDiff.Status == "SAME" {
			run.progress.SameTableCount++
		}
		run.progress.TotalInserts += tblDiff.InsertCount
		run.progress.TotalUpdates += tblDiff.UpdateCount
		run.progress.TotalDeletes += tblDiff.DeleteCount
		if total > 0 {
			run.progress.ProgressPct = float64(i+1) * 100.0 / float64(total)
		}
		run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
		run.broadcastLocked(false)
		run.mu.Unlock()
	}

	run.mu.Lock()
	run.progress.Status = "DONE"
	run.progress.CurrentTable = ""
	run.progress.ProgressPct = 100
	run.progress.ElapsedMS = time.Since(run.startedAt).Milliseconds()
	run.broadcastLocked(true)
	run.mu.Unlock()
}

func (s *Server) handleGetDataDiffResult(w http.ResponseWriter, r *http.Request) {
	diffID := r.PathValue("diffId")
	run, ok := s.dataDiffRuns.Get(diffID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据对比快照已过期或不存在，请重新执行对比")
		return
	}
	writeJSON(w, http.StatusOK, run.FullResult())
}

func (s *Server) handleCancelDataDiff(w http.ResponseWriter, r *http.Request) {
	diffID := r.PathValue("diffId")
	run, ok := s.dataDiffRuns.Get(diffID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据对比任务不存在")
		return
	}
	run.cancel()
	writeJSON(w, http.StatusOK, map[string]string{"status": "CANCELLING"})
}

func (s *Server) handleDataDiffEventsStream(w http.ResponseWriter, r *http.Request) {
	diffID := r.PathValue("diffId")
	run, ok := s.dataDiffRuns.Get(diffID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据对比任务不存在")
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

type dataDiffTableSelection struct {
	TableName   string   `json:"table_name"`
	Mode        string   `json:"mode"` // rows | full_table
	RowIDs      []string `json:"row_ids"`
	AllowDelete bool     `json:"allow_delete"`
}

func (s *Server) handleDataDiffApplyAsync(w http.ResponseWriter, r *http.Request) {
	diffID := r.PathValue("diffId")
	diffRun, ok := s.dataDiffRuns.Get(diffID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据对比快照已过期或不存在，请重新执行对比")
		return
	}

	var req struct {
		Selections        []dataDiffTableSelection `json:"selections"`
		ConfirmTargetName string                   `json:"confirm_target_name"`
		ProdUnlockToken   string                   `json:"prod_unlock_token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Selections) == 0 {
		writeJSONError(w, http.StatusBadRequest, "未选择任何待同步的数据表或记录")
		return
	}

	diffProg := diffRun.Progress()
	srcConn, err := s.store.GetConnection(r.Context(), diffProg.SrcConnID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "源连接不存在")
		return
	}
	dstConn, err := s.store.GetConnection(r.Context(), diffProg.DstConnID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "目标连接不存在")
		return
	}

	// 强制校验生产库防呆（支持 Touch ID / 专用密码一次性解锁票据与 CLI confirm_target_name）
	if err := s.validateWriteAccess(dstConn, req.ConfirmTargetName, req.ProdUnlockToken); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	type resolvedTableTask struct {
		TableName   string
		Mode        string
		PKCols      []string
		AllCols     []string
		AllowDelete bool
		Changes     []model.RowChange
		PlannedRows int64
	}

	diffRun.mu.Lock()
	maskRules := append([]model.MaskRule(nil), diffRun.maskRules...)
	tasks := make([]resolvedTableTask, 0, len(req.Selections))
	tableStates := make([]dataApplyTableState, 0, len(req.Selections))

	for _, sel := range req.Selections {
		tbl, exists := diffRun.tablesByKey[sel.TableName]
		if !exists {
			continue
		}
		mode := strings.TrimSpace(sel.Mode)
		if mode == "" {
			mode = "rows"
		}
		if mode == "full_table" {
			planned := tbl.InsertCount + tbl.UpdateCount
			if sel.AllowDelete {
				planned += tbl.DeleteCount
			}
			tasks = append(tasks, resolvedTableTask{
				TableName:   tbl.TableName,
				Mode:        "full_table",
				PKCols:      append([]string(nil), tbl.PrimaryKey...),
				AllCols:     append([]string(nil), tbl.Columns...),
				AllowDelete: sel.AllowDelete,
				PlannedRows: planned,
			})
			tableStates = append(tableStates, dataApplyTableState{
				TableName:   tbl.TableName,
				Mode:        "full_table",
				PlannedRows: planned,
				Status:      "PENDING",
			})
			continue
		}

		// rows 模式：精准提取用户勾选行对应的无损强类型 RowChange
		wanted := make(map[string]bool, len(sel.RowIDs))
		for _, rid := range sel.RowIDs {
			wanted[rid] = true
		}
		changes := make([]model.RowChange, 0, len(sel.RowIDs))
		for _, row := range tbl.Rows {
			if wanted[row.ID] {
				changes = append(changes, row.RawChange)
			}
		}
		if len(changes) == 0 {
			continue
		}
		tasks = append(tasks, resolvedTableTask{
			TableName:   tbl.TableName,
			Mode:        "rows",
			PKCols:      append([]string(nil), tbl.PrimaryKey...),
			AllCols:     append([]string(nil), tbl.Columns...),
			Changes:     changes,
			PlannedRows: int64(len(changes)),
		})
		tableStates = append(tableStates, dataApplyTableState{
			TableName:   tbl.TableName,
			Mode:        "rows",
			PlannedRows: int64(len(changes)),
			Status:      "PENDING",
		})
	}
	diffRun.mu.Unlock()

	if len(tasks) == 0 {
		writeJSONError(w, http.StatusBadRequest, "所选记录为空或已不在当前对比快照中，请重新勾选或重新对比")
		return
	}

	maskPipe, _ := masker.NewPipeline(maskRules)

	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	runID := uuid.NewString()
	applyRun := &dataApplyRun{
		startedAt: time.Now(),
		cancel:    cancel,
		snapshot: dataApplySnapshot{
			RunID:       runID,
			DiffID:      diffID,
			SrcName:     srcConn.Name,
			DstName:     dstConn.Name,
			DstSchema:   diffProg.DstSchema,
			Status:      "RUNNING",
			TotalTables: len(tasks),
			Tables:      tableStates,
		},
	}
	s.dataApplyRuns.Put(applyRun)

	go func() {
		defer cancel()

		dstSess, dstClose, err := s.openSyncSession(runCtx, dstConn)
		if err != nil {
			applyRun.mu.Lock()
			applyRun.snapshot.Status = "FAILED"
			applyRun.snapshot.ErrorSummary = fmt.Sprintf("连接目标库失败: %v", err)
			for i := range applyRun.snapshot.Tables {
				applyRun.snapshot.Tables[i].Status = "SKIPPED"
			}
			applyRun.snapshot.SkippedTables = len(applyRun.snapshot.Tables)
			applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
			applyRun.broadcastLocked(true)
			applyRun.mu.Unlock()
			return
		}
		defer dstClose()

		var srcSess syncer.SyncSession
		var srcClose func()
		needSrc := false
		for _, t := range tasks {
			if t.Mode == "full_table" {
				needSrc = true
				break
			}
		}
		if needSrc {
			srcSess, srcClose, err = s.openSyncSession(runCtx, srcConn)
			if err != nil {
				applyRun.mu.Lock()
				applyRun.snapshot.Status = "FAILED"
				applyRun.snapshot.ErrorSummary = fmt.Sprintf("连接源库失败: %v", err)
				for i := range applyRun.snapshot.Tables {
					applyRun.snapshot.Tables[i].Status = "SKIPPED"
				}
				applyRun.snapshot.SkippedTables = len(applyRun.snapshot.Tables)
				applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
				applyRun.broadcastLocked(true)
				applyRun.mu.Unlock()
				return
			}
			defer srcClose()
		}

		total := len(tasks)
		for i, task := range tasks {
			if runCtx.Err() != nil {
				applyRun.mu.Lock()
				applyRun.snapshot.Status = "CANCELLED"
				applyRun.snapshot.CurrentTable = ""
				applyRun.snapshot.ErrorSummary = "用户主动中止了后续表同步"
				for j := i; j < total; j++ {
					applyRun.snapshot.Tables[j].Status = "CANCELLED"
					applyRun.snapshot.SkippedTables++
				}
				applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
				applyRun.broadcastLocked(true)
				applyRun.mu.Unlock()
				return
			}

			applyRun.mu.Lock()
			applyRun.snapshot.CurrentTable = task.TableName
			applyRun.snapshot.Tables[i].Status = "RUNNING"
			applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
			applyRun.broadcastLocked(false)
			applyRun.mu.Unlock()

			tblStart := time.Now()
			onBatch := func(bIns, bUpd, bDel int64) {
				applyRun.mu.Lock()
				applyRun.snapshot.Tables[i].InsertedRows += bIns
				applyRun.snapshot.Tables[i].UpdatedRows += bUpd
				applyRun.snapshot.Tables[i].DeletedRows += bDel
				applyRun.snapshot.InsertedRows += bIns
				applyRun.snapshot.UpdatedRows += bUpd
				applyRun.snapshot.DeletedRows += bDel
				applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
				applyRun.broadcastLocked(false)
				applyRun.mu.Unlock()
			}

			var execErr error
			if task.Mode == "full_table" {
				_, _, _, execErr = syncer.ApplyFullTableDiff(
					runCtx,
					srcSess, dstSess,
					driver.TableRef{Schema: diffProg.SrcSchema, Table: task.TableName},
					driver.TableRef{Schema: diffProg.DstSchema, Table: task.TableName},
					task.PKCols, task.AllCols,
					maskPipe,
					task.AllowDelete,
					30000, 500,
					onBatch,
				)
			} else {
				_, _, _, execErr = syncer.ApplySelectedRows(
					runCtx,
					dstSess,
					driver.TableRef{Schema: diffProg.DstSchema, Table: task.TableName},
					task.PKCols, task.AllCols,
					task.Changes,
					200,
					onBatch,
				)
			}

			tblElapsed := time.Since(tblStart).Milliseconds()
			if execErr != nil {
				if errors.Is(execErr, context.Canceled) {
					applyRun.mu.Lock()
					applyRun.snapshot.Tables[i].Status = "CANCELLED"
					applyRun.snapshot.Tables[i].ElapsedMS = tblElapsed
					for j := i + 1; j < total; j++ {
						applyRun.snapshot.Tables[j].Status = "CANCELLED"
						applyRun.snapshot.SkippedTables++
					}
					applyRun.snapshot.Status = "CANCELLED"
					applyRun.snapshot.CurrentTable = ""
					applyRun.snapshot.ErrorSummary = "用户主动中止了数据同步"
					applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
					applyRun.broadcastLocked(true)
					applyRun.mu.Unlock()
					return
				}

				s.recordAudit(context.Background(), runID, "data_diff.apply", model.RiskWarn,
					fmt.Sprintf("精准同步表 [%s.%s.%s] 失败: %v", dstConn.Name, diffProg.DstSchema, task.TableName, execErr), 0, "FAILED")

				applyRun.mu.Lock()
				applyRun.snapshot.Tables[i].Status = "FAILED"
				applyRun.snapshot.Tables[i].ElapsedMS = tblElapsed
				applyRun.snapshot.Tables[i].Error = execErr.Error()
				applyRun.snapshot.FailedTables++
				for j := i + 1; j < total; j++ {
					applyRun.snapshot.Tables[j].Status = "SKIPPED"
					applyRun.snapshot.SkippedTables++
				}
				applyRun.snapshot.Status = "FAILED"
				applyRun.snapshot.CurrentTable = ""
				applyRun.snapshot.ErrorSummary = fmt.Sprintf("表「%s」同步失败，已停止后续表写入：%v", task.TableName, execErr)
				applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
				applyRun.snapshot.ProgressPct = float64(applyRun.snapshot.DoneTables+applyRun.snapshot.FailedTables) * 100.0 / float64(total)
				applyRun.broadcastLocked(true)
				applyRun.mu.Unlock()
				return
			}

			applyRun.mu.Lock()
			tSnap := applyRun.snapshot.Tables[i]
			applyRun.snapshot.Tables[i].Status = "DONE"
			applyRun.snapshot.Tables[i].ElapsedMS = tblElapsed
			applyRun.snapshot.DoneTables++
			applyRun.snapshot.ProgressPct = float64(applyRun.snapshot.DoneTables) * 100.0 / float64(total)
			applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
			applyRun.broadcastLocked(false)
			applyRun.mu.Unlock()

			risk := model.RiskSafe
			if tSnap.DeletedRows > 0 || dstConn.EnvTag == model.EnvProd {
				risk = model.RiskWarn
			}
			s.recordAudit(context.Background(), runID, "data_diff.apply", risk,
				fmt.Sprintf("精准同步表 [%s.%s.%s] (%s): 新增 %d, 修改 %d, 删除 %d",
					dstConn.Name, diffProg.DstSchema, task.TableName, task.Mode, tSnap.InsertedRows, tSnap.UpdatedRows, tSnap.DeletedRows),
				tSnap.InsertedRows+tSnap.UpdatedRows+tSnap.DeletedRows, "SUCCESS")
		}

		applyRun.mu.Lock()
		applyRun.snapshot.Status = "DONE"
		applyRun.snapshot.CurrentTable = ""
		applyRun.snapshot.ProgressPct = 100
		applyRun.snapshot.ElapsedMS = time.Since(applyRun.startedAt).Milliseconds()
		applyRun.broadcastLocked(true)
		applyRun.mu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, applyRun.Snapshot())
}

func (s *Server) handleCancelDataApplyRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.dataApplyRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据同步执行记录不存在")
		return
	}
	run.cancel()
	writeJSON(w, http.StatusOK, map[string]string{"status": "CANCELLING"})
}

func (s *Server) handleDataApplyEventsStream(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	run, ok := s.dataApplyRuns.Get(runID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "数据同步执行记录不存在")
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
