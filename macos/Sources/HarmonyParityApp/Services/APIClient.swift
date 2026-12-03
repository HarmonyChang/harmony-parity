import Foundation

enum APIClientError: LocalizedError {
    case notConfigured
    case serverError(String)
    case invalidResponse

    var errorDescription: String? {
        switch self {
        case .notConfigured: return "本地核心引擎尚未就绪"
        case .serverError(let msg): return msg
        case .invalidResponse: return "引擎响应格式无效"
        }
    }
}

final class APIClient {
    private var baseURL: String = ""
    private var token: String = ""
    private let session: URLSession

    init() {
        let cfg = URLSessionConfiguration.default
        cfg.timeoutIntervalForRequest = 60
        cfg.timeoutIntervalForResource = 3600
        self.session = URLSession(configuration: cfg)
    }

    func configure(baseURL: String, token: String) {
        self.baseURL = baseURL.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        self.token = token
    }

    private func makeRequest(path: String, method: String = "GET", body: Data? = nil) throws -> URLRequest {
        guard !baseURL.isEmpty, let url = URL(string: "\(baseURL)/api/v1\(path)") else {
            throw APIClientError.notConfigured
        }
        var req = URLRequest(url: url)
        req.httpMethod = method
        req.setValue(token, forHTTPHeaderField: "X-HarmonyParity-Token")
        if let body {
            req.httpBody = body
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return req
    }

    private func send<T: Decodable>(_ path: String, method: String = "GET", body: Encodable? = nil) async throws -> T {
        let data: Data?
        if let body {
            data = try JSONEncoder().encode(AnyEncodable(body))
        } else {
            data = nil
        }
        let req = try makeRequest(path: path, method: method, body: data)
        let (respData, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else {
            throw APIClientError.invalidResponse
        }
        if !(200...299).contains(http.statusCode) {
            if let apiErr = try? JSONDecoder().decode(APIErrorResponse.self, from: respData) {
                throw APIClientError.serverError(apiErr.error)
            }
            throw APIClientError.serverError("请求失败 (HTTP \(http.statusCode))")
        }
        return try JSONDecoder().decode(T.self, from: respData)
    }

    private func sendNoContent(_ path: String, method: String = "DELETE", body: Encodable? = nil) async throws {
        let data: Data?
        if let body {
            data = try JSONEncoder().encode(AnyEncodable(body))
        } else {
            data = nil
        }
        let req = try makeRequest(path: path, method: method, body: data)
        let (respData, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else {
            throw APIClientError.invalidResponse
        }
        if !(200...299).contains(http.statusCode) {
            if let apiErr = try? JSONDecoder().decode(APIErrorResponse.self, from: respData) {
                throw APIClientError.serverError(apiErr.error)
            }
            throw APIClientError.serverError("请求失败 (HTTP \(http.statusCode))")
        }
    }

    // MARK: - Health & Connections

    func health() async throws -> HealthInfo {
        try await send("/health")
    }

    func listConnections() async throws -> [Connection] {
        try await send("/connections")
    }

    func createConnection(_ payload: ConnectionPayload) async throws -> Connection {
        try await send("/connections", method: "POST", body: payload)
    }

    func updateConnection(id: String, _ payload: ConnectionPayload) async throws -> Connection {
        try await send("/connections/\(id)", method: "PUT", body: payload)
    }

    func deleteConnection(id: String) async throws {
        try await sendNoContent("/connections/\(id)", method: "DELETE")
    }

    func testConnection(id: String) async throws -> TestConnectionResult {
        try await send("/connections/\(id)/test", method: "POST")
    }

    func testDraftConnection(_ payload: ConnectionPayload) async throws -> TestConnectionResult {
        try await send("/connections/test-draft", method: "POST", body: payload)
    }

    func listSchemas(connectionID: String) async throws -> SchemaListResult {
        try await send("/connections/\(connectionID)/schemas")
    }

    // MARK: - Navicat Import

    func previewNavicatImport(xml: String) async throws -> NavicatPreviewResult {
        struct Req: Encodable { let xml: String }
        return try await send("/connections/import/navicat/preview", method: "POST", body: Req(xml: xml))
    }

    func commitNavicatImport(items: [ConnectionPayload], skipDuplicate: Bool) async throws -> NavicatCommitResult {
        struct Req: Encodable {
            let items: [ConnectionPayload]
            let skip_duplicate: Bool
        }
        return try await send("/connections/import/navicat/commit", method: "POST", body: Req(items: items, skip_duplicate: skipDuplicate))
    }

    // MARK: - Schema Diff

    func analyzeSchemaDiff(
        srcConnID: String,
        dstConnID: String,
        srcSchema: String,
        dstSchema: String,
        ignoreAutoInc: Bool,
        ignoreComments: Bool,
        ignoreCollation: Bool
    ) async throws -> SchemaDiffAnalyzeResult {
        struct Req: Encodable {
            let src_conn_id: String
            let dst_conn_id: String
            let src_schema: String
            let dst_schema: String
            let ignore_auto_increment: Bool
            let ignore_comments: Bool
            let ignore_collation: Bool
        }
        return try await send("/schema-diff/analyze", method: "POST", body: Req(
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            src_schema: srcSchema,
            dst_schema: dstSchema,
            ignore_auto_increment: ignoreAutoInc,
            ignore_comments: ignoreComments,
            ignore_collation: ignoreCollation
        ))
    }

    func applySchemaDiff(diffID: String, statementIDs: [String], confirmTargetName: String) async throws -> SchemaDiffApplyResult {
        struct Req: Encodable {
            let statement_ids: [String]
            let confirm_target_name: String
        }
        return try await send("/schema-diff/\(diffID)/apply", method: "POST", body: Req(
            statement_ids: statementIDs,
            confirm_target_name: confirmTargetName
        ))
    }

    // MARK: - Data Sync Jobs & SSE

    func previewSyncTables(
        srcConnID: String,
        dstConnID: String,
        srcSchema: String,
        dstSchema: String
    ) async throws -> SyncTablePreviewResult {
        struct Req: Encodable {
            let src_conn_id: String
            let dst_conn_id: String
            let src_schema: String
            let dst_schema: String
        }
        return try await send("/jobs/preview-tables", method: "POST", body: Req(
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            src_schema: srcSchema,
            dst_schema: dstSchema
        ))
    }

    func startSyncJob(
        srcConnID: String,
        dstConnID: String,
        srcSchema: String,
        dstSchema: String,
        tables: [String],
        mode: String,
        checksumMode: String,
        allowDelete: Bool,
        workers: Int,
        chunkSize: Int64,
        maxRowsPerSec: Int64,
        maskRules: [MaskRule],
        agentID: String,
        confirmTargetName: String
    ) async throws -> JobRecord {
        struct Req: Encodable {
            let src_conn_id: String
            let dst_conn_id: String
            let src_schema: String
            let dst_schema: String
            let tables: [String]
            let mode: String
            let checksum_mode: String
            let allow_delete: Bool
            let workers: Int
            let chunk_size: Int64
            let max_rows_per_sec: Int64
            let mask_rules: [MaskRule]
            let agent_id: String
            let confirm_target_name: String
        }
        return try await send("/jobs", method: "POST", body: Req(
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            src_schema: srcSchema,
            dst_schema: dstSchema,
            tables: tables,
            mode: mode,
            checksum_mode: checksumMode,
            allow_delete: allowDelete,
            workers: workers,
            chunk_size: chunkSize,
            max_rows_per_sec: maxRowsPerSec,
            mask_rules: maskRules,
            agent_id: agentID,
            confirm_target_name: confirmTargetName
        ))
    }

    func listJobs() async throws -> [JobRecord] {
        try await send("/jobs")
    }

    func pauseJob(id: String) async throws {
        try await sendNoContent("/jobs/\(id)/pause", method: "POST")
    }

    func resumeJob(id: String) async throws -> JobRecord {
        try await send("/jobs/\(id)/resume", method: "POST")
    }

    func retryFailedJob(id: String) async throws -> JobRecord {
        try await send("/jobs/\(id)/retry-failed", method: "POST")
    }

    func cancelJob(id: String) async throws {
        try await sendNoContent("/jobs/\(id)/cancel", method: "POST")
    }

    // MARK: - Redis Sync

    func previewRedisSync(
        srcConnID: String,
        dstConnID: String,
        pattern: String,
        scanCount: Int64,
        bigKeyThresholdMB: Int64
    ) async throws -> RedisPreviewResult {
        struct Req: Encodable {
            let src_conn_id: String
            let dst_conn_id: String
            let pattern: String
            let scan_count: Int64
            let big_key_threshold_mb: Int64
        }
        return try await send("/redis-sync/preview", method: "POST", body: Req(
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            pattern: pattern,
            scan_count: scanCount,
            big_key_threshold_mb: bigKeyThresholdMB
        ))
    }

    func executeRedisSync(
        srcConnID: String,
        dstConnID: String,
        pattern: String,
        scanCount: Int64,
        bigKeyThresholdMB: Int64,
        preserveTTL: Bool,
        skipExpiringUnderMS: Int64,
        replaceExisting: Bool,
        confirmTargetName: String
    ) async throws -> RedisSyncResult {
        struct Req: Encodable {
            let src_conn_id: String
            let dst_conn_id: String
            let pattern: String
            let scan_count: Int64
            let big_key_threshold_mb: Int64
            let preserve_ttl: Bool
            let skip_expiring_under_ms: Int64
            let replace_existing: Bool
            let confirm_target_name: String
        }
        return try await send("/redis-sync/execute", method: "POST", body: Req(
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            pattern: pattern,
            scan_count: scanCount,
            big_key_threshold_mb: bigKeyThresholdMB,
            preserve_ttl: preserveTTL,
            skip_expiring_under_ms: skipExpiringUnderMS,
            replace_existing: replaceExisting,
            confirm_target_name: confirmTargetName
        ))
    }

    func updateThrottle(jobID: String, maxRowsPerSec: Int64) async throws {
        struct Req: Encodable { let max_rows_per_sec: Int64 }
        try await sendNoContent("/jobs/\(jobID)/throttle", method: "PATCH", body: Req(max_rows_per_sec: maxRowsPerSec))
    }

    func streamJobEvents(jobID: String) -> AsyncThrowingStream<JobProgressEvent, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let req = try makeRequest(path: "/jobs/\(jobID)/events", method: "GET")
                    let (bytes, response) = try await session.bytes(for: req)
                    guard let http = response as? HTTPURLResponse, (200...299).contains(http.statusCode) else {
                        continuation.finish(throwing: APIClientError.invalidResponse)
                        return
                    }
                    for try await line in bytes.lines {
                        if line.hasPrefix("data: ") {
                            let jsonStr = String(line.dropFirst(6))
                            if let data = jsonStr.data(using: .utf8),
                               let ev = try? JSONDecoder().decode(JobProgressEvent.self, from: data) {
                                continuation.yield(ev)
                                if ["DONE", "FAILED", "CANCELLED", "PAUSED"].contains(ev.status) {
                                    break
                                }
                            }
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
            }
        }
    }

    // MARK: - Agents, Profiles & Audit

    func listAgents() async throws -> [AgentNode] {
        try await send("/agents")
    }

    func createAgent(_ payload: AgentPayload) async throws -> AgentNode {
        try await send("/agents", method: "POST", body: payload)
    }

    func deleteAgent(id: String) async throws {
        try await sendNoContent("/agents/\(id)", method: "DELETE")
    }

    func pingAgent(id: String) async throws -> AgentPingResult {
        try await send("/agents/\(id)/ping", method: "POST")
    }

    func listProfiles() async throws -> [ProfileRecord] {
        try await send("/profiles")
    }

    func createDataSyncProfile(
        name: String,
        srcConnID: String,
        dstConnID: String,
        agentID: String,
        srcSchema: String,
        dstSchema: String,
        tables: [String],
        mode: String,
        checksumMode: String,
        allowDelete: Bool,
        workers: Int,
        chunkSize: Int64,
        maxRowsPerSec: Int64,
        maskRules: [MaskRule]
    ) async throws -> ProfileRecord {
        struct DataSyncCfg: Encodable {
            let mode: String
            let checksum_mode: String
            let allow_delete: Bool
            let workers: Int
            let chunk_size: Int64
            let max_rows_per_sec: Int64
        }
        struct Req: Encodable {
            let name: String
            let kind: String
            let src_conn_id: String
            let dst_conn_id: String
            let agent_id: String
            let src_schema: String
            let dst_schema: String
            let tables: [String]
            let data_sync: DataSyncCfg
            let mask_rules: [MaskRule]
        }
        return try await send("/profiles", method: "POST", body: Req(
            name: name,
            kind: mode == "fast_clone" ? "clone" : "data_sync",
            src_conn_id: srcConnID,
            dst_conn_id: dstConnID,
            agent_id: agentID,
            src_schema: srcSchema,
            dst_schema: dstSchema,
            tables: tables,
            data_sync: DataSyncCfg(
                mode: mode,
                checksum_mode: checksumMode,
                allow_delete: allowDelete,
                workers: workers,
                chunk_size: chunkSize,
                max_rows_per_sec: maxRowsPerSec
            ),
            mask_rules: maskRules
        ))
    }

    func importProfileYAML(_ yaml: String) async throws -> ProfileRecord {
        struct Req: Encodable { let yaml: String }
        return try await send("/profiles/import", method: "POST", body: Req(yaml: yaml))
    }

    func deleteProfile(id: String) async throws {
        try await sendNoContent("/profiles/\(id)", method: "DELETE")
    }

    func listAuditLogs() async throws -> [AuditLogEntry] {
        try await send("/audit-logs")
    }
}

private struct AnyEncodable: Encodable {
    private let encodeClosure: (Encoder) throws -> Void
    init(_ wrapped: Encodable) {
        self.encodeClosure = wrapped.encode
    }
    func encode(to encoder: Encoder) throws {
        try encodeClosure(encoder)
    }
}
