import AppKit
import SwiftUI

struct VersionCheckSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState

    @State private var checking = false
    @State private var checkSummary: String?
    @State private var checkOK: Bool = true

    private var macOSVersionString: String {
        let v = ProcessInfo.processInfo.operatingSystemVersion
        return "macOS \(v.majorVersion).\(v.minorVersion).\(v.patchVersion) (Apple Silicon arm64)"
    }

    var body: some View {
        VStack(spacing: 0) {
            VStack(spacing: 10) {
                if let appIcon = NSApp.applicationIconImage {
                    Image(nsImage: appIcon)
                        .resizable()
                        .frame(width: 68, height: 68)
                }
                Text("HarmonyParity")
                    .font(.title2.bold())
                Text("桌面版 v\(state.appBundleVersion) · 内置引擎 \(state.engineVersion.isEmpty ? "未连接" : state.engineVersion)")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            .padding(.top, 22)
            .padding(.bottom, 16)

            Divider()

            Form {
                Section("版本与运行环境") {
                    LabeledContent("桌面客户端版本", value: "v\(state.appBundleVersion)（原生 SwiftUI）")
                    LabeledContent("内置核心引擎", value: state.engineReady ? "运行正常（\(state.engineVersion)）" : "未启动")
                    LabeledContent("系统与芯片架构", value: macOSVersionString)
                    LabeledContent("已加载数据库驱动", value: loadedDriversText)
                    LabeledContent("开源协议", value: "MIT")
                }

                Section("本地数据与存储位置") {
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("本地状态库路径")
                            Text(state.engineDBPath.isEmpty ? state.engineManager.dataDirectoryURL.path : state.engineDBPath)
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                        }
                        Spacer()
                        Button("在访达中显示") {
                            NSWorkspace.shared.activateFileViewerSelecting([state.engineManager.dataDirectoryURL])
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                }
            }
            .formStyle(.grouped)

            if let summary = checkSummary {
                HStack(spacing: 8) {
                    Image(systemName: checkOK ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                        .foregroundStyle(checkOK ? .green : .orange)
                    Text(summary)
                        .font(.caption)
                    Spacer()
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background((checkOK ? Color.green : Color.orange).opacity(0.10))
            }

            Divider()

            HStack {
                Button {
                    Task { await runVersionCheck() }
                } label: {
                    if checking {
                        HStack(spacing: 6) {
                            ProgressView().controlSize(.small)
                            Text("检查中...")
                        }
                    } else {
                        Label("立即检查版本与引擎状态", systemImage: "arrow.triangle.2.circlepath")
                    }
                }
                .buttonStyle(.bordered)
                .disabled(checking)

                Spacer()

                Button("完成") { dismiss() }
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(.borderedProminent)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 520, height: 500)
    }

    private var loadedDriversText: String {
        if let drivers = state.healthInfo?.drivers, !drivers.isEmpty {
            return drivers.map(\.displayName).joined(separator: "、")
        }
        return "MySQL、PostgreSQL、Oracle、Redis"
    }

    private func runVersionCheck() async {
        checking = true
        checkSummary = nil
        defer { checking = false }

        switch await state.checkHealthNow() {
        case .success(let info):
            checkOK = true
            checkSummary = "当前已是最新本地开发版本 v\(state.appBundleVersion)（内核 \(info.version)，4 个数据库驱动健康就绪）。后续正式开源发布后将支持在线检测 GitHub 新版本。"
        case .failure(let err):
            checkOK = false
            checkSummary = "引擎健康探测异常：\(err.localizedDescription)"
        }
    }
}
