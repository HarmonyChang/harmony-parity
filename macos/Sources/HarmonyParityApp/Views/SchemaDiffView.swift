import AppKit
import SwiftUI
import UniformTypeIdentifiers

struct SchemaDiffView: View {
    @Bindable var state: AppState

    enum TableFilter: String, CaseIterable, Identifiable {
        case diffOnly = "差异表"
        case add = "新增"
        case modify = "修改"
        case drop = "删除"
        case all = "全部"

        var id: String { rawValue }
    }

    enum DetailTab: String, CaseIterable, Identifiable {
        case columns = "字段对比"
        case indexesAndFKs = "索引与外键"
        case ddlCompare = "建表 DDL 对照"
        case tableSQL = "本表 SQL"

        var id: String { rawValue }
    }

    @State private var sourceConnID: String = ""
    @State private var targetConnID: String = ""
    @State private var sourceSchemas: [String] = []
    @State private var targetSchemas: [String] = []
    @State private var sourceSchema: String = ""
    @State private var targetSchema: String = ""

    @State private var ignoreAutoInc: Bool = true
    @State private var ignoreComments: Bool = false
    @State private var ignoreCollation: Bool = false

    @State private var tableFilter: TableFilter = .diffOnly
    @State private var tableSearch: String = ""
    @State private var selectedTableName: String?
    @State private var detailTab: DetailTab = .columns
    @State private var onlyChangedColumns: Bool = false

    @State private var analyzing: Bool = false
    @State private var applying: Bool = false
    @State private var snapshotExecuted: Bool = false
    @State private var showSQLSummarySheet: Bool = false
    @State private var showApplyConfirm: Bool = false
    @State private var showApplyProgressSheet: Bool = false
    @State private var cancellingApply: Bool = false
    @State private var showSelectAllUnsafeAlert: Bool = false
    @State private var errorMsg: String?
    @State private var analysis: SchemaDiffAnalyzeResult?
    @State private var statements: [DDLStatement] = []
    @State private var tableDiffs: [TableDiff] = []
    @State private var activeApplySnapshot: SchemaApplySnapshot?
    @State private var applyStreamTask: Task<Void, Never>?

    private var srcConn: Connection? { state.connections.first { $0.id == sourceConnID } }
    private var dstConn: Connection? { state.connections.first { $0.id == targetConnID } }

    private var canAnalyze: Bool {
        guard let s = srcConn, let d = dstConn else { return false }
        return s.dialect == d.dialect && !(s.id == d.id && sourceSchema == targetSchema)
            && !sourceSchema.isEmpty && !targetSchema.isEmpty && !analyzing
    }

    private var selectedStatements: [DDLStatement] {
        statements.filter(\.checked)
    }

    private var selectedTableCount: Int {
        let checkedIDs = Set(selectedStatements.map(\.id))
        return tableDiffs.filter { !$0.statementIDs.isEmpty && $0.statementIDs.contains(where: { checkedIDs.contains($0) }) }.count
    }

    private var diffTableCount: Int {
        tableDiffs.filter { $0.status != "SAME" }.count
    }

    private var prodBlocked: Bool {
        guard let d = dstConn else { return true }
        return d.readOnlyLock
    }

    private var canApplySelected: Bool {
        !selectedStatements.isEmpty && !prodBlocked && !applying && !snapshotExecuted
    }

    private var visibleTables: [TableDiff] {
        let q = tableSearch.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return tableDiffs.filter { tbl in
            switch tableFilter {
            case .diffOnly:
                if tbl.status == "SAME" { return false }
            case .add:
                if tbl.status != "ADD" { return false }
            case .modify:
                if tbl.status != "MODIFY" { return false }
            case .drop:
                if tbl.status != "DROP" { return false }
            case .all:
                break
            }
            if !q.isEmpty && !tbl.tableName.lowercased().contains(q) {
                return false
            }
            return true
        }
    }

    private var selectedTable: TableDiff? {
        if let name = selectedTableName, let found = visibleTables.first(where: { $0.tableName == name }) {
            return found
        }
        return visibleTables.first
    }

