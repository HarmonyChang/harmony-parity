import SwiftUI

struct MainWorkspaceView: View {
    @Bindable var state: AppState

    var body: some View {
        NavigationSplitView {
            sidebarContent
                .navigationSplitViewColumnWidth(min: 230, ideal: 256, max: 320)
        } detail: {
            ZStack(alignment: .bottom) {
                detailContent
                    .frame(maxWidth: .infinity, maxHeight: .infinity)

                if let toast = state.toastMessage {
                    HStack(spacing: 8) {
                        Image(systemName: "info.circle.fill")
                            .foregroundStyle(.blue)
                        Text(toast)
                            .font(.callout)
                    }
                    .padding(.horizontal, 14)
                    .padding(.vertical, 9)
                    .background(.regularMaterial, in: Capsule())
                    .overlay(Capsule().stroke(Color.primary.opacity(0.12), lineWidth: 1))
                    .shadow(color: .black.opacity(0.14), radius: 10, y: 4)
                    .padding(.bottom, 18)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                }
            }
            .animation(.easeOut(duration: 0.2), value: state.toastMessage)
        }
        .toolbar {
            ToolbarItemGroup(placement: .primaryAction) {
                Button {
                    state.showingNavicatImportSheet = true
                } label: {
                    Label("导入 Navicat", systemImage: "square.and.arrow.down")
                }
                .help("从 Navicat 导出的 .ncx 文件批量导入连接 (⇧⌘I)")

                Button {
                    state.openNewConnection()
                } label: {
                    Label("新建连接", systemImage: "plus")
                }
                .help("新建数据库连接 (⌘N)")

                Button {
                    Task { await state.refreshAll() }
                } label: {
                    Label("刷新", systemImage: "arrow.clockwise")
                }
                .help("刷新连接列表与审计记录 (⌘R)")

                Button {
                    state.showingProdSecuritySettingsSheet = true
                } label: {
                    Label("生产安全锁", systemImage: state.prodGuardConfigured ? "lock.shield.fill" : "lock.shield")
                }
                .help("配置生产环境专用安全密码与 Touch ID 指纹解锁 (⇧⌘L)")

                Button {
                    state.showingHelpSheet = true
                } label: {
                    Label("使用帮助", systemImage: "questionmark.circle")
                }
                .help("查看分步骤使用帮助与操作指南 (⌘?)")

                Button {
                    state.showingVersionSheet = true
                } label: {
                    Label("检查版本", systemImage: "info.circle")
                }
                .help("检查当前版本与引擎运行状态 (⇧⌘U)")
            }
        }
        .sheet(isPresented: $state.showingNewConnectionSheet) {
            ConnectionSheetView(state: state, editing: state.editingConnection, cloningFrom: state.cloningConnection)
        }
        .sheet(isPresented: $state.showingNavicatImportSheet) {
            NavicatImportSheetView(state: state)
        }
        .sheet(isPresented: $state.showingHelpSheet) {
            HelpGuideSheetView(state: state)
        }
        .sheet(isPresented: $state.showingVersionSheet) {
            VersionCheckSheetView(state: state)
        }
        .sheet(isPresented: $state.showingProdSecuritySettingsSheet) {
            ProdSecuritySettingsSheetView(state: state)
        }
        .sheet(item: $state.pendingProdUnlock) { unlockReq in
            ProdUnlockSheetView(state: state, request: unlockReq)
        }
    }

