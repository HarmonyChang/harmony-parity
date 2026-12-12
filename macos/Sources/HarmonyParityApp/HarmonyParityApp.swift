import AppKit
import SwiftUI

final class AppDelegate: NSObject, NSApplicationDelegate {
    /// 直接强引用引擎管理器，确保 applicationWillTerminate 同步关闭内置引擎、零后台残留
    var engineManager: EngineManager?
    private var windowCloseObserver: NSObjectProtocol?

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.regular)
        NSApp.activate(ignoringOtherApps: true)

        // 监听窗口关闭：当最后一个主窗口关闭时立即触发彻底退出（避免点击红叉后留在程序坞后台）
        windowCloseObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.willCloseNotification,
            object: nil,
            queue: .main
        ) { _ in
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.08) {
                let visibleMainWindows = NSApp.windows.filter { win in
                    win.isVisible && win.canBecomeMain && !(win is NSPanel)
                }
                if visibleMainWindows.isEmpty {
                    NSApp.terminate(nil)
                }
            }
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        if let obs = windowCloseObserver {
            NotificationCenter.default.removeObserver(obs)
            windowCloseObserver = nil
        }
        // 同步执行清理（切勿包裹在异步 Task 中，否则系统会在清理前杀掉主进程导致子进程残留）
        engineManager?.stop()
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        true
    }
}

@main
struct HarmonyParityApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var appDelegate
    @State private var appState = AppState()

    var body: some Scene {
        WindowGroup("HarmonyParity") {
            MainWorkspaceView(state: appState)
                .frame(minWidth: 1060, minHeight: 680)
                .task {
                    appDelegate.engineManager = appState.engineManager
                    await appState.boot()
                }
        }
        .defaultSize(width: 1320, height: 840)
        .commands {
            CommandGroup(after: .appInfo) {
                Button("生产环境安全锁设置...") {
                    appState.showingProdSecuritySettingsSheet = true
                }
                .keyboardShortcut("l", modifiers: [.command, .shift])

                Button("检查版本与运行状态...") {
                    appState.showingVersionSheet = true
                }
                .keyboardShortcut("u", modifiers: [.command, .shift])
            }

            CommandGroup(replacing: .newItem) {
                Button("新建数据库连接...") {
                    appState.openNewConnection()
                }
                .keyboardShortcut("n", modifiers: .command)

                Button("导入 Navicat 连接 (.ncx)...") {
                    appState.showingNavicatImportSheet = true
                }
                .keyboardShortcut("i", modifiers: [.command, .shift])

                Divider()

                Button("刷新连接与审计记录") {
                    Task { await appState.refreshAll() }
                }
                .keyboardShortcut("r", modifiers: .command)
            }

            CommandGroup(replacing: .help) {
                Button("HarmonyParity 使用帮助与操作指南...") {
                    appState.showingHelpSheet = true
                }
                .keyboardShortcut("?", modifiers: .command)

                Divider()

                Button("检查版本与运行环境...") {
                    appState.showingVersionSheet = true
                }
            }
        }
    }
}
