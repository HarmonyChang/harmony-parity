import AppKit
import SwiftUI

/// 同步前「可视化数据对比与按表 / 按行精准选择同步」工作区
struct DataDiffWorkspaceView: View {
    @Bindable var state: AppState

    let srcConn: Connection?
    let dstConn: Connection?
    let sourceSchema: String
    let targetSchema: String
    let loadingSchemas: Bool
    @Binding var scopeTables: [SyncTablePreviewItem]
    let loadingScopeTables: Bool
    let maskRules: [MaskRule]
    let onRefreshScopeTables: () -> Void

    enum TableFilter: String, CaseIterable, Identifiable {
        case diffOnly = "有差异"
        case all = "全部"
        var id: String { rawValue }
    }

    enum RowOpFilter: String, CaseIterable, Identifiable {
        case all = "全部"
        case insert = "新增"
        case update = "修改"
        case delete = "删除"
        var id: String { rawValue }
    }

    @State private var showScopePickerPopover: Bool = false
    @State private var scopeSearch: String = ""

    @State private var comparing: Bool = false
    @State private var compareProgress: DataDiffProgressSnapshot?
    @State private var compareStreamTask: Task<Void, Never>?
    @State private var diffResultID: String?
    @State private var diffTables: [DataDiffTable] = []
    @State private var fullTableModeNames: Set<String> = []
    @State private var fullTableAllowDeleteNames: Set<String> = []

    @State private var tableFilter: TableFilter = .diffOnly
    @State private var tableSearch: String = ""
    @State private var selectedTableName: String?
    @State private var rowOpFilter: RowOpFilter = .all
    @State private var rowSearch: String = ""

    @State private var applying: Bool = false
    @State private var snapshotExecuted: Bool = false
    @State private var activeApplySnapshot: DataApplySnapshot?
    @State private var showApplyProgressSheet: Bool = false
    @State private var cancellingApply: Bool = false
    @State private var applyStreamTask: Task<Void, Never>?

    @State private var showApplyConfirm: Bool = false
    @State private var showSelectAllWithDeleteAlert: Bool = false
    @State private var errorMsg: String?

    private var compareDisabledReason: String? {
        guard let s = srcConn, let d = dstConn else {
            return "请先选择源库与目标库"
        }
        if s.dialect != d.dialect {
            return "源库与目标库类型不一致"
        }
        if loadingSchemas {
            return "正在拉取库 / 模式列表..."
        }
        if sourceSchema.isEmpty || targetSchema.isEmpty {
            return "请先选择源库与目标库的库名 / 模式"
        }
        if s.id == d.id && sourceSchema == targetSchema {
            return "源库与目标库指向了同一个库"
        }
        if !scopeTables.isEmpty && !scopeTables.contains(where: \.checked) {
            return "对比范围未勾选任何表（可能目标缺表/缺列未默认勾选）"
        }
        if comparing {
            return "正在对比中..."
        }
        if applying {
            return "正在同步中..."
        }
        return nil
    }

    private var canCompare: Bool {
        compareDisabledReason == nil
    }

    private var prodBlocked: Bool {
        guard let d = dstConn else { return true }
        return d.readOnlyLock
    }

    private var selectedScopeTableNames: [String] {
        scopeTables.filter(\.checked).map(\.tableName)
    }

    private var diffTableCount: Int {
        diffTables.filter { $0.status == "DIFF" }.count
    }

    private var visibleTables: [DataDiffTable] {
        let q = tableSearch.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return diffTables.filter { tbl in
            if tableFilter == .diffOnly && tbl.status != "DIFF" {
                return false
            }
            if !q.isEmpty && !tbl.tableName.lowercased().contains(q) {
                return false
            }
            return true
        }
    }

    private var selectedTableIndex: Int? {
        if let name = selectedTableName, let idx = diffTables.firstIndex(where: { $0.tableName == name }) {
            return idx
        }
        if let first = visibleTables.first, let idx = diffTables.firstIndex(where: { $0.tableName == first.tableName }) {
            return idx
        }
        return nil
    }

    private struct SelectionSummary {
        var tableCount: Int = 0
        var rowCount: Int64 = 0
        var insertCount: Int64 = 0
        var updateCount: Int64 = 0
        var deleteCount: Int64 = 0
        var fullTableCount: Int = 0
    }

    private var selectionSummary: SelectionSummary {
        var s = SelectionSummary()
        for tbl in diffTables where tbl.status == "DIFF" {
            if fullTableModeNames.contains(tbl.tableName) {
                s.tableCount += 1
                s.fullTableCount += 1
                s.insertCount += tbl.insertCount
                s.updateCount += tbl.updateCount
                if fullTableAllowDeleteNames.contains(tbl.tableName) {
                    s.deleteCount += tbl.deleteCount
                }
                s.rowCount += tbl.insertCount + tbl.updateCount + (fullTableAllowDeleteNames.contains(tbl.tableName) ? tbl.deleteCount : 0)
            } else {
                let checkedRows = (tbl.rows ?? []).filter(\.checked)
                if !checkedRows.isEmpty {
                    s.tableCount += 1
                    s.rowCount += Int64(checkedRows.count)
                    for r in checkedRows {
                        switch r.op {
                        case "INSERT": s.insertCount += 1
                        case "UPDATE": s.updateCount += 1
                        case "DELETE": s.deleteCount += 1
                        default: break
                        }
                    }
                }
            }
        }
        return s
    }

