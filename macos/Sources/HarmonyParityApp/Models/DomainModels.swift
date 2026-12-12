import SwiftUI

enum Dialect: String, Codable, CaseIterable, Identifiable, Hashable {
    case mysql
    case postgres
    case oracle
    case redis

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .mysql: return "MySQL"
        case .postgres: return "PostgreSQL"
        case .oracle: return "Oracle"
        case .redis: return "Redis"
        }
    }

    var defaultPort: Int {
        switch self {
        case .mysql: return 3306
        case .postgres: return 5432
        case .oracle: return 1521
        case .redis: return 6379
        }
    }

    var defaultUsername: String {
        switch self {
        case .mysql: return "root"
        case .postgres: return "postgres"
        case .oracle: return "system"
        case .redis: return ""
        }
    }

    var dbFieldLabel: String {
        switch self {
        case .mysql, .postgres: return "默认数据库名"
        case .oracle: return "服务名 / SID"
        case .redis: return "默认库编号"
        }
    }

    var dbPlaceholder: String {
        switch self {
        case .mysql: return "例如 app_prod"
        case .postgres: return "例如 postgres"
        case .oracle: return "例如 ORCLPDB1"
        case .redis: return "0"
        }
    }

    var sfSymbol: String {
        switch self {
        case .mysql: return "cylinder.split.1x2.fill"
        case .postgres: return "externaldrive.fill"
        case .oracle: return "circle.hexagongrid.fill"
        case .redis: return "bolt.horizontal.circle.fill"
        }
    }

    var accentColor: Color {
        switch self {
        case .mysql: return Color(red: 0.09, green: 0.45, blue: 0.82)
        case .postgres: return Color(red: 0.25, green: 0.37, blue: 0.78)
        case .oracle: return Color(red: 0.80, green: 0.20, blue: 0.16)
        case .redis: return Color(red: 0.85, green: 0.18, blue: 0.22)
        }
    }

    var isRelational: Bool {
        self != .redis
    }
}

enum EnvTag: String, Codable, CaseIterable, Identifiable, Hashable {
    case dev
    case staging
    case prod

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .dev: return "开发环境"
        case .staging: return "测试 / 预发环境"
        case .prod: return "生产环境"
        }
    }

    var shortName: String {
        switch self {
        case .dev: return "开发"
        case .staging: return "测试"
        case .prod: return "生产"
        }
    }

    var color: Color {
        switch self {
        case .dev: return .green
        case .staging: return .orange
        case .prod: return .red
        }
    }
}

enum RiskLevel: String, Codable, CaseIterable, Identifiable {
    case safe = "SAFE"
    case warn = "WARN"
    case dangerous = "DANGEROUS"

    var id: String { rawValue }

    var color: Color {
        switch self {
        case .safe: return .green
        case .warn: return .orange
        case .dangerous: return .red
        }
    }

    var label: String {
        switch self {
        case .safe: return "安全"
        case .warn: return "警告"
        case .dangerous: return "高危"
        }
    }
}

struct SSHConfig: Codable, Hashable {
    var enabled: Bool = false
    var host: String = ""
    var port: Int = 22
    var username: String = ""
    var authType: String = "private_key"
    var privateKeyPath: String?

    enum CodingKeys: String, CodingKey {
        case enabled, host, port, username
        case authType = "auth_type"
        case privateKeyPath = "private_key_path"
    }
}

struct SSHConfigInput: Codable {
    var enabled: Bool = false
    var host: String = ""
    var port: Int = 22
    var username: String = ""
    var authType: String = "private_key"
    var privateKeyPath: String?
    var password: String?
    var passphrase: String?

    enum CodingKeys: String, CodingKey {
        case enabled, host, port, username, password, passphrase
        case authType = "auth_type"
        case privateKeyPath = "private_key_path"
    }
}

struct TLSConfig: Codable, Hashable {
    var enabled: Bool = false
    var skipVerify: Bool = false

    enum CodingKeys: String, CodingKey {
        case enabled
        case skipVerify = "skip_verify"
    }
}

