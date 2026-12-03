import AppKit
import SwiftUI
import UniformTypeIdentifiers

struct AuditAndTemplatesView: View {
    @Bindable var state: AppState

    enum Tab: String, CaseIterable, Identifiable {
        case profiles = "YAML 任务模板"
        case agents = "Remote Agent 节点"
        case audit = "不可变审计日志"

        var id: String { rawValue }
    }

    @State private var selectedTab: Tab = .profiles
    @State private var selectedProfileID: String?
    @State private var showingYAMLImporter: Bool = false

    @State private var agentName: String = ""
    @State private var agentURL: String = "http://10.0.0.10:18421"
    @State private var agentToken: String = ""
    @State private var pingingAgentIDs: Set<String> = []
    @State private var pingResults: [String: AgentPingResult] = [:]

    private let sampleYAML = """
# HarmonyParity Job Profile (零明文凭证：仅引用连接名称)
version: 1
name: order-prod-to-staging-daily
kind: data_sync
source:
  connection: orders-mysql-prod
  schema: app_prod
target:
  connection: orders-mysql-staging
  schema: app_staging
data_sync:
  mode: diff_sync
  checksum_mode: db_side
  allow_delete: false
  workers: 8
  chunk_size: 30000
  max_rows_per_sec: 50000
mask_rules:
  - table: users
    column: mobile
    strategy: phone
  - table: "*"
    column: email
    strategy: email
"""

