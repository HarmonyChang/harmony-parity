import SwiftUI

struct DataSyncView: View {
    @Bindable var state: AppState

    enum WorkspaceMode: String, CaseIterable, Identifiable {
        case compareAndSelect = "对比并选数据同步"
        case bulkEngine = "整库分片 / 高速克隆"
        var id: String { rawValue }
    }

    @State private var workspaceMode: WorkspaceMode = .compareAndSelect

    @State private var sourceConnID: String = ""
    @State private var targetConnID: String = ""
    @State private var sourceSchemas: [String] = []
    @State private var targetSchemas: [String] = []
    @State private var sourceSchema: String = ""
    @State private var targetSchema: String = ""

    @State private var syncMode: String = "diff_sync"
    @State private var checksumMode: String = "db_side"
    @State private var allowDelete: Bool = false
    @State private var selectedAgentID: String = ""
    @State private var showMasking: Bool = false
    @State private var maskRules: [MaskRule] = []
    @State private var draftMaskTable: String = "*"
    @State private var draftMaskColumn: String = ""
    @State private var draftMaskStrategy: MaskStrategy = .phone
    @State private var draftMaskExtra: String = ""

    @State private var showAdvanced: Bool = false
    @State private var workers: Int = 8
    @State private var chunkSize: Int64 = 30000
    @State private var maxRowsPerSec: Double = 50000

    @State private var showSaveProfileSheet: Bool = false
    @State private var profileNameInput: String = ""

    @State private var syncTables: [SyncTablePreviewItem] = []
    @State private var loadingSourceSchemas: Bool = false
    @State private var loadingTargetSchemas: Bool = false
    @State private var loadingTables: Bool = false
    @State private var previewTablesTask: Task<Void, Never>?
    @State private var tableSearch: String = ""
    @State private var showSelectAllUnsafeAlert: Bool = false

    @State private var starting: Bool = false
    @State private var showProgressSheet: Bool = false
    @State private var errorMsg: String?
    @State private var activeJobID: String?
    @State private var progress: JobProgressEvent?
    @State private var streamTask: Task<Void, Never>?

    private var srcConn: Connection? { state.connections.first { $0.id == sourceConnID } }
    private var dstConn: Connection? { state.connections.first { $0.id == targetConnID } }
    private var isRunning: Bool { progress?.status == "RUNNING" }

    private var selectedTableNames: [String] {
        syncTables.filter(\.checked).map(\.tableName)
    }

    private var unsafeSyncTables: [SyncTablePreviewItem] {
        syncTables.filter { $0.riskLevel != .safe }
    }

    private var filteredSyncTables: [SyncTablePreviewItem] {
        let q = tableSearch.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if q.isEmpty { return syncTables }
        return syncTables.filter { $0.tableName.lowercased().contains(q) }
    }

    private var canPreviewTables: Bool {
        guard let s = srcConn, let d = dstConn else { return false }
        return s.dialect == d.dialect && !(s.id == d.id && sourceSchema == targetSchema)
            && !sourceSchema.isEmpty && !targetSchema.isEmpty
    }

    private var prodBlocked: Bool {
        guard let d = dstConn else { return true }
        return d.readOnlyLock
    }

    private var canStart: Bool {
        guard let s = srcConn, let d = dstConn else { return false }
        let tableSelectionOK = syncTables.isEmpty || !selectedTableNames.isEmpty
        return s.dialect == d.dialect && !(s.id == d.id && sourceSchema == targetSchema)
            && !sourceSchema.isEmpty && !targetSchema.isEmpty
            && tableSelectionOK
            && !prodBlocked && !starting && !isRunning
    }

