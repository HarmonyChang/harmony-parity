package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/masker"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

// SyncSession 由 MySQL / PostgreSQL / Oracle 驱动实现，提供分片规划、校验、流式读与高速写能力
type SyncSession interface {
	driver.Session
	InspectSchema(ctx context.Context, schemaName string, opts driver.InspectOpts) (*model.SchemaIR, error)
	EstimateTable(ctx context.Context, ref driver.TableRef) (*driver.TableStats, error)
	PlanChunks(ctx context.Context, ref driver.TableRef, targetRows int64) ([]model.ChunkRange, error)
	ChunkChecksum(ctx context.Context, snap *driver.SnapshotHandle, req driver.ChecksumReq) (*driver.ChecksumResult, error)
	StreamChunk(ctx context.Context, snap *driver.SnapshotHandle, req driver.StreamReq) (driver.RowIterator, error)
	ApplyChanges(ctx context.Context, ref driver.TableRef, pkCols, allCols []string, batch []model.RowChange, opts driver.WriteOpts) error
	BulkCopy(ctx context.Context, ref driver.TableRef, cols []string, iter driver.RowIterator, batchSize int) (int64, error)
}

// PostSyncHook 是可选接口：PostgreSQL / Oracle 可在表同步完毕后自动推进关联 Sequence
type PostSyncHook interface {
	PostSyncTable(ctx context.Context, ref driver.TableRef) error
}

type SessionOpener func(ctx context.Context, conn *model.Connection) (SyncSession, func(), error)

type JobRequest struct {
	SrcConn       *model.Connection
	DstConn       *model.Connection
	SrcSchema     string
	DstSchema     string
	Tables        []string // 留空则同步源 Schema 下所有共有表
	Mode          string   // diff_sync | fast_clone
	ChecksumMode  string   // db_side | engine_stream
	AllowDelete   bool
	Workers       int
	ChunkSize     int64
	MaxRowsPerSec int64
	BatchSize     int
	MaskRules     []model.MaskRule
}

// persistedJobMeta 随 Job 落盘于 jobs.snapshot_meta_json，支撑应用重启或暂停后的精确断点续跑
type persistedJobMeta struct {
	SrcConnID     string           `json:"src_conn_id"`
	DstConnID     string           `json:"dst_conn_id"`
	SrcSchema     string           `json:"src_schema"`
	DstSchema     string           `json:"dst_schema"`
	Tables        []string         `json:"tables,omitempty"`
	Mode          string           `json:"mode"`
	ChecksumMode  string           `json:"checksum_mode"`
	AllowDelete   bool             `json:"allow_delete"`
	Workers       int              `json:"workers"`
	ChunkSize     int64            `json:"chunk_size"`
	MaxRowsPerSec int64            `json:"max_rows_per_sec"`
	BatchSize     int              `json:"batch_size"`
	MaskRules     []model.MaskRule `json:"mask_rules,omitempty"`
}

type JobEvent struct {
	JobID        string  `json:"job_id"`
	Status       string  `json:"status"`
	TotalTables  int     `json:"total_tables"`
	TotalChunks  int     `json:"total_chunks"`
	DoneChunks   int     `json:"done_chunks"`
	FailedChunks int     `json:"failed_chunks"`
	InsertedRows int64   `json:"inserted_rows"`
	UpdatedRows  int64   `json:"updated_rows"`
	DeletedRows  int64   `json:"deleted_rows"`
	RowsPerSec   int64   `json:"rows_per_sec"`
	RateLimit    int64   `json:"rate_limit"`
	Message      string  `json:"message,omitempty"`
	ProgressPct  float64 `json:"progress_pct"`
}

type activeJob struct {
	id           string
	req          JobRequest
	maskPipeline *masker.Pipeline
	limiter      *DynamicLimiter
	cancel       context.CancelFunc
	done         chan struct{}
	pauseFlag    atomic.Bool
	cancelFlag   atomic.Bool

	mu   sync.RWMutex
	subs map[chan JobEvent]struct{}
}