    private var selectedProfile: ProfileRecord? {
        if let id = selectedProfileID, let found = state.profiles.first(where: { $0.id == id }) {
            return found
        }
        return state.profiles.first
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Picker("面板", selection: $selectedTab) {
                    ForEach(Tab.allCases) { t in
                        Text(t.rawValue).tag(t)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .frame(maxWidth: 440)

                Spacer()

                if selectedTab == .profiles {
                    Button {
                        showingYAMLImporter = true
                    } label: {
                        Label("导入 .yaml", systemImage: "square.and.arrow.down")
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }

                Button {
                    Task { await state.refreshAll() }
                } label: {
                    Label("刷新", systemImage: "arrow.clockwise")
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
            }
            .padding(.horizontal, 16)
            .padding(.vertical, 10)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            switch selectedTab {
            case .profiles:
                profilesPanel
            case .agents:
                agentsPanel
            case .audit:
                auditPanel
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .fileImporter(
            isPresented: $showingYAMLImporter,
            allowedContentTypes: [UTType.yaml, UTType.plainText],
            allowsMultipleSelection: false
        ) { result in
            Task { await handleImportYAMLFile(result) }
        }
    }

    // MARK: - YAML 任务模板面板

    private var profilesPanel: some View {
        HSplitView {
            VStack(spacing: 0) {
                HStack {
                    Text("已保存模板 (\(state.profiles.count))")
                        .font(.headline)
                    Spacer()
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 10)

                Divider()

                if state.profiles.isEmpty {
                    ContentUnavailableView {
                        Label("暂无已保存 YAML 模板", systemImage: "doc.plaintext")
                    } description: {
                        Text("可在「数据同步与克隆」页点击「存为 YAML 模板」，或点击右上角「导入 .yaml」直接导入命令行任务模板。")
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    List(state.profiles, selection: $selectedProfileID) { prof in
                        HStack {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(prof.name)
                                    .font(.callout.weight(.semibold))
                                HStack(spacing: 6) {
                                    Text(LocalizationHelper.profileKind(prof.kind))
                                        .font(.caption2.weight(.semibold))
                                        .foregroundStyle(.blue)
                                        .padding(.horizontal, 6)
                                        .padding(.vertical, 1)
                                        .background(Color.blue.opacity(0.12), in: Capsule())
                                    if let updated = prof.updatedAt {
                                        Text(String(updated.prefix(19)).replacingOccurrences(of: "T", with: " "))
                                            .font(.caption2)
                                            .foregroundStyle(.secondary)
                                    }
                                }
                            }
                            Spacer()
                            Button(role: .destructive) {
                                Task { await deleteProfile(prof) }
                            } label: {
                                Image(systemName: "trash")
                            }
                            .buttonStyle(.borderless)
                            .help("删除模板")
                        }
                        .padding(.vertical, 4)
                        .tag(prof.id)
                    }
                    .listStyle(.inset)
                }
            }
            .frame(minWidth: 280, idealWidth: 320)

            VStack(spacing: 0) {
                HStack(spacing: 8) {
                    Label(selectedProfile?.name ?? "示例 YAML 任务模板（供 CLI 定时任务）", systemImage: "terminal")
                        .font(.headline)
                        .lineLimit(1)
                    Spacer()
                    if let prof = selectedProfile {
                        Button {
                            let cmd = "harmony-parity \(prof.kind == "schema_diff" ? "diff" : (prof.kind == "clone" ? "clone" : "sync")) -f \(prof.name).yaml"
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(cmd, forType: .string)
                            state.showToast("已复制无头 CLI 执行命令")
                        } label: {
                            Label("复制 CLI 命令", systemImage: "terminal")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)

                        Button {
                            exportProfileToDisk(prof)
                        } label: {
                            Label("导出 .yaml", systemImage: "square.and.arrow.up")
                        }
                        .buttonStyle(.borderedProminent)
                        .controlSize(.small)
                    }

                    Button {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(selectedProfile?.configYAML ?? sampleYAML, forType: .string)
                        state.showToast("已复制 YAML 内容")
                    } label: {
                        Label("复制", systemImage: "doc.on.doc")
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 10)

                Divider()

                ScrollView {
                    Text(selectedProfile?.configYAML ?? sampleYAML)
                        .font(.system(size: 12.5, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(16)
                }
                .background(Color(nsColor: .textBackgroundColor))
            }
            .frame(minWidth: 420, maxWidth: .infinity)
        }
    }

    // MARK: - Remote Agent 跳板机节点面板

    private var agentsPanel: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 10) {
                    HStack {
                        Label("在 Linux 内网跳板机启动 Remote Agent", systemImage: "server.rack")
                            .font(.headline)
                        Spacer()
                        Button {
                            let cmd = "./harmony-parity-linux-amd64 agent --listen 0.0.0.0:18421 --token <至少16位随机密钥>"
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(cmd, forType: .string)
                            state.showToast("已复制跳板机 Agent 启动命令")
                        } label: {
                            Label("复制启动命令", systemImage: "doc.on.doc")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                    Text("将零 CGO 编译的单文件 harmony-parity 二进制放至离数据库最近的跳板机后，在下方注册即可让亿级数据走内网万兆直传，不占用本机 VPN 带宽。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Text("./harmony-parity-linux-amd64 agent --listen 0.0.0.0:18421 --token <至少16位随机密钥>")
                        .font(.system(.caption, design: .monospaced))
                        .textSelection(.enabled)
                        .padding(10)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                VStack(alignment: .leading, spacing: 12) {
                    Text("注册新的 Remote Agent 节点")
                        .font(.headline)

                    HStack(spacing: 10) {
                        TextField("节点名称（如 idc-bastion-01）", text: $agentName)
                            .textFieldStyle(.roundedBorder)
                            .frame(width: 200)
                        TextField("服务地址（如 http://10.0.0.10:18421）", text: $agentURL)
                            .textFieldStyle(.roundedBorder)
                        SecureField("访问令牌（存入系统钥匙串）", text: $agentToken)
                            .textFieldStyle(.roundedBorder)
                            .frame(width: 210)
                        Button("注册节点") {
                            Task { await registerAgent() }
                        }
                        .buttonStyle(.borderedProminent)
                        .disabled(agentName.trimmingCharacters(in: .whitespaces).isEmpty || agentURL.trimmingCharacters(in: .whitespaces).isEmpty)
                    }
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                VStack(alignment: .leading, spacing: 10) {
                    Text("已注册节点 (\(state.agents.count))")
                        .font(.headline)

                    if state.agents.isEmpty {
                        Text("尚未注册远程跳板机节点；日常中小规模同步直接使用本机内置引擎即可。")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .padding(.vertical, 8)
                    } else {
                        VStack(spacing: 0) {
                            ForEach(Array(state.agents.enumerated()), id: \.element.id) { idx, node in
                                if idx > 0 { Divider() }
                                HStack(spacing: 12) {
                                    Circle()
                                        .fill(node.status == "online" ? Color.green : (node.status == "offline" ? Color.red : Color.orange))
                                        .frame(width: 8, height: 8)
                                    VStack(alignment: .leading, spacing: 2) {
                                        HStack(spacing: 8) {
                                            Text(node.name)
                                                .font(.callout.weight(.semibold))
                                            Text(LocalizationHelper.agentStatus(node.status))
                                                .font(.caption2.weight(.semibold))
                                                .foregroundStyle(node.status == "online" ? .green : .secondary)
                                        }
                                        Text(node.endpointURL)
                                            .font(.system(.caption, design: .monospaced))
                                            .foregroundStyle(.secondary)
                                        if let pr = pingResults[node.id] {
                                            Text(pr.ok ? "探测正常 · 延迟 \(pr.latencyMS) ms · 版本 \(pr.version ?? "-")" : "探测失败：\(pr.error ?? "不可达")")
                                                .font(.caption2)
                                                .foregroundStyle(pr.ok ? .green : .red)
                                        }
                                    }
                                    Spacer()
                                    Button {
                                        Task { await pingAgent(node) }
                                    } label: {
                                        if pingingAgentIDs.contains(node.id) {
                                            ProgressView().controlSize(.small)
                                        } else {
                                            Label("探测连通", systemImage: "antenna.radiowaves.left.and.right")
                                        }
                                    }
                                    .buttonStyle(.bordered)
                                    .controlSize(.small)
                                    .disabled(pingingAgentIDs.contains(node.id))

                                    Button(role: .destructive) {
                                        Task { await deleteAgent(node) }
                                    } label: {
                                        Image(systemName: "trash")
                                    }
                                    .buttonStyle(.borderless)
                                }
                                .padding(.horizontal, 12)
                                .padding(.vertical, 10)
                            }
                        }
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                    }
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
            }
            .padding(24)
        }
    }

    // MARK: - 不可变审计日志面板

    private var auditPanel: some View {
        VStack(spacing: 0) {
            if state.auditLogs.isEmpty {
                ContentUnavailableView {
                    Label("暂无审计记录", systemImage: "clock.arrow.circlepath")
                } description: {
                    Text("连接变更、结构对比 DDL 执行、数据同步、YAML 模板与 Remote Agent 调度都会自动留痕于本地 SQLite。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                List(state.auditLogs) { log in
                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Text(LocalizationHelper.auditPhase(log.phase))
                                .font(.caption.weight(.semibold))
                            Text(log.riskLevel.label)
                                .font(.caption2.weight(.semibold))
                                .foregroundStyle(log.riskLevel.color)
                                .padding(.horizontal, 6)
                                .padding(.vertical, 1)
                                .background(log.riskLevel.color.opacity(0.14), in: Capsule())
                            Spacer()
                            Text(log.executedAt)
                                .font(.system(.caption2, design: .monospaced))
                                .foregroundStyle(.secondary)
                        }
                        Text(log.statementOrSummary)
                            .font(.system(.caption, design: .monospaced))
                            .textSelection(.enabled)
                            .lineLimit(3)
                    }
                    .padding(.vertical, 4)
                }
                .listStyle(.inset)
            }
        }
    }

    // MARK: - Actions

    private func handleImportYAMLFile(_ result: Result<[URL], Error>) async {
        switch result {
        case .failure(let err):
            state.showToast("选择文件失败：\(err.localizedDescription)")
        case .success(let urls):
            guard let url = urls.first else { return }
            let access = url.startAccessingSecurityScopedResource()
            defer { if access { url.stopAccessingSecurityScopedResource() } }
            do {
                let text = try String(contentsOf: url, encoding: .utf8)
                let prof = try await state.api.importProfileYAML(text)
                selectedProfileID = prof.id
                await state.refreshAll()
                state.showToast("已导入模板「\(prof.name)」")
            } catch {
                state.showToast("导入 YAML 失败：\(error.localizedDescription)")
            }
        }
    }

    private func exportProfileToDisk(_ prof: ProfileRecord) {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "\(prof.name).yaml"
        panel.allowedContentTypes = [.yaml, .plainText]
        panel.canCreateDirectories = true
        if panel.runModal() == .OK, let url = panel.url {
            do {
                try prof.configYAML.write(to: url, atomically: true, encoding: .utf8)
                state.showToast("已导出至 \(url.lastPathComponent)")
            } catch {
                state.showToast("导出失败：\(error.localizedDescription)")
            }
        }
    }

    private func deleteProfile(_ prof: ProfileRecord) async {
        do {
            try await state.api.deleteProfile(id: prof.id)
            if selectedProfileID == prof.id { selectedProfileID = nil }
            await state.refreshAll()
            state.showToast("已删除模板「\(prof.name)」")
        } catch {
            state.showToast("删除模板失败：\(error.localizedDescription)")
        }
    }

    private func registerAgent() async {
        let name = agentName.trimmingCharacters(in: .whitespaces)
        let url = agentURL.trimmingCharacters(in: .whitespaces)
        guard !name.isEmpty, !url.isEmpty else { return }
        do {
            let node = try await state.api.createAgent(AgentPayload(name: name, endpointURL: url, token: agentToken))
            agentName = ""
            agentToken = ""
            await state.refreshAll()
            state.showToast("已注册 Remote Agent「\(node.name)」")
        } catch {
            state.showToast("注册失败：\(error.localizedDescription)")
        }
    }

    private func pingAgent(_ node: AgentNode) async {
        pingingAgentIDs.insert(node.id)
        defer { pingingAgentIDs.remove(node.id) }
        do {
            let res = try await state.api.pingAgent(id: node.id)
            pingResults[node.id] = res
            await state.refreshAll()
        } catch {
            state.showToast("探测失败：\(error.localizedDescription)")
        }
    }

    private func deleteAgent(_ node: AgentNode) async {
        do {
            try await state.api.deleteAgent(id: node.id)
            pingResults.removeValue(forKey: node.id)
            await state.refreshAll()
            state.showToast("已移除 Remote Agent「\(node.name)」")
        } catch {
            state.showToast("移除失败：\(error.localizedDescription)")
        }
    }
}
