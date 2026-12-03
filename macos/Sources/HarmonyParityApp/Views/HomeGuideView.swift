import SwiftUI

struct HomeGuideView: View {
    @Bindable var state: AppState

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 24) {
                headerBanner
                quickWorkflowSteps
                taskLaunchGrid
                connectionsTableSection
            }
            .padding(24)
        }
        .background(Color(nsColor: .windowBackgroundColor))
    }

    private var headerBanner: some View {
        HStack(alignment: .center) {
            VStack(alignment: .leading, spacing: 4) {
                Text("HarmonyParity 工作台")
                    .font(.title.bold())
                Text("补齐 Navicat 免费版的高级能力：同构结构对比、亿级分片数据同步与整库高速克隆。")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            Spacer()
            HStack(spacing: 10) {
                Button {
                    state.showingNavicatImportSheet = true
                } label: {
                    Label("从 Navicat 导入 (.ncx)", systemImage: "square.and.arrow.down")
                }
                .buttonStyle(.bordered)
                .controlSize(.large)

                Button {
                    state.openNewConnection()
                } label: {
                    Label("新建数据库连接", systemImage: "plus")
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
            }
        }
    }

    private var quickWorkflowSteps: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("三步上手流程")
                    .font(.headline)
                Spacer()
                Button {
                    state.showingHelpSheet = true
                } label: {
                    Label("查看图文操作指南", systemImage: "questionmark.circle")
                }
                .buttonStyle(.link)
                .font(.callout)
            }

            HStack(spacing: 12) {
                StepGuideCard(
                    step: "1",
                    title: "准备源库与目标库",
                    detail: state.connections.count >= 2
                        ? "已配置 \(state.connections.count) 个连接，可直接进入对比或同步。"
                        : "从 Navicat 导出 .ncx 一键导入，或点击右上角新建 2 个连接。",
                    completed: state.connections.count >= 2
                )
                StepGuideCard(
                    step: "2",
                    title: "选择任务类型",
                    detail: "点选下方「数据结构对比」「分片数据同步」或「整库高速克隆」，选中源库和目标库。",
                    completed: false
                )
                StepGuideCard(
                    step: "3",
                    title: "预览确认再执行",
                    detail: "先核对变更清单与高危拦截提示，确认无误后再安全写入目标库。",
                    completed: false
                )
            }
        }
    }

    private var taskLaunchGrid: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("选择你要执行的任务")
                .font(.headline)

            LazyVGrid(columns: [GridItem(.adaptive(minimum: 230), spacing: 14)], spacing: 14) {
                TaskActionCard(
                    icon: "arrow.left.arrow.right.square.fill",
                    tint: .blue,
                    title: "数据结构对比",
                    subtitle: "批量抽取元数据、按外键顺序生成变更脚本，高危删表/删列默认拦截。",
                    badge: "MySQL · PG · Oracle"
                ) {
                    state.selectedSection = .schemaDiff
                }

                TaskActionCard(
                    icon: "arrow.triangle.2.circlepath.circle.fill",
                    tint: .teal,
                    title: "分片数据同步",
                    subtitle: "按主键均匀切片比对校验和，未变动分片零传输跳过，支持断点续跑。",
                    badge: "MySQL · PG · Oracle"
                ) {
                    state.preselectedSyncMode = "diff_sync"
                    state.selectedSection = .dataSync
                }

                TaskActionCard(
                    icon: "doc.on.doc.fill",
                    tint: .indigo,
                    title: "整库高速克隆",
                    subtitle: "启用 PG 原生 COPY、MySQL 批量直灌与 Oracle 事务批写，面向百万/亿级大表。",
                    badge: "MySQL · PG · Oracle"
                ) {
                    state.preselectedSyncMode = "fast_clone"
                    state.selectedSection = .dataSync
                }

                TaskActionCard(
                    icon: "bolt.horizontal.circle.fill",
                    tint: .red,
                    title: "Redis 扫描同步",
                    subtitle: "全链路禁用 KEYS *，基于渐进扫描、Pipeline 迁移与大键自动拆分保护。",
                    badge: "Redis 已就绪"
                ) {
                    state.selectedSection = .redisSync
                }
            }
        }
    }

    private var connectionsTableSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("已保存的数据库连接")
                    .font(.headline)
                Spacer()
                Text("右键左侧列表项可快速设为源库或测试连通性")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            if state.connections.isEmpty {
                VStack(spacing: 12) {
                    Image(systemName: "externaldrive.badge.plus")
                        .font(.system(size: 30))
                        .foregroundStyle(.secondary)
                    Text("还没有配置数据库连接")
                        .font(.headline)
                    Text("在 Navicat 中点击「文件 -> 导出连接」保存 .ncx 文件，点击下方按钮即可一键批量迁移。")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                        .frame(maxWidth: 460)
                    HStack(spacing: 10) {
                        Button("导入 Navicat (.ncx)") {
                            state.showingNavicatImportSheet = true
                        }
                        .buttonStyle(.bordered)
                        Button("新建连接") {
                            state.openNewConnection()
                        }
                        .buttonStyle(.borderedProminent)
                    }
                }
                .frame(maxWidth: .infinity)
                .padding(.vertical, 36)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
            } else {
                VStack(spacing: 0) {
                    ForEach(Array(state.connections.enumerated()), id: \.element.id) { idx, conn in
                        if idx > 0 {
                            Divider()
                        }
                        ConnectionRowCard(
                            conn: conn,
                            testResult: state.testResults[conn.id],
                            isTesting: state.testingConnectionIDs.contains(conn.id),
                            onTest: { Task { await state.testSavedConnection(conn) } },
                            onEdit: { state.openEditConnection(conn) },
                            onDuplicate: { state.openDuplicateConnection(conn) },
                            onToggleLock: { Task { await state.toggleReadOnlyLock(conn) } },
                            onSchemaDiff: { state.openSchemaDiff(withSource: conn) },
                            onDataSync: { state.openDataSync(withSource: conn) },
                            onDelete: { Task { await state.deleteConnection(conn) } }
                        )
                    }
                }
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
            }
        }
    }
}