func (a *activeJob) broadcast(ev JobEvent) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for ch := range a.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

type Manager struct {
	store  *store.Store
	opener SessionOpener

	mu     sync.RWMutex
	active map[string]*activeJob
}

func NewManager(st *store.Store, opener SessionOpener) *Manager {
	return &Manager{
		store:  st,
		opener: opener,
		active: make(map[string]*activeJob),
	}
}

func (m *Manager) StartJob(req JobRequest) (*model.Job, error) {
	normalizeRequest(&req)
	pipe, err := masker.NewPipeline(req.MaskRules)
	if err != nil {
		return nil, fmt.Errorf("脱敏规则校验失败: %w", err)
	}

	metaBytes, _ := json.Marshal(persistedJobMeta{
		SrcConnID:     req.SrcConn.ID,
		DstConnID:     req.DstConn.ID,
		SrcSchema:     req.SrcSchema,
		DstSchema:     req.DstSchema,
		Tables:        req.Tables,
		Mode:          req.Mode,
		ChecksumMode:  req.ChecksumMode,
		AllowDelete:   req.AllowDelete,
		Workers:       req.Workers,
		ChunkSize:     req.ChunkSize,
		MaxRowsPerSec: req.MaxRowsPerSec,
		BatchSize:     req.BatchSize,
		MaskRules:     req.MaskRules,
	})

	now := time.Now().UTC()
	job := &model.Job{
		ID:               uuid.NewString(),
		Mode:             req.Mode,
		Status:           "RUNNING",
		SnapshotMetaJSON: string(metaBytes),
		StartedAt:        &now,
		CreatedAt:        now,
	}
	if err := m.store.CreateJob(context.Background(), job); err != nil {
		return nil, fmt.Errorf("创建任务记录失败: %w", err)
	}
	if err := m.store.UpdateJobProgress(context.Background(), job); err != nil {
		return nil, err
	}

	return m.launch(job, req, pipe, false)
}

// ResumeJob 从 SQLite 持久化断点恢复 PAUSED / FAILED 任务（仅执行 PENDING 分片，已 DONE/SKIPPED 零重复）
func (m *Manager) ResumeJob(ctx context.Context, jobID string, retryFailed bool, connLoader func(context.Context, string) (*model.Connection, error)) (*model.Job, error) {
	m.mu.RLock()
	_, running := m.active[jobID]
	m.mu.RUnlock()
	if running {
		return nil, errors.New("任务已在运行中")
	}

	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if job.Status == "DONE" {
		return nil, errors.New("任务已全部完成，无需续跑")
	}

	var meta persistedJobMeta
	if err := json.Unmarshal([]byte(job.SnapshotMetaJSON), &meta); err != nil || meta.SrcConnID == "" || meta.DstConnID == "" {
		return nil, errors.New("该历史任务缺少断点元数据，无法续跑")
	}

	srcConn, err := connLoader(ctx, meta.SrcConnID)
	if err != nil {
		return nil, fmt.Errorf("加载源连接失败: %w", err)
	}
	dstConn, err := connLoader(ctx, meta.DstConnID)
	if err != nil {
		return nil, fmt.Errorf("加载目标连接失败: %w", err)
	}

	if retryFailed {
		if _, err := m.store.ResetFailedChunksToPending(ctx, jobID); err != nil {
			return nil, fmt.Errorf("重置失败分片状态失败: %w", err)
		}
	}

	req := JobRequest{
		SrcConn:       srcConn,
		DstConn:       dstConn,
		SrcSchema:     meta.SrcSchema,
		DstSchema:     meta.DstSchema,
		Tables:        meta.Tables,
		Mode:          meta.Mode,
		ChecksumMode:  meta.ChecksumMode,
		AllowDelete:   meta.AllowDelete,
		Workers:       meta.Workers,
		ChunkSize:     meta.ChunkSize,
		MaxRowsPerSec: meta.MaxRowsPerSec,
		BatchSize:     meta.BatchSize,
		MaskRules:     meta.MaskRules,
	}
	normalizeRequest(&req)
	pipe, err := masker.NewPipeline(req.MaskRules)
	if err != nil {
		return nil, fmt.Errorf("断点脱敏规则校验失败: %w", err)
	}

	job.Status = "RUNNING"
	job.ErrorSummary = ""
	job.FinishedAt = nil
	if err := m.store.UpdateJobProgress(ctx, job); err != nil {
		return nil, err
	}

	return m.launch(job, req, pipe, true)
}