struct Connection: Codable, Identifiable, Hashable {
    let id: String
    var name: String
    var dialect: Dialect
    var envTag: EnvTag
    var readOnlyLock: Bool
    var host: String
    var port: Int
    var databaseName: String
    var oracleMode: String?
    var redisDB: Int?
    var username: String
    var hasSecret: Bool
    var ssh: SSHConfig?
    var tls: TLSConfig?
    var createdAt: String?
    var updatedAt: String?

    enum CodingKeys: String, CodingKey {
        case id, name, dialect, host, port, username, ssh, tls
        case envTag = "env_tag"
        case readOnlyLock = "read_only_lock"
        case databaseName = "database_name"
        case oracleMode = "oracle_mode"
        case redisDB = "redis_db"
        case hasSecret = "has_secret"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    var addressSummary: String {
        if dialect == .redis {
            return "\(host):\(port) / db\(redisDB ?? 0)"
        }
        return databaseName.isEmpty ? "\(host):\(port)" : "\(host):\(port) / \(databaseName)"
    }
}

struct ConnectionPayload: Codable {
    var existingID: String?
    var name: String
    var dialect: Dialect
    var envTag: EnvTag
    var readOnlyLock: Bool
    var host: String
    var port: Int
    var databaseName: String
    var oracleMode: String?
    var redisDB: Int?
    var username: String
    var password: String?
    var cloneSecretsFromID: String?
    var ssh: SSHConfigInput?
    var tls: TLSConfig?

    enum CodingKeys: String, CodingKey {
        case name, dialect, host, port, username, password, ssh, tls
        case existingID = "existing_id"
        case envTag = "env_tag"
        case readOnlyLock = "read_only_lock"
        case databaseName = "database_name"
        case oracleMode = "oracle_mode"
        case redisDB = "redis_db"
        case cloneSecretsFromID = "clone_secrets_from_id"
    }
}

struct TestConnectionResult: Codable {
    let ok: Bool
    let latencyMS: Int64
    let serverVersion: String?
    let charset: String?
    let readOnly: Bool?
    let role: String?
    let error: String?

    enum CodingKeys: String, CodingKey {
        case ok, charset, role, error
        case latencyMS = "latency_ms"
        case serverVersion = "server_version"
        case readOnly = "read_only"
    }
}

struct HealthInfo: Codable {
    let status: String
    let version: String
    let mode: String
    let drivers: [Dialect]
}

struct AgentNode: Codable, Identifiable, Hashable {
    let id: String
    let name: String
    let endpointURL: String
    let status: String
    let lastSeenAt: String?

    enum CodingKeys: String, CodingKey {
        case id, name, status
        case endpointURL = "endpoint_url"
        case lastSeenAt = "last_seen_at"
    }
}

struct AgentPayload: Codable {
    var name: String
    var endpointURL: String
    var token: String

    enum CodingKeys: String, CodingKey {
        case name, token
        case endpointURL = "endpoint_url"
    }
}

struct AgentPingResult: Codable {
    let ok: Bool
    let latencyMS: Int64
    let version: String?
    let mode: String?
    let error: String?

    enum CodingKeys: String, CodingKey {
        case ok, version, mode, error
        case latencyMS = "latency_ms"
    }
}

enum MaskStrategy: String, Codable, CaseIterable, Identifiable {
    case phone
    case email
    case idCard = "id_card"
    case name
    case hash
    case null
    case fixed

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .phone: return "手机号（保留前 3 后 4）"
        case .email: return "邮箱（保留首字与域名）"
        case .idCard: return "证件号（保留前 6 后 4）"
        case .name: return "姓名（保留首字）"
        case .hash: return "一致性哈希（跨表关联不丢）"
        case .null: return "置空（NULL）"
        case .fixed: return "固定值替换"
        }
    }
}

struct MaskRule: Codable, Identifiable, Hashable {
    var id: UUID = UUID()
    var table: String
    var column: String
    var strategy: String
    var salt: String?
    var value: String?

    enum CodingKeys: String, CodingKey {
        case table, column, strategy, salt, value
    }
}

struct ProfileRecord: Codable, Identifiable, Hashable {
    let id: String
    let name: String
    let kind: String
    let srcConnID: String
    let dstConnID: String
    let agentID: String?
    let configYAML: String
    let createdAt: String?
    let updatedAt: String?

