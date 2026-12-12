import SwiftUI

struct RedisSyncView: View {
    @Bindable var state: AppState

    @State private var sourceConnID: String = ""
    @State private var targetConnID: String = ""
    @State private var dummySchema: String = ""

    @State private var pattern: String = "*"
    @State private var scanCount: Int = 500
    @State private var bigKeyThresholdMB: Int = 10
    @State private var preserveTTL: Bool = true
    @State private var skipExpiringSoon: Bool = false
    @State private var replaceExisting: Bool = true

    @State private var scanning: Bool = false
    @State private var syncing: Bool = false
    @State private var previewExecuted: Bool = false
    @State private var showSyncConfirm: Bool = false
    @State private var showSyncProgressSheet: Bool = false
    @State private var cancellingSync: Bool = false
    @State private var errorMsg: String?
    @State private var preview: RedisPreviewResult?
    @State private var activeSyncSnapshot: RedisSyncSnapshot?
    @State private var syncStreamTask: Task<Void, Never>?

    private var srcConn: Connection? { state.connections.first { $0.id == sourceConnID } }
    private var dstConn: Connection? { state.connections.first { $0.id == targetConnID } }

    private var prodBlocked: Bool {
        guard let d = dstConn else { return true }
        return d.readOnlyLock
    }

    private var canPreview: Bool {
        guard let s = srcConn, let d = dstConn else { return false }
        return s.dialect == .redis && d.dialect == .redis && s.id != d.id && !scanning && !syncing
    }