    private var sidebarContent: some View {
        VStack(spacing: 0) {
            List(selection: Binding<SidebarSection?>(
                get: { state.selectedSection },
                set: { if let val = $0 { state.selectedSection = val } }
            )) {
                Section("工作台") {
                    Label("开始与连接", systemImage: "house")
                        .tag(SidebarSection.home)
                    Label("结构对比", systemImage: "arrow.left.arrow.right.square")
                        .tag(SidebarSection.schemaDiff)
                    Label("数据同步与克隆", systemImage: "arrow.triangle.2.circlepath")
                        .tag(SidebarSection.dataSync)
                    Label("Redis 同步", systemImage: "bolt.horizontal.circle")
                        .tag(SidebarSection.redisSync)
                    Label("模板、节点与审计", systemImage: "clock.arrow.circlepath")
                        .tag(SidebarSection.audit)
                }

                Section("已保存连接 (\(state.connections.count))") {
                    if state.filteredConnections.isEmpty {
                        Text(state.connections.isEmpty ? "暂无连接，点击下方导入或新建" : "无匹配结果")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(state.filteredConnections) { conn in
                            SidebarConnectionRow(
                                conn: conn,
                                testResult: state.testResults[conn.id],
                                isTesting: state.testingConnectionIDs.contains(conn.id)
                            )
                            .contentShape(Rectangle())
                            .onTapGesture(count: 2) {
                                state.openEditConnection(conn)
                            }
                            .contextMenu {
                                Button {
                                    Task { await state.testSavedConnection(conn) }
                                } label: {
                                    Label("测试连通性", systemImage: "bolt.fill")
                                }

                                if conn.dialect.isRelational {
                                    Divider()
                                    Button {
                                        state.openSchemaDiff(withSource: conn)
                                    } label: {
                                        Label("作为源库 -> 对比结构", systemImage: "arrow.left.arrow.right.square")
                                    }
                                    Button {
                                        state.openDataSync(withSource: conn, mode: "diff_sync")
                                    } label: {
                                        Label("作为源库 -> 同步数据", systemImage: "arrow.triangle.2.circlepath")
                                    }
                                    Button {
                                        state.openDataSync(withSource: conn, mode: "fast_clone")
                                    } label: {
                                        Label("作为源库 -> 高速克隆", systemImage: "doc.on.doc")
                                    }
                                } else {
                                    Divider()
                                    Button {
                                        state.openRedisSync(withSource: conn)
                                    } label: {
                                        Label("作为源库 -> Redis 迁移", systemImage: "bolt.horizontal.circle")
                                    }
                                }

                                Divider()
                                Button {
                                    state.openEditConnection(conn)
                                } label: {
                                    Label("编辑连接...", systemImage: "pencil")
                                }

                                Button {
                                    state.openDuplicateConnection(conn)
                                } label: {
                                    Label("复制连接...", systemImage: "doc.on.doc")
                                }

                                Button {
                                    Task { await state.toggleReadOnlyLock(conn) }
                                } label: {
                                    Label(
                                        conn.readOnlyLock ? "解除只读锁（允许写入）" : "开启只读锁（防误写）",
                                        systemImage: conn.readOnlyLock ? "lock.open" : "lock.fill"
                                    )
                                }

                                Divider()
                                Button(role: .destructive) {
                                    Task { await state.deleteConnection(conn) }
                                } label: {
                                    Label("删除连接", systemImage: "trash")
                                }
                            }
                        }
                    }
                }
            }
            .listStyle(.sidebar)
            .searchable(text: $state.searchText, placement: .sidebar, prompt: "筛选连接或主机")

            Divider()

            HStack(spacing: 8) {
                Button {
                    state.showingVersionSheet = true
                } label: {
                    HStack(spacing: 6) {
                        Circle()
                            .fill(state.engineReady ? Color.green : Color.red)
                            .frame(width: 7, height: 7)
                        Text(state.engineReady ? "引擎就绪 · v\(state.appBundleVersion)" : "引擎启动中...")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                .buttonStyle(.plain)
                .help("点击检查版本与运行状态")

                Spacer()

                Button {
                    state.showingHelpSheet = true
                } label: {
                    Image(systemName: "questionmark.circle")
                }
                .buttonStyle(.borderless)
                .help("使用帮助与操作指南")

                Button {
                    state.openNewConnection()
                } label: {
                    Image(systemName: "plus")
                }
                .buttonStyle(.borderless)
                .help("新建连接")
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        }
    }

    @ViewBuilder
    private var detailContent: some View {
        if let startupError = state.startupError {
            ContentUnavailableView {
                Label("内置同步引擎启动失败", systemImage: "exclamationmark.triangle.fill")
            } description: {
                Text(startupError)
            } actions: {
                Button("重试启动") {
                    Task { await state.boot() }
                }
                .buttonStyle(.borderedProminent)
            }
        } else {
            switch state.selectedSection {
            case .home:
                HomeGuideView(state: state)
            case .schemaDiff:
                SchemaDiffView(state: state)
            case .dataSync:
                DataSyncView(state: state)
            case .redisSync:
                RedisSyncView(state: state)
            case .audit:
                AuditAndTemplatesView(state: state)
            }
        }
    }
}

private struct SidebarConnectionRow: View {
    let conn: Connection
    let testResult: TestConnectionResult?
    let isTesting: Bool

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: conn.dialect.sfSymbol)
                .font(.system(size: 13))
                .foregroundStyle(conn.dialect.accentColor)
                .frame(width: 18)

            VStack(alignment: .leading, spacing: 1) {
                HStack(spacing: 4) {
                    Text(conn.name)
                        .font(.callout)
                        .lineLimit(1)
                    if conn.readOnlyLock {
                        Image(systemName: "lock.fill")
                            .font(.system(size: 9))
                            .foregroundStyle(.red)
                    }
                }
                Text(conn.addressSummary)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }

            Spacer(minLength: 4)

            if isTesting {
                ProgressView()
                    .controlSize(.mini)
            } else if let res = testResult {
                Image(systemName: res.ok ? "checkmark.circle.fill" : "xmark.circle.fill")
                    .font(.caption2)
                    .foregroundStyle(res.ok ? .green : .red)
            } else {
                Circle()
                    .fill(conn.envTag.color)
                    .frame(width: 6, height: 6)
                    .help(conn.envTag.displayName)
            }
        }
        .padding(.vertical, 2)
    }
}