    var body: some View {
        VStack(spacing: 0) {
            // 顶部标题、模式切换与主操作
            HStack(spacing: 12) {
                VStack(alignment: .leading, spacing: 2) {
                    Text("数据对比与同步")
                        .font(.title2.bold())
                    Text(workspaceMode == .compareAndSelect
                        ? "先对比各表真实数据差异（新增 / 修改 / 删除与变更字段），按表、按行精准勾选后再执行同步。"
                        : "面向千万 / 亿级大表与整库高速克隆：主键分片校验、O(1) 内存流式归并、Remote Agent 与 SQLite 断点续跑。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()

                Picker("同步工作模式", selection: $workspaceMode) {
                    ForEach(WorkspaceMode.allCases) { m in
                        Text(m.rawValue).tag(m)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .frame(width: 280)

                if workspaceMode == .bulkEngine {
                    if isRunning, let jobID = activeJobID {
                        HStack(spacing: 8) {
                            Button {
                                showProgressSheet = true
                            } label: {
                                Label("查看进度弹窗", systemImage: "gauge.with.dots.needle.67percent")
                            }
                            .buttonStyle(.borderedProminent)

                            Button {
                                Task { try? await state.api.pauseJob(id: jobID) }
                            } label: {
                                Label("暂停", systemImage: "pause.fill")
                            }
                            .buttonStyle(.bordered)

                            Button(role: .destructive) {
                                Task { try? await state.api.cancelJob(id: jobID) }
                            } label: {
                                Label("取消", systemImage: "stop.fill")
                            }
                            .buttonStyle(.bordered)
                        }
                    } else {
                        HStack(spacing: 8) {
                            Button {
                                if let s = srcConn, let d = dstConn {
                                    profileNameInput = "\(s.name)-to-\(d.name)"
                                }
                                showSaveProfileSheet = true
                            } label: {
                                Label("存为 YAML 模板", systemImage: "doc.badge.plus")
                            }
                            .buttonStyle(.bordered)
                            .disabled(srcConn == nil || dstConn == nil || srcConn?.dialect != dstConn?.dialect)

                            Button {
                                requestStartJob()
                            } label: {
                                Label(starting ? "启动中..." : "开始同步", systemImage: "play.fill")
                            }
                            .buttonStyle(.borderedProminent)
                            .disabled(!canStart)
                        }
                    }
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)

            EndpointPairBar(
                connections: state.connections,
                allowedDialects: [.mysql, .postgres, .oracle],
                sourceConnID: $sourceConnID,
                targetConnID: $targetConnID,
                sourceSchema: $sourceSchema,
                targetSchema: $targetSchema,
                sourceSchemas: sourceSchemas,
                targetSchemas: targetSchemas,
                prodGuardConfigured: state.prodGuardConfigured,
                prodBiometricEnabled: state.prodBiometricEnabled,
                onUnlockTarget: { dst in Task { await state.toggleReadOnlyLock(dst) } },
                onEditTarget: { dst in state.openEditConnection(dst) },
                onOpenSecuritySettings: { state.showingProdSecuritySettingsSheet = true }
            )
            .padding(.horizontal, 20)
            .padding(.bottom, 10)

            if let err = errorMsg {
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: "xmark.circle.fill")
                        .foregroundStyle(.red)
                    Text(err)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("关闭") { errorMsg = nil }
                        .buttonStyle(.borderless)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
                .background(Color.red.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
                .padding(.horizontal, 20)
                .padding(.bottom, 8)
            }

            if workspaceMode == .compareAndSelect {
                DataDiffWorkspaceView(
                    state: state,
                    srcConn: srcConn,
                    dstConn: dstConn,
                    sourceSchema: sourceSchema,
                    targetSchema: targetSchema,
                    loadingSchemas: loadingSourceSchemas || loadingTargetSchemas,
                    scopeTables: $syncTables,
                    loadingScopeTables: loadingTables,
                    maskRules: maskRules,
                    onRefreshScopeTables: {
                        Task { await loadSyncTables() }
                    }
                )
            } else {
                Divider()
                ScrollView {
                    VStack(alignment: .leading, spacing: 18) {

                // 实时执行进度面板（支持一键展开独立进度弹窗）
                if let p = progress {
                    VStack(alignment: .leading, spacing: 10) {
                        HStack {
                            Label("执行状态：\(LocalizationHelper.jobStatus(p.status))", systemImage: p.status == "DONE" ? "checkmark.circle.fill" : "gauge.with.dots.needle.67percent")
                                .font(.headline)
                                .foregroundStyle(p.status == "FAILED" ? .red : (p.status == "DONE" ? .green : .primary))
                            Spacer()
                            Text(String(format: "%.1f%% (%d / %d 分片)", p.progressPct, p.doneChunks, p.totalChunks))
                                .font(.system(.callout, design: .monospaced))
                                .foregroundStyle(.secondary)
                            Button("展开进度弹窗") {
                                showProgressSheet = true
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                        }

                        ProgressView(value: min(100, max(0, p.progressPct)), total: 100)
                            .tint(p.status == "FAILED" ? .red : .accentColor)

                        HStack(spacing: 20) {
                            metricPill(label: "实时速率", value: "\(p.rowsPerSec) 行/秒")
                            metricPill(label: "新增行", value: "\(p.insertedRows)")
                            metricPill(label: "更新行", value: "\(p.updatedRows)")
                            metricPill(label: "删除行", value: "\(p.deletedRows)")
                            if p.failedChunks > 0 {
                                metricPill(label: "失败分片", value: "\(p.failedChunks)")
                            }
                        }

                        if let msg = p.message, !msg.isEmpty {
                            Text(msg)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    .padding(16)
                    .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                    .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                }

                // 同步表范围选择与安全检查
                VStack(alignment: .leading, spacing: 10) {
                    HStack(spacing: 8) {
                        Text(syncTables.isEmpty
                            ? "同步表清单与风险检查"
                            : "同步表清单（已选 \(selectedTableNames.count) / \(syncTables.count) 表）")
                            .font(.headline)

                        Spacer()

                        if !syncTables.isEmpty {
                            HStack(spacing: 4) {
                                Button("全选") { requestSelectAllTables() }
                                    .buttonStyle(.link)
                                    .font(.caption)
                                Text("·").foregroundStyle(.tertiary)
                                Button("选安全项") { selectSafeTablesOnly() }
                                    .buttonStyle(.link)
                                    .font(.caption)
                                Text("·").foregroundStyle(.tertiary)
                                Button("全不选") { unselectAllTables() }
                                    .buttonStyle(.link)
                                    .font(.caption)
                            }
                        }

                        Button {
                            Task { await loadSyncTables() }
                        } label: {
                            if loadingTables {
                                HStack(spacing: 5) {
                                    ProgressView().controlSize(.small)
                                    Text("扫描中...")
                                }
                            } else {
                                Label(syncTables.isEmpty ? "加载表清单" : "刷新表清单", systemImage: "tablecells")
                            }
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(!canPreviewTables || loadingTables)
                    }

                    if syncTables.isEmpty {
                        Text(canPreviewTables
                            ? "已选好源/目标库，系统会自动加载可同步表清单并标记无主键、缺列或目标缺失等风险表；未加载时直接启动将同步全部共有表。"
                            : "请先在上方选好源库、目标库及对应 Schema，自动加载可同步表清单与风险检查。")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        HStack(spacing: 8) {
                            Image(systemName: "magnifyingglass")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                            TextField("筛选表名...", text: $tableSearch)
                                .textFieldStyle(.plain)
                                .font(.callout)
                            if !tableSearch.isEmpty {
                                Button { tableSearch = "" } label: {
                                    Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary)
                                }
                                .buttonStyle(.plain)
                            }
                            Spacer()
                            let safeCnt = syncTables.filter { $0.riskLevel == .safe }.count
                            let warnCnt = syncTables.filter { $0.riskLevel == .warn }.count
                            let dangerCnt = syncTables.filter { $0.riskLevel == .dangerous }.count
                            Text("安全 \(safeCnt) · 警告 \(warnCnt) · 高危 \(dangerCnt)")
                                .font(.system(.caption2, design: .monospaced))
                                .foregroundStyle(.secondary)
                        }
                        .padding(.horizontal, 8)
                        .padding(.vertical, 5)
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                        .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                        ScrollView {
                            LazyVStack(spacing: 0) {
                                ForEach(Array(filteredSyncTables.enumerated()), id: \.element.id) { idx, tbl in
                                    if idx > 0 { Divider() }
                                    if let realIdx = syncTables.firstIndex(where: { $0.id == tbl.id }) {
                                        HStack(spacing: 10) {
                                            Toggle("", isOn: $syncTables[realIdx].checked)
                                                .labelsHidden()
                                            Text(tbl.tableName)
                                                .font(.system(.callout, design: .monospaced).weight(.medium))
                                                .frame(minWidth: 150, alignment: .leading)
                                                .lineLimit(1)
                                            Text(tbl.riskLevel.label)
                                                .font(.caption2.weight(.semibold))
                                                .foregroundStyle(tbl.riskLevel.color)
                                                .padding(.horizontal, 6)
                                                .padding(.vertical, 1)
                                                .background(tbl.riskLevel.color.opacity(0.14), in: Capsule())
                                            Text(tbl.reason)
                                                .font(.caption)
                                                .foregroundStyle(.secondary)
                                                .lineLimit(1)
                                            Spacer()
                                            Text("\(tbl.columnCount) 列")
                                                .font(.system(.caption2, design: .monospaced))
                                                .foregroundStyle(.secondary)
                                        }
                                        .padding(.horizontal, 10)
                                        .padding(.vertical, 6)
                                    }
                                }
                            }
                        }
                        .frame(maxHeight: 220)
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                    }
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                // 常用核心选项（精简清晰，不做参数轰炸）
                VStack(alignment: .leading, spacing: 14) {
                    Text("同步模式与安全策略")
                        .font(.headline)

                    Picker("作业模式", selection: $syncMode) {
                        Text("分片差异比对同步（推荐日常）").tag("diff_sync")
                        Text("整库原生高速克隆（PG COPY / MySQL 批量）").tag("fast_clone")
                    }
                    .pickerStyle(.segmented)

                    Text(syncMode == "diff_sync"
                        ? "自动按主键均匀切片并比对校验和，未变动数据分片零传输直接跳过，仅写入差异行。"
                        : "绕过差异比对，直接通过 PostgreSQL COPY 或 MySQL 批量直灌通道全量写入，适合新库或空表高速克隆。")
                        .font(.caption)
                        .foregroundStyle(.secondary)

                    Divider()

                    Toggle(isOn: $allowDelete) {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("同步删除目标库多余行（谨慎开启）")
                            Text("默认关闭：仅向目标库执行新增与更新，不会删除目标端已有记录。")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }

                    if !state.agents.isEmpty {
                        Divider()
                        Picker("执行引擎节点", selection: $selectedAgentID) {
                            Text("本机内置引擎 (127.0.0.1)").tag("")
                            ForEach(state.agents) { agent in
                                Text("Remote Agent · \(agent.name) (\(LocalizationHelper.agentStatus(agent.status)))").tag(agent.id)
                            }
                        }
                        if !selectedAgentID.isEmpty {
                            Text("亿级大库将直接在远程跳板机内网高速直传，连接凭据仅随单次任务驻留内存，绝不落盘。")
                                .font(.caption)
                                .foregroundStyle(.blue)
                        }
                    }
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                // 字段级脱敏管道（默认折叠，同步到测试/开发环境按需启用）
                DisclosureGroup(
                    maskRules.isEmpty ? "字段级脱敏管道（生产 -> 测试按需配置）" : "字段级脱敏管道（已启用 \(maskRules.count) 条规则）",
                    isExpanded: $showMasking
                ) {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("同步流经引擎时在内存中完成字段脱敏（O(1) 内存），支持手机号、邮箱、证件号、姓名、一致性哈希等策略；配置脱敏的表自动走流式比对确保二次同步幂等。")
                            .font(.caption)
                            .foregroundStyle(.secondary)

                        HStack(spacing: 8) {
                            TextField("表名（* 匹配所有表）", text: $draftMaskTable)
                                .textFieldStyle(.roundedBorder)
                                .frame(width: 150)
                            TextField("列名（如 mobile）", text: $draftMaskColumn)
                                .textFieldStyle(.roundedBorder)
                                .frame(width: 150)
                            Picker("策略", selection: $draftMaskStrategy) {
                                ForEach(MaskStrategy.allCases) { st in
                                    Text(st.displayName).tag(st)
                                }
                            }
                            .labelsHidden()
                            .frame(width: 200)

                            if draftMaskStrategy == .hash || draftMaskStrategy == .fixed {
                                TextField(draftMaskStrategy == .hash ? "可选盐值" : "固定替换值", text: $draftMaskExtra)
                                    .textFieldStyle(.roundedBorder)
                                    .frame(width: 110)
                            }

                            Button("添加规则") {
                                let tbl = draftMaskTable.trimmingCharacters(in: .whitespaces)
                                let col = draftMaskColumn.trimmingCharacters(in: .whitespaces)
                                guard !tbl.isEmpty, !col.isEmpty else { return }
                                let extra = draftMaskExtra.trimmingCharacters(in: .whitespaces)
                                maskRules.append(MaskRule(
                                    table: tbl,
                                    column: col,
                                    strategy: draftMaskStrategy.rawValue,
                                    salt: draftMaskStrategy == .hash && !extra.isEmpty ? extra : nil,
                                    value: draftMaskStrategy == .fixed && !extra.isEmpty ? extra : nil
                                ))
                                draftMaskColumn = ""
                                draftMaskExtra = ""
                            }
                            .buttonStyle(.bordered)
                            .disabled(draftMaskTable.trimmingCharacters(in: .whitespaces).isEmpty || draftMaskColumn.trimmingCharacters(in: .whitespaces).isEmpty)
                        }

                        if !maskRules.isEmpty {
                            VStack(spacing: 0) {
                                ForEach(Array(maskRules.enumerated()), id: \.element.id) { idx, rule in
                                    if idx > 0 { Divider() }
                                    HStack {
                                        Text("\(rule.table).\(rule.column)")
                                            .font(.system(.callout, design: .monospaced))
                                        Spacer()
                                        Text(MaskStrategy(rawValue: rule.strategy)?.displayName ?? rule.strategy)
                                            .font(.caption)
                                            .foregroundStyle(.secondary)
                                        Button(role: .destructive) {
                                            maskRules.removeAll { $0.id == rule.id }
                                        } label: {
                                            Image(systemName: "trash")
                                        }
                                        .buttonStyle(.borderless)
                                    }
                                    .padding(.horizontal, 10)
                                    .padding(.vertical, 6)
                                }
                            }
                            .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                            .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                        }
                    }
                    .padding(.top, 10)
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                // 亿级大库高级调优（默认折叠，清爽不干扰）
                DisclosureGroup("高级性能调优（千万/亿级大库按需展开）", isExpanded: $showAdvanced) {
                    VStack(alignment: .leading, spacing: 14) {
                        if syncMode == "diff_sync" {
                            Picker("校验和算力位置", selection: $checksumMode) {
                                Text("省带宽（数据库侧聚合双摘要）").tag("db_side")
                                Text("省源库 CPU（引擎侧流式归并）").tag("engine_stream")
                            }
                            .pickerStyle(.radioGroup)
                        }

                        Stepper("并发分片协程数：\(workers) 路", value: $workers, in: 1...32)

                        Picker("单分片目标行数", selection: $chunkSize) {
                            Text("10,000 行 / 片").tag(Int64(10000))
                            Text("30,000 行 / 片（默认）").tag(Int64(30000))
                            Text("50,000 行 / 片").tag(Int64(50000))
                            Text("100,000 行 / 片").tag(Int64(100000))
                        }

                        VStack(alignment: .leading, spacing: 4) {
                            HStack {
                                Text("写入速率上限（支持运行中实时热调整）")
                                Spacer()
                                Text("\(Int(maxRowsPerSec)) 行/秒")
                                    .font(.system(.caption, design: .monospaced))
                                    .foregroundStyle(.secondary)
                            }
                            Slider(value: $maxRowsPerSec, in: 2000...300000, step: 2000) { editing in
                                if !editing, isRunning, let id = activeJobID {
                                    Task { try? await state.api.updateThrottle(jobID: id, maxRowsPerSec: Int64(maxRowsPerSec)) }
                                }
                            }
                        }
                    }
                    .padding(.top, 10)
                }
                .padding(16)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                // 历史任务与断点续跑面板
                if !state.jobs.isEmpty {
                    VStack(alignment: .leading, spacing: 10) {
                        HStack {
                            Text("最近同步任务与断点续跑")
                                .font(.headline)
                            Spacer()
                            Button {
                                Task { await state.refreshAll() }
                            } label: {
                                Label("刷新", systemImage: "arrow.clockwise")
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                        }

                        VStack(spacing: 0) {
                            ForEach(Array(state.jobs.prefix(10).enumerated()), id: \.element.id) { idx, job in
                                if idx > 0 { Divider() }
                                HStack(spacing: 12) {
                                    VStack(alignment: .leading, spacing: 2) {
                                        HStack(spacing: 8) {
                                            Text(job.mode == "fast_clone" ? "整库高速克隆" : "分片差异同步")
                                                .font(.callout.weight(.semibold))
                                            Text(LocalizationHelper.jobStatus(job.status))
                                                .font(.caption2.weight(.semibold))
                                                .foregroundStyle(job.status == "DONE" ? .green : (job.status == "FAILED" ? .red : .orange))
                                                .padding(.horizontal, 6)
                                                .padding(.vertical, 1)
                                                .background(
                                                    (job.status == "DONE" ? Color.green : (job.status == "FAILED" ? Color.red : Color.orange)).opacity(0.12),
                                                    in: Capsule()
                                                )
                                        }
                                        Text("分片 \(job.doneChunks)/\(job.totalChunks) · 新增 \(job.insertedRows) · 更新 \(job.updatedRows) · 删除 \(job.deletedRows)\(job.failedChunks > 0 ? " · 失败 \(job.failedChunks) 片" : "")")
                                            .font(.system(.caption, design: .monospaced))
                                            .foregroundStyle(.secondary)
                                    }
                                    Spacer()
                                    if job.status == "PAUSED" {
                                        Button("断点续跑") {
                                            Task { await resumeExistingJob(jobID: job.id, retryFailed: false) }
                                        }
                                        .buttonStyle(.borderedProminent)
                                        .controlSize(.small)
                                        .disabled(isRunning)
                                    } else if job.status == "FAILED" {
                                        Button("重试失败分片") {
                                            Task { await resumeExistingJob(jobID: job.id, retryFailed: true) }
                                        }
                                        .buttonStyle(.bordered)
                                        .controlSize(.small)
                                        .disabled(isRunning)
                                    }
                                }
                                .padding(.horizontal, 12)
                                .padding(.vertical, 8)
                            }
                        }
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                    }
                    .padding(16)
                    .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                    .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                }
            }
            .padding(24)
                }
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .onAppear {
            syncMode = state.preselectedSyncMode
            if state.preselectedSyncMode == "fast_clone" {
                workspaceMode = .bulkEngine
            }
            if !state.preselectedSyncSrcID.isEmpty && sourceConnID.isEmpty {
                sourceConnID = state.preselectedSyncSrcID
            }
        }
        .onChange(of: state.preselectedSyncSrcID) { _, newVal in
            if !newVal.isEmpty { sourceConnID = newVal }
        }
        .onChange(of: state.preselectedSyncMode) { _, newMode in
            syncMode = newMode
            if newMode == "fast_clone" {
                workspaceMode = .bulkEngine
            }
        }
        .onChange(of: sourceConnID) { _, newID in
            previewTablesTask?.cancel()
            loadingTables = false
            syncTables = []
            Task { await loadSchemas(for: newID, isSource: true) }
        }
        .onChange(of: targetConnID) { _, newID in
            previewTablesTask?.cancel()
            loadingTables = false
            syncTables = []
            Task { await loadSchemas(for: newID, isSource: false) }
        }
        .onChange(of: sourceSchema) { _, _ in
            scheduleLoadSyncTables()
        }
        .onChange(of: targetSchema) { _, _ in
            scheduleLoadSyncTables()
        }
        .onDisappear {
            previewTablesTask?.cancel()
            streamTask?.cancel()
        }
        .alert(
            "包含 \(unsafeSyncTables.count) 张不安全/风险表，确认全选？",
            isPresented: $showSelectAllUnsafeAlert
        ) {
            Button("确认全选（含不安全项）", role: .destructive) {
                selectAllTablesForce()
            }
            Button("仅选安全项") {
                selectSafeTablesOnly()
            }
            Button("取消", role: .cancel) {}
        } message: {
            let dangerCnt = syncTables.filter { $0.riskLevel == .dangerous }.count
            let warnCnt = syncTables.filter { $0.riskLevel == .warn }.count
            let preview = unsafeSyncTables.prefix(5)
                .map { "[\($0.riskLevel.label)] \($0.tableName)" }
                .joined(separator: "、")
            let suffix = unsafeSyncTables.count > 5 ? " 等 \(unsafeSyncTables.count) 张表" : ""
            Text("检测到 \(dangerCnt) 张高危表（目标缺失或结构缺列）与 \(warnCnt) 张警告表（无主键直灌）：\(preview)\(suffix)。\n\n是否仍要全部勾选？")
        }
        .sheet(isPresented: $showProgressSheet) {
            if let p = progress, let jobID = activeJobID {
                let agentLabel: String = {
                    if let agent = state.agents.first(where: { $0.id == selectedAgentID }) {
                        return "Remote Agent · \(agent.name)"
                    }
                    return "本机内置引擎"
                }()
                DataSyncProgressSheetView(
                    sourceLabel: "\(srcConn?.name ?? "源库").\(sourceSchema)",
                    targetLabel: "\(dstConn?.name ?? "目标库").\(targetSchema)",
                    modeLabel: syncMode == "fast_clone" ? "整库高速克隆" : "分片差异同步",
                    executorLabel: agentLabel,
                    progress: p,
                    maxRowsPerSec: $maxRowsPerSec,
                    onThrottleCommit: { limit in
                        Task { try? await state.api.updateThrottle(jobID: jobID, maxRowsPerSec: limit) }
                    },
                    onPause: {
                        Task { try? await state.api.pauseJob(id: jobID) }
                    },
                    onCancel: {
                        Task { try? await state.api.cancelJob(id: jobID) }
                    },
                    onResume: {
                        Task { await resumeExistingJob(jobID: jobID, retryFailed: false) }
                    },
                    onRetryFailed: {
                        Task { await resumeExistingJob(jobID: jobID, retryFailed: true) }
                    },
                    onMinimize: {
                        showProgressSheet = false
                    },
                    onClose: {
                        showProgressSheet = false
                    },
                    onRefreshTables: {
                        showProgressSheet = false
                        Task { await loadSyncTables() }
                    }
                )
            }
        }
        .sheet(isPresented: $showSaveProfileSheet) {
            VStack(alignment: .leading, spacing: 14) {
                Text("保存为可复用 YAML 任务模板")
                    .font(.headline)
                Text("模板仅记录连接名称、同步参数与脱敏规则，绝不包含任何数据库明文密码；保存后可直接导出供 harmony-parity CLI 定时调度。")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                TextField("模板名称（如 orders-daily-sync）", text: $profileNameInput)
                    .textFieldStyle(.roundedBorder)
                HStack {
                    Spacer()
                    Button("取消") { showSaveProfileSheet = false }
                    Button("保存模板") {
                        Task { await saveAsProfile() }
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(profileNameInput.trimmingCharacters(in: .whitespaces).isEmpty)
                }
            }
            .padding(20)
            .frame(width: 420)
        }
    }

    private func metricPill(label: String, value: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            Text(value).font(.system(.callout, design: .monospaced).weight(.semibold))
        }
    }

    private func loadSchemas(for connID: String, isSource: Bool) async {
        if isSource {
            sourceSchemas = []
            sourceSchema = ""
        } else {
            targetSchemas = []
            targetSchema = ""
        }
        guard !connID.isEmpty else { return }

        if isSource { loadingSourceSchemas = true } else { loadingTargetSchemas = true }
        defer {
            if isSource { loadingSourceSchemas = false } else { loadingTargetSchemas = false }
        }

        do {
            let res = try await state.api.listSchemas(connectionID: connID)
            // 防止切换连接过快导致旧请求回写覆盖
            guard connID == (isSource ? sourceConnID : targetConnID) else { return }

            let connFallback = state.connections.first(where: { $0.id == connID })?.databaseName ?? ""
            var list = res.schemas
            let preferred = !res.defaultSchema.isEmpty ? res.defaultSchema : connFallback
            if list.isEmpty && !preferred.isEmpty {
                list = [preferred]
            }
            let picked = (!preferred.isEmpty && list.contains(preferred))
                ? preferred
                : (list.first ?? preferred)

            if isSource {
                sourceSchemas = list
                sourceSchema = picked
            } else {
                targetSchemas = list
                targetSchema = picked
            }
            errorMsg = nil
        } catch {
            guard connID == (isSource ? sourceConnID : targetConnID) else { return }
            errorMsg = "拉取\(isSource ? "源库" : "目标库") Schema 失败：\(error.localizedDescription)"
        }
    }

    private func scheduleLoadSyncTables() {
        previewTablesTask?.cancel()
        syncTables = []
        guard canPreviewTables else {
            loadingTables = false
            return
        }
        previewTablesTask = Task {
            // 短暂防抖，合并连接切换与库名切换连续触发的请求
            try? await Task.sleep(for: .milliseconds(120))
            guard !Task.isCancelled else { return }
            await loadSyncTables()
        }
    }

    private func loadSyncTables() async {
        guard canPreviewTables else { return }
        let reqSrcID = sourceConnID
        let reqDstID = targetConnID
        let reqSrcSchema = sourceSchema
        let reqDstSchema = targetSchema

        loadingTables = true
        do {
            let res = try await state.api.previewSyncTables(
                srcConnID: reqSrcID,
                dstConnID: reqDstID,
                srcSchema: reqSrcSchema,
                dstSchema: reqDstSchema
            )
            guard !Task.isCancelled,
                  reqSrcID == sourceConnID,
                  reqDstID == targetConnID,
                  reqSrcSchema == sourceSchema,
                  reqDstSchema == targetSchema else {
                return
            }
            syncTables = res.tables
            errorMsg = nil
            loadingTables = false
        } catch {
            guard !Task.isCancelled,
                  reqSrcID == sourceConnID,
                  reqDstID == targetConnID,
                  reqSrcSchema == sourceSchema,
                  reqDstSchema == targetSchema else {
                return
            }
            errorMsg = "加载同步表清单失败：\(error.localizedDescription)"
            loadingTables = false
        }
    }

    private func requestSelectAllTables() {
        guard !syncTables.isEmpty else { return }
        if !unsafeSyncTables.isEmpty {
            showSelectAllUnsafeAlert = true
        } else {
            selectAllTablesForce()
        }
    }

    private func selectAllTablesForce() {
        for i in syncTables.indices {
            syncTables[i].checked = true
        }
        state.showToast("已全选 \(syncTables.count) 张表")
    }

    private func selectSafeTablesOnly() {
        for i in syncTables.indices {
            syncTables[i].checked = syncTables[i].riskLevel == .safe
        }
    }

    private func unselectAllTables() {
        for i in syncTables.indices {
            syncTables[i].checked = false
        }
    }

    private func requestStartJob() {
        guard canStart, let dst = dstConn else { return }
        if dst.envTag == .prod {
            let modeTitle = syncMode == "fast_clone" ? "整库高速克隆" : "数据差异同步"
            let tableDesc = syncTables.isEmpty ? "全部共有表" : "已选 \(selectedTableNames.count) 张表"
            let delWarn = allowDelete ? "，并已开启删除目标库多余行" : ""
            let summary = "向生产库「\(dst.name).\(targetSchema)」执行\(modeTitle)（范围：\(tableDesc)\(delWarn)）。"
            state.requestProdUnlock(
                targetConn: dst,
                actionCode: "data_sync",
                actionTitle: "启动\(modeTitle)",
                detailSummary: summary,
                hasDangerousOps: allowDelete || syncMode == "fast_clone"
            ) { unlockToken in
                Task { await startJob(prodUnlockToken: unlockToken) }
            }
        } else {
            Task { await startJob(prodUnlockToken: "") }
        }
    }

    private func startJob(prodUnlockToken: String) async {
        starting = true
        errorMsg = nil
        streamTask?.cancel()
        defer { starting = false }
        do {
            let job = try await state.api.startSyncJob(
                srcConnID: sourceConnID,
                dstConnID: targetConnID,
                srcSchema: sourceSchema,
                dstSchema: targetSchema,
                tables: syncTables.isEmpty ? [] : selectedTableNames,
                mode: syncMode,
                checksumMode: checksumMode,
                allowDelete: allowDelete,
                workers: workers,
                chunkSize: chunkSize,
                maxRowsPerSec: Int64(maxRowsPerSec),
                maskRules: maskRules,
                agentID: selectedAgentID,
                prodUnlockToken: prodUnlockToken
            )
            let initMsg = selectedAgentID.isEmpty ? "已提交引擎，正在规划分片..." : "已下发至 Remote Agent，正在规划内网分片..."
            attachEventStream(jobID: job.id, initialMessage: initMsg)
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func saveAsProfile() async {
        let name = profileNameInput.trimmingCharacters(in: .whitespaces)
        guard !name.isEmpty else { return }
        do {
            let prof = try await state.api.createDataSyncProfile(
                name: name,
                srcConnID: sourceConnID,
                dstConnID: targetConnID,
                agentID: selectedAgentID,
                srcSchema: sourceSchema,
                dstSchema: targetSchema,
                tables: syncTables.isEmpty ? [] : selectedTableNames,
                mode: syncMode,
                checksumMode: checksumMode,
                allowDelete: allowDelete,
                workers: workers,
                chunkSize: chunkSize,
                maxRowsPerSec: Int64(maxRowsPerSec),
                maskRules: maskRules
            )
            showSaveProfileSheet = false
            await state.refreshAll()
            state.showToast("已保存 YAML 模板「\(prof.name)」")
        } catch {
            errorMsg = "保存模板失败：\(error.localizedDescription)"
            showSaveProfileSheet = false
        }
    }

    private func resumeExistingJob(jobID: String, retryFailed: Bool) async {
        errorMsg = nil
        streamTask?.cancel()
        do {
            let job = retryFailed
                ? try await state.api.retryFailedJob(id: jobID)
                : try await state.api.resumeJob(id: jobID)
            attachEventStream(jobID: job.id, initialMessage: retryFailed ? "正在重试失败分片..." : "正在从 SQLite 断点续跑...")
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func attachEventStream(jobID: String, initialMessage: String) {
        activeJobID = jobID
        progress = JobProgressEvent(
            jobID: jobID,
            status: "RUNNING",
            totalTables: 0,
            totalChunks: 0,
            doneChunks: 0,
            failedChunks: 0,
            insertedRows: 0,
            updatedRows: 0,
            deletedRows: 0,
            rowsPerSec: 0,
            rateLimit: Int64(maxRowsPerSec),
            message: initialMessage,
            progressPct: 0
        )
        showProgressSheet = true
        streamTask = Task {
            do {
                for try await ev in state.api.streamJobEvents(jobID: jobID) {
                    await MainActor.run {
                        self.progress = ev
                    }
                }
                await state.refreshAll()
            } catch {
                await state.refreshAll()
            }
        }
    }
}