    enum CodingKeys: String, CodingKey {
        case id, name, kind
        case srcConnID = "src_conn_id"
        case dstConnID = "dst_conn_id"
        case agentID = "agent_id"
        case configYAML = "config_yaml"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

struct NavicatPreviewItem: Codable, Identifiable {
    var id: String { "\(payload.name)-\(payload.host)-\(payload.port)" }
    var payload: ConnectionPayload
    let sourceType: String
    let duplicateName: Bool
    let passwordRequired: Bool

    enum CodingKeys: String, CodingKey {
        case payload
        case sourceType = "source_type"
        case duplicateName = "duplicate_name"
        case passwordRequired = "password_required"
    }
}

struct NavicatSkippedItem: Codable, Identifiable {
    var id: String { "\(name)-\(sourceType)" }
    let name: String
    let sourceType: String
    let reason: String

    enum CodingKeys: String, CodingKey {
        case name, reason
        case sourceType = "source_type"
    }
}

struct NavicatPreviewResult: Codable {
    let items: [NavicatPreviewItem]
    let skipped: [NavicatSkippedItem]
}

struct NavicatCommitResult: Codable {
    let imported: Int
    let skippedDuplicates: Int

    enum CodingKeys: String, CodingKey {
        case imported
        case skippedDuplicates = "skipped_duplicates"
    }
}

struct SchemaListResult: Codable {
    let connectionID: String
    let dialect: Dialect
    let defaultSchema: String
    let schemas: [String]

    enum CodingKeys: String, CodingKey {
        case dialect, schemas
        case connectionID = "connection_id"
        case defaultSchema = "default"
    }
}

struct DDLStatement: Codable, Identifiable {
    let id: String
    let tableName: String?
    let objectName: String
    let action: String
    let riskLevel: RiskLevel
    let sql: String
    let reason: String
    var checked: Bool

    enum CodingKeys: String, CodingKey {
        case id, action, sql, reason, checked
        case tableName = "table_name"
        case objectName = "object_name"
        case riskLevel = "risk_level"
    }
}

struct ColumnIR: Codable, Hashable {
    let name: String
    let dataType: String
    let columnType: String
    let nullable: Bool
    let defaultValue: String?
    let autoIncrement: Bool?
    let generated: Bool?
    let comment: String?
    let collation: String?
    let position: Int

    enum CodingKeys: String, CodingKey {
        case name, nullable, generated, comment, collation, position
        case dataType = "data_type"
        case columnType = "column_type"
        case defaultValue = "default_value"
        case autoIncrement = "auto_increment"
    }

    var displayType: String {
        columnType.isEmpty ? dataType : columnType
    }
}

struct IndexIR: Codable, Hashable {
    let name: String
    let unique: Bool
    let columns: [String]
    let type: String?
}

struct ForeignKeyIR: Codable, Hashable {
    let name: String
    let columns: [String]
    let refSchema: String?
    let refTable: String
    let refColumns: [String]
    let onDelete: String?
    let onUpdate: String?

    enum CodingKeys: String, CodingKey {
        case name, columns
        case refSchema = "ref_schema"
        case refTable = "ref_table"
        case refColumns = "ref_columns"
        case onDelete = "on_delete"
        case onUpdate = "on_update"
    }
}

struct ColumnDiff: Codable, Identifiable, Hashable {
    var id: String { columnName }
    let columnName: String
    let status: String // ADD | MODIFY | DROP | SAME
    let changedFields: [String]?
    let riskLevel: RiskLevel?
    let statementID: String?
    let source: ColumnIR?
    let target: ColumnIR?

    enum CodingKeys: String, CodingKey {
        case status, source, target
        case columnName = "column_name"
        case changedFields = "changed_fields"
        case riskLevel = "risk_level"
        case statementID = "statement_id"
    }

    func hasChange(_ field: String) -> Bool {
        changedFields?.contains(field) == true
    }
}

struct IndexDiff: Codable, Identifiable, Hashable {
    var id: String { indexName }
    let indexName: String
    let status: String // ADD | MODIFY | DROP | SAME
    let riskLevel: RiskLevel?
    let statementID: String?
    let source: IndexIR?
    let target: IndexIR?

