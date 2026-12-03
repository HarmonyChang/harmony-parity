package model

import "time"

type Dialect string

const (
	DialectMySQL    Dialect = "mysql"
	DialectPostgres Dialect = "postgres"
	DialectOracle   Dialect = "oracle"
	DialectRedis    Dialect = "redis"
)

func (d Dialect) Valid() bool {
	switch d {
	case DialectMySQL, DialectPostgres, DialectOracle, DialectRedis:
		return true
	default:
		return false
	}
}

type EnvTag string

const (
	EnvDev     EnvTag = "dev"
	EnvStaging EnvTag = "staging"
	EnvProd    EnvTag = "prod"
)

func (e EnvTag) Valid() bool {
	switch e {
	case EnvDev, EnvStaging, EnvProd:
		return true
	default:
		return false
	}
}

type RiskLevel string

const (
	RiskSafe      RiskLevel = "SAFE"
	RiskWarn      RiskLevel = "WARN"
	RiskDangerous RiskLevel = "DANGEROUS"
)

type SSHConfig struct {
	Enabled        bool   `json:"enabled"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Username       string `json:"username"`
	AuthType       string `json:"auth_type"` // password | private_key
	PrivateKeyPath string `json:"private_key_path,omitempty"`
}

type SSHConfigInput struct {
	SSHConfig
	Password   string `json:"password,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

type TLSConfig struct {
	Enabled    bool `json:"enabled"`
	SkipVerify bool `json:"skip_verify,omitempty"`
}

// Connection 持久化于 SQLite，严禁包含任何明文密码
type Connection struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Dialect      Dialect    `json:"dialect"`
	EnvTag       EnvTag     `json:"env_tag"`
	ReadOnlyLock bool       `json:"read_only_lock"`
	Host         string     `json:"host"`
	Port         int        `json:"port"`
	DatabaseName string     `json:"database_name"`
	OracleMode   string     `json:"oracle_mode,omitempty"` // service_name | sid
	RedisDB      int        `json:"redis_db,omitempty"`
	Username     string     `json:"username"`
	SecretRef    string     `json:"-"` // 仅后端内部用于查询系统钥匙串
	HasSecret    bool       `json:"has_secret"`
	SSH          *SSHConfig `json:"ssh,omitempty"`
	TLS          *TLSConfig `json:"tls,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ConnectionPayload 仅用于 API 创建/更新入参，敏感字段会立即转存至系统钥匙串
type ConnectionPayload struct {
	Name               string          `json:"name"`
	Dialect            Dialect         `json:"dialect"`
	EnvTag             EnvTag          `json:"env_tag"`
	ReadOnlyLock       bool            `json:"read_only_lock"`
	Host               string          `json:"host"`
	Port               int             `json:"port"`
	DatabaseName       string          `json:"database_name"`
	OracleMode         string          `json:"oracle_mode,omitempty"`
	RedisDB            int             `json:"redis_db,omitempty"`
	Username           string          `json:"username"`
	Password           string          `json:"password,omitempty"`
	CloneSecretsFromID string          `json:"clone_secrets_from_id,omitempty"`
	SSH                *SSHConfigInput `json:"ssh,omitempty"`
	TLS                *TLSConfig      `json:"tls,omitempty"`
}

type TestConnectionResult struct {
	OK            bool   `json:"ok"`
	LatencyMS     int64  `json:"latency_ms"`
	ServerVersion string `json:"server_version,omitempty"`
	Charset       string `json:"charset,omitempty"`
	ReadOnly      bool   `json:"read_only,omitempty"`
	Role          string `json:"role,omitempty"`
	Error         string `json:"error,omitempty"`
}

type AgentNode struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	EndpointURL   string     `json:"endpoint_url"`
	AuthSecretRef string     `json:"-"`
	Status        string     `json:"status"` // online | offline | unknown
	LastSeenAt    *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type AgentPayload struct {
	Name        string `json:"name"`
	EndpointURL string `json:"endpoint_url"`
	Token       string `json:"token,omitempty"`
}

type Profile struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"` // schema_diff | data_sync | clone | redis_sync
	SrcConnID  string    `json:"src_conn_id"`
	DstConnID  string    `json:"dst_conn_id"`
	AgentID    string    `json:"agent_id,omitempty"`
	ConfigYAML string    `json:"config_yaml"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Job struct {
	ID               string     `json:"id"`
	ProfileID        string     `json:"profile_id,omitempty"`
	Mode             string     `json:"mode"`
	Status           string     `json:"status"` // PENDING | RUNNING | PAUSED | DONE | FAILED | CANCELLED
	SnapshotMetaJSON string     `json:"snapshot_meta_json,omitempty"`
	TotalTables      int        `json:"total_tables"`
	TotalChunks      int        `json:"total_chunks"`
	DoneChunks       int        `json:"done_chunks"`
	FailedChunks     int        `json:"failed_chunks"`
	InsertedRows     int64      `json:"inserted_rows"`
	UpdatedRows      int64      `json:"updated_rows"`
	DeletedRows      int64      `json:"deleted_rows"`
	BytesTransferred int64      `json:"bytes_transferred"`
	ErrorSummary     string     `json:"error_summary,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

type JobTable struct {
	ID            string `json:"id"`
	JobID         string `json:"job_id"`
	SchemaName    string `json:"schema_name"`
	TableName     string `json:"table_name"`
	Strategy      string `json:"strategy"`
	EstimatedRows int64  `json:"estimated_rows"`
	Status        string `json:"status"`
	DDLExecuted   bool   `json:"ddl_executed"`
	ElapsedMS     int64  `json:"elapsed_ms"`
}

type JobChunk struct {
	ID             string `json:"id"`
	JobID          string `json:"job_id"`
	TableID        string `json:"table_id"`
	ChunkIndex     int    `json:"chunk_index"`
	LowerBoundJSON string `json:"lower_bound_json"`
	UpperBoundJSON string `json:"upper_bound_json"`
	LastCursorJSON string `json:"last_cursor_json,omitempty"`
	SrcChecksum    string `json:"src_checksum,omitempty"`
	DstChecksum    string `json:"dst_checksum,omitempty"`
	Status         string `json:"status"` // PENDING | CHECKSUMMING | SKIPPED | DIFFING | APPLYING | RETRY_WAIT | DONE | FAILED
	RetryCount     int    `json:"retry_count"`
	RowsAffected   int64  `json:"rows_affected"`
	ErrorMessage   string `json:"error_message,omitempty"`
}

type AuditLog struct {
	ID                 string    `json:"id"`
	JobID              string    `json:"job_id,omitempty"`
	Phase              string    `json:"phase"`
	RiskLevel          RiskLevel `json:"risk_level"`
	StatementOrSummary string    `json:"statement_or_summary"`
	AffectedRows       int64     `json:"affected_rows"`
	Status             string    `json:"status"` // SUCCESS | FAILED | SKIPPED
	ExecutedAt         time.Time `json:"executed_at"`
}

// ---------------- Schema Diff & Data Sync 领域中间模型 ----------------

type SchemaIR struct {
	Dialect Dialect   `json:"dialect"`
	Name    string    `json:"name"`
	Tables  []TableIR `json:"tables"`
}

type TableIR struct {
	Schema      string       `json:"schema"`
	Name        string       `json:"name"`
	Comment     string       `json:"comment,omitempty"`
	Columns     []ColumnIR   `json:"columns"`
	PrimaryKey  []string     `json:"primary_key,omitempty"`
	Indexes     []IndexIR    `json:"indexes,omitempty"`
	ForeignKeys []ForeignKey `json:"foreign_keys,omitempty"`
}

type ColumnIR struct {
	Name          string `json:"name"`
	DataType      string `json:"data_type"`
	ColumnType    string `json:"column_type"`
	Nullable      bool   `json:"nullable"`
	DefaultValue  string `json:"default_value,omitempty"`
	AutoIncrement bool   `json:"auto_increment,omitempty"`
	Generated     bool   `json:"generated,omitempty"`
	Comment       string `json:"comment,omitempty"`
	Collation     string `json:"collation,omitempty"`
	Position      int    `json:"position"`
}

type IndexIR struct {
	Name    string   `json:"name"`
	Unique  bool     `json:"unique"`
	Columns []string `json:"columns"`
	Type    string   `json:"type,omitempty"`
}

type ForeignKey struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"ref_schema"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
	OnDelete   string   `json:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty"`
}