private struct StepGuideCard: View {
    let step: String
    let title: String
    let detail: String
    let completed: Bool

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            ZStack {
                Circle()
                    .fill(completed ? Color.green.opacity(0.18) : Color.accentColor.opacity(0.14))
                    .frame(width: 24, height: 24)
                if completed {
                    Image(systemName: "checkmark")
                        .font(.caption.bold())
                        .foregroundStyle(.green)
                } else {
                    Text(step)
                        .font(.caption.bold())
                        .foregroundStyle(Color.accentColor)
                }
            }
            VStack(alignment: .leading, spacing: 3) {
                Text(title)
                    .font(.callout.weight(.semibold))
                Text(detail)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }
}

private struct TaskActionCard: View {
    let icon: String
    let tint: Color
    let title: String
    let subtitle: String
    let badge: String
    let action: () -> Void

    @State private var hovered = false

    var body: some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Image(systemName: icon)
                        .font(.system(size: 22))
                        .foregroundStyle(tint)
                    Spacer()
                    Text(badge)
                        .font(.caption2.weight(.medium))
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, 7)
                        .padding(.vertical, 2)
                        .background(Color.primary.opacity(0.06), in: Capsule())
                }
                Text(title)
                    .font(.headline)
                    .foregroundStyle(.primary)
                Text(subtitle)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(14)
            .frame(maxWidth: .infinity, minHeight: 118, alignment: .topLeading)
            .background(
                Color(nsColor: .controlBackgroundColor),
                in: RoundedRectangle(cornerRadius: 10)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 10)
                    .stroke(hovered ? tint.opacity(0.55) : Color.primary.opacity(0.08), lineWidth: 1)
            )
        }
        .buttonStyle(.plain)
        .onHover { hovered = $0 }
    }
}

private struct ConnectionRowCard: View {
    let conn: Connection
    let testResult: TestConnectionResult?
    let isTesting: Bool
    let onTest: () -> Void
    let onEdit: () -> Void
    let onDuplicate: () -> Void
    let onToggleLock: () -> Void
    let onSchemaDiff: () -> Void
    let onDataSync: () -> Void
    let onDelete: () -> Void

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: conn.dialect.sfSymbol)
                .font(.system(size: 18))
                .foregroundStyle(conn.dialect.accentColor)
                .frame(width: 28, height: 28)
                .background(conn.dialect.accentColor.opacity(0.12), in: RoundedRectangle(cornerRadius: 7))

            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(conn.name)
                        .font(.callout.weight(.semibold))
                    Text(conn.dialect.displayName)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                    Text(conn.envTag.shortName)
                        .font(.caption2.weight(.medium))
                        .foregroundStyle(conn.envTag.color)
                        .padding(.horizontal, 6)
                        .padding(.vertical, 1)
                        .background(conn.envTag.color.opacity(0.12), in: Capsule())
                    if conn.readOnlyLock {
                        Label("只读锁", systemImage: "lock.fill")
                            .font(.caption2)
                            .foregroundStyle(.red)
                    }
                    if conn.ssh?.enabled == true {
                        Label("SSH", systemImage: "network")
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                    }
                }
                HStack(spacing: 10) {
                    Text(conn.addressSummary)
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.secondary)
                    if let res = testResult, res.ok {
                        Text("连通 · \(res.latencyMS) ms \(res.serverVersion ?? "")")
                            .font(.caption)
                            .foregroundStyle(.green)
                    }
                }
                if let res = testResult, !res.ok {
                    Text("失败：\(res.error ?? "未知错误")")
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.red)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            Spacer()

            HStack(spacing: 6) {
                Button(action: onTest) {
                    if isTesting {
                        ProgressView().controlSize(.small)
                    } else {
                        Text("测试")
                    }
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(isTesting)

                if conn.dialect.isRelational {
                    Button("对比结构", action: onSchemaDiff)
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    Button("同步数据", action: onDataSync)
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                }

                Button(action: onToggleLock) {
                    Image(systemName: conn.readOnlyLock ? "lock.open" : "lock.fill")
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .help(conn.readOnlyLock ? "解除只读锁" : "开启只读锁")

                Button(action: onDuplicate) {
                    Image(systemName: "doc.on.doc")
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .help("复制连接（方便改端口或用户名）")

                Button(action: onEdit) {
                    Image(systemName: "pencil")
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .help("编辑连接")

                Button(role: .destructive, action: onDelete) {
                    Image(systemName: "trash")
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .help("删除连接")
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
    }
}