    enum CodingKeys: String, CodingKey {
        case status, source, target
        case indexName = "index_name"
        case riskLevel = "risk_level"
        case statementID = "statement_id"
    }
}

struct ForeignKeyDiff: Codable, Identifiable, Hashable {
    var id: String { fkName }
    let fkName: String
    let status: String // ADD | MODIFY | DROP | SAME
    let riskLevel: RiskLevel?
    let statementID: String?
    let source: ForeignKeyIR?
    let target: ForeignKeyIR?

    enum CodingKeys: String, CodingKey {
        case status, source, target
        case fkName = "fk_name"
        case riskLevel = "risk_level"
        case statementID = "statement_id"
    }
}

struct TableDiff: Codable, Identifiable, Hashable {
    var id: String { tableName }
    let tableName: String
    let status: String // ADD | MODIFY | DROP | SAME
    let maxRisk: RiskLevel
    let sourceDDL: String?
    let targetDDL: String?
    let pkChanged: Bool
    let pkStatementID: String?
    let sourcePK: [String]?
    let targetPK: [String]?
    let columnDiffs: [ColumnDiff]
    let indexDiffs: [IndexDiff]
    let fkDiffs: [ForeignKeyDiff]
    let statementIDs: [String]

    enum CodingKeys: String, CodingKey {
        case status
        case tableName = "table_name"
        case maxRisk = "max_risk"
        case sourceDDL = "source_ddl"
        case targetDDL = "target_ddl"
        case pkChanged = "pk_changed"
        case pkStatementID = "pk_statement_id"
        case sourcePK = "source_pk"
        case targetPK = "target_pk"
        case columnDiffs = "column_diffs"
        case indexDiffs = "index_diffs"
        case fkDiffs = "fk_diffs"
        case statementIDs = "statement_ids"
    }
}

struct SchemaDiffAnalyzeResult: Codable {
    let diffID: String
    let dialect: Dialect
    let srcSchema: String
    let dstSchema: String
    let srcTableCount: Int
    let dstTableCount: Int
    let safeCount: Int
    let warnCount: Int
    let dangerousCount: Int
    let statements: [DDLStatement]
    let tables: [TableDiff]?

    enum CodingKeys: String, CodingKey {
        case dialect, statements, tables
        case diffID = "diff_id"
        case srcSchema = "src_schema"
        case dstSchema = "dst_schema"
        case srcTableCount = "src_table_count"
        case dstTableCount = "dst_table_count"
        case safeCount = "safe_count"
        case warnCount = "warn_count"
        case dangerousCount = "dangerous_count"
    }
}

struct SchemaDiffApplyItemResult: Codable, Identifiable {
    let id: String
    let objectName: String
    let riskLevel: RiskLevel
    let status: String
    let error: String?

    enum CodingKeys: String, CodingKey {
        case id, status, error
        case objectName = "object_name"
        case riskLevel = "risk_level"
    }
}

struct SchemaDiffApplyResult: Codable {
    let diffID: String
    let applied: Int
    let failed: Int
    let results: [SchemaDiffApplyItemResult]

    enum CodingKeys: String, CodingKey {
        case applied, failed, results
        case diffID = "diff_id"
    }
}

struct SyncTablePreviewItem: Codable, Identifiable, Hashable {
    var id: String { tableName }
    let tableName: String
    let inTarget: Bool
    let hasPrimaryKey: Bool
    let columnMismatch: Bool
    let columnCount: Int
    let riskLevel: RiskLevel
    let reason: String
    var checked: Bool

    enum CodingKeys: String, CodingKey {
        case reason, checked
        case tableName = "table_name"
        case inTarget = "in_target"
        case hasPrimaryKey = "has_primary_key"
        case columnMismatch = "column_mismatch"
        case columnCount = "column_count"
        case riskLevel = "risk_level"
    }
}

struct SyncTablePreviewResult: Codable {
    let srcSchema: String
    let dstSchema: String
    let totalCount: Int
    let safeCount: Int
    let warnCount: Int
    let dangerousCount: Int
    let tables: [SyncTablePreviewItem]