    private var canApplySelected: Bool {
        diffResultID != nil && selectionSummary.tableCount > 0 && !prodBlocked && !applying && !comparing && !snapshotExecuted
    }

    var body: some View {
        VStack(spacing: 0) {
            // 操作控制条（选对比表范围 + 开始对比 + 执行已选同步）
            HStack(spacing: 10) {
                Button {
                    showScopePickerPopover.toggle()
                } label: {
                    if loadingScopeTables {
                        HStack(spacing: 5) {
                            ProgressView().controlSize(.small)
                            Text("扫描表清单...")
                        }
                    } else if scopeTables.isEmpty {
                        Label("对比范围：全部共有表", systemImage: "tablecells")
                    } else {
                        Label("对比范围：已选 \(selectedScopeTableNames.count) / \(scopeTables.count) 表", systemImage: "checklist")
                    }
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(srcConn == nil || dstConn == nil || sourceSchema.isEmpty || targetSchema.isEmpty)
                .popover(isPresented: $showScopePickerPopover, arrowEdge: .bottom) {
                    scopePickerPopoverContent
                }

                if !maskRules.isEmpty {
                    Label("已套用 \(maskRules.count) 条脱敏规则对比", systemImage: "eye.slash")
                        .font(.caption)
                        .foregroundStyle(.blue)
                }

                if let reason = compareDisabledReason, !comparing, !applying {
                    HStack(spacing: 6) {
                        if loadingSchemas {
                            ProgressView().controlSize(.mini)
                        } else {
                            Image(systemName: "info.circle")
                                .font(.caption)
                                .foregroundStyle(.orange)
                        }
                        Text(reason)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        if !scopeTables.isEmpty && !scopeTables.contains(where: \.checked) {
                            Button("全选参与对比") {
                                for i in scopeTables.indices {
                                    scopeTables[i].checked = true
                                }
                            }
                            .buttonStyle(.link)
                            .font(.caption)
                        }
                    }
                }

                Spacer()

                if comparing {
                    Button(role: .destructive) {
                        Task { await cancelCompare() }
                    } label: {
                        Label("取消对比", systemImage: "stop.circle")
                    }
                    .buttonStyle(.bordered)
                } else {
                    Button {
                        Task { await runDataCompare() }
                    } label: {
                        Label(diffTables.isEmpty ? "开始数据对比" : "重新对比数据", systemImage: "arrow.left.arrow.right.square")
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(!canCompare)
                }

                if diffResultID != nil && diffTableCount > 0 {
                    let sum = selectionSummary
                    Button {
                        requestApplySelected()
                    } label: {
                        Label(
                            applying ? "同步中..." : (snapshotExecuted ? "已执行（请重新对比）" : "同步已选 (\(sum.tableCount) 表 · \(sum.rowCount) 条)"),
                            systemImage: snapshotExecuted ? "checkmark.circle" : "play.fill"
                        )
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(sum.deleteCount > 0 ? .orange : .green)
                    .disabled(!canApplySelected)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 9)
            .background(Color(nsColor: .controlBackgroundColor))

            // 实时对比进度条
            if comparing, let prog = compareProgress {
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 10) {
                        ProgressView().controlSize(.small)
                        Text(prog.currentTable?.isEmpty == false
                            ? "正在对比表「\(prog.currentTable!)」（\(prog.scannedTables) / \(max(1, prog.totalTables))）..."
                            : "正在读取元数据并规划数据分片...")
                            .font(.caption.weight(.medium))
                        Spacer()
                        Text("已发现差异：+\(prog.totalInserts) 新增 · ~\(prog.totalUpdates) 修改 · -\(prog.totalDeletes) 删除")
                            .font(.system(.caption2, design: .monospaced))
                            .foregroundStyle(.secondary)
                    }
                    ProgressView(value: min(100, max(0, prog.progressPct)), total: 100)
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background(Color.blue.opacity(0.07))
            }

            if let err = errorMsg {
                HStack(spacing: 8) {
                    Image(systemName: "xmark.circle.fill").foregroundStyle(.red)
                    Text(err).font(.caption).foregroundStyle(.red).textSelection(.enabled)
                    Spacer()
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 7)
                .background(Color.red.opacity(0.08))
            }

            if let snap = activeApplySnapshot, snapshotExecuted {
                HStack(spacing: 10) {
                    Image(systemName: snap.status == "DONE" ? "checkmark.circle.fill" : (snap.status == "RUNNING" ? "clock.fill" : "exclamationmark.triangle.fill"))
                        .foregroundStyle(snap.status == "DONE" ? .green : (snap.status == "RUNNING" ? .blue : .orange))
                    Text(snap.status == "RUNNING"
                        ? "正在同步已选数据：已完成 \(snap.doneTables) / \(snap.totalTables) 表..."
                        : "本轮数据同步已执行（新增 \(snap.insertedRows) · 修改 \(snap.updatedRows) · 删除 \(snap.deletedRows)），当前旧对比快照已锁定以防误重复执行。")
                        .font(.caption.weight(.medium))
                    Spacer()
                    Button("查看执行进度") {
                        showApplyProgressSheet = true
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)

                    if snap.isFinished {
                        Button {
                            Task { await runDataCompare() }
                        } label: {
                            Label("刷新重新对比", systemImage: "arrow.clockwise")
                        }
                        .buttonStyle(.borderedProminent)
                        .controlSize(.small)
                    }
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background((snap.status == "DONE" ? Color.green : (snap.status == "RUNNING" ? Color.blue : Color.orange)).opacity(0.10))
            }

            Divider()

            // 主工作区：左「表级数据差异勾选」+ 右「当前表逐行字段差异高亮对照」
            if diffResultID == nil && !comparing {
                ContentUnavailableView {
                    Label("先对比数据差异，再精准勾选同步", systemImage: "tablecells.badge.ellipsis")
                } description: {
                    Text("选好源库、目标库及对比表范围后点击「开始数据对比」。\n对比完成后可逐表、逐条查看新增 / 修改 / 删除的数据行及具体变化字段，按需勾选后再执行同步；大表自动走分片摘要短路，避免内存溢出。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                HSplitView {
                    tableListPane
                        .frame(minWidth: 270, idealWidth: 315, maxWidth: 400)
                    rowDetailPane
                        .frame(minWidth: 560, maxWidth: .infinity)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .onChange(of: srcConn?.id) { _, _ in resetDiffState() }
        .onChange(of: dstConn?.id) { _, _ in resetDiffState() }
        .onChange(of: sourceSchema) { _, _ in resetDiffState() }
        .onChange(of: targetSchema) { _, _ in resetDiffState() }
        .onDisappear {
            compareStreamTask?.cancel()
            applyStreamTask?.cancel()
        }
        .sheet(isPresented: $showApplyProgressSheet) {
            if let snap = activeApplySnapshot {
                DataApplyProgressSheetView(
                    snapshot: snap,
                    isCancelling: cancellingApply,
                    onCancelRun: {
                        Task { await cancelActiveApplyRun() }
                    },
                    onClose: {
                        showApplyProgressSheet = false
                    },
                    onRefreshAndRecompare: {
                        showApplyProgressSheet = false
                        Task { await runDataCompare() }
                    }
                )
            }
        }
        .confirmationDialog(
            "确认将已选数据同步到目标库「\(dstConn?.name ?? "").\(targetSchema)」？",
            isPresented: $showApplyConfirm,
            titleVisibility: .visible
        ) {
            let sum = selectionSummary
            Button("确认开始同步", role: sum.deleteCount > 0 ? .destructive : nil) {
                Task { await runApplyAsync(prodUnlockToken: "") }
            }
            Button("取消", role: .cancel) {}
        } message: {
            let sum = selectionSummary
            Text("本次将同步 \(sum.tableCount) 张表，共 \(sum.rowCount) 条记录（新增 \(sum.insertCount) · 修改 \(sum.updateCount) · 删除 \(sum.deleteCount)）。")
        }
        .alert(
            "包含目标库删除记录，确认全选所有差异？",
            isPresented: $showSelectAllWithDeleteAlert
        ) {
            Button("确认全选（含删除记录）", role: .destructive) {
                selectAllRowsAcrossTables(includeDelete: true)
            }
            Button("仅选新增与修改") {
                selectAllRowsAcrossTables(includeDelete: false)
            }
            Button("取消", role: .cancel) {}
        } message: {
            let totalDel = diffTables.reduce(Int64(0)) { $0 + $1.deleteCount }
            Text("检测到 \(totalDel) 条仅目标库存在的记录（勾选后同步将从目标库删除这些行）。是否确认全部勾选？")
        }
    }

    // MARK: - 对比范围选择 Popover

    private var scopePickerPopoverContent: some View {
        let q = scopeSearch.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let filtered = q.isEmpty ? scopeTables : scopeTables.filter { $0.tableName.lowercased().contains(q) }
        return VStack(spacing: 0) {
            HStack {
                Text("选择参与数据对比的表")
                    .font(.headline)
                Spacer()
                Button("刷新") { onRefreshScopeTables() }
                    .buttonStyle(.bordered)
                    .controlSize(.mini)
            }
            .padding(12)

            HStack(spacing: 6) {
                Image(systemName: "magnifyingglass").font(.caption).foregroundStyle(.secondary)
                TextField("筛选表名...", text: $scopeSearch)
                    .textFieldStyle(.plain)
                    .font(.callout)
                Spacer()
                Button("全选") {
                    for i in scopeTables.indices { scopeTables[i].checked = true }
                }.buttonStyle(.link).font(.caption)
                Text("·").foregroundStyle(.tertiary)
                Button("选安全") {
                    for i in scopeTables.indices { scopeTables[i].checked = scopeTables[i].riskLevel == .safe }
                }.buttonStyle(.link).font(.caption)
                Text("·").foregroundStyle(.tertiary)
                Button("全不选") {
                    for i in scopeTables.indices { scopeTables[i].checked = false }
                }.buttonStyle(.link).font(.caption)
            }
            .padding(.horizontal, 12)
            .padding(.bottom, 8)

            Divider()

            if scopeTables.isEmpty {
                Text("暂无表清单，点击「刷新」加载。")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .padding(24)
            } else {
                ScrollView {
                    LazyVStack(spacing: 0) {
                        ForEach(filtered) { tbl in
                            if let realIdx = scopeTables.firstIndex(where: { $0.id == tbl.id }) {
                                HStack(spacing: 8) {
                                    Toggle("", isOn: $scopeTables[realIdx].checked)
                                        .labelsHidden()
                                    Text(tbl.tableName)
                                        .font(.system(.callout, design: .monospaced))
                                        .lineLimit(1)
                                    Spacer()
                                    Text(tbl.riskLevel.label)
                                        .font(.caption2.weight(.semibold))
                                        .foregroundStyle(tbl.riskLevel.color)
                                        .padding(.horizontal, 5)
                                        .padding(.vertical, 1)
                                        .background(tbl.riskLevel.color.opacity(0.14), in: Capsule())
                                }
                                .padding(.horizontal, 12)
                                .padding(.vertical, 5)
                                Divider()
                            }
                        }
                    }
                }
                .frame(height: 280)
            }
        }
        .frame(width: 360)
    }

    // MARK: - 左栏：表级数据差异勾选列表

    private var tableListPane: some View {
        VStack(spacing: 0) {
            VStack(spacing: 8) {
                HStack(spacing: 6) {
                    Image(systemName: "magnifyingglass").font(.caption).foregroundStyle(.secondary)
                    TextField("搜索表名...", text: $tableSearch)
                        .textFieldStyle(.plain)
                        .font(.callout)
                    if !tableSearch.isEmpty {
                        Button { tableSearch = "" } label: {
                            Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary)
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.horizontal, 8)
                .padding(.vertical, 5)
                .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.primary.opacity(0.10), lineWidth: 1))

                Picker("表筛选", selection: $tableFilter) {
                    Text("有差异 (\(diffTableCount))").tag(TableFilter.diffOnly)
                    Text("全部 (\(diffTables.count))").tag(TableFilter.all)
                }
                .pickerStyle(.segmented)
                .labelsHidden()

                HStack(spacing: 4) {
                    Text("已选 \(selectionSummary.tableCount) 表")
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button("全选(含删)") { requestSelectAllAcrossTables() }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(diffTableCount == 0)
                    Text("·").foregroundStyle(.tertiary)
                    Button("选增改") { selectAllRowsAcrossTables(includeDelete: false) }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(diffTableCount == 0)
                    Text("·").foregroundStyle(.tertiary)
                    Button("全不选") { unselectAllAcrossTables() }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(diffTableCount == 0)
                }
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            if visibleTables.isEmpty {
                ContentUnavailableView {
                    Label(
                        diffTableCount == 0 ? "所有表数据完全一致" : "无匹配表",
                        systemImage: diffTableCount == 0 ? "checkmark.seal.fill" : "line.3.horizontal.decrease.circle"
                    )
                } description: {
                    Text(diffTableCount == 0 ? "源库与目标库所对比的表数据完全对等，无需同步。" : "切换上方筛选或清空搜索词。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                List(visibleTables, selection: $selectedTableName) { tbl in
                    tableDiffRow(tbl)
                        .tag(tbl.tableName)
                }
                .listStyle(.inset)
            }
        }
    }

    private func tableDiffRow(_ tbl: DataDiffTable) -> some View {
        let checkSymbol: String = {
            if fullTableModeNames.contains(tbl.tableName) { return "checkmark.square.fill" }
            let rows = tbl.rows ?? []
            let checked = rows.filter(\.checked).count
            if checked == 0 { return "square" }
            if checked == rows.count { return "checkmark.square.fill" }
            return "minus.square.fill"
        }()

        return HStack(spacing: 8) {
            if tbl.status == "DIFF" {
                Button {
                    toggleWholeTableSelection(tableName: tbl.tableName)
                } label: {
                    Image(systemName: checkSymbol)
                        .font(.callout)
                        .foregroundStyle(checkSymbol == "square" ? Color.secondary : Color.accentColor)
                }
                .buttonStyle(.plain)
                .frame(width: 18)
                .help("勾选或取消整张表的数据变更")
            } else if tbl.status == "SAME" {
                Image(systemName: "checkmark.circle.fill")
                    .font(.callout)
                    .foregroundStyle(.green.opacity(0.75))
                    .frame(width: 18)
            } else {
                Image(systemName: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.orange)
                    .frame(width: 18)
            }

            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(tbl.tableName)
                        .font(.system(.callout, design: .monospaced).weight(.medium))
                        .lineLimit(1)
                    Spacer()
                    tableStatusBadge(tbl)
                }

                HStack(spacing: 6) {
                    if tbl.status == "DIFF" {
                        HStack(spacing: 5) {
                            if tbl.insertCount > 0 {
                                Text("+\(tbl.insertCount)").foregroundStyle(.green)
                            }
                            if tbl.updateCount > 0 {
                                Text("~\(tbl.updateCount)").foregroundStyle(.orange)
                            }
                            if tbl.deleteCount > 0 {
                                Text("-\(tbl.deleteCount)").foregroundStyle(.red)
                            }
                        }
                        .font(.system(.caption2, design: .monospaced).weight(.semibold))
                    } else {
                        Text(tbl.reason ?? "数据一致")
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }

                    Spacer()

                    if tbl.status == "DIFF" {
                        if fullTableModeNames.contains(tbl.tableName) {
                            Text("整表分片")
                                .font(.caption2.weight(.semibold))
                                .foregroundStyle(.purple)
                        } else {
                            let rows = tbl.rows ?? []
                            let checked = rows.filter(\.checked).count
                            Text("\(checked)/\(rows.count)\(tbl.rowsTruncated ? "+" : "")")
                                .font(.system(.caption2, design: .monospaced))
                                .foregroundStyle(checked > 0 ? Color.accentColor : Color.secondary)
                        }
                    }
                }
            }
        }
        .padding(.vertical, 3)
    }

    @ViewBuilder
    private func tableStatusBadge(_ tbl: DataDiffTable) -> some View {
        switch tbl.status {
        case "DIFF":
            Text(tbl.rowsTruncated ? "大表差异" : "有差异")
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.orange)
                .padding(.horizontal, 6)
                .padding(.vertical, 1)
                .background(Color.orange.opacity(0.14), in: Capsule())
        case "SAME":
            Text("一致")
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.green)
                .padding(.horizontal, 6)
                .padding(.vertical, 1)
                .background(Color.green.opacity(0.14), in: Capsule())
        case "NO_PK":
            Text("无主键")
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.orange)
                .padding(.horizontal, 6)
                .padding(.vertical, 1)
                .background(Color.orange.opacity(0.14), in: Capsule())
        default:
            Text("跳过")
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.red)
                .padding(.horizontal, 6)
                .padding(.vertical, 1)
                .background(Color.red.opacity(0.14), in: Capsule())
        }
    }

    // MARK: - 右栏：当前选中表的逐行数据差异高亮对照表

    @ViewBuilder
    private var rowDetailPane: some View {
        if let tblIdx = selectedTableIndex {
            let tbl = diffTables[tblIdx]
            let allRows = tbl.rows ?? []
            let filteredRows = filterRows(allRows)
            let isFullTableMode = fullTableModeNames.contains(tbl.tableName)

            VStack(spacing: 0) {
                // 表头概览 + 筛选
                VStack(spacing: 9) {
                    HStack(spacing: 10) {
                        Image(systemName: "tablecells")
                            .font(.title3)
                            .foregroundStyle(tbl.status == "DIFF" ? .orange : (tbl.status == "SAME" ? .green : .red))
                        VStack(alignment: .leading, spacing: 2) {
                            HStack(spacing: 8) {
                                Text(tbl.tableName)
                                    .font(.system(.title3, design: .monospaced).bold())
                                tableStatusBadge(tbl)
                                if let pk = tbl.primaryKey, !pk.isEmpty {
                                    Text("PK: \(pk.joined(separator: ", "))")
                                        .font(.system(.caption2, design: .monospaced))
                                        .foregroundStyle(.secondary)
                                }
                            }
                            Text("源表 \(tbl.srcRowCount) 行 · 目标表 \(tbl.dstRowCount) 行 · 新增 \(tbl.insertCount) · 修改 \(tbl.updateCount) · 删除 \(tbl.deleteCount)")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        Spacer()

                        if tbl.status == "DIFF" && !isFullTableMode {
                            HStack(spacing: 6) {
                                Button("全选本表") { setTableRowsChecked(tblIdx, mode: .all) }
                                    .buttonStyle(.bordered)
                                    .controlSize(.small)
                                Button("仅选增改") { setTableRowsChecked(tblIdx, mode: .insertUpdateOnly) }
                                    .buttonStyle(.bordered)
                                    .controlSize(.small)
                                Button("全不选") { setTableRowsChecked(tblIdx, mode: .none) }
                                    .buttonStyle(.bordered)
                                    .controlSize(.small)
                            }
                        }
                    }

                    // 大表截断提示与整表分片模式切换
                    if tbl.status == "DIFF" && tbl.rowsTruncated {
                        HStack(spacing: 10) {
                            Image(systemName: "info.circle.fill").foregroundStyle(.blue)
                            Text("该表共 \(tbl.totalDiffCount) 条差异，当前已展开前 \(allRows.count) 条样本（防大表内存溢出）：")
                                .font(.caption)
                            Spacer()
                            Toggle("改为整表分片同步全部差异", isOn: Binding(
                                get: { fullTableModeNames.contains(tbl.tableName) },
                                set: { enabled in
                                    if enabled {
                                        fullTableModeNames.insert(tbl.tableName)
                                    } else {
                                        fullTableModeNames.remove(tbl.tableName)
                                    }
                                }
                            ))
                            .toggleStyle(.checkbox)
                            .font(.caption.weight(.medium))

                            if isFullTableMode {
                                Toggle("含删除多余行", isOn: Binding(
                                    get: { fullTableAllowDeleteNames.contains(tbl.tableName) },
                                    set: { enabled in
                                        if enabled {
                                            fullTableAllowDeleteNames.insert(tbl.tableName)
                                        } else {
                                            fullTableAllowDeleteNames.remove(tbl.tableName)
                                        }
                                    }
                                ))
                                .toggleStyle(.checkbox)
                                .font(.caption)
                                .foregroundStyle(.red)
                            }
                        }
                        .padding(.horizontal, 10)
                        .padding(.vertical, 6)
                        .background(Color.blue.opacity(0.08), in: RoundedRectangle(cornerRadius: 6))
                    }

                    if tbl.status == "DIFF" {
                        HStack(spacing: 12) {
                            Picker("操作筛选", selection: $rowOpFilter) {
                                Text("全部 (\(allRows.count))").tag(RowOpFilter.all)
                                Text("新增 (\(allRows.filter { $0.op == "INSERT" }.count))").tag(RowOpFilter.insert)
                                Text("修改 (\(allRows.filter { $0.op == "UPDATE" }.count))").tag(RowOpFilter.update)
                                Text("删除 (\(allRows.filter { $0.op == "DELETE" }.count))").tag(RowOpFilter.delete)
                            }
                            .pickerStyle(.segmented)
                            .labelsHidden()
                            .frame(maxWidth: 420)

                            HStack(spacing: 6) {
                                Image(systemName: "magnifyingglass").font(.caption).foregroundStyle(.secondary)
                                TextField("按主键或字段值搜索...", text: $rowSearch)
                                    .textFieldStyle(.plain)
                                    .font(.caption)
                                if !rowSearch.isEmpty {
                                    Button { rowSearch = "" } label: {
                                        Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary)
                                    }
                                    .buttonStyle(.plain)
                                }
                            }
                            .padding(.horizontal, 8)
                            .padding(.vertical, 4)
                            .frame(maxWidth: 220)
                            .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                            .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.primary.opacity(0.10), lineWidth: 1))

                            Spacer()
                        }
                    }
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 10)
                .background(Color(nsColor: .controlBackgroundColor))

                Divider()

                if tbl.status != "DIFF" {
                    ContentUnavailableView {
                        Label(
                            tbl.status == "SAME" ? "数据完全一致" : "无法按行展示数据差异",
                            systemImage: tbl.status == "SAME" ? "checkmark.seal.fill" : "exclamationmark.triangle"
                        )
                    } description: {
                        Text(tbl.reason ?? "该表源库与目标库数据完全一致。")
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if filteredRows.isEmpty {
                    ContentUnavailableView {
                        Label("当前筛选条件下无差异行", systemImage: "line.3.horizontal.decrease.circle")
                    } description: {
                        Text("切换上方操作类型筛选或清空搜索词。")
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    rowComparisonTable(tblIdx: tblIdx, tbl: tbl, rows: filteredRows, isFullTableMode: isFullTableMode)
                }
            }
        } else {
            ContentUnavailableView {
                Label("请选择左侧数据表", systemImage: "tablecells")
            } description: {
                Text("点击左侧任意有差异的数据表，即可逐行核对新增、修改与删除记录并按需勾选。")
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func rowComparisonTable(tblIdx: Int, tbl: DataDiffTable, rows: [DataDiffRow], isFullTableMode: Bool) -> some View {
        let cols = tbl.columns ?? []
        let pkSet = Set(tbl.primaryKey ?? [])
        let dataCols = cols.filter { !pkSet.contains($0) }
        let totalWidth = max(720, CGFloat(38 + 60 + 160 + dataCols.count * 165))

        return ScrollView([.horizontal, .vertical]) {
            LazyVStack(alignment: .leading, spacing: 0, pinnedViews: [.sectionHeaders]) {
                Section {
                    ForEach(rows) { row in
                        if let rowIdx = diffTables[tblIdx].rows?.firstIndex(where: { $0.id == row.id }) {
                            rowDiffGridRow(
                                row: row,
                                checkedBinding: Binding(
                                    get: { diffTables[tblIdx].rows?[rowIdx].checked ?? false },
                                    set: { newVal in
                                        diffTables[tblIdx].rows?[rowIdx].checked = newVal
                                    }
                                ),
                                dataCols: dataCols,
                                isFullTableMode: isFullTableMode
                            )
                            Divider()
                        }
                    }
                } header: {
                    HStack(spacing: 0) {
                        gridHeaderCell("选", width: 38, alignment: .center)
                        gridHeaderCell("操作", width: 60, alignment: .center)
                        gridHeaderCell("主键", width: 160)
                        ForEach(dataCols, id: \.self) { col in
                            gridHeaderCell(col, width: 165)
                        }
                    }
                    .frame(height: 30)
                    .background(Color(nsColor: .controlBackgroundColor))
                    .overlay(alignment: .bottom) { Divider() }
                }
            }
            .frame(minWidth: totalWidth, alignment: .leading)
        }
        .background(Color(nsColor: .textBackgroundColor))
    }

    private func rowDiffGridRow(row: DataDiffRow, checkedBinding: Binding<Bool>, dataCols: [String], isFullTableMode: Bool) -> some View {
        let rowTint: Color = {
            switch row.op {
            case "INSERT": return Color.green.opacity(0.06)
            case "UPDATE": return Color.orange.opacity(0.06)
            case "DELETE": return Color.red.opacity(0.06)
            default: return Color.clear
            }
        }()

        return HStack(alignment: .center, spacing: 0) {
            Group {
                if isFullTableMode {
                    Image(systemName: "checkmark.square.fill")
                        .font(.caption)
                        .foregroundStyle(.purple.opacity(0.75))
                        .help("已选择整表分片同步全部差异")
                } else {
                    Toggle("", isOn: checkedBinding)
                        .labelsHidden()
                }
            }
            .frame(width: 38, alignment: .center)

            opPill(row.op)
                .frame(width: 60, alignment: .center)

            HStack(spacing: 4) {
                Image(systemName: "key.fill")
                    .font(.caption2)
                    .foregroundStyle(.orange)
                Text(row.pkDisplay)
                    .font(.system(.caption, design: .monospaced).weight(.semibold))
                    .lineLimit(2)
                    .textSelection(.enabled)
            }
            .padding(.horizontal, 8)
            .frame(width: 160, alignment: .leading)

            ForEach(dataCols, id: \.self) { col in
                dataDiffCell(
                    op: row.op,
                    changed: row.isColumnChanged(col),
                    srcVal: row.sourceValues?[col],
                    dstVal: row.targetValues?[col],
                    width: 165
                )
            }
        }
        .padding(.vertical, 6)
        .background(rowTint)
    }

    private func dataDiffCell(op: String, changed: Bool, srcVal: String?, dstVal: String?, width: CGFloat) -> some View {
        Group {
            if op == "INSERT" {
                Text(srcVal ?? "NULL")
                    .font(.system(.caption, design: .monospaced))
                    .foregroundStyle(.green)
                    .lineLimit(2)
                    .textSelection(.enabled)
            } else if op == "DELETE" {
                Text(dstVal ?? "NULL")
                    .font(.system(.caption, design: .monospaced))
                    .foregroundStyle(.red)
                    .strikethrough(true, color: .red.opacity(0.6))
                    .lineLimit(2)
                    .textSelection(.enabled)
            } else if changed {
                VStack(alignment: .leading, spacing: 2) {
                    Text("目标: \(dstVal ?? "NULL")")
                        .font(.system(size: 11, design: .monospaced))
                        .foregroundStyle(.secondary)
                        .strikethrough(true, color: .secondary.opacity(0.6))
                        .lineLimit(1)
                    Text("源库: \(srcVal ?? "NULL")")
                        .font(.system(size: 11, weight: .semibold, design: .monospaced))
                        .foregroundStyle(.orange)
                        .lineLimit(1)
                }
                .padding(.horizontal, 5)
                .padding(.vertical, 2)
                .background(Color.orange.opacity(0.14), in: RoundedRectangle(cornerRadius: 4))
                .textSelection(.enabled)
            } else {
                Text(srcVal ?? dstVal ?? "NULL")
                    .font(.system(.caption, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
        }
        .padding(.horizontal, 8)
        .frame(width: width, alignment: .leading)
    }

    private func gridHeaderCell(_ title: String, width: CGFloat, alignment: Alignment = .leading) -> some View {
        Text(title)
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, 8)
            .frame(width: width, alignment: alignment)
            .lineLimit(1)
    }

    private func opPill(_ op: String) -> some View {
        let (label, color): (String, Color) = {
            switch op {
            case "INSERT": return ("新增", .green)
            case "UPDATE": return ("修改", .orange)
            case "DELETE": return ("删除", .red)
            default: return (op, .secondary)
            }
        }()
        return Text(label)
            .font(.caption2.weight(.semibold))
            .foregroundStyle(color)
            .padding(.horizontal, 6)
            .padding(.vertical, 1)
            .background(color.opacity(0.14), in: Capsule())
    }

    // MARK: - Selection Helpers

    private enum TableSelectMode { case all, insertUpdateOnly, none }

    private func filterRows(_ rows: [DataDiffRow]) -> [DataDiffRow] {
        let q = rowSearch.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return rows.filter { row in
            switch rowOpFilter {
            case .all: break
            case .insert: if row.op != "INSERT" { return false }
            case .update: if row.op != "UPDATE" { return false }
            case .delete: if row.op != "DELETE" { return false }
            }
            if !q.isEmpty {
                if row.pkDisplay.lowercased().contains(q) { return true }
                if row.sourceValues?.values.contains(where: { $0.lowercased().contains(q) }) == true { return true }
                if row.targetValues?.values.contains(where: { $0.lowercased().contains(q) }) == true { return true }
                return false
            }
            return true
        }
    }

    private func toggleWholeTableSelection(tableName: String) {
        guard let idx = diffTables.firstIndex(where: { $0.tableName == tableName }) else { return }
        if fullTableModeNames.contains(tableName) {
            fullTableModeNames.remove(tableName)
            setTableRowsChecked(idx, mode: .none)
            return
        }
        let rows = diffTables[idx].rows ?? []
        let hasChecked = rows.contains(where: \.checked)
        if hasChecked {
            setTableRowsChecked(idx, mode: .none)
        } else {
            let hasNonDelete = rows.contains { $0.op != "DELETE" }
            setTableRowsChecked(idx, mode: hasNonDelete ? .insertUpdateOnly : .all)
        }
    }

    private func setTableRowsChecked(_ tblIdx: Int, mode: TableSelectMode) {
        guard var rows = diffTables[tblIdx].rows else { return }
        for i in rows.indices {
            switch mode {
            case .all: rows[i].checked = true
            case .insertUpdateOnly: rows[i].checked = rows[i].op != "DELETE"
            case .none: rows[i].checked = false
            }
        }
        diffTables[tblIdx].rows = rows
    }

    private func requestSelectAllAcrossTables() {
        let hasDeletes = diffTables.contains { $0.deleteCount > 0 }
        if hasDeletes {
            showSelectAllWithDeleteAlert = true
        } else {
            selectAllRowsAcrossTables(includeDelete: true)
        }
    }

    private func selectAllRowsAcrossTables(includeDelete: Bool) {
        for i in diffTables.indices where diffTables[i].status == "DIFF" {
            setTableRowsChecked(i, mode: includeDelete ? .all : .insertUpdateOnly)
        }
        state.showToast(includeDelete ? "已全选全部差异数据（含删除）" : "已勾选全部新增与修改数据")
    }

    private func unselectAllAcrossTables() {
        fullTableModeNames.removeAll()
        fullTableAllowDeleteNames.removeAll()
        for i in diffTables.indices {
            setTableRowsChecked(i, mode: .none)
        }
    }

    private func resetDiffState() {
        compareStreamTask?.cancel()
        applyStreamTask?.cancel()
        comparing = false
        compareProgress = nil
        diffResultID = nil
        diffTables = []
        fullTableModeNames.removeAll()
        fullTableAllowDeleteNames.removeAll()
        selectedTableName = nil
        snapshotExecuted = false
        activeApplySnapshot = nil
        errorMsg = nil
    }

    // MARK: - API Calls

    private func runDataCompare() async {
        guard let s = srcConn, let d = dstConn, canCompare else { return }
        comparing = true
        errorMsg = nil
        snapshotExecuted = false
        activeApplySnapshot = nil
        diffTables = []
        diffResultID = nil
        fullTableModeNames.removeAll()
        fullTableAllowDeleteNames.removeAll()
        compareStreamTask?.cancel()

        do {
            let initProg = try await state.api.startDataDiffAnalyze(
                srcConnID: s.id,
                dstConnID: d.id,
                srcSchema: sourceSchema,
                dstSchema: targetSchema,
                tables: scopeTables.isEmpty ? [] : selectedScopeTableNames,
                maxRowsPerTable: 500,
                maskRules: maskRules
            )
            compareProgress = initProg

            compareStreamTask = Task {
                do {
                    for try await prog in state.api.streamDataDiffEvents(diffID: initProg.diffID) {
                        await MainActor.run {
                            self.compareProgress = prog
                        }
                        if prog.isFinished {
                            if prog.status == "DONE" {
                                let full = try await state.api.getDataDiffResult(diffID: prog.diffID)
                                await MainActor.run {
                                    self.diffResultID = full.diffID
                                    self.diffTables = full.tables ?? []
                                    self.tableFilter = self.diffTables.contains(where: { $0.status == "DIFF" }) ? .diffOnly : .all
                                    self.selectedTableName = self.visibleTables.first?.tableName ?? self.diffTables.first?.tableName
                                    self.rowOpFilter = .all
                                    self.comparing = false
                                }
                            } else {
                                await MainActor.run {
                                    if let err = prog.error, !err.isEmpty {
                                        self.errorMsg = err
                                    }
                                    self.comparing = false
                                }
                            }
                        }
                    }
                } catch {
                    await MainActor.run {
                        self.errorMsg = error.localizedDescription
                        self.comparing = false
                    }
                }
            }
        } catch {
            comparing = false
            errorMsg = error.localizedDescription
        }
    }

    private func cancelCompare() async {
        guard let diffID = compareProgress?.diffID else { return }
        try? await state.api.cancelDataDiff(diffID: diffID)
    }

    private func buildApplySelections() -> [DataDiffTableSelectionPayload] {
        var sels: [DataDiffTableSelectionPayload] = []
        for tbl in diffTables where tbl.status == "DIFF" {
            if fullTableModeNames.contains(tbl.tableName) {
                sels.append(DataDiffTableSelectionPayload(
                    tableName: tbl.tableName,
                    mode: "full_table",
                    rowIDs: [],
                    allowDelete: fullTableAllowDeleteNames.contains(tbl.tableName)
                ))
            } else {
                let ids = (tbl.rows ?? []).filter(\.checked).map(\.id)
                if !ids.isEmpty {
                    sels.append(DataDiffTableSelectionPayload(
                        tableName: tbl.tableName,
                        mode: "rows",
                        rowIDs: ids,
                        allowDelete: false
                    ))
                }
            }
        }
        return sels
    }

    private func requestApplySelected() {
        guard canApplySelected, let dst = dstConn else { return }
        let sum = selectionSummary
        if dst.envTag == .prod {
            let detail = "向生产库「\(dst.name).\(targetSchema)」精准同步 \(sum.tableCount) 张表，共 \(sum.rowCount) 条记录（新增 \(sum.insertCount) · 修改 \(sum.updateCount) · 删除 \(sum.deleteCount)）。"
            state.requestProdUnlock(
                targetConn: dst,
                actionCode: "data_diff_apply",
                actionTitle: "执行精准数据同步",
                detailSummary: detail,
                hasDangerousOps: sum.deleteCount > 0 || sum.fullTableCount > 0
            ) { unlockToken in
                Task { await runApplyAsync(prodUnlockToken: unlockToken) }
            }
        } else {
            showApplyConfirm = true
        }
    }

    private func runApplyAsync(prodUnlockToken: String) async {
        guard let diffID = diffResultID else { return }
        let sels = buildApplySelections()
        guard !sels.isEmpty else { return }

        applying = true
        cancellingApply = false
        errorMsg = nil
        applyStreamTask?.cancel()

        do {
            let initSnap = try await state.api.startDataDiffApplyAsync(
                diffID: diffID,
                selections: sels,
                prodUnlockToken: prodUnlockToken
            )
            snapshotExecuted = true
            activeApplySnapshot = initSnap
            showApplyProgressSheet = true

            applyStreamTask = Task {
                do {
                    for try await snap in state.api.streamDataApplyEvents(runID: initSnap.runID) {
                        await MainActor.run {
                            self.activeApplySnapshot = snap
                            if snap.isFinished {
                                self.applying = false
                                self.cancellingApply = false
                            }
                        }
                        if snap.isFinished {
                            await state.refreshAll()
                        }
                    }
                } catch {
                    await MainActor.run {
                        self.applying = false
                        self.cancellingApply = false
                    }
                }
            }
        } catch {
            applying = false
            errorMsg = error.localizedDescription
        }
    }

    private func cancelActiveApplyRun() async {
        guard let runID = activeApplySnapshot?.runID else { return }
        cancellingApply = true
        try? await state.api.cancelDataApplyRun(runID: runID)
    }
}