func (m *Manager) launch(job *model.Job, req JobRequest, pipe *masker.Pipeline, isResume bool) (*model.Job, error) {
	ctx, cancel := context.WithCancel(context.Background())
	aj := &activeJob{
		id:           job.ID,
		req:          req,
		maskPipeline: pipe,
		limiter:      NewDynamicLimiter(req.MaxRowsPerSec),
		cancel:       cancel,
		done:         make(chan struct{}),
		subs:         make(map[chan JobEvent]struct{}),
	}

	m.mu.Lock()
	m.active[job.ID] = aj
	m.mu.Unlock()

	go m.runJob(ctx, aj, job, isResume)
	return job, nil
}

// WaitJob 阻塞等待指定任务结束并返回终态记录，期间通过 onEvent 回调实时进度（供无头 CLI 使用）
func (m *Manager) WaitJob(ctx context.Context, jobID string, onEvent func(JobEvent)) (*model.Job, error) {
	m.mu.RLock()
	aj, ok := m.active[jobID]
	m.mu.RUnlock()
	if !ok {
		return m.store.GetJob(ctx, jobID)
	}

	ch, unsub := m.Subscribe(jobID)
	defer unsub()

	for {
		select {
		case <-ctx.Done():
			_ = m.PauseJob(jobID)
			<-aj.done
			return m.store.GetJob(context.Background(), jobID)
		case ev, open := <-ch:
			if open && onEvent != nil {
				onEvent(ev)
			}
		case <-aj.done:
			// 排空缓冲通道中的最后一条终态事件
			for {
				select {
				case ev, open := <-ch:
					if !open {
						return m.store.GetJob(context.Background(), jobID)
					}
					if onEvent != nil {
						onEvent(ev)
					}
				default:
					return m.store.GetJob(context.Background(), jobID)
				}
			}
		}
	}
}

func (m *Manager) PauseJob(jobID string) error {
	m.mu.RLock()
	aj, ok := m.active[jobID]
	m.mu.RUnlock()
	if !ok {
		return errors.New("任务未在运行中")
	}
	aj.pauseFlag.Store(true)
	aj.cancel()
	return nil
}

func (m *Manager) CancelJob(jobID string) error {
	m.mu.RLock()
	aj, ok := m.active[jobID]
	m.mu.RUnlock()
	if !ok {
		return errors.New("任务未在运行中")
	}
	aj.cancelFlag.Store(true)
	aj.cancel()
	return nil
}

func (m *Manager) UpdateThrottle(jobID string, maxRowsPerSec int64) error {
	m.mu.RLock()
	aj, ok := m.active[jobID]
	m.mu.RUnlock()
	if !ok {
		return errors.New("任务未在运行中")
	}
	aj.limiter.SetRate(maxRowsPerSec)
	return nil
}

func (m *Manager) Subscribe(jobID string) (<-chan JobEvent, func()) {
	ch := make(chan JobEvent, 16)
	m.mu.RLock()
	aj, ok := m.active[jobID]
	m.mu.RUnlock()
	if !ok {
		go func() {
			defer close(ch)
			if j, err := m.store.GetJob(context.Background(), jobID); err == nil {
				ch <- jobToEvent(j, 0, 0, "")
			}
		}()
		return ch, func() {}
	}

	aj.mu.Lock()
	aj.subs[ch] = struct{}{}
	aj.mu.Unlock()

	unsub := func() {
		aj.mu.Lock()
		delete(aj.subs, ch)
		aj.mu.Unlock()
	}
	return ch, unsub
}