    enum CodingKeys: String, CodingKey {
        case tables
        case srcSchema = "src_schema"
        case dstSchema = "dst_schema"
        case totalCount = "total_count"
        case safeCount = "safe_count"
        case warnCount = "warn_count"
        case dangerousCount = "dangerous_count"
    }
}

struct JobRecord: Codable, Identifiable {
    let id: String
    let mode: String
    let status: String
    let totalTables: Int
    let totalChunks: Int
    let doneChunks: Int
    let failedChunks: Int
    let insertedRows: Int64
    let updatedRows: Int64
    let deletedRows: Int64
    let errorSummary: String?

    enum CodingKeys: String, CodingKey {
        case id, mode, status
        case totalTables = "total_tables"
        case totalChunks = "total_chunks"
        case doneChunks = "done_chunks"
        case failedChunks = "failed_chunks"
        case insertedRows = "inserted_rows"
        case updatedRows = "updated_rows"
        case deletedRows = "deleted_rows"
        case errorSummary = "error_summary"
    }
}

struct JobProgressEvent: Codable {
    let jobID: String
    let status: String
    let totalTables: Int
    let totalChunks: Int
    let doneChunks: Int
    let failedChunks: Int
    let insertedRows: Int64
    let updatedRows: Int64
    let deletedRows: Int64
    let rowsPerSec: Int64
    let rateLimit: Int64
    let message: String?
    let progressPct: Double

    enum CodingKeys: String, CodingKey {
        case status, message
        case jobID = "job_id"
        case totalTables = "total_tables"
        case totalChunks = "total_chunks"
        case doneChunks = "done_chunks"
        case failedChunks = "failed_chunks"
        case insertedRows = "inserted_rows"
        case updatedRows = "updated_rows"
        case deletedRows = "deleted_rows"
        case rowsPerSec = "rows_per_sec"
        case rateLimit = "rate_limit"
        case progressPct = "progress_pct"
    }
}

struct AuditLogEntry: Codable, Identifiable {
    let id: String
    let jobID: String?
    let phase: String
    let riskLevel: RiskLevel
    let statementOrSummary: String
    let affectedRows: Int64
    let status: String
    let executedAt: String

    enum CodingKeys: String, CodingKey {
        case id, phase, status
        case jobID = "job_id"
        case riskLevel = "risk_level"
        case statementOrSummary = "statement_or_summary"
        case affectedRows = "affected_rows"
        case executedAt = "executed_at"
    }
}

struct RedisKeyDiffSample: Codable, Identifiable {
    var id: String { key }
    let key: String
    let srcType: String
    let dstType: String?
    let pttlMS: Int64
    let memoryBytes: Int64
    let status: String
    let isBigKey: Bool

    enum CodingKeys: String, CodingKey {
        case key, status
        case srcType = "src_type"
        case dstType = "dst_type"
        case pttlMS = "pttl_ms"
        case memoryBytes = "memory_bytes"
        case isBigKey = "is_big_key"
    }
}

struct RedisPreviewResult: Codable {
    let scannedKeys: Int
    let missingInDst: Int
    let existsInDst: Int
    let typeConflicts: Int
    let bigKeyCount: Int
    let truncated: Bool
    let typeCounts: [String: Int]
    let samples: [RedisKeyDiffSample]

    enum CodingKeys: String, CodingKey {
        case truncated, samples
        case scannedKeys = "scanned_keys"
        case missingInDst = "missing_in_dst"
        case existsInDst = "exists_in_dst"
        case typeConflicts = "type_conflicts"
        case bigKeyCount = "big_key_count"
        case typeCounts = "type_counts"
    }
}

struct RedisSyncResult: Codable {
    let scannedKeys: Int64
    let syncedKeys: Int64
    let bigKeysSplit: Int64
    let skippedExisting: Int64
    let skippedExpired: Int64
    let failedKeys: Int64
    let elapsedMS: Int64

    enum CodingKeys: String, CodingKey {
        case scannedKeys = "scanned_keys"
        case syncedKeys = "synced_keys"
        case bigKeysSplit = "big_keys_split"
        case skippedExisting = "skipped_existing"
        case skippedExpired = "skipped_expired"
        case failedKeys = "failed_keys"
        case elapsedMS = "elapsed_ms"
    }
}

struct APIErrorResponse: Codable {
    let error: String
}

struct ProdGuardStatus: Codable {
    let configured: Bool
    let biometricEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case configured
        case biometricEnabled = "biometric_enabled"
    }
}

struct ProdUnlockResult: Codable {
    let unlockToken: String
    let targetConnID: String
    let method: String
    let expiresInSec: Int

