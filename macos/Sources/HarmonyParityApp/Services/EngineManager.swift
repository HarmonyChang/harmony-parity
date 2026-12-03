import Foundation
import Security

struct EngineHandshake: Codable {
    let ready: Bool
    let baseURL: String
    let version: String
    let dbPath: String?

    enum CodingKeys: String, CodingKey {
        case ready, version
        case baseURL = "base_url"
        case dbPath = "db_path"
    }
}

final class EngineManager {
    private let lock = NSLock()
    private var process: Process?
    private var stdinPipe: Pipe?
    private(set) var baseURL: String = ""
    private(set) var sessionToken: String = ""
    private(set) var version: String = ""
    private(set) var dbPath: String = ""

    var dataDirectoryURL: URL {
        let fm = FileManager.default
        let appSupport = fm.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent(".harmony-parity")
        let dir = appSupport.appendingPathComponent("HarmonyParity", isDirectory: true)
        try? fm.createDirectory(at: dir, withIntermediateDirectories: true)
        migrateLegacyDesktopDBIfNeeded(appSupport: appSupport, targetDir: dir)
        return dir
    }

    private func migrateLegacyDesktopDBIfNeeded(appSupport: URL, targetDir: URL) {
        let fm = FileManager.default
        let targetDB = targetDir.appendingPathComponent("harmony-parity.db")
        if fm.fileExists(atPath: targetDB.path) {
            return
        }
        let legacyDB = appSupport.appendingPathComponent("DBParity", isDirectory: true)
            .appendingPathComponent("dbparity.db")
        guard fm.fileExists(atPath: legacyDB.path) else { return }
        for suffix in ["", "-wal", "-shm"] {
            let src = URL(fileURLWithPath: legacyDB.path + suffix)
            let dst = URL(fileURLWithPath: targetDB.path + suffix)
            if fm.fileExists(atPath: src.path) && !fm.fileExists(atPath: dst.path) {
                try? fm.copyItem(at: src, to: dst)
            }
        }
    }

    func start() async throws -> (baseURL: String, token: String, version: String, dbPath: String) {
        stop()

        let binaryURL = try resolveEngineBinary()
        let token = generateRandomHexToken(byteCount: 32)
        let dataDir = dataDirectoryURL

        let proc = Process()
        proc.executableURL = binaryURL
        proc.arguments = [
            "serve",
            "--addr", "127.0.0.1:0",
            "--data-dir", dataDir.path,
            "--token", token,
            "--json-ready",
            "--watch-stdin"
        ]

        let inPipe = Pipe()
        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        proc.standardInput = inPipe
        proc.standardOutput = stdoutPipe
        proc.standardError = stderrPipe

        try proc.run()
        setActiveProcess(proc, stdinPipe: inPipe, token: token)

        let handshake: EngineHandshake = try await withCheckedThrowingContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                let handle = stdoutPipe.fileHandleForReading
                var buffer = Data()
                let deadline = Date().addingTimeInterval(10)

                while Date() < deadline {
                    let chunk = handle.availableData
                    if chunk.isEmpty {
                        break
                    }
                    buffer.append(chunk)
                    if let newlineIndex = buffer.firstIndex(of: 0x0A) {
                        let lineData = buffer.subdata(in: 0..<newlineIndex)
                        if let parsed = try? JSONDecoder().decode(EngineHandshake.self, from: lineData), parsed.ready {
                            continuation.resume(returning: parsed)
                            return
                        }
                    }
                }

                let errData = stderrPipe.fileHandleForReading.readDataToEndOfFile()
                let errText = String(data: errData, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "内置引擎启动超时"
                continuation.resume(throwing: NSError(
                    domain: "HarmonyParityEngine",
                    code: 1,
                    userInfo: [NSLocalizedDescriptionKey: "内置同步引擎启动失败：\(errText)"]
                ))
            }
        }

        self.baseURL = handshake.baseURL
        self.version = handshake.version
        self.dbPath = handshake.dbPath ?? dataDir.appendingPathComponent("harmony-parity.db").path

        // 握手完成后持续排空子进程输出管道，避免长任务期间管道写满阻塞
        stdoutPipe.fileHandleForReading.readabilityHandler = { handle in
            _ = handle.availableData
        }
        stderrPipe.fileHandleForReading.readabilityHandler = { handle in
            _ = handle.availableData
        }
        return (handshake.baseURL, token, handshake.version, self.dbPath)
    }

    private func setActiveProcess(_ proc: Process, stdinPipe: Pipe, token: String) {
        lock.withLock {
            self.process = proc
            self.stdinPipe = stdinPipe
            self.sessionToken = token
        }
    }

    /// 同步关闭内置引擎进程，供 applicationWillTerminate 直接调用，杜绝后台进程残留
    func stop() {
        let (proc, inPipe): (Process?, Pipe?) = lock.withLock {
            let p = process
            let pipe = stdinPipe
            process = nil
            stdinPipe = nil
            return (p, pipe)
        }

        // 1. 立即关闭 stdin 写端，触发 Go 引擎 --watch-stdin 的 EOF 优雅退出
        try? inPipe?.fileHandleForWriting.close()

        guard let proc else { return }
        if proc.isRunning {
            proc.terminate()
            let deadline = Date().addingTimeInterval(1.5)
            while proc.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.03)
            }
            if proc.isRunning {
                kill(proc.processIdentifier, SIGKILL)
            }
        }
    }

    private func resolveEngineBinary() throws -> URL {
        let fm = FileManager.default
        var candidates: [URL] = []

        if let execDir = Bundle.main.executableURL?.deletingLastPathComponent() {
            candidates.append(execDir.appendingPathComponent("harmony-parity-engine"))
            candidates.append(execDir.appendingPathComponent("harmony-parity"))
        }
        if let resDir = Bundle.main.resourceURL {
            candidates.append(resDir.appendingPathComponent("harmony-parity-engine"))
        }
        let cwd = URL(fileURLWithPath: fm.currentDirectoryPath)
        candidates.append(cwd.appendingPathComponent("../engine/bin/harmony-parity").standardizedFileURL)
        candidates.append(cwd.appendingPathComponent("engine/bin/harmony-parity").standardizedFileURL)

        for url in candidates {
            if fm.isExecutableFile(atPath: url.path) {
                return url
            }
        }
        throw NSError(
            domain: "HarmonyParityEngine",
            code: 2,
            userInfo: [NSLocalizedDescriptionKey: "未找到内置引擎二进制文件 (harmony-parity-engine)，请重新执行打包脚本。"]
        )
    }

    private func generateRandomHexToken(byteCount: Int) -> String {
        var bytes = [UInt8](repeating: 0, count: byteCount)
        _ = SecRandomCopyBytes(kSecRandomDefault, byteCount, &bytes)
        return bytes.map { String(format: "%02x", $0) }.joined()
    }
}