func (m *Manager) runJob(ctx context.Context, aj *activeJob, job *model.Job, isResume bool) {
	defer func() {
		m.mu.Lock()
		delete(m.active, aj.id)
		m.mu.Unlock()
		close(aj.done)
	}()

	srcSess, srcCleanup, err := m.opener(ctx, aj.req.SrcConn)
	if err != nil {
		m.failJob(aj, job, fmt.Sprintf("连接源库失败: %v", err))
		return
	}
	defer srcCleanup()

	dstSess, dstCleanup, err := m.opener(ctx, aj.req.DstConn)
	if err != nil {
		m.failJob(aj, job, fmt.Sprintf("连接目标库失败: %v", err))
		return
	}
	defer dstCleanup()

	srcIR, err := srcSess.InspectSchema(ctx, aj.req.SrcSchema, driver.InspectOpts{IncludeTables: aj.req.Tables})
	if err != nil {
		m.failJob(aj, job, fmt.Sprintf("读取源库表元数据失败: %v", err))
		return
	}
	dstIR, err := dstSess.InspectSchema(ctx, aj.req.DstSchema, driver.InspectOpts{IncludeTables: aj.req.Tables})
	if err != nil {
		m.failJob(aj, job, fmt.Sprintf("读取目标库表元数据失败: %v", err))
		return
	}

	srcTableSet := make(map[string]model.TableIR, len(srcIR.Tables))
	for _, t := range srcIR.Tables {
		srcTableSet[t.Name] = t
	}
	dstTableSet := make(map[string]model.TableIR, len(dstIR.Tables))
	for _, t := range dstIR.Tables {
		dstTableSet[t.Name] = t
	}

	type tablePlan struct {
		jt       model.JobTable
		ir       model.TableIR
		syncCols []string
		pkIdx    []int
	}

	plansByTableID := make(map[string]tablePlan)
	var chunksToRun []model.JobChunk
	var initialDone, initialFailed int64

	if !isResume {
		for _, t := range srcIR.Tables {
			if _, exists := dstTableSet[t.Name]; !exists {
				continue
			}
			syncCols := writableColumns(t)
			pkIdx := resolvePKIndices(syncCols, t.PrimaryKey)

			est, _ := srcSess.EstimateTable(ctx, driver.TableRef{Schema: aj.req.SrcSchema, Table: t.Name})
			estRows := int64(0)
			if est != nil {
				estRows = est.EstimatedRows
			}
			ranges, err := srcSess.PlanChunks(ctx, driver.TableRef{Schema: aj.req.SrcSchema, Table: t.Name}, aj.req.ChunkSize)
			if err != nil {
				m.failJob(aj, job, fmt.Sprintf("规划表 %s 分片失败: %v", t.Name, err))
				return
			}

			jt := model.JobTable{
				ID:            uuid.NewString(),
				JobID:         job.ID,
				SchemaName:    aj.req.SrcSchema,
				TableName:     t.Name,
				Strategy:      aj.req.Mode,
				EstimatedRows: estRows,
				Status:        "RUNNING",
			}
			if err := m.store.CreateJobTable(ctx, &jt); err != nil {
				m.failJob(aj, job, fmt.Sprintf("写入表计划失败: %v", err))
				return
			}

			tblChunks := make([]model.JobChunk, 0, len(ranges))
			for _, r := range ranges {
				lb, _ := json.Marshal(r.LowerBound)
				ub, _ := json.Marshal(r.UpperBound)
				tblChunks = append(tblChunks, model.JobChunk{
					ID:             uuid.NewString(),
					JobID:          job.ID,
					TableID:        jt.ID,
					ChunkIndex:     r.Index,
					LowerBoundJSON: string(lb),
					UpperBoundJSON: string(ub),
					Status:         "PENDING",
				})
			}
			if err := m.store.CreateJobChunksBatch(ctx, tblChunks); err != nil {
				m.failJob(aj, job, fmt.Sprintf("持久化分片 Checkpoint 失败: %v", err))
				return
			}

			plansByTableID[jt.ID] = tablePlan{jt: jt, ir: t, syncCols: syncCols, pkIdx: pkIdx}
			chunksToRun = append(chunksToRun, tblChunks...)
		}

		job.TotalTables = len(plansByTableID)
		job.TotalChunks = len(chunksToRun)
		_ = m.store.UpdateJobProgress(ctx, job)
		aj.broadcast(jobToEvent(job, 0, aj.limiter.CurrentRate(), fmt.Sprintf("已规划 %d 张表、%d 个分片，启动 %d 路并发执行", job.TotalTables, job.TotalChunks, aj.req.Workers)))
	} else {
		// 断点续跑：加载已落盘的 job_tables 与未完成分片，已完成/跳过分片零重复执行
		savedTables, err := m.store.ListJobTables(ctx, job.ID)
		if err != nil {
			m.failJob(aj, job, fmt.Sprintf("读取断点表计划失败: %v", err))
			return
		}
		for _, jt := range savedTables {
			t, ok := srcTableSet[jt.TableName]
			if !ok {
				continue
			}
			syncCols := writableColumns(t)
			pkIdx := resolvePKIndices(syncCols, t.PrimaryKey)
			plansByTableID[jt.ID] = tablePlan{jt: jt, ir: t, syncCols: syncCols, pkIdx: pkIdx}
		}

		allChunks, err := m.store.ListJobChunks(ctx, job.ID)
		if err != nil {
			m.failJob(aj, job, fmt.Sprintf("读取断点分片失败: %v", err))
			return
		}
		for _, c := range allChunks {
			switch c.Status {
			case "DONE", "SKIPPED":
				initialDone++
			case "FAILED":
				initialFailed++
			default:
				if _, ok := plansByTableID[c.TableID]; ok {
					chunksToRun = append(chunksToRun, c)
				}
			}
		}
		job.TotalChunks = len(allChunks)
		job.DoneChunks = int(initialDone)
		job.FailedChunks = int(initialFailed)
		_ = m.store.UpdateJobProgress(ctx, job)
		aj.broadcast(jobToEvent(job, 0, aj.limiter.CurrentRate(), fmt.Sprintf("从断点续跑：跳过已完成 %d 片，继续执行剩余 %d 片", initialDone, len(chunksToRun))))
	}

	if len(chunksToRun) == 0 {
		now := time.Now().UTC()
		job.Status = "DONE"
		job.FinishedAt = &now
		_ = m.store.UpdateJobProgress(ctx, job)
		aj.broadcast(jobToEvent(job, 0, aj.limiter.CurrentRate(), "无待执行分片，任务已完成"))
		return
	}

	var doneChunks, failedChunks atomic.Int64
	doneChunks.Store(initialDone)
	failedChunks.Store(initialFailed)

	var insRows, updRows, delRows, processedRows atomic.Int64
	insRows.Store(job.InsertedRows)
	updRows.Store(job.UpdatedRows)
	delRows.Store(job.DeletedRows)
	startAt := time.Now()

	workCh := make(chan model.JobChunk, len(chunksToRun))
	for _, c := range chunksToRun {
		workCh <- c
	}
	close(workCh)

	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-ticker.C:
				elapsed := time.Since(startAt).Seconds()
				rps := int64(0)
				if elapsed > 0.1 {
					rps = int64(float64(processedRows.Load()) / elapsed)
				}
				job.DoneChunks = int(doneChunks.Load())
				job.FailedChunks = int(failedChunks.Load())
				job.InsertedRows = insRows.Load()
				job.UpdatedRows = updRows.Load()
				job.DeletedRows = delRows.Load()
				_ = m.store.UpdateJobProgress(context.Background(), job)
				aj.broadcast(jobToEvent(job, rps, aj.limiter.CurrentRate(), ""))
			}
		}
	}()

	var wg sync.WaitGroup
	for w := 0; w < aj.req.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for chunk := range workCh {
				if ctx.Err() != nil {
					return
				}
				plan := plansByTableID[chunk.TableID]
				stats, skipped, err := m.executeChunkWithRetry(ctx, aj, srcSess, dstSess, plan.ir, plan.syncCols, plan.pkIdx, &chunk)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					chunk.Status = "FAILED"
					chunk.ErrorMessage = err.Error()
					_ = m.store.UpdateJobChunk(context.Background(), &chunk)
					failedChunks.Add(1)
					continue
				}
				if skipped {
					chunk.Status = "SKIPPED"
				} else {
					chunk.Status = "DONE"
				}
				chunk.RowsAffected = stats.Inserted + stats.Updated + stats.Deleted
				_ = m.store.UpdateJobChunk(context.Background(), &chunk)

				doneChunks.Add(1)
				insRows.Add(stats.Inserted)
				updRows.Add(stats.Updated)
				delRows.Add(stats.Deleted)
				processedRows.Add(stats.SrcRows + stats.Inserted + stats.Updated + stats.Deleted)
			}
		}()
	}
	wg.Wait()
	close(stopProgress)
	<-progressDone

	// 若任务全部成功，触发目标驱动的后置钩子（例如 PostgreSQL 自动推进 Sequence 避免后续业务插入主键冲突）
	if !aj.pauseFlag.Load() && !aj.cancelFlag.Load() && failedChunks.Load() == 0 {
		if hook, ok := dstSess.(PostSyncHook); ok {
			for _, plan := range plansByTableID {
				_ = hook.PostSyncTable(context.Background(), driver.TableRef{
					Schema: aj.req.DstSchema,
					Table:  plan.ir.Name,
				})
				_ = m.store.UpdateJobTableStatus(context.Background(), plan.jt.ID, "DONE", time.Since(startAt).Milliseconds())
			}
		}
	}

	now := time.Now().UTC()
	job.DoneChunks = int(doneChunks.Load())
	job.FailedChunks = int(failedChunks.Load())
	job.InsertedRows = insRows.Load()
	job.UpdatedRows = updRows.Load()
	job.DeletedRows = delRows.Load()

	switch {
	case aj.pauseFlag.Load():
		job.Status = "PAUSED"
	case aj.cancelFlag.Load():
		job.Status = "CANCELLED"
		job.FinishedAt = &now
	case job.FailedChunks > 0:
		job.Status = "FAILED"
		job.ErrorSummary = fmt.Sprintf("共有 %d 个分片执行失败，可点击「重试失败分片」继续恢复", job.FailedChunks)
		job.FinishedAt = &now
	default:
		job.Status = "DONE"
		job.FinishedAt = &now
	}

	_ = m.store.UpdateJobProgress(context.Background(), job)
	aj.broadcast(jobToEvent(job, 0, aj.limiter.CurrentRate(), fmt.Sprintf("任务已结束（状态：%s）", job.Status)))
}