    enum CodingKeys: String, CodingKey {
        case method
        case unlockToken = "unlock_token"
        case targetConnID = "target_conn_id"
        case expiresInSec = "expires_in_sec"
    }
}

struct SchemaApplyItemState: Codable, Identifiable {
    let id: String
    let tableName: String?
    let objectName: String
    let action: String
    let riskLevel: RiskLevel
    let sql: String
    let reason: String
    let status: String // PENDING | RUNNING | SUCCESS | FAILED | SKIPPED | CANCELLED
    let elapsedMS: Int64
    let error: String?

    enum CodingKeys: String, CodingKey {
        case id, action, sql, reason, status, error
        case tableName = "table_name"
        case objectName = "object_name"
        case riskLevel = "risk_level"
        case elapsedMS = "elapsed_ms"
    }
}

struct SchemaApplySnapshot: Codable, Identifiable {
    var id: String { runID }
    let runID: String
    let diffID: String
    let targetName: String
    let targetSchema: String
    let status: String // RUNNING | DONE | FAILED | CANCELLED
    let totalCount: Int
    let appliedCount: Int
    let failedCount: Int
    let skippedCount: Int
    let currentIndex: Int
    let elapsedMS: Int64
    let progressPct: Double
    let errorSummary: String?
    let items: [SchemaApplyItemState]

    enum CodingKeys: String, CodingKey {
        case status, items
        case runID = "run_id"
        case diffID = "diff_id"
        case targetName = "target_name"
        case targetSchema = "target_schema"
        case totalCount = "total_count"
        case appliedCount = "applied_count"
        case failedCount = "failed_count"
        case skippedCount = "skipped_count"
        case currentIndex = "current_index"
        case elapsedMS = "elapsed_ms"
        case progressPct = "progress_pct"
        case errorSummary = "error_summary"
    }

    var isFinished: Bool {
        ["DONE", "FAILED", "CANCELLED"].contains(status)
    }
}

struct RedisSyncSnapshot: Codable, Identifiable {
    var id: String { runID }
    let runID: String
    let srcName: String
    let dstName: String
    let pattern: String
    let status: String // RUNNING | DONE | FAILED | CANCELLED
    let scannedKeys: Int64
    let syncedKeys: Int64
    let bigKeysSplit: Int64
    let skippedExisting: Int64
    let skippedExpired: Int64
    let failedKeys: Int64
    let elapsedMS: Int64
    let error: String?

    enum CodingKeys: String, CodingKey {
        case pattern, status, error
        case runID = "run_id"
        case srcName = "src_name"
        case dstName = "dst_name"
        case scannedKeys = "scanned_keys"
        case syncedKeys = "synced_keys"
        case bigKeysSplit = "big_keys_split"
        case skippedExisting = "skipped_existing"
        case skippedExpired = "skipped_expired"
        case failedKeys = "failed_keys"
        case elapsedMS = "elapsed_ms"
    }

    var isFinished: Bool {
        ["DONE", "FAILED", "CANCELLED"].contains(status)
    }
}

struct DataDiffRow: Codable, Identifiable, Hashable {
    let id: String
    let op: String // INSERT | UPDATE | DELETE
    let pkDisplay: String
    let changedColumns: [String]?
    let sourceValues: [String: String]?
    let targetValues: [String: String]?
    var checked: Bool

    enum CodingKeys: String, CodingKey {
        case id, op, checked
        case pkDisplay = "pk_display"
        case changedColumns = "changed_columns"
        case sourceValues = "source_values"
        case targetValues = "target_values"
    }

    func isColumnChanged(_ col: String) -> Bool {
        changedColumns?.contains(col) == true
    }
}

struct DataDiffTable: Codable, Identifiable, Hashable {
    var id: String { tableName }
    let tableName: String
    let status: String // DIFF | SAME | NO_PK | MISSING_IN_DST | COLUMN_MISMATCH | ERROR
    let primaryKey: [String]?
    let columns: [String]?
    let srcRowCount: Int64
    let dstRowCount: Int64
    let insertCount: Int64
    let updateCount: Int64
    let deleteCount: Int64
    let rowsTruncated: Bool
    let reason: String?
    var rows: [DataDiffRow]?

