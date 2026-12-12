import Foundation
import Observation

enum SidebarSection: Hashable {
    case home
    case schemaDiff
    case dataSync
    case redisSync
    case audit
}

@MainActor
@Observable
final class AppState {
    let engineManager = EngineManager()
    let api = APIClient()

    var selectedSection: SidebarSection = .home
    var engineReady: Bool = false
    var engineVersion: String = ""
    var engineDBPath: String = ""
    var healthInfo: HealthInfo?
    var startupError: String?

    var connections: [Connection] = []
    var agents: [AgentNode] = []
    var profiles: [ProfileRecord] = []
    var jobs: [JobRecord] = []
    var auditLogs: [AuditLogEntry] = []
    var searchText: String = ""

    var preselectedSchemaSrcID: String = ""
    var preselectedSyncSrcID: String = ""
    var preselectedRedisSrcID: String = ""
    var preselectedSyncMode: String = "diff_sync"

    var showingNewConnectionSheet: Bool = false
    var editingConnection: Connection?
    var cloningConnection: Connection?
    var showingNavicatImportSheet: Bool = false
    var showingHelpSheet: Bool = false
    var showingVersionSheet: Bool = false
    var showingProdSecuritySettingsSheet: Bool = false
    var pendingProdUnlock: ProdUnlockRequest?

    var prodGuardConfigured: Bool = false
    var prodBiometricEnabled: Bool = false

    var testResults: [String: TestConnectionResult] = [:]
    var testingConnectionIDs: Set<String> = []
    var toastMessage: String?

    var appBundleVersion: String {
        Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "0.5.0"
    }

    func boot() async {
        do {
            let (baseURL, token, version, dbPath) = try await engineManager.start()
            api.configure(baseURL: baseURL, token: token)
            self.engineVersion = version
            self.engineDBPath = dbPath
            self.engineReady = true
            self.startupError = nil
            await refreshAll()
        } catch {
            self.engineReady = false
            self.startupError = error.localizedDescription
        }
    }

    func refreshAll() async {
        guard engineReady else { return }
        do {
            async let h = api.health()
            async let conns = api.listConnections()
            async let agts = api.listAgents()
            async let profs = api.listProfiles()
            async let jbs = api.listJobs()
            async let logs = api.listAuditLogs()
            async let guardStatus = api.getProdGuardStatus()
            self.healthInfo = try await h
            self.connections = try await conns
            self.agents = try await agts
            self.profiles = try await profs
            self.jobs = try await jbs
            self.auditLogs = try await logs
            if let gs = try? await guardStatus {
                self.prodGuardConfigured = gs.configured
                self.prodBiometricEnabled = gs.biometricEnabled
            }
        } catch {
            showToast("刷新数据失败：\(error.localizedDescription)")
        }
    }

    func checkHealthNow() async -> Result<HealthInfo, Error> {
        do {
            let info = try await api.health()
            self.healthInfo = info
            self.engineReady = true
            return .success(info)
        } catch {
            return .failure(error)
        }
    }

    func testSavedConnection(_ conn: Connection) async {
        testingConnectionIDs.insert(conn.id)
        defer { testingConnectionIDs.remove(conn.id) }
        do {
            let res = try await api.testConnection(id: conn.id)
            testResults[conn.id] = res
            if res.ok {
                showToast("「\(conn.name)」连接成功（耗时 \(res.latencyMS) 毫秒）")
            } else {
                showToast("「\(conn.name)」连接失败：\(res.error ?? "未知错误")")
            }
        } catch {
            showToast("连接测试失败：\(error.localizedDescription)")
        }
    }

    func deleteConnection(_ conn: Connection) async {
        do {
            try await api.deleteConnection(id: conn.id)
            testResults.removeValue(forKey: conn.id)
            await refreshAll()
            showToast("已删除连接「\(conn.name)」")
        } catch {
            showToast("删除失败：\(error.localizedDescription)")
        }
    }

    func openNewConnection() {
        editingConnection = nil
        cloningConnection = nil
        showingNewConnectionSheet = true
    }

    func openEditConnection(_ conn: Connection) {
        editingConnection = conn
        cloningConnection = nil
        showingNewConnectionSheet = true
    }