type SchemaDiff struct {
	Dialect    Dialect        `json:"dialect"`
	Statements []DDLStatement `json:"statements"`
	Tables     []TableDiff    `json:"tables"`
}

type DDLStatement struct {
	ID         string    `json:"id"`
	TableName  string    `json:"table_name"`
	ObjectName string    `json:"object_name"`
	Action     string    `json:"action"` // ADD | MODIFY | DROP
	RiskLevel  RiskLevel `json:"risk_level"`
	SQL        string    `json:"sql"`
	Reason     string    `json:"reason"`
	Checked    bool      `json:"checked"`
}

type TableDiff struct {
	TableName    string           `json:"table_name"`
	Status       string           `json:"status"` // ADD | MODIFY | DROP | SAME
	MaxRisk      RiskLevel        `json:"max_risk"`
	SourceDDL    string           `json:"source_ddl,omitempty"`
	TargetDDL    string           `json:"target_ddl,omitempty"`
	PKChanged    bool             `json:"pk_changed"`
	PKStmtID     string           `json:"pk_statement_id,omitempty"`
	SourcePK     []string         `json:"source_pk,omitempty"`
	TargetPK     []string         `json:"target_pk,omitempty"`
	ColumnDiffs  []ColumnDiff     `json:"column_diffs"`
	IndexDiffs   []IndexDiff      `json:"index_diffs"`
	FKDiffs      []ForeignKeyDiff `json:"fk_diffs"`
	StatementIDs []string         `json:"statement_ids"`
}