func (m *Manager) executeChunkWithRetry(
	ctx context.Context,
	aj *activeJob,
	srcSess, dstSess SyncSession,
	tbl model.TableIR,
	syncCols []string,
	pkIdx []int,
	chunk *model.JobChunk,
) (DiffStats, bool, error) {
	var cr model.ChunkRange
	cr.Index = chunk.ChunkIndex
	if chunk.LowerBoundJSON != "" && chunk.LowerBoundJSON != "null" {
		_ = json.Unmarshal([]byte(chunk.LowerBoundJSON), &cr.LowerBound)
	}
	if chunk.UpperBoundJSON != "" && chunk.UpperBoundJSON != "null" {
		_ = json.Unmarshal([]byte(chunk.UpperBoundJSON), &cr.UpperBound)
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return DiffStats{}, false, ctx.Err()
		}
		stats, skipped, err := m.executeChunkOnce(ctx, aj, srcSess, dstSess, tbl, syncCols, pkIdx, cr, chunk)
		if err == nil {
			return stats, skipped, nil
		}
		lastErr = err
		chunk.RetryCount = attempt + 1
		backoff := time.Duration(1<<attempt) * 500 * time.Millisecond
		select {
		case <-ctx.Done():
			return DiffStats{}, false, ctx.Err()
		case <-time.After(backoff):
		}
	}
	return DiffStats{}, false, lastErr
}

