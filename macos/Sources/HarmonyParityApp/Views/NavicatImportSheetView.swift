import SwiftUI
import UniformTypeIdentifiers

struct NavicatImportSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState

    struct SelectableRow: Identifiable {
        let id = UUID()
        var selected: Bool
        var item: NavicatPreviewItem
    }

    @State private var showingFileImporter = false
    @State private var fileName = ""
    @State private var rows: [SelectableRow] = []
    @State private var skipped: [NavicatSkippedItem] = []
    @State private var skipDuplicate = true
    @State private var parsing = false
    @State private var importing = false
    @State private var errorMsg: String?

    private var selectedCount: Int {
        rows.filter(\.selected).count
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Image(systemName: "square.and.arrow.down.fill")
                    .font(.title3)
                    .foregroundStyle(.blue)
                VStack(alignment: .leading, spacing: 2) {
                    Text("从 Navicat 导入连接 (.ncx)")
                        .font(.headline)
                    Text("在 Navicat 中选择「文件 -> 导出连接」保存 .ncx 文件，点击下方按钮选择导入。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)

            Divider()

            VStack(alignment: .leading, spacing: 14) {
                HStack(spacing: 12) {
                    Button {
                        showingFileImporter = true
                    } label: {
                        Label(fileName.isEmpty ? "选择 .ncx 文件..." : "重新选择（\(fileName)）", systemImage: "folder")
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(parsing)

                    if parsing {
                        ProgressView().controlSize(.small)
                        Text("正在解析...")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }

                    Spacer()

                    Toggle("跳过同名连接", isOn: $skipDuplicate)
                        .toggleStyle(.checkbox)
                }

                if let err = errorMsg {
                    Label(err, systemImage: "exclamationmark.triangle.fill")
                        .font(.caption)
                        .foregroundStyle(.red)
                }

                if rows.isEmpty && skipped.isEmpty {
                    ContentUnavailableView {
                        Label("尚未选择 Navicat 导出文件", systemImage: "doc.badge.arrow.up")
                    } description: {
                        Text("自动识别 MySQL、PostgreSQL、Oracle、Redis 连接参数与 SSH 隧道；名称含「生产 / prod」的连接将自动开启只读锁。")
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    List {
                        Section("可导入连接（已选 \(selectedCount) / \(rows.count)）") {
                            ForEach($rows) { $row in
                                HStack(spacing: 10) {
                                    Toggle("", isOn: $row.selected)
                                        .labelsHidden()
                                    Image(systemName: row.item.payload.dialect.sfSymbol)
                                        .foregroundStyle(row.item.payload.dialect.accentColor)
                                        .frame(width: 18)
                                    VStack(alignment: .leading, spacing: 2) {
                                        HStack(spacing: 6) {
                                            Text(row.item.payload.name)
                                                .font(.callout.weight(.medium))
                                            if row.item.duplicateName {
                                                Text("已存在同名")
                                                    .font(.caption2)
                                                    .foregroundStyle(.orange)
                                            }
                                            if row.item.payload.readOnlyLock {
                                                Image(systemName: "lock.fill")
                                                    .font(.caption2)
                                                    .foregroundStyle(.red)
                                            }
                                        }
                                        Text("\(row.item.payload.host):\(row.item.payload.port) \(row.item.payload.databaseName)")
                                            .font(.system(.caption, design: .monospaced))
                                            .foregroundStyle(.secondary)
                                    }
                                    Spacer()
                                    SecureField(
                                        "补填密码（可选）",
                                        text: Binding(
                                            get: { row.item.payload.password ?? "" },
                                            set: { row.item.payload.password = $0.isEmpty ? nil : $0 }
                                        )
                                    )
                                    .textFieldStyle(.roundedBorder)
                                    .frame(width: 148)
                                    Picker("环境", selection: $row.item.payload.envTag) {
                                        ForEach(EnvTag.allCases) { env in
                                            Text(env.shortName).tag(env)
                                        }
                                    }
                                    .labelsHidden()
                                    .frame(width: 82)
                                    .onChange(of: row.item.payload.envTag) { _, newEnv in
                                        if newEnv == .prod {
                                            row.item.payload.readOnlyLock = true
                                        }
                                    }
                                }
                                .padding(.vertical, 2)
                            }
                        }

                        if !skipped.isEmpty {
                            Section("已忽略的不兼容项 (\(skipped.count))") {
                                ForEach(skipped) { s in
                                    VStack(alignment: .leading, spacing: 2) {
                                        Text(s.name).font(.callout)
                                        Text(s.reason).font(.caption).foregroundStyle(.secondary)
                                    }
                                }
                            }
                        }
                    }
                    .listStyle(.bordered)
                }
            }
            .padding(20)
            .frame(maxWidth: .infinity, maxHeight: .infinity)

            Divider()

            HStack {
                Text("提示：Navicat 导出的密码为私有加密密文，出于开源合规不自动解密；可直接在上方补填密码或导入后双击补填（存入系统钥匙串）。")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Spacer()
                Button("关闭") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(importing ? "导入中..." : "导入选中的 \(selectedCount) 个连接") {
                    Task { await commitImport() }
                }
                .buttonStyle(.borderedProminent)
                .disabled(importing || selectedCount == 0)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 760, height: 540)
        .fileImporter(
            isPresented: $showingFileImporter,
            allowedContentTypes: [UTType.xml, UTType(filenameExtension: "ncx") ?? .xml, .data],
            allowsMultipleSelection: false
        ) { result in
            switch result {
            case .success(let urls):
                if let url = urls.first {
                    Task { await loadFile(url) }
                }
            case .failure(let err):
                errorMsg = err.localizedDescription
            }
        }
    }

    private func loadFile(_ url: URL) async {
        parsing = true
        errorMsg = nil
        defer { parsing = false }
        let accessed = url.startAccessingSecurityScopedResource()
        defer { if accessed { url.stopAccessingSecurityScopedResource() } }
        do {
            let xml = try String(contentsOf: url, encoding: .utf8)
            fileName = url.lastPathComponent
            let res = try await state.api.previewNavicatImport(xml: xml)
            rows = res.items.map { SelectableRow(selected: !$0.duplicateName, item: $0) }
            skipped = res.skipped
        } catch {
            errorMsg = "解析文件失败：\(error.localizedDescription)"
        }
    }

    private func commitImport() async {
        importing = true
        errorMsg = nil
        defer { importing = false }
        do {
            let payloads = rows.filter(\.selected).map(\.item.payload)
            let res = try await state.api.commitNavicatImport(items: payloads, skipDuplicate: skipDuplicate)
            await state.refreshAll()
            state.showToast("已导入 \(res.imported) 个 Navicat 连接（跳过重名 \(res.skippedDuplicates) 个）")
            dismiss()
        } catch {
            errorMsg = error.localizedDescription
        }
    }
}