    func openDuplicateConnection(_ conn: Connection) {
        editingConnection = nil
        cloningConnection = conn
        showingNewConnectionSheet = true
    }

    func requestProdUnlock(
        targetConn: Connection,
        actionCode: String,
        actionTitle: String,
        detailSummary: String,
        hasDangerousOps: Bool = false,
        onUnlocked: @escaping (String) -> Void
    ) {
        pendingProdUnlock = ProdUnlockRequest(
            targetConn: targetConn,
            actionCode: actionCode,
            actionTitle: actionTitle,
            detailSummary: detailSummary,
            hasDangerousOps: hasDangerousOps,
            onUnlocked: onUnlocked
        )
    }

    func toggleReadOnlyLock(_ conn: Connection) async {
        // 解除「生产环境」只读锁前，先走统一的指纹 / 专用密码安全解锁防误触
        if conn.envTag == .prod && conn.readOnlyLock {
            requestProdUnlock(
                targetConn: conn,
                actionCode: "unlock_readonly",
                actionTitle: "解除生产只读锁",
                detailSummary: "解除生产连接「\(conn.name)」的写入只读锁，使其可作为结构变更或数据同步目标端（后续执行实际写入时仍会再次安全验证）。",
                hasDangerousOps: false
            ) { [weak self] _ in
                guard let self else { return }
                Task { await self.performToggleReadOnlyLock(conn) }
            }
            return
        }
        await performToggleReadOnlyLock(conn)
    }

    private func performToggleReadOnlyLock(_ conn: Connection) async {
        let nextLocked = !conn.readOnlyLock
        let sshInput: SSHConfigInput? = conn.ssh.map {
            SSHConfigInput(
                enabled: $0.enabled,
                host: $0.host,
                port: $0.port,
                username: $0.username,
                authType: $0.authType,
                privateKeyPath: $0.privateKeyPath
            )
        }
        let payload = ConnectionPayload(
            existingID: conn.id,
            name: conn.name,
            dialect: conn.dialect,
            envTag: conn.envTag,
            readOnlyLock: nextLocked,
            host: conn.host,
            port: conn.port,
            databaseName: conn.databaseName,
            oracleMode: conn.oracleMode,
            redisDB: conn.redisDB,
            username: conn.username,
            password: nil,
            cloneSecretsFromID: nil,
            ssh: sshInput,
            tls: conn.tls
        )
        do {
            _ = try await api.updateConnection(id: conn.id, payload)
            await refreshAll()
            if nextLocked {
                showToast("已为「\(conn.name)」开启写入只读锁")
            } else if conn.envTag == .prod {
                showToast("已解除「\(conn.name)」的只读锁（执行生产写入时仍需指纹或专用密码解锁）")
            } else {
                showToast("已解除「\(conn.name)」的只读锁")
            }
        } catch {
            showToast("切换只读锁失败：\(error.localizedDescription)")
        }
    }

    func uniqueCopyName(baseName: String) -> String {
        let existing = Set(connections.map(\.name))
        let candidate = "\(baseName) 副本"
        if !existing.contains(candidate) {
            return candidate
        }
        var idx = 2
        while existing.contains("\(baseName) 副本 \(idx)") {
            idx += 1
        }
        return "\(baseName) 副本 \(idx)"
    }

    func openSchemaDiff(withSource conn: Connection) {
        preselectedSchemaSrcID = conn.id
        selectedSection = .schemaDiff
    }

    func openDataSync(withSource conn: Connection, mode: String = "diff_sync") {
        preselectedSyncSrcID = conn.id
        preselectedSyncMode = mode
        selectedSection = .dataSync
    }

    func openRedisSync(withSource conn: Connection) {
        preselectedRedisSrcID = conn.id
        selectedSection = .redisSync
    }

    func showToast(_ message: String) {
        toastMessage = message
        Task {
            try? await Task.sleep(for: .seconds(3.5))
            if toastMessage == message {
                toastMessage = nil
            }
        }
    }

    var filteredConnections: [Connection] {
        let q = searchText.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if q.isEmpty { return connections }
        return connections.filter {
            $0.name.lowercased().contains(q)
                || $0.host.lowercased().contains(q)
                || $0.databaseName.lowercased().contains(q)
                || $0.dialect.displayName.lowercased().contains(q)
        }
    }
}