func (m *Manager) executeChunkOnce(
	ctx context.Context,
	aj *activeJob,
	srcSess, dstSess SyncSession,
	tbl model.TableIR,
	syncCols []string,
	pkIdx []int,
	cr model.ChunkRange,
	chunk *model.JobChunk,
) (DiffStats, bool, error) {
	srcRef := driver.TableRef{Schema: aj.req.SrcSchema, Table: tbl.Name}
	dstRef := driver.TableRef{Schema: aj.req.DstSchema, Table: tbl.Name}
	tableMasker := aj.maskPipeline.ForTable(tbl.Name, syncCols)

	wrapSrc := func(it driver.RowIterator) driver.RowIterator {
		if tableMasker == nil {
			return it
		}
		return &maskingRowIterator{base: it, tm: tableMasker}
	}

	if aj.req.Mode == "fast_clone" {
		iter, err := srcSess.StreamChunk(ctx, nil, driver.StreamReq{
			Table:   srcRef,
			Chunk:   cr,
			Columns: syncCols,
			PKCols:  tbl.PrimaryKey,
		})
		if err != nil {
			return DiffStats{}, false, err
		}
		defer iter.Close()

		copied, err := dstSess.BulkCopy(ctx, dstRef, syncCols, wrapSrc(iter), aj.req.BatchSize)
		if err != nil {
			return DiffStats{}, false, err
		}
		_ = aj.limiter.WaitN(ctx, int(copied))
		return DiffStats{SrcRows: copied, Inserted: copied}, false, nil
	}

	// 若当前表配置了脱敏规则，跳过源库未脱敏侧的 DB 聚合校验，改为流式脱敏后比对（确保幂等且不漏脱敏）
	if aj.req.ChecksumMode == "db_side" && tableMasker == nil {
		srcCS, err := srcSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{Table: srcRef, Chunk: cr, Columns: syncCols, PKCols: tbl.PrimaryKey})
		if err != nil {
			return DiffStats{}, false, err
		}
		dstCS, err := dstSess.ChunkChecksum(ctx, nil, driver.ChecksumReq{Table: dstRef, Chunk: cr, Columns: syncCols, PKCols: tbl.PrimaryKey})
		if err != nil {
			return DiffStats{}, false, err
		}
		chunk.SrcChecksum = fmt.Sprintf("%d:%s:%s", srcCS.RowCount, srcCS.HashXOR, srcCS.HashSum)
		chunk.DstChecksum = fmt.Sprintf("%d:%s:%s", dstCS.RowCount, dstCS.HashXOR, dstCS.HashSum)
		if chunk.SrcChecksum == chunk.DstChecksum {
			return DiffStats{SrcRows: srcCS.RowCount, DstRows: dstCS.RowCount}, true, nil
		}
	}

	if len(pkIdx) == 0 {
		iter, err := srcSess.StreamChunk(ctx, nil, driver.StreamReq{Table: srcRef, Chunk: cr, Columns: syncCols})
		if err != nil {
			return DiffStats{}, false, err
		}
		defer iter.Close()
		copied, err := dstSess.BulkCopy(ctx, dstRef, syncCols, wrapSrc(iter), aj.req.BatchSize)
		return DiffStats{SrcRows: copied, Inserted: copied}, false, err
	}

	srcIter, err := srcSess.StreamChunk(ctx, nil, driver.StreamReq{Table: srcRef, Chunk: cr, Columns: syncCols, PKCols: tbl.PrimaryKey})
	if err != nil {
		return DiffStats{}, false, err
	}
	defer srcIter.Close()

	dstIter, err := dstSess.StreamChunk(ctx, nil, driver.StreamReq{Table: dstRef, Chunk: cr, Columns: syncCols, PKCols: tbl.PrimaryKey})
	if err != nil {
		return DiffStats{}, false, err
	}
	defer dstIter.Close()

	stats, err := MergeDiffChunk(wrapSrc(srcIter), dstIter, pkIdx, syncCols, aj.req.AllowDelete, aj.req.BatchSize, func(batch []model.RowChange) error {
		if err := aj.limiter.WaitN(ctx, len(batch)); err != nil {
			return err
		}
		return dstSess.ApplyChanges(ctx, dstRef, tbl.PrimaryKey, syncCols, batch, driver.WriteOpts{
			BatchSize:   aj.req.BatchSize,
			AllowDelete: aj.req.AllowDelete,
		})
	})
	return stats, false, err
}