    var body: some View {
        VStack(spacing: 0) {
            // 顶部标题与主操作
            HStack {
                VStack(alignment: .leading, spacing: 2) {
                    Text("数据结构对比")
                        .font(.title2.bold())
                    Text("左侧按表选择，右侧按字段属性逐项对照（类型、可空性、默认值、注释、索引与外键），确认后一键整理所选表的同步 SQL。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                HStack(spacing: 8) {
                    Button {
                        Task { await runAnalyze() }
                    } label: {
                        if analyzing {
                            HStack(spacing: 6) {
                                ProgressView().controlSize(.small)
                                Text("比对中...")
                            }
                        } else {
                            Label("开始结构对比", systemImage: "arrow.left.arrow.right.square")
                        }
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(!canAnalyze)

                    if analysis != nil && !statements.isEmpty {
                        Button {
                            showSQLSummarySheet = true
                        } label: {
                            Label("整理已选 SQL (\(selectedStatements.count))", systemImage: "doc.text.magnifyingglass")
                        }
                        .buttonStyle(.bordered)
                        .disabled(selectedStatements.isEmpty)

                        Button {
                            requestApplyExecution()
                        } label: {
                            Label(
                                applying ? "执行中..." : (snapshotExecuted ? "已执行（需重新对比）" : "执行已选"),
                                systemImage: snapshotExecuted ? "checkmark.circle" : "play.fill"
                            )
                        }
                        .buttonStyle(.bordered)
                        .disabled(!canApplySelected)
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

            // 忽略项与表状态筛选条
            HStack(spacing: 14) {
                Toggle("忽略自增当前值", isOn: $ignoreAutoInc)
                    .toggleStyle(.checkbox)
                Toggle("忽略表/列注释", isOn: $ignoreComments)
                    .toggleStyle(.checkbox)
                Toggle("忽略排序规则", isOn: $ignoreCollation)
                    .toggleStyle(.checkbox)

                Spacer()

                Picker("表筛选", selection: $tableFilter) {
                    ForEach(TableFilter.allCases) { f in
                        Text(filterLabel(f)).tag(f)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .frame(width: 360)
            }
            .font(.caption)
            .padding(.horizontal, 20)
            .padding(.vertical, 8)
            .background(Color(nsColor: .controlBackgroundColor))

            if let err = errorMsg {
                HStack(spacing: 8) {
                    Image(systemName: "xmark.circle.fill").foregroundStyle(.red)
                    Text(err).font(.caption).foregroundStyle(.red)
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
                        ? "正在执行结构变更：已完成 \(snap.appliedCount) / \(snap.totalCount) 条..."
                        : "本轮变更已执行（成功 \(snap.appliedCount) 条，失败 \(snap.failedCount) 条，跳过 \(snap.skippedCount) 条），当前对比结果已锁定以防重复执行。")
                        .font(.caption.weight(.medium))
                    Spacer()
                    Button("查看执行进度") {
                        showApplyProgressSheet = true
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)

                    if snap.isFinished {
                        Button {
                            Task { await runAnalyze() }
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

            // 主工作区：左「表级对比勾选列表」+ 右「当前选中表的字段/索引/外键/DDL 可视化对照」
            if analysis == nil {
                ContentUnavailableView {
                    Label("等待执行结构对比", systemImage: "arrow.left.arrow.right.square")
                } description: {
                    Text("在上方选好源库、目标库及对应库名，点击右上角「开始结构对比」。\n比对完成后可逐表核对每个字段的数据类型、可空性、默认值、注释与索引差异，最后一键整理所选表的变更 SQL。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                HSplitView {
                    tableListPane
                        .frame(minWidth: 270, idealWidth: 310, maxWidth: 400)
                    tableDetailPane
                        .frame(minWidth: 560, maxWidth: .infinity)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .onAppear {
            if !state.preselectedSchemaSrcID.isEmpty && sourceConnID.isEmpty {
                sourceConnID = state.preselectedSchemaSrcID
            }
        }
        .onChange(of: state.preselectedSchemaSrcID) { _, newVal in
            if !newVal.isEmpty { sourceConnID = newVal }
        }
        .onChange(of: sourceConnID) { _, newID in
            Task { await loadSchemas(for: newID, isSource: true) }
        }
        .onChange(of: targetConnID) { _, newID in
            Task { await loadSchemas(for: newID, isSource: false) }
        }
        .onDisappear {
            applyStreamTask?.cancel()
        }
        .sheet(isPresented: $showSQLSummarySheet) {
            SchemaDiffSQLSheetView(
                srcLabel: "\(srcConn?.name ?? "").\(sourceSchema)",
                dstLabel: "\(dstConn?.name ?? "").\(targetSchema)",
                selectedTableCount: selectedTableCount,
                statements: selectedStatements,
                canApplyDirectly: canApplySelected,
                onCopy: { count in
                    state.showToast("已复制 \(count) 条变更 SQL 到剪贴板")
                },
                onExported: { fileName in
                    state.showToast("已导出 SQL 脚本：\(fileName)")
                },
                onRequestApply: {
                    showSQLSummarySheet = false
                    requestApplyExecution()
                }
            )
        }
        .sheet(isPresented: $showApplyProgressSheet) {
            if let snap = activeApplySnapshot {
                SchemaApplyProgressSheetView(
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
                        Task { await runAnalyze() }
                    }
                )
            }
        }
        .confirmationDialog(
            "确认向目标库执行 \(selectedStatements.count) 条变更语句？",
            isPresented: $showApplyConfirm,
            titleVisibility: .visible
        ) {
            Button("确认执行", role: selectedStatements.contains(where: { $0.riskLevel == .dangerous }) ? .destructive : nil) {
                Task { await runApplyAsync(prodUnlockToken: "") }
            }
            Button("取消", role: .cancel) {}
        } message: {
            let dangerCnt = selectedStatements.filter { $0.riskLevel == .dangerous }.count
            Text("目标库：\(dstConn?.name ?? "").\(targetSchema)（涉及 \(selectedTableCount) 张表\(dangerCnt > 0 ? "，包含 \(dangerCnt) 条高危破坏性语句" : "")）")
        }
        .alert(
            "包含 \(unsafeStatementsForSelectAll.count) 条不安全变更，确认全选？",
            isPresented: $showSelectAllUnsafeAlert
        ) {
            Button("确认全选（含高危项）", role: .destructive) {
                selectAllForce()
            }
            Button("仅选安全项") {
                selectAllSafe()
            }
            Button("取消", role: .cancel) {}
        } message: {
            let preview = unsafeStatementsForSelectAll.prefix(5)
                .map { "[\(LocalizationHelper.ddlAction($0.action))] \($0.objectName)" }
                .joined(separator: "、")
            let suffix = unsafeStatementsForSelectAll.count > 5 ? " 等 \(unsafeStatementsForSelectAll.count) 项" : ""
            Text("检测到高危不安全项（可能导致数据丢失、锁表或执行失败）：\(preview)\(suffix)。\n\n是否仍要全部勾选？")
        }
    }

    // MARK: - 左栏：表级勾选列表

    private var tableListPane: some View {
        VStack(spacing: 0) {
            VStack(spacing: 8) {
                HStack(spacing: 6) {
                    Image(systemName: "magnifyingglass")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    TextField("搜索表名...", text: $tableSearch)
                        .textFieldStyle(.plain)
                        .font(.callout)
                    if !tableSearch.isEmpty {
                        Button { tableSearch = "" } label: {
                            Image(systemName: "xmark.circle.fill")
                                .foregroundStyle(.secondary)
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.horizontal, 8)
                .padding(.vertical, 5)
                .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.primary.opacity(0.10), lineWidth: 1))

                HStack(spacing: 4) {
                    Text("已选 \(selectedTableCount) 表 · \(selectedStatements.count) 条")
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                    Spacer()
                    Button("全选") { requestSelectAll() }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(statements.isEmpty)
                    Text("·").foregroundStyle(.tertiary)
                    Button("选安全项") { selectAllSafe() }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(statements.isEmpty)
                    Text("·").foregroundStyle(.tertiary)
                    Button("全不选") { unselectAll() }
                        .buttonStyle(.link)
                        .font(.caption)
                        .disabled(statements.isEmpty)
                }
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            if visibleTables.isEmpty {
                ContentUnavailableView {
                    Label(
                        diffTableCount == 0 ? "所有表结构完全一致" : "无匹配表",
                        systemImage: diffTableCount == 0 ? "checkmark.seal.fill" : "line.3.horizontal.decrease.circle"
                    )
                } description: {
                    Text(diffTableCount == 0 ? "源库与目标库结构完全对等，无需同步。" : "切换上方筛选标签或清空搜索词查看其余表。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                List(visibleTables, selection: $selectedTableName) { tbl in
                    tableListRow(tbl)
                        .tag(tbl.tableName)
                }
                .listStyle(.inset)
            }
        }
    }

    private func tableListRow(_ tbl: TableDiff) -> some View {
        let checkState = tableCheckState(tbl)
        return HStack(spacing: 8) {
            if tbl.status == "SAME" {
                Image(systemName: "checkmark.circle.fill")
                    .font(.callout)
                    .foregroundStyle(.green.opacity(0.75))
                    .frame(width: 18)
            } else {
                Button {
                    toggleTableSelection(tbl)
                } label: {
                    Image(systemName: checkState.symbolName)
                        .font(.callout)
                        .foregroundStyle(checkState == .none ? Color.secondary : Color.accentColor)
                }
                .buttonStyle(.plain)
                .frame(width: 18)
                .help("勾选或取消整张表的同步变更")
            }

            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(tbl.tableName)
                        .font(.system(.callout, design: .monospaced).weight(.medium))
                        .lineLimit(1)
                    Spacer()
                    statusPill(status: tbl.status, isTable: true)
                }
                HStack(spacing: 6) {
                    Text(tableChangeSummary(tbl))
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                    Spacer()
                    if !tbl.statementIDs.isEmpty {
                        let checkedCnt = checkedStatementCount(for: tbl)
                        Text("\(checkedCnt)/\(tbl.statementIDs.count)")
                            .font(.system(.caption2, design: .monospaced))
                            .foregroundStyle(checkedCnt > 0 ? Color.accentColor : Color.secondary)
                    }
                }
            }
        }
        .padding(.vertical, 3)
    }

    // MARK: - 右栏：当前选中表的精细结构对比

    @ViewBuilder
    private var tableDetailPane: some View {
        if let tbl = selectedTable {
            VStack(spacing: 0) {
                // 表头信息与标签切换
                VStack(spacing: 10) {
                    HStack(spacing: 10) {
                        Image(systemName: "tablecells")
                            .font(.title3)
                            .foregroundStyle(statusColor(tbl.status))
                        VStack(alignment: .leading, spacing: 2) {
                            HStack(spacing: 8) {
                                Text(tbl.tableName)
                                    .font(.system(.title3, design: .monospaced).bold())
                                statusPill(status: tbl.status, isTable: true)
                                if tbl.status != "SAME" && tbl.maxRisk == .dangerous {
                                    Text("含高危变更")
                                        .font(.caption2.weight(.semibold))
                                        .foregroundStyle(.red)
                                        .padding(.horizontal, 6)
                                        .padding(.vertical, 1)
                                        .background(Color.red.opacity(0.14), in: Capsule())
                                }
                            }
                            pkSummaryLine(tbl)
                        }

                        Spacer()

                        if tbl.status != "SAME" {
                            let isAnyChecked = checkedStatementCount(for: tbl) > 0
                            Button(isAnyChecked ? "取消本表勾选" : "勾选本表变更") {
                                toggleTableSelection(tbl)
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                        }
                    }

                    HStack {
                        Picker("对比视图", selection: $detailTab) {
                            ForEach(DetailTab.allCases) { tab in
                                Text(detailTabLabel(tab, for: tbl)).tag(tab)
                            }
                        }
                        .pickerStyle(.segmented)
                        .labelsHidden()
                        .frame(maxWidth: 480)

                        Spacer()

                        if detailTab == .columns {
                            Toggle("仅看差异字段", isOn: $onlyChangedColumns)
                                .toggleStyle(.checkbox)
                                .font(.caption)
                        }
                    }
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 10)
                .background(Color(nsColor: .controlBackgroundColor))

                Divider()

                switch detailTab {
                case .columns:
                    columnComparisonView(tbl)
                case .indexesAndFKs:
                    indexAndFKComparisonView(tbl)
                case .ddlCompare:
                    ddlSideBySideView(tbl)
                case .tableSQL:
                    singleTableSQLView(tbl)
                }
            }
        } else {
            ContentUnavailableView {
                Label("请选择左侧数据表", systemImage: "tablecells")
            } description: {
                Text("点击左侧任意表名即可展开字段属性、索引、外键及建表 DDL 的逐项对照。")
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    // MARK: - 视图 1：Navicat 风格字段属性逐项对照表

    private func columnComparisonView(_ tbl: TableDiff) -> some View {
        let displayedCols = onlyChangedColumns
            ? tbl.columnDiffs.filter { $0.status != "SAME" }
            : tbl.columnDiffs
        let srcPKSet = Set(tbl.sourcePK ?? [])
        let dstPKSet = Set(tbl.targetPK ?? [])

        return VStack(spacing: 0) {
            // 图例与统计栏
            HStack(spacing: 12) {
                let changedCount = tbl.columnDiffs.filter { $0.status != "SAME" }.count
                Text("共 \(tbl.columnDiffs.count) 列 · 差异 \(changedCount) 列")
                    .font(.caption.weight(.medium))
                    .foregroundStyle(.secondary)
                Spacer()
                legendDot(color: .green, text: "新增列（仅源库有）")
                legendDot(color: .orange, text: "属性变更（旧目标 -> 新源）")
                legendDot(color: .red, text: "删除列（仅目标库有）")
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 6)
            .background(Color(nsColor: .windowBackgroundColor))

            Divider()

            if displayedCols.isEmpty {
                ContentUnavailableView {
                    Label("无差异字段", systemImage: "checkmark.circle")
                } description: {
                    Text(onlyChangedColumns ? "该表所有字段属性均一致，取消勾选「仅看差异字段」可查看完整列清单。" : "未读取到字段信息。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView([.horizontal, .vertical]) {
                    LazyVStack(alignment: .leading, spacing: 0, pinnedViews: [.sectionHeaders]) {
                        Section {
                            ForEach(displayedCols) { col in
                                columnComparisonRow(col, table: tbl, isPK: srcPKSet.contains(col.columnName) || dstPKSet.contains(col.columnName))
                                Divider()
                            }
                        } header: {
                            columnTableHeader
                        }
                    }
                    .frame(minWidth: 960, alignment: .leading)
                }
                .background(Color(nsColor: .textBackgroundColor))
            }
        }
    }

    private var columnTableHeader: some View {
        HStack(spacing: 0) {
            headerCell("选", width: 38, alignment: .center)
            headerCell("状态", width: 58, alignment: .center)
            headerCell("字段名", width: 165)
            headerCell("数据类型（目标 -> 源）", width: 175)
            headerCell("允许空", width: 92)
            headerCell("默认值", width: 135)
            headerCell("字段注释", width: 175)
            headerCell("排序规则 / 自增", width: 145)
        }
        .frame(height: 30)
        .background(Color(nsColor: .controlBackgroundColor))
        .overlay(alignment: .bottom) { Divider() }
    }

    private func columnComparisonRow(_ col: ColumnDiff, table: TableDiff, isPK: Bool) -> some View {
        let rowTint: Color = {
            switch col.status {
            case "ADD": return Color.green.opacity(0.07)
            case "MODIFY": return Color.orange.opacity(0.07)
            case "DROP": return Color.red.opacity(0.07)
            default: return Color.clear
            }
        }()

        return HStack(alignment: .center, spacing: 0) {
            // 1. 勾选框（仅对可独立控制的列变更语句开放；新增表/删表随整表勾选）
            Group {
                if let sid = col.statementID, let idx = statements.firstIndex(where: { $0.id == sid }) {
                    Toggle("", isOn: $statements[idx].checked)
                        .labelsHidden()
                } else if table.status == "ADD" || table.status == "DROP" {
                    Image(systemName: tableCheckState(table) == .all ? "checkmark.square.fill" : "square")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .help("随整张表一起勾选或取消")
                } else {
                    Text("—").font(.caption2).foregroundStyle(.quaternary)
                }
            }
            .frame(width: 38, alignment: .center)

            // 2. 状态徽标
            statusPill(status: col.status, isTable: false)
                .frame(width: 58, alignment: .center)

            // 3. 字段名（含 PK 钥匙、高危提示）
            HStack(spacing: 4) {
                if isPK {
                    Image(systemName: "key.fill")
                        .font(.caption2)
                        .foregroundStyle(.orange)
                        .help("主键字段")
                }
                Text(col.columnName)
                    .font(.system(.callout, design: .monospaced).weight(col.status == "SAME" ? .regular : .semibold))
                    .lineLimit(1)
                if col.riskLevel == .dangerous {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.caption2)
                        .foregroundStyle(.red)
                        .help("高危字段变更，默认不勾选")
                }
            }
            .padding(.horizontal, 8)
            .frame(width: 165, alignment: .leading)

            // 4. 数据类型
            attrDiffCell(
                status: col.status,
                changed: col.hasChange("type"),
                srcVal: col.source?.displayType,
                dstVal: col.target?.displayType,
                width: 175,
                monospaced: true
            )

            // 5. 允许空
            attrDiffCell(
                status: col.status,
                changed: col.hasChange("nullable"),
                srcVal: col.source.map { $0.nullable ? "可空" : "NOT NULL" },
                dstVal: col.target.map { $0.nullable ? "可空" : "NOT NULL" },
                width: 92,
                monospaced: false
            )

            // 6. 默认值
            attrDiffCell(
                status: col.status,
                changed: col.hasChange("default"),
                srcVal: col.source.map { formatOptional($0.defaultValue) },
                dstVal: col.target.map { formatOptional($0.defaultValue) },
                width: 135,
                monospaced: true
            )

            // 7. 注释
            attrDiffCell(
                status: col.status,
                changed: col.hasChange("comment"),
                srcVal: col.source.map { formatOptional($0.comment) },
                dstVal: col.target.map { formatOptional($0.comment) },
                width: 175,
                monospaced: false
            )

            // 8. 排序规则 / 自增
            attrDiffCell(
                status: col.status,
                changed: col.hasChange("collation") || col.hasChange("auto_increment"),
                srcVal: col.source.map { formatExtra($0) },
                dstVal: col.target.map { formatExtra($0) },
                width: 145,
                monospaced: true
            )
        }
        .padding(.vertical, 6)
        .background(rowTint)
    }

    private func attrDiffCell(
        status: String,
        changed: Bool,
        srcVal: String?,
        dstVal: String?,
        width: CGFloat,
        monospaced: Bool
    ) -> some View {
        let font: Font = monospaced ? .system(.caption, design: .monospaced) : .caption
        return Group {
            if status == "ADD" {
                Text(srcVal ?? "—")
                    .font(font)
                    .foregroundStyle(.green)
                    .lineLimit(2)
            } else if status == "DROP" {
                Text(dstVal ?? "—")
                    .font(font)
                    .foregroundStyle(.red)
                    .strikethrough(true, color: .red.opacity(0.6))
                    .lineLimit(2)
            } else if changed {
                VStack(alignment: .leading, spacing: 2) {
                    Text("目标: \(dstVal ?? "—")")
                        .font(.system(size: 11, design: monospaced ? .monospaced : .default))
                        .foregroundStyle(.secondary)
                        .strikethrough(true, color: .secondary.opacity(0.6))
                        .lineLimit(1)
                    Text("源库: \(srcVal ?? "—")")
                        .font(.system(size: 11, weight: .semibold, design: monospaced ? .monospaced : .default))
                        .foregroundStyle(.orange)
                        .lineLimit(1)
                }
                .padding(.horizontal, 5)
                .padding(.vertical, 2)
                .background(Color.orange.opacity(0.14), in: RoundedRectangle(cornerRadius: 4))
            } else {
                Text(srcVal ?? dstVal ?? "—")
                    .font(font)
                    .foregroundStyle(status == "SAME" ? .secondary : .primary)
                    .lineLimit(2)
            }
        }
        .padding(.horizontal, 8)
        .frame(width: width, alignment: .leading)
    }

    // MARK: - 视图 2：索引与外键对照

    private func indexAndFKComparisonView(_ tbl: TableDiff) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                if tbl.pkChanged {
                    HStack(spacing: 10) {
                        if let sid = tbl.pkStatementID, let idx = statements.firstIndex(where: { $0.id == sid }) {
                            Toggle("", isOn: $statements[idx].checked)
                                .labelsHidden()
                        }
                        Image(systemName: "key.fill").foregroundStyle(.red)
                        VStack(alignment: .leading, spacing: 2) {
                            Text("主键结构变更（高危）")
                                .font(.callout.weight(.semibold))
                                .foregroundStyle(.red)
                            Text("目标主键：\((tbl.targetPK ?? []).isEmpty ? "无" : (tbl.targetPK ?? []).joined(separator: ", "))  ->  源库主键：\((tbl.sourcePK ?? []).isEmpty ? "无" : (tbl.sourcePK ?? []).joined(separator: ", "))")
                                .font(.system(.caption, design: .monospaced))
                        }
                        Spacer()
                    }
                    .padding(12)
                    .background(Color.red.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.red.opacity(0.25), lineWidth: 1))
                }

                // 索引清单
                VStack(alignment: .leading, spacing: 8) {
                    Text("二级索引对比 (\(tbl.indexDiffs.count))")
                        .font(.headline)
                    if tbl.indexDiffs.isEmpty {
                        Text("该表没有二级索引。")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        VStack(spacing: 0) {
                            ForEach(Array(tbl.indexDiffs.enumerated()), id: \.element.id) { idx, item in
                                if idx > 0 { Divider() }
                                HStack(spacing: 10) {
                                    if let sid = item.statementID, let sIdx = statements.firstIndex(where: { $0.id == sid }) {
                                        Toggle("", isOn: $statements[sIdx].checked)
                                            .labelsHidden()
                                    } else {
                                        Text("—").font(.caption2).foregroundStyle(.quaternary).frame(width: 18)
                                    }
                                    statusPill(status: item.status, isTable: false)
                                    Text(item.indexName)
                                        .font(.system(.callout, design: .monospaced).weight(.medium))
                                        .frame(width: 180, alignment: .leading)
                                    VStack(alignment: .leading, spacing: 2) {
                                        if let src = item.source {
                                            Text("源库：\(src.unique ? "UNIQUE " : "INDEX ")(\(src.columns.joined(separator: ", ")))")
                                                .font(.system(.caption, design: .monospaced))
                                                .foregroundStyle(item.status == "ADD" ? .green : .primary)
                                        }
                                        if let dst = item.target, item.status != "SAME" {
                                            Text("目标：\(dst.unique ? "UNIQUE " : "INDEX ")(\(dst.columns.joined(separator: ", ")))")
                                                .font(.system(.caption, design: .monospaced))
                                                .foregroundStyle(item.status == "DROP" ? .red : .secondary)
                                        }
                                    }
                                    Spacer()
                                }
                                .padding(.horizontal, 12)
                                .padding(.vertical, 8)
                            }
                        }
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                    }
                }

                // 外键清单
                VStack(alignment: .leading, spacing: 8) {
                    Text("外键约束对比 (\(tbl.fkDiffs.count))")
                        .font(.headline)
                    if tbl.fkDiffs.isEmpty {
                        Text("该表没有外键约束。")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        VStack(spacing: 0) {
                            ForEach(Array(tbl.fkDiffs.enumerated()), id: \.element.id) { idx, item in
                                if idx > 0 { Divider() }
                                HStack(spacing: 10) {
                                    if let sid = item.statementID, let sIdx = statements.firstIndex(where: { $0.id == sid }) {
                                        Toggle("", isOn: $statements[sIdx].checked)
                                            .labelsHidden()
                                    } else {
                                        Text("—").font(.caption2).foregroundStyle(.quaternary).frame(width: 18)
                                    }
                                    statusPill(status: item.status, isTable: false)
                                    Text(item.fkName)
                                        .font(.system(.callout, design: .monospaced).weight(.medium))
                                        .frame(width: 180, alignment: .leading)
                                    VStack(alignment: .leading, spacing: 2) {
                                        if let src = item.source {
                                            Text("源库：(\(src.columns.joined(separator: ", "))) -> \(src.refTable)(\(src.refColumns.joined(separator: ", "))) [DEL: \(src.onDelete ?? "NO ACTION")]")
                                                .font(.system(.caption, design: .monospaced))
                                                .foregroundStyle(item.status == "ADD" ? .green : .primary)
                                        }
                                        if let dst = item.target, item.status != "SAME" {
                                            Text("目标：(\(dst.columns.joined(separator: ", "))) -> \(dst.refTable)(\(dst.refColumns.joined(separator: ", "))) [DEL: \(dst.onDelete ?? "NO ACTION")]")
                                                .font(.system(.caption, design: .monospaced))
                                                .foregroundStyle(item.status == "DROP" ? .red : .secondary)
                                        }
                                    }
                                    Spacer()
                                }
                                .padding(.horizontal, 12)
                                .padding(.vertical, 8)
                            }
                        }
                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                    }
                }
            }
            .padding(18)
        }
        .background(Color(nsColor: .windowBackgroundColor))
    }

    // MARK: - 视图 3：源 / 目标完整建表 DDL 并排对照

    private func ddlSideBySideView(_ tbl: TableDiff) -> some View {
        HSplitView {
            ddlPanel(
                title: "源库建表定义（\(srcConn?.name ?? "").\(sourceSchema)）",
                accent: .blue,
                sql: tbl.sourceDDL ?? "-- 源库不存在此表"
            )
            ddlPanel(
                title: "目标库建表定义（\(dstConn?.name ?? "").\(targetSchema)）",
                accent: .teal,
                sql: tbl.targetDDL ?? "-- 目标库不存在此表"
            )
        }
    }

    private func ddlPanel(title: String, accent: Color, sql: String) -> some View {
        VStack(spacing: 0) {
            HStack {
                Text(title)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(accent)
                Spacer()
                Button {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(sql, forType: .string)
                    state.showToast("已复制建表 DDL")
                } label: {
                    Image(systemName: "doc.on.doc")
                }
                .buttonStyle(.borderless)
                .help("复制此建表 DDL")
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 7)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            ScrollView([.vertical, .horizontal]) {
                Text(sql)
                    .font(.system(size: 12, design: .monospaced))
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(14)
            }
            .background(Color(nsColor: .textBackgroundColor))
        }
    }

    // MARK: - 视图 4：单表变更 SQL 清单

    private func singleTableSQLView(_ tbl: TableDiff) -> some View {
        let idSet = Set(tbl.statementIDs)
        let tblStmts = statements.filter { idSet.contains($0.id) }
        return VStack(spacing: 0) {
            if tblStmts.isEmpty {
                ContentUnavailableView {
                    Label("该表无需生成变更 SQL", systemImage: "checkmark.seal.fill")
                } description: {
                    Text("源库与目标库中的该表结构完全一致。")
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 12) {
                        ForEach(tblStmts) { stmt in
                            if let idx = statements.firstIndex(where: { $0.id == stmt.id }) {
                                VStack(alignment: .leading, spacing: 8) {
                                    HStack(spacing: 8) {
                                        Toggle("", isOn: $statements[idx].checked)
                                            .labelsHidden()
                                        Text("[\(LocalizationHelper.ddlAction(stmt.action))] \(stmt.objectName)")
                                            .font(.system(.callout, design: .monospaced).weight(.semibold))
                                        Text(stmt.riskLevel.label)
                                            .font(.caption2.weight(.semibold))
                                            .foregroundStyle(stmt.riskLevel.color)
                                            .padding(.horizontal, 6)
                                            .padding(.vertical, 1)
                                            .background(stmt.riskLevel.color.opacity(0.14), in: Capsule())
                                        Spacer()
                                        Button {
                                            NSPasteboard.general.clearContents()
                                            NSPasteboard.general.setString(stmt.sql, forType: .string)
                                            state.showToast("已复制单条 SQL")
                                        } label: {
                                            Label("复制", systemImage: "doc.on.doc")
                                        }
                                        .buttonStyle(.bordered)
                                        .controlSize(.mini)
                                    }
                                    Text(stmt.reason)
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                    Text(stmt.sql)
                                        .font(.system(size: 12, design: .monospaced))
                                        .textSelection(.enabled)
                                        .padding(10)
                                        .frame(maxWidth: .infinity, alignment: .leading)
                                        .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 6))
                                }
                                .padding(12)
                                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                                .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                            }
                        }
                    }
                    .padding(16)
                }
            }
        }
    }

    // MARK: - Helper Views & Selection Logic

    private enum TableCheckState {
        case none, partial, all

        var symbolName: String {
            switch self {
            case .none: return "square"
            case .partial: return "minus.square.fill"
            case .all: return "checkmark.square.fill"
            }
        }
    }

    private func checkedStatementCount(for tbl: TableDiff) -> Int {
        let idSet = Set(tbl.statementIDs)
        return statements.filter { idSet.contains($0.id) && $0.checked }.count
    }

    private func tableCheckState(_ tbl: TableDiff) -> TableCheckState {
        guard !tbl.statementIDs.isEmpty else { return .none }
        let checked = checkedStatementCount(for: tbl)
        if checked == 0 { return .none }
        if checked == tbl.statementIDs.count { return .all }
        return .partial
    }

    private func toggleTableSelection(_ tbl: TableDiff) {
        let idSet = Set(tbl.statementIDs)
        let current = tableCheckState(tbl)
        if current == .none {
            // 优先勾选该表的非高危项；若整张表只有高危项（如 DROP TABLE），则允许用户主动勾选
            let hasNonDanger = statements.contains { idSet.contains($0.id) && $0.riskLevel != .dangerous }
            for i in statements.indices where idSet.contains(statements[i].id) {
                statements[i].checked = hasNonDanger ? (statements[i].riskLevel != .dangerous) : true
            }
        } else {
            for i in statements.indices where idSet.contains(statements[i].id) {
                statements[i].checked = false
            }
        }
    }

    private var unsafeStatementsForSelectAll: [DDLStatement] {
        statements.filter { $0.riskLevel == .dangerous }
    }

    private func requestSelectAll() {
        guard !statements.isEmpty else { return }
        if !unsafeStatementsForSelectAll.isEmpty {
            showSelectAllUnsafeAlert = true
        } else {
            selectAllForce()
        }
    }

    private func selectAllForce() {
        for i in statements.indices {
            statements[i].checked = true
        }
        state.showToast("已全选 \(statements.count) 条变更")
    }

    private func selectAllSafe() {
        for i in statements.indices {
            statements[i].checked = statements[i].riskLevel != .dangerous
        }
    }

    private func unselectAll() {
        for i in statements.indices {
            statements[i].checked = false
        }
    }

    private func filterLabel(_ f: TableFilter) -> String {
        switch f {
        case .diffOnly: return "差异 (\(diffTableCount))"
        case .add: return "新增 (\(tableDiffs.filter { $0.status == "ADD" }.count))"
        case .modify: return "修改 (\(tableDiffs.filter { $0.status == "MODIFY" }.count))"
        case .drop: return "删除 (\(tableDiffs.filter { $0.status == "DROP" }.count))"
        case .all: return "全部 (\(tableDiffs.count))"
        }
    }

    private func detailTabLabel(_ tab: DetailTab, for tbl: TableDiff) -> String {
        switch tab {
        case .columns:
            let chg = tbl.columnDiffs.filter { $0.status != "SAME" }.count
            return chg > 0 ? "字段对比 (\(chg))" : "字段对比"
        case .indexesAndFKs:
            let chg = tbl.indexDiffs.filter { $0.status != "SAME" }.count + tbl.fkDiffs.filter { $0.status != "SAME" }.count + (tbl.pkChanged ? 1 : 0)
            return chg > 0 ? "索引与外键 (\(chg))" : "索引与外键"
        case .ddlCompare:
            return "建表 DDL 对照"
        case .tableSQL:
            return tbl.statementIDs.isEmpty ? "本表 SQL" : "本表 SQL (\(tbl.statementIDs.count))"
        }
    }

    private func tableChangeSummary(_ tbl: TableDiff) -> String {
        switch tbl.status {
        case "ADD":
            return "新建表 · \(tbl.columnDiffs.count) 列 · \(tbl.indexDiffs.count) 索引"
        case "DROP":
            return "目标独有（删表高危，默认不勾选）"
        case "SAME":
            return "结构完全一致（\(tbl.columnDiffs.count) 列）"
        default:
            let colAdd = tbl.columnDiffs.filter { $0.status == "ADD" }.count
            let colMod = tbl.columnDiffs.filter { $0.status == "MODIFY" }.count
            let colDrop = tbl.columnDiffs.filter { $0.status == "DROP" }.count
            let idxChg = tbl.indexDiffs.filter { $0.status != "SAME" }.count
            let fkChg = tbl.fkDiffs.filter { $0.status != "SAME" }.count
            var parts: [String] = []
            var colParts: [String] = []
            if colAdd > 0 { colParts.append("+\(colAdd)") }
            if colMod > 0 { colParts.append("~\(colMod)") }
            if colDrop > 0 { colParts.append("-\(colDrop)") }
            if !colParts.isEmpty { parts.append("列 \(colParts.joined(separator: " "))") }
            if tbl.pkChanged { parts.append("主键变更") }
            if idxChg > 0 { parts.append("索引 \(idxChg)") }
            if fkChg > 0 { parts.append("外键 \(fkChg)") }
            return parts.isEmpty ? "存在属性变更" : parts.joined(separator: " · ")
        }
    }

    @ViewBuilder
    private func pkSummaryLine(_ tbl: TableDiff) -> some View {
        let srcPK = (tbl.sourcePK ?? []).joined(separator: ", ")
        let dstPK = (tbl.targetPK ?? []).joined(separator: ", ")
        if tbl.pkChanged {
            Text("主键变更：目标 [\(dstPK.isEmpty ? "无" : dstPK)] -> 源库 [\(srcPK.isEmpty ? "无" : srcPK)]")
                .font(.caption)
                .foregroundStyle(.red)
        } else {
            let pk = srcPK.isEmpty ? dstPK : srcPK
            Text("主键：\(pk.isEmpty ? "无主键" : pk) · 共 \(tbl.columnDiffs.count) 列 · \(tbl.indexDiffs.count) 索引 · \(tbl.fkDiffs.count) 外键")
                .font(.caption)
                .foregroundStyle(.secondary)
        }
    }

    private func headerCell(_ title: String, width: CGFloat, alignment: Alignment = .leading) -> some View {
        Text(title)
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, 8)
            .frame(width: width, alignment: alignment)
    }

    private func legendDot(color: Color, text: String) -> some View {
        HStack(spacing: 4) {
            Circle().fill(color).frame(width: 7, height: 7)
            Text(text).font(.caption2).foregroundStyle(.secondary)
        }
    }

    private func statusColor(_ status: String) -> Color {
        switch status {
        case "ADD": return .green
        case "MODIFY": return .orange
        case "DROP": return .red
        default: return .secondary
        }
    }

    private func statusPill(status: String, isTable: Bool) -> some View {
        let label: String = {
            switch status {
            case "ADD": return isTable ? "新增表" : "新增"
            case "MODIFY": return isTable ? "有变更" : "变更"
            case "DROP": return isTable ? "删表" : "删除"
            default: return "一致"
            }
        }()
        let color = statusColor(status)
        return Text(label)
            .font(.caption2.weight(.semibold))
            .foregroundStyle(color)
            .padding(.horizontal, 6)
            .padding(.vertical, 1)
            .background(color.opacity(0.14), in: Capsule())
    }

    private func formatOptional(_ raw: String?) -> String {
        guard let s = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !s.isEmpty else {
            return "—"
        }
        return s
    }

    private func formatExtra(_ c: ColumnIR) -> String {
        var parts: [String] = []
        if c.autoIncrement == true { parts.append("AUTO_INCREMENT") }
        if let col = c.collation, !col.isEmpty { parts.append(col) }
        return parts.isEmpty ? "—" : parts.joined(separator: " · ")
    }

    // MARK: - API Calls

    private func loadSchemas(for connID: String, isSource: Bool) async {
        if isSource {
            sourceSchemas = []
            sourceSchema = ""
        } else {
            targetSchemas = []
            targetSchema = ""
        }
        guard !connID.isEmpty else { return }
        do {
            let res = try await state.api.listSchemas(connectionID: connID)
            let picked = (!res.defaultSchema.isEmpty && res.schemas.contains(res.defaultSchema))
                ? res.defaultSchema
                : (res.schemas.first ?? res.defaultSchema)
            if isSource {
                sourceSchemas = res.schemas
                sourceSchema = picked
            } else {
                targetSchemas = res.schemas
                targetSchema = picked
            }
            errorMsg = nil
        } catch {
            errorMsg = "拉取 Schema 列表失败：\(error.localizedDescription)"
        }
    }

    private func runAnalyze() async {
        analyzing = true
        errorMsg = nil
        snapshotExecuted = false
        activeApplySnapshot = nil
        applyStreamTask?.cancel()
        defer { analyzing = false }
        do {
            let res = try await state.api.analyzeSchemaDiff(
                srcConnID: sourceConnID,
                dstConnID: targetConnID,
                srcSchema: sourceSchema,
                dstSchema: targetSchema,
                ignoreAutoInc: ignoreAutoInc,
                ignoreComments: ignoreComments,
                ignoreCollation: ignoreCollation
            )
            analysis = res
            statements = res.statements
            tableDiffs = res.tables ?? []
            tableFilter = tableDiffs.contains(where: { $0.status != "SAME" }) ? .diffOnly : .all
            selectedTableName = visibleTables.first?.tableName ?? tableDiffs.first?.tableName
            detailTab = .columns
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func requestApplyExecution() {
        guard canApplySelected, let dst = dstConn else { return }
        let dangerCnt = selectedStatements.filter { $0.riskLevel == .dangerous }.count
        if dst.envTag == .prod {
            let summary = "向生产库「\(dst.name).\(targetSchema)」执行 \(selectedStatements.count) 条 DDL 结构变更（涉及 \(selectedTableCount) 张表\(dangerCnt > 0 ? "，含 \(dangerCnt) 条高危语句" : "")）。"
            state.requestProdUnlock(
                targetConn: dst,
                actionCode: "schema_apply",
                actionTitle: "执行结构变更 SQL",
                detailSummary: summary,
                hasDangerousOps: dangerCnt > 0
            ) { unlockToken in
                Task { await runApplyAsync(prodUnlockToken: unlockToken) }
            }
        } else {
            showApplyConfirm = true
        }
    }

    private func runApplyAsync(prodUnlockToken: String) async {
        guard let a = analysis else { return }
        applying = true
        cancellingApply = false
        errorMsg = nil
        applyStreamTask?.cancel()
        do {
            let initialSnap = try await state.api.startSchemaApplyAsync(
                diffID: a.diffID,
                statementIDs: selectedStatements.map(\.id),
                prodUnlockToken: prodUnlockToken
            )
            snapshotExecuted = true
            activeApplySnapshot = initialSnap
            showApplyProgressSheet = true

            applyStreamTask = Task {
                do {
                    for try await snap in state.api.streamSchemaApplyEvents(runID: initialSnap.runID) {
                        await MainActor.run {
                            activeApplySnapshot = snap
                            if snap.isFinished {
                                applying = false
                                cancellingApply = false
                            }
                        }
                        if snap.isFinished {
                            await state.refreshAll()
                        }
                    }
                } catch {
                    await MainActor.run {
                        applying = false
                        cancellingApply = false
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
        try? await state.api.cancelSchemaApplyRun(runID: runID)
    }
}

// MARK: - 最终勾选 SQL 整理汇总弹窗

private struct SchemaDiffSQLSheetView: View {
    @Environment(\.dismiss) private var dismiss

    let srcLabel: String
    let dstLabel: String
    let selectedTableCount: Int
    let statements: [DDLStatement]
    let canApplyDirectly: Bool
    let onCopy: (Int) -> Void
    let onExported: (String) -> Void
    let onRequestApply: () -> Void

    @State private var includeComments: Bool = true

    private var formattedSQL: String {
        if includeComments {
            let header = "-- HarmonyParity 结构同步脚本\n-- 源库: \(srcLabel)  ->  目标库: \(dstLabel)\n-- 已勾选 \(selectedTableCount) 张表，共 \(statements.count) 条语句（已按外键依赖拓扑排序）\n\n"
            let body = statements.map { stmt in
                "-- [\(stmt.riskLevel.label)] [\(LocalizationHelper.ddlAction(stmt.action))] \(stmt.objectName) -- \(stmt.reason)\n\(stmt.sql)"
            }.joined(separator: "\n\n")
            return header + body
        }
        return statements.map(\.sql).joined(separator: "\n\n")
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Image(systemName: "doc.text.fill")
                    .font(.title3)
                    .foregroundStyle(.blue)
                VStack(alignment: .leading, spacing: 2) {
                    Text("已勾选表变更 SQL 汇总")
                        .font(.headline)
                    Text("\(srcLabel) -> \(dstLabel) · 共涉及 \(selectedTableCount) 张表、\(statements.count) 条 DDL（严格按外键依赖顺序排列）")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Toggle("包含变更说明注释", isOn: $includeComments)
                    .toggleStyle(.checkbox)
                    .font(.caption)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)

            Divider()

            ScrollView([.vertical, .horizontal]) {
                Text(formattedSQL)
                    .font(.system(size: 12.5, design: .monospaced))
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(16)
            }
            .background(Color(nsColor: .textBackgroundColor))

            Divider()

            HStack {
                Button {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(formattedSQL, forType: .string)
                    onCopy(statements.count)
                } label: {
                    Label("复制全部 SQL", systemImage: "doc.on.doc")
                }
                .buttonStyle(.borderedProminent)

                Button {
                    exportSQLToFile()
                } label: {
                    Label("导出为 .sql 文件", systemImage: "square.and.arrow.up")
                }
                .buttonStyle(.bordered)

                Spacer()

                Button("关闭") { dismiss() }
                    .keyboardShortcut(.cancelAction)

                Button {
                    onRequestApply()
                } label: {
                    Label("直接执行至目标库", systemImage: "play.fill")
                }
                .buttonStyle(.bordered)
                .disabled(!canApplyDirectly)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 840, height: 600)
    }

    private func exportSQLToFile() {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "harmony-parity-schema-sync.sql"
        panel.allowedContentTypes = [.plainText]
        panel.canCreateDirectories = true
        if panel.runModal() == .OK, let url = panel.url {
            try? formattedSQL.write(to: url, atomically: true, encoding: .utf8)
            onExported(url.lastPathComponent)
        }
    }
}
