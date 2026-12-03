import AppKit
import SwiftUI

struct ConnectionSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState
    let editing: Connection?
    var cloningFrom: Connection? = nil

    @State private var initialized: Bool = false
    @State private var reuseSourceSecrets: Bool = true
    @State private var name: String = ""
    @State private var dialect: Dialect = .mysql
    @State private var envTag: EnvTag = .dev
    @State private var readOnlyLock: Bool = false
    @State private var host: String = "127.0.0.1"
    @State private var portText: String = "3306"
    @State private var databaseName: String = ""
    @State private var oracleMode: String = "service_name"
    @State private var redisDB: Int = 0
    @State private var username: String = "root"
    @State private var password: String = ""
    @State private var tlsEnabled: Bool = false
    @State private var tlsSkipVerify: Bool = false

    @State private var sshEnabled: Bool = false
    @State private var sshHost: String = ""
    @State private var sshPortText: String = "22"
    @State private var sshUser: String = ""
    @State private var sshAuthType: String = "private_key"
    @State private var sshKeyPath: String = "~/.ssh/id_ed25519"
    @State private var sshPassword: String = ""
    @State private var sshPassphrase: String = ""

    @State private var testing: Bool = false
    @State private var saving: Bool = false
    @State private var testResult: TestConnectionResult?
    @State private var errorMsg: String?

    var body: some View {
        VStack(spacing: 0) {
            // 顶部标题条
            HStack {
                Image(systemName: dialect.sfSymbol)
                    .font(.title3)
                    .foregroundStyle(dialect.accentColor)
                VStack(alignment: .leading, spacing: 2) {
                    Text(editing != nil ? "编辑数据库连接" : (cloningFrom != nil ? "复制数据库连接" : "新建数据库连接"))
                        .font(.headline)
                    Text(cloningFrom != nil
                        ? "已预填源连接参数，修改名称、端口或用户名后即可快速保存；密码与 SSH 口令存入系统钥匙串。"
                        : "密码与 SSH 口令直接写入 macOS 系统钥匙串，本地 SQLite 零明文。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)

            Divider()

            Form {
                Section("基本配置") {
                    TextField("连接名称", text: $name, prompt: Text("例如 订单库-测试"))

                    Picker("数据库类型", selection: $dialect) {
                        ForEach(Dialect.allCases) { d in
                            Label(d.displayName, systemImage: d.sfSymbol).tag(d)
                        }
                    }
                    .onChange(of: dialect) { _, newValue in
                        if initialized && editing == nil && cloningFrom == nil {
                            portText = String(newValue.defaultPort)
                            username = newValue.defaultUsername
                        }
                    }

                    Picker("环境标签", selection: $envTag) {
                        ForEach(EnvTag.allCases) { env in
                            Text(env.displayName).tag(env)
                        }
                    }
                    .onChange(of: envTag) { _, newEnv in
                        if initialized && newEnv == .prod {
                            readOnlyLock = true
                        }
                    }

                    Toggle(isOn: $readOnlyLock) {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("开启写入只读锁")
                            Text(editing == nil && envTag == .prod
                                ? "新建生产环境连接保存时默认加锁防误写；如需作为写入目标，保存后可右键连接或在此弹窗中一键关闭。"
                                : "开启后仅允许作为源库读取，防止误把生产库选作写入目标；关闭后保存即可解除只读锁。")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                }

                Section("服务器与凭证") {
                    HStack {
                        TextField("主机地址", text: $host, prompt: Text("127.0.0.1"))
                        TextField("端口", text: $portText)
                            .frame(width: 90)
                    }

                    if dialect == .redis {
                        Stepper("默认 DB 编号：\(redisDB)", value: $redisDB, in: 0...15)
                    } else {
                        TextField(dialect.dbFieldLabel, text: $databaseName, prompt: Text(dialect.dbPlaceholder))
                    }

                    if dialect == .oracle {
                        Picker("Oracle 连接方式", selection: $oracleMode) {
                            Text("Service Name").tag("service_name")
                            Text("SID").tag("sid")
                        }
                        .pickerStyle(.segmented)
                    }

                    TextField("用户名", text: $username, prompt: Text(dialect == .redis ? "ACL 用户名（可选）" : "用户名"))
                    SecureField(
                        "密码（存系统钥匙串）",
                        text: $password,
                        prompt: Text(editing != nil
                            ? "留空保持原密码不变"
                            : (cloningFrom != nil && reuseSourceSecrets ? "留空复用原连接密码，或输入新密码覆盖" : "输入数据库密码"))
                    )
                    if let src = cloningFrom, src.hasSecret {
                        Toggle(isOn: $reuseSourceSecrets) {
                            Text("留空密码时自动复用「\(src.name)」的钥匙串密码与 SSH 口令")
                                .font(.caption)
                        }
                    }

                    Toggle("启用 SSL / TLS 加密连接", isOn: $tlsEnabled)
                    if tlsEnabled {
                        Toggle("跳过自签名证书校验", isOn: $tlsSkipVerify)
                    }
                }

                Section("SSH 跳板机隧道") {
                    Toggle("通过 SSH 跳板机转发连接", isOn: $sshEnabled)
                    if sshEnabled {
                        HStack {
                            TextField("跳板机主机", text: $sshHost, prompt: Text("bastion.example.com"))
                            TextField("端口", text: $sshPortText)
                                .frame(width: 80)
                        }
                        TextField("SSH 用户名", text: $sshUser)
                        Picker("认证方式", selection: $sshAuthType) {
                            Text("私钥文件").tag("private_key")
                            Text("SSH 密码").tag("password")
                        }
                        .pickerStyle(.segmented)

                        if sshAuthType == "private_key" {
                            HStack {
                                TextField("私钥路径", text: $sshKeyPath)
                                Button("选择...") {
                                    pickSSHKeyFile()
                                }
                            }
                            SecureField("私钥口令（无口令可留空）", text: $sshPassphrase)
                        } else {
                            SecureField("SSH 登录密码", text: $sshPassword)
                        }
                    }
                }
            }
            .formStyle(.grouped)

            // 连通性测试或错误反馈条（完整多行展示 + 一键复制详情，绝不截断底层错误码）
            if let res = testResult {
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: res.ok ? "checkmark.circle.fill" : "xmark.circle.fill")
                        .foregroundStyle(res.ok ? .green : .red)
                        .padding(.top, 1)
                    Text(res.ok
                        ? "连接成功（\(res.latencyMS) ms）\(res.serverVersion.map { "· \($0)" } ?? "")"
                        : "连接失败：\(res.error ?? "未知错误")")
                        .font(.caption)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    if !res.ok, let errText = res.error, !errText.isEmpty {
                        Button("复制报错") {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(errText, forType: .string)
                            state.showToast("已复制完整报错信息")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                    }
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background((res.ok ? Color.green : Color.red).opacity(0.10))
            } else if let err = errorMsg {
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .foregroundStyle(.red)
                        .padding(.top, 1)
                    Text(err)
                        .font(.caption)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background(Color.red.opacity(0.10))
            }

            Divider()

            // 原生吸底操作栏：左侧「测试连接」，右侧「取消」「保存」
            HStack {
                Button {
                    Task { await runDraftTest() }
                } label: {
                    if testing {
                        HStack(spacing: 6) {
                            ProgressView().controlSize(.small)
                            Text("测试中...")
                        }
                    } else {
                        Label("测试连接", systemImage: "bolt.fill")
                    }
                }
                .buttonStyle(.bordered)
                .disabled(testing || host.trimmingCharacters(in: .whitespaces).isEmpty)

                Spacer()

                Button("取消") {
                    dismiss()
                }
                .keyboardShortcut(.cancelAction)

                Button(saving ? "保存中..." : "保存连接") {
                    Task { await saveConnection() }
                }
                .buttonStyle(.borderedProminent)
                .keyboardShortcut(.defaultAction)
                .disabled(saving || name.trimmingCharacters(in: .whitespaces).isEmpty || host.trimmingCharacters(in: .whitespaces).isEmpty)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 560, height: 640)
        .onAppear { loadEditingState() }
    }

    private func loadEditingState() {
        defer { initialized = true }
        let source = editing ?? cloningFrom
        guard let c = source else { return }
        if editing != nil {
            name = c.name
        } else {
            name = state.uniqueCopyName(baseName: c.name)
            reuseSourceSecrets = c.hasSecret
        }
        dialect = c.dialect
        envTag = c.envTag
        readOnlyLock = c.readOnlyLock
        host = c.host
        portText = String(c.port)
        databaseName = c.databaseName
        oracleMode = c.oracleMode ?? "service_name"
        redisDB = c.redisDB ?? 0
        username = c.username
        tlsEnabled = c.tls?.enabled ?? false
        tlsSkipVerify = c.tls?.skipVerify ?? false
        if let ssh = c.ssh, ssh.enabled {
            sshEnabled = true
            sshHost = ssh.host
            sshPortText = String(ssh.port)
            sshUser = ssh.username
            sshAuthType = ssh.authType
            sshKeyPath = ssh.privateKeyPath ?? "~/.ssh/id_ed25519"
        }
    }

    private func buildPayload() -> ConnectionPayload {
        let port = Int(portText) ?? dialect.defaultPort
        let sshPayload: SSHConfigInput? = sshEnabled ? SSHConfigInput(
            enabled: true,
            host: sshHost,
            port: Int(sshPortText) ?? 22,
            username: sshUser,
            authType: sshAuthType,
            privateKeyPath: sshAuthType == "private_key" ? sshKeyPath : nil,
            password: sshPassword.isEmpty ? nil : sshPassword,
            passphrase: sshPassphrase.isEmpty ? nil : sshPassphrase
        ) : nil

        let tlsPayload: TLSConfig? = tlsEnabled ? TLSConfig(enabled: true, skipVerify: tlsSkipVerify) : nil

        return ConnectionPayload(
            existingID: editing?.id,
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            dialect: dialect,
            envTag: envTag,
            readOnlyLock: readOnlyLock,
            host: host.trimmingCharacters(in: .whitespacesAndNewlines),
            port: port,
            databaseName: dialect == .redis ? "" : databaseName.trimmingCharacters(in: .whitespacesAndNewlines),
            oracleMode: dialect == .oracle ? oracleMode : nil,
            redisDB: dialect == .redis ? redisDB : nil,
            username: username.trimmingCharacters(in: .whitespacesAndNewlines),
            password: password.isEmpty ? nil : password,
            cloneSecretsFromID: (editing == nil && reuseSourceSecrets) ? cloningFrom?.id : nil,
            ssh: sshPayload,
            tls: tlsPayload
        )
    }

    private func runDraftTest() async {
        testing = true
        testResult = nil
        errorMsg = nil
        defer { testing = false }
        do {
            testResult = try await state.api.testDraftConnection(buildPayload())
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func saveConnection() async {
        saving = true
        errorMsg = nil
        defer { saving = false }
        do {
            let payload = buildPayload()
            if let existing = editing {
                _ = try await state.api.updateConnection(id: existing.id, payload)
                state.showToast("已更新连接「\(payload.name)」")
            } else {
                _ = try await state.api.createConnection(payload)
                state.showToast("已创建连接「\(payload.name)」")
            }
            await state.refreshAll()
            dismiss()
        } catch {
            errorMsg = error.localizedDescription
        }
    }

    private func pickSSHKeyFile() {
        let panel = NSOpenPanel()
        panel.title = "选择 SSH 私钥文件"
        panel.showsHiddenFiles = true
        panel.allowsMultipleSelection = false
        panel.canChooseDirectories = false
        panel.directoryURL = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".ssh")
        if panel.runModal() == .OK, let url = panel.url {
            sshKeyPath = url.path
        }
    }
}