type maskingRowIterator struct {
	base driver.RowIterator
	tm   *masker.TableMasker
}

func (m *maskingRowIterator) Next() bool   { return m.base.Next() }
func (m *maskingRowIterator) Err() error   { return m.base.Err() }
func (m *maskingRowIterator) Close() error { return m.base.Close() }
func (m *maskingRowIterator) Values() ([]any, error) {
	vals, err := m.base.Values()
	if err != nil {
		return nil, err
	}
	return m.tm.MaskRow(vals), nil
}

func (m *Manager) failJob(aj *activeJob, job *model.Job, msg string) {
	now := time.Now().UTC()
	job.Status = "FAILED"
	job.ErrorSummary = msg
	job.FinishedAt = &now
	_ = m.store.UpdateJobProgress(context.Background(), job)
	aj.broadcast(jobToEvent(job, 0, aj.limiter.CurrentRate(), msg))
}

func normalizeRequest(req *JobRequest) {
	if req.Mode == "" {
		req.Mode = "diff_sync"
	}
	if req.ChecksumMode == "" {
		req.ChecksumMode = "db_side"
	}
	if req.Workers <= 0 {
		req.Workers = 4
	}
	if req.Workers > 32 {
		req.Workers = 32
	}
	if req.ChunkSize <= 0 {
		req.ChunkSize = 30000
	}
	if req.BatchSize <= 0 {
		req.BatchSize = 1000
	}
}

