package driver

import (
	"context"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

// ResolvedConnConfig 是已经解开钥匙串凭证与 SSH 本地映射端口后的运行时连接参数，仅存在于内存中
type ResolvedConnConfig struct {
	Dialect      model.Dialect
	Host         string // 若经过 SSH 隧道，此处为本地 127.0.0.1
	Port         int    // 若经过 SSH 隧道，此处为本地随机映射端口
	DatabaseName string
	OracleMode   string // service_name | sid
	RedisDB      int
	Username     string
	Password     string
	TLS          *model.TLSConfig
}

type ServerInfo struct {
	Version  string
	Charset  string
	ReadOnly bool
	Role     string
}

type Connector interface {
	Dialect() model.Dialect
	Open(ctx context.Context, cfg ResolvedConnConfig) (Session, error)
}

type Session interface {
	Dialect() model.Dialect
	Ping(ctx context.Context) (*ServerInfo, error)
	Close() error
}

// ---------------- 关系型数据库能力接口（MySQL / PostgreSQL / Oracle 实现） ----------------

type InspectOpts struct {
	IncludeTables []string
	ExcludeTables []string
}

type DDLOpts struct {
	IgnoreAutoIncrement bool
	IgnoreComments      bool
	IgnoreCollation     bool
}

type SchemaInspector interface {
	ListSchemas(ctx context.Context) ([]string, error)
	InspectSchema(ctx context.Context, schema string, opts InspectOpts) (*model.SchemaIR, error)
	RenderDDL(diff *model.SchemaDiff, opts DDLOpts) ([]model.DDLStatement, error)
}

type TableRef struct {
	Schema string
	Table  string
}

type TableStats struct {
	EstimatedRows int64
	DataBytes     int64
	PrimaryKey    []string
}

type ChunkSplitter interface {
	EstimateTable(ctx context.Context, ref TableRef) (*TableStats, error)
	PlanChunks(ctx context.Context, ref TableRef, targetRows int64) ([]model.ChunkRange, error)
}

type SnapshotMode string

const (
	SnapshotLockFree   SnapshotMode = "lock_free"
	SnapshotConsistent SnapshotMode = "consistent"
)

type SnapshotHandle struct {
	Token string
	SCN   uint64
}

type ChecksumReq struct {
	Table   TableRef
	Chunk   model.ChunkRange
	Columns []string
	PKCols  []string
}

type ChecksumResult struct {
	RowCount int64
	HashXOR  string
	HashSum  string
}

type StreamReq struct {
	Table   TableRef
	Chunk   model.ChunkRange
	Columns []string
	PKCols  []string
}

type RowIterator interface {
	Next() bool
	Values() ([]any, error)
	Err() error
	Close() error
}

type DataReader interface {
	BeginSnapshot(ctx context.Context, mode SnapshotMode) (*SnapshotHandle, error)
	ReleaseSnapshot(ctx context.Context, snap *SnapshotHandle) error
	ChunkChecksum(ctx context.Context, snap *SnapshotHandle, req ChecksumReq) (*ChecksumResult, error)
	StreamChunk(ctx context.Context, snap *SnapshotHandle, req StreamReq) (RowIterator, error)
}

type WriteOpts struct {
	BatchSize   int
	AllowDelete bool
}

type BulkOpts struct {
	BatchSize int
	UseBinary bool
}

type FastWriter interface {
	ApplyChanges(ctx context.Context, ref TableRef, batch []model.RowChange, opts WriteOpts) error
	BulkCopy(ctx context.Context, ref TableRef, iter RowIterator, opts BulkOpts) (int64, error)
	ToggleConstraints(ctx context.Context, ref TableRef, enable bool) error
}

type LoadMetrics struct {
	ActiveThreads  int
	ReplicationLag int64 // 秒
	LockWaits      int
}

type HealthProber interface {
	ProbeLoad(ctx context.Context) (*LoadMetrics, error)
}

// ---------------- Redis 专项能力接口 ----------------

type RedisSyncOpts struct {
	BigKeyThresholdBytes int64
	PreserveTTL          bool
	ReplaceExisting      bool
}

type BatchResult struct {
	SyncedKeys  int64
	SkippedKeys int64
	BigKeys     int64
}

type KVSyncSession interface {
	Session
	ScanKeys(ctx context.Context, db int, pattern string, cursor uint64, count int64) ([]string, uint64, error)
	InspectKeyBatch(ctx context.Context, db int, keys []string) ([]model.KeyMeta, error)
	SyncKeyBatch(ctx context.Context, dst KVSyncSession, db int, keys []model.KeyMeta, opts RedisSyncOpts) (*BatchResult, error)
}