    enum CodingKeys: String, CodingKey {
        case status, columns, reason, rows
        case tableName = "table_name"
        case primaryKey = "primary_key"
        case srcRowCount = "src_row_count"
        case dstRowCount = "dst_row_count"
        case insertCount = "insert_count"
        case updateCount = "update_count"
        case deleteCount = "delete_count"
        case rowsTruncated = "rows_truncated"
    }

    var totalDiffCount: Int64 {
        insertCount + updateCount + deleteCount
    }
}

struct DataDiffProgressSnapshot: Codable, Identifiable {
    var id: String { diffID }
    let diffID: String
    let srcConnID: String
    let dstConnID: String
    let srcName: String
    let dstName: String
    let srcSchema: String
    let dstSchema: String
    let status: String // RUNNING | DONE | FAILED | CANCELLED
    let totalTables: Int
    let scannedTables: Int
    let diffTableCount: Int
    let sameTableCount: Int
    let totalInserts: Int64
    let totalUpdates: Int64
    let totalDeletes: Int64
    let currentTable: String?
    let progressPct: Double
    let elapsedMS: Int64
    let error: String?

    enum CodingKeys: String, CodingKey {
        case status, error
        case diffID = "diff_id"
        case srcConnID = "src_conn_id"
        case dstConnID = "dst_conn_id"
        case srcName = "src_name"
        case dstName = "dst_name"
        case srcSchema = "src_schema"
        case dstSchema = "dst_schema"
        case totalTables = "total_tables"
        case scannedTables = "scanned_tables"
        case diffTableCount = "diff_table_count"
        case sameTableCount = "same_table_count"
        case totalInserts = "total_inserts"
        case totalUpdates = "total_updates"
        case totalDeletes = "total_deletes"
        case currentTable = "current_table"
        case progressPct = "progress_pct"
        case elapsedMS = "elapsed_ms"
    }

    var isFinished: Bool {
        ["DONE", "FAILED", "CANCELLED"].contains(status)
    }
}

struct DataDiffFullResult: Codable {
    let diffID: String
    let srcConnID: String
    let dstConnID: String
    let srcName: String
    let dstName: String
    let srcSchema: String
    let dstSchema: String
    let status: String
    let totalTables: Int
    let scannedTables: Int
    let diffTableCount: Int
    let sameTableCount: Int
    let totalInserts: Int64
    let totalUpdates: Int64
    let totalDeletes: Int64
    let elapsedMS: Int64
    let error: String?
    let tables: [DataDiffTable]?

    enum CodingKeys: String, CodingKey {
        case status, error, tables
        case diffID = "diff_id"
        case srcConnID = "src_conn_id"
        case dstConnID = "dst_conn_id"
        case srcName = "src_name"
        case dstName = "dst_name"
        case srcSchema = "src_schema"
        case dstSchema = "dst_schema"
        case totalTables = "total_tables"
        case scannedTables = "scanned_tables"
        case diffTableCount = "diff_table_count"
        case sameTableCount = "same_table_count"
        case totalInserts = "total_inserts"
        case totalUpdates = "total_updates"
        case totalDeletes = "total_deletes"
        case elapsedMS = "elapsed_ms"
    }
}

struct DataDiffTableSelectionPayload: Encodable {
    let tableName: String
    let mode: String // rows | full_table
    let rowIDs: [String]
    let allowDelete: Bool

    enum CodingKeys: String, CodingKey {
        case mode
        case tableName = "table_name"
        case rowIDs = "row_ids"
        case allowDelete = "allow_delete"
    }
}

struct DataApplyTableState: Codable, Identifiable {
    var id: String { tableName }
    let tableName: String
    let mode: String
    let plannedRows: Int64
    let insertedRows: Int64
    let updatedRows: Int64
    let deletedRows: Int64
    let status: String // PENDING | RUNNING | DONE | FAILED | SKIPPED | CANCELLED
    let elapsedMS: Int64
    let error: String?