func writableColumns(t model.TableIR) []string {
	cols := make([]string, 0, len(t.Columns))
	for _, c := range t.Columns {
		if c.Generated {
			continue
		}
		cols = append(cols, c.Name)
	}
	return cols
}

func resolvePKIndices(cols, pkCols []string) []int {
	if len(pkCols) == 0 {
		return nil
	}
	pos := make(map[string]int, len(cols))
	for i, c := range cols {
		pos[c] = i
	}
	out := make([]int, 0, len(pkCols))
	for _, pk := range pkCols {
		idx, ok := pos[pk]
		if !ok {
			return nil
		}
		out = append(out, idx)
	}
	return out
}

func jobToEvent(j *model.Job, rps, rateLimit int64, msg string) JobEvent {
	pct := 0.0
	if j.TotalChunks > 0 {
		pct = float64(j.DoneChunks+j.FailedChunks) / float64(j.TotalChunks) * 100.0
	} else if j.Status == "DONE" {
		pct = 100.0
	}
	return JobEvent{
		JobID:        j.ID,
		Status:       j.Status,
		TotalTables:  j.TotalTables,
		TotalChunks:  j.TotalChunks,
		DoneChunks:   j.DoneChunks,
		FailedChunks: j.FailedChunks,
		InsertedRows: j.InsertedRows,
		UpdatedRows:  j.UpdatedRows,
		DeletedRows:  j.DeletedRows,
		RowsPerSec:   rps,
		RateLimit:    rateLimit,
		Message:      msg,
		ProgressPct:  pct,
	}
}