type ColumnDiff struct {
	ColumnName    string    `json:"column_name"`
	Status        string    `json:"status"` // ADD | MODIFY | DROP | SAME
	ChangedFields []string  `json:"changed_fields,omitempty"`
	RiskLevel     RiskLevel `json:"risk_level,omitempty"`
	StatementID   string    `json:"statement_id,omitempty"`
	Source        *ColumnIR `json:"source,omitempty"`
	Target        *ColumnIR `json:"target,omitempty"`
}

type IndexDiff struct {
	IndexName   string    `json:"index_name"`
	Status      string    `json:"status"` // ADD | MODIFY | DROP | SAME
	RiskLevel   RiskLevel `json:"risk_level,omitempty"`
	StatementID string    `json:"statement_id,omitempty"`
	Source      *IndexIR  `json:"source,omitempty"`
	Target      *IndexIR  `json:"target,omitempty"`
}

type ForeignKeyDiff struct {
	FKName      string      `json:"fk_name"`
	Status      string      `json:"status"` // ADD | MODIFY | DROP | SAME
	RiskLevel   RiskLevel   `json:"risk_level,omitempty"`
	StatementID string      `json:"statement_id,omitempty"`
	Source      *ForeignKey `json:"source,omitempty"`
	Target      *ForeignKey `json:"target,omitempty"`
}

type ChunkRange struct {
	Index      int   `json:"index"`
	LowerBound []any `json:"lower_bound,omitempty"`
	UpperBound []any `json:"upper_bound,omitempty"`
	RowIDStart string `json:"rowid_start,omitempty"`
	RowIDEnd   string `json:"rowid_end,omitempty"`
}

type RowChange struct {
	Op     string         `json:"op"` // INSERT | UPDATE | DELETE
	PK     []any          `json:"pk"`
	Values map[string]any `json:"values,omitempty"`
}

type KeyMeta struct {
	Key        string `json:"key"`
	Type       string `json:"type"`
	PTTLMS     int64  `json:"pttl_ms"`
	MemoryByte int64  `json:"memory_byte"`
}

// MaskRule 定义字段级脱敏策略，表名支持 "*" 通配，大小写不敏感
type MaskRule struct {
	Table    string `json:"table" yaml:"table"`
	Column   string `json:"column" yaml:"column"`
	Strategy string `json:"strategy" yaml:"strategy"` // phone | email | id_card | name | hash | null | fixed
	Salt     string `json:"salt,omitempty" yaml:"salt,omitempty"`
	Value    string `json:"value,omitempty" yaml:"value,omitempty"`
}