    enum CodingKeys: String, CodingKey {
        case mode, status, error
        case tableName = "table_name"
        case plannedRows = "planned_rows"
        case insertedRows = "inserted_rows"
        case updatedRows = "updated_rows"
        case deletedRows = "deleted_rows"
        case elapsedMS = "elapsed_ms"
    }
}

struct DataApplySnapshot: Codable, Identifiable {
    var id: String { runID }
    let runID: String
    let diffID: String
    let srcName: String
    let dstName: String
    let dstSchema: String
    let status: String // RUNNING | DONE | FAILED | CANCELLED
    let totalTables: Int
    let doneTables: Int
    let failedTables: Int
    let skippedTables: Int
    let insertedRows: Int64
    let updatedRows: Int64
    let deletedRows: Int64
    let currentTable: String?
    let progressPct: Double
    let elapsedMS: Int64
    let errorSummary: String?
    let tables: [DataApplyTableState]

    enum CodingKeys: String, CodingKey {
        case status, tables
        case runID = "run_id"
        case diffID = "diff_id"
        case srcName = "src_name"
        case dstName = "dst_name"
        case dstSchema = "dst_schema"
        case totalTables = "total_tables"
        case doneTables = "done_tables"
        case failedTables = "failed_tables"
        case skippedTables = "skipped_tables"
        case insertedRows = "inserted_rows"
        case updatedRows = "updated_rows"
        case deletedRows = "deleted_rows"
        case currentTable = "current_table"
        case progressPct = "progress_pct"
        case elapsedMS = "elapsed_ms"
        case errorSummary = "error_summary"
    }

    var isFinished: Bool {
        ["DONE", "FAILED", "CANCELLED"].contains(status)
    }
}

enum LocalizationHelper {
    static func ddlAction(_ raw: String) -> String {
        switch raw.uppercased() {
        case "ADD": return "新增"
        case "MODIFY": return "修改"
        case "DROP": return "删除"
        default: return raw
        }
    }

    static func jobStatus(_ raw: String) -> String {
        switch raw.uppercased() {
        case "PENDING": return "等待中"
        case "RUNNING": return "运行中"
        case "PAUSED": return "已暂停"
        case "DONE": return "已完成"
        case "FAILED": return "执行失败"
        case "CANCELLED": return "已取消"
        case "SUCCESS": return "成功"
        case "SKIPPED": return "已跳过"
        default: return raw
        }
    }

    static func redisKeyStatus(_ raw: String) -> String {
        switch raw {
        case "MISSING_IN_DST": return "目标缺失"
        case "TYPE_CONFLICT": return "类型冲突"
        case "EXISTS_IN_DST": return "目标已存在"
        default: return raw
        }
    }

    static func auditPhase(_ raw: String) -> String {
        switch raw {
        case "connection.create": return "新建连接"
        case "connection.update": return "更新连接"
        case "connection.delete": return "删除连接"
        case "connection.import_navicat": return "导入 Navicat 连接"
        case "security.prod_guard_config": return "配置生产安全锁"
        case "security.prod_unlock": return "生产环境安全解锁"
        case "schema_diff.apply": return "执行结构变更"
        case "cli.schema_diff.apply": return "CLI 执行结构变更"
        case "data_diff.apply": return "精准数据同步"
        case "data_sync.start": return "启动数据同步"
        case "data_sync.remote_dispatch": return "远程 Agent 下发同步"
        case "data_sync.resume": return "断点续跑同步"
        case "data_sync.retry_failed": return "重试失败分片"
        case "redis_sync.execute": return "执行 Redis 迁移"
        case "cli.redis_sync.execute": return "CLI 执行 Redis 迁移"
        case "profile.create": return "保存 YAML 模板"
        case "profile.import": return "导入 YAML 模板"
        case "profile.delete": return "删除 YAML 模板"
        case "agent.create": return "注册 Remote Agent"
        case "agent.delete": return "移除 Remote Agent"
        default: return raw
        }
    }

    static func profileKind(_ raw: String) -> String {
        switch raw {
        case "schema_diff": return "结构对比"
        case "data_sync": return "数据同步"
        case "clone": return "高速克隆"
        case "redis_sync": return "Redis 迁移"
        default: return raw
        }
    }

    static func agentStatus(_ raw: String) -> String {
        switch raw {
        case "online": return "在线"
        case "offline": return "离线"
        default: return "未探测"
        }
    }
}