    private var canExecute: Bool {
        canPreview && !prodBlocked && !previewExecuted
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                HStack {
                    VStack(alignment: .leading, spacing: 2) {
                        Text("Redis 键空间对比与安全迁移")
                            .font(.title2.bold())
                        Text("全链路禁用高危 KEYS * 命令，基于渐进扫描与批量序列化迁移，并自动拆分超阈值大键。")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()

                    HStack(spacing: 8) {
                        Button {
                            Task { await runPreview() }
                        } label: {
                            if scanning {
                                HStack(spacing: 6) {
                                    ProgressView().controlSize(.small)
                                    Text("扫描中...")
                                }
                            } else {
                                Label("扫描对比预览", systemImage: "magnifyingglass")
                            }
                        }
                        .buttonStyle(.bordered)
                        .disabled(!canPreview)

                        Button {
                            requestExecute()
                        } label: {
                            if syncing {
                                HStack(spacing: 6) {
                                    ProgressView().controlSize(.small)
                                    Text("迁移中...")
                                }
                            } else {
                                Label(previewExecuted ? "已执行（请刷新扫描）" : "开始安全迁移", systemImage: previewExecuted ? "checkmark.circle" : "bolt.horizontal.circle.fill")
                            }
                        }
                        .buttonStyle(.borderedProminent)
                        .disabled(!canExecute)
                    }
                }

                EndpointPairBar(
                    connections: state.connections,
                    allowedDialects: [.redis],
                    sourceConnID: $sourceConnID,
                    targetConnID: $targetConnID,
                    sourceSchema: $dummySchema,
                    targetSchema: $dummySchema,
                    sourceSchemas: [],
                    targetSchemas: [],
                    prodGuardConfigured: state.prodGuardConfigured,
                    prodBiometricEnabled: state.prodBiometricEnabled,
                    onUnlockTarget: { dst in Task { await state.toggleReadOnlyLock(dst) } },
                    onEditTarget: { dst in state.openEditConnection(dst) },
                    onOpenSecuritySettings: { state.showingProdSecuritySettingsSheet = true }
                )

                if let err = errorMsg {
                    Label(err, systemImage: "xmark.circle.fill")
                        .font(.caption)
                        .foregroundStyle(.red)
                }

                if let snap = activeSyncSnapshot {
                    HStack(spacing: 12) {
                        Image(systemName: snap.status == "DONE" ? "checkmark.circle.fill" : (snap.status == "RUNNING" ? "bolt.horizontal.circle.fill" : "exclamationmark.triangle.fill"))
                            .foregroundStyle(snap.status == "DONE" ? .green : (snap.status == "RUNNING" ? .blue : .orange))
                        VStack(alignment: .leading, spacing: 2) {
                            Text(snap.status == "RUNNING"
                                ? "Redis 迁移进行中：已扫描 \(snap.scannedKeys) 键，已同步 \(snap.syncedKeys) 键..."
                                : "迁移\(LocalizationHelper.jobStatus(snap.status))（耗时 \(snap.elapsedMS) 毫秒）：同步 \(snap.syncedKeys) 键 · 大键拆分 \(snap.bigKeysSplit) · 跳过 \(snap.skippedExisting + snap.skippedExpired) · 失败 \(snap.failedKeys)")
                                .font(.callout.weight(.medium))
                            if previewExecuted && snap.isFinished {
                                Text("为防止误重复执行，请点击右侧「刷新重新扫描对比」后再发起下一轮迁移。")
                                    .font(.caption2)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        Spacer()
                        Button("查看进度弹窗") {
                            showSyncProgressSheet = true
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)

                        if snap.isFinished {
                            Button {
                                Task { await runPreview() }
                            } label: {
                                Label("刷新重新扫描对比", systemImage: "arrow.clockwise")
                            }
                            .buttonStyle(.borderedProminent)
                            .controlSize(.small)
                        }
                    }
                    .padding(14)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background((snap.status == "DONE" ? Color.green : (snap.status == "RUNNING" ? Color.blue : Color.orange)).opacity(0.10), in: RoundedRectangle(cornerRadius: 10))
                }

                // 参数配置卡片
                VStack(alignment: .leading, spacing: 12) {
                    Text("扫描与迁移策略")
                        .font(.headline)

                    HStack(spacing: 16) {
                        VStack(alignment: .leading, spacing: 4) {
                            Text("键前缀匹配模式").font(.caption).foregroundStyle(.secondary)
                            TextField("*", text: $pattern)
                                .textFieldStyle(.roundedBorder)
                                .font(.system(.callout, design: .monospaced))
                        }
                        Stepper("单批扫描步长：\(scanCount)", value: $scanCount, in: 100...5000, step: 100)
                        Stepper("大键拆分阈值：\(bigKeyThresholdMB) MB", value: $bigKeyThresholdMB, in: 1...200)
                    }

                    HStack(spacing: 20) {
                        Toggle("保留剩余过期时间（毫秒级）", isOn: $preserveTTL)
                            .toggleStyle(.checkbox)
                        Toggle("跳过 5 秒内即将过期键", isOn: $skipExpiringSoon)
                            .toggleStyle(.checkbox)
                            .disabled(!preserveTTL)
                        Toggle("覆盖目标库已存在同名键", isOn: $replaceExisting)
                            .toggleStyle(.checkbox)
                    }
                    .font(.callout)
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                // 预览结果清单
                if let p = preview {
                    VStack(alignment: .leading, spacing: 10) {
                        HStack {
                            Text("键空间扫描预览\(p.truncated ? "（已抽样前 \(p.scannedKeys) 个键）" : "")")
                                .font(.headline)
                            Spacer()
                            HStack(spacing: 16) {
                                statBlock("扫描总数", "\(p.scannedKeys)")
                                statBlock("目标缺失", "\(p.missingInDst)")
                                statBlock("目标已存在", "\(p.existsInDst)")
                                statBlock("类型冲突", "\(p.typeConflicts)")
                                statBlock("大键预警", "\(p.bigKeyCount)")
                            }
                        }

                        if p.samples.isEmpty {
                            Text("源库当前匹配条件下没有发现任何键。")
                                .font(.callout)
                                .foregroundStyle(.secondary)
                                .padding(.vertical, 12)
                        } else {
                            VStack(spacing: 0) {
                                ForEach(Array(p.samples.prefix(100).enumerated()), id: \.element.id) { idx, item in
                                    if idx > 0 { Divider() }
                                    HStack(spacing: 10) {
                                        Text(item.key)
                                            .font(.system(.callout, design: .monospaced))
                                            .lineLimit(1)
                                        Spacer()
                                        if item.isBigKey {
                                            Text("大键 · \(formatBytes(item.memoryBytes))")
                                                .font(.caption2.weight(.semibold))
                                                .foregroundStyle(.red)
                                                .padding(.horizontal, 6)
                                                .padding(.vertical, 1)
                                                .background(Color.red.opacity(0.12), in: Capsule())
                                        }
                                        Text(item.srcType)
                                            .font(.system(.caption, design: .monospaced))
                                            .foregroundStyle(.secondary)
                                            .frame(width: 58, alignment: .trailing)
                                        Text(item.pttlMS < 0 ? "永不过期" : "\(item.pttlMS / 1000) 秒")
                                            .font(.caption)
                                            .foregroundStyle(.secondary)
                                            .frame(width: 72, alignment: .trailing)
                                        Text(LocalizationHelper.redisKeyStatus(item.status))
                                            .font(.caption2.weight(.medium))
                                            .foregroundStyle(item.status == "TYPE_CONFLICT" ? .red : (item.status == "MISSING_IN_DST" ? .blue : .secondary))
                                            .frame(width: 72, alignment: .trailing)
                                    }
                                    .padding(.horizontal, 12)
                                    .padding(.vertical, 7)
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
            }
            .padding(24)
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .onAppear {
            if !state.preselectedRedisSrcID.isEmpty && sourceConnID.isEmpty {
                sourceConnID = state.preselectedRedisSrcID
            }
        }
        .onChange(of: state.preselectedRedisSrcID) { _, newVal in
            if !newVal.isEmpty { sourceConnID = newVal }
        }
        .onChange(of: sourceConnID) { _, _ in previewExecuted = false }
        .onChange(of: targetConnID) { _, _ in previewExecuted = false }
        .onChange(of: pattern) { _, _ in previewExecuted = false }
        .onDisappear {
            syncStreamTask?.cancel()
        }
        .sheet(isPresented: $showSyncProgressSheet) {
            if let snap = activeSyncSnapshot {
                RedisSyncProgressSheetView(
                    snapshot: snap,
                    isCancelling: cancellingSync,
                    onCancelRun: {
                        Task { await cancelActiveRedisRun() }
                    },
                    onClose: {
                        showSyncProgressSheet = false
                    },
                    onRefreshPreview: {
                        showSyncProgressSheet = false
                        Task { await runPreview() }
                    }
                )
            }
        }
        .confirmationDialog(
            "确认向目标 Redis「\(dstConn?.name ?? "")」执行迁移？",
            isPresented: $showSyncConfirm,
            titleVisibility: .visible
        ) {
            Button("确认开始迁移") {
                Task { await runExecuteAsync(prodUnlockToken: "") }
            }
            Button("取消", role: .cancel) {}
        } message: {
            Text("匹配模式：\(pattern)，\(replaceExisting ? "遇到同名键将覆盖写入" : "遇到同名键将自动跳过")，大于 \(bigKeyThresholdMB) MB 的键将自动安全分批拆分迁移。")
        }
    }

    private func statBlock(_ label: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            Text(value).font(.system(.callout, design: .monospaced).weight(.semibold))
        }
    }

    private func formatBytes(_ bytes: Int64) -> String {
        if bytes <= 0 { return "-" }
        let mb = Double(bytes) / (1024 * 1024)
        if mb >= 1 { return String(format: "%.1f MB", mb) }
        return String(format: "%.0f KB", Double(bytes) / 1024)
    }

    private func runPreview() async {
        scanning = true
        errorMsg = nil
        previewExecuted = false
        defer { scanning = false }
        do {
            preview = try await state.api.previewRedisSync(
                srcConnID: sourceConnID,
                dstConnID: targetConnID,
                pattern: pattern,
                scanCount: Int64(scanCount),
                bigKeyThresholdMB: Int64(bigKeyThresholdMB)
            )
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func requestExecute() {
        guard canExecute, let dst = dstConn else { return }
        if dst.envTag == .prod {
            let summary = "向生产 Redis「\(dst.name)」迁移匹配模式为 \(pattern) 的键（\(replaceExisting ? "同名键将覆盖写入" : "跳过已存在键")，大键阈值 \(bigKeyThresholdMB) MB）。"
            state.requestProdUnlock(
                targetConn: dst,
                actionCode: "redis_sync",
                actionTitle: "执行 Redis 键空间迁移",
                detailSummary: summary,
                hasDangerousOps: replaceExisting
            ) { unlockToken in
                Task { await runExecuteAsync(prodUnlockToken: unlockToken) }
            }
        } else {
            showSyncConfirm = true
        }
    }

    private func runExecuteAsync(prodUnlockToken: String) async {
        syncing = true
        cancellingSync = false
        errorMsg = nil
        syncStreamTask?.cancel()
        do {
            let initialSnap = try await state.api.startRedisSyncAsync(
                srcConnID: sourceConnID,
                dstConnID: targetConnID,
                pattern: pattern,
                scanCount: Int64(scanCount),
                bigKeyThresholdMB: Int64(bigKeyThresholdMB),
                preserveTTL: preserveTTL,
                skipExpiringUnderMS: skipExpiringSoon ? 5000 : 0,
                replaceExisting: replaceExisting,
                prodUnlockToken: prodUnlockToken
            )
            previewExecuted = true
            activeSyncSnapshot = initialSnap
            showSyncProgressSheet = true

            syncStreamTask = Task {
                do {
                    for try await snap in state.api.streamRedisSyncEvents(runID: initialSnap.runID) {
                        await MainActor.run {
                            activeSyncSnapshot = snap
                            if snap.isFinished {
                                syncing = false
                                cancellingSync = false
                            }
                        }
                        if snap.isFinished {
                            await state.refreshAll()
                            if snap.status == "DONE" {
                                state.showToast("Redis 迁移完成：共同步 \(snap.syncedKeys) 个键")
                            }
                        }
                    }
                } catch {
                    await MainActor.run {
                        syncing = false
                        cancellingSync = false
                    }
                }
            }
        } catch {
            syncing = false
            errorMsg = error.localizedDescription
        }
    }

    private func cancelActiveRedisRun() async {
        guard let runID = activeSyncSnapshot?.runID else { return }
        cancellingSync = true
        try? await state.api.cancelRedisSyncRun(runID: runID)
    }
}
