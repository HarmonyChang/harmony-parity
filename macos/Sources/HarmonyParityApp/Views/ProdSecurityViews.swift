import SwiftUI

struct ProdUnlockRequest: Identifiable {
    let id = UUID()
    let targetConn: Connection
    let actionCode: String
    let actionTitle: String
    let detailSummary: String
    let hasDangerousOps: Bool
    let onUnlocked: (String) -> Void
}

// MARK: - 生产环境安全解锁弹窗（支持 macOS Touch ID 指纹 + 专用安全密码）

struct ProdUnlockSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState
    let request: ProdUnlockRequest

    @State private var passcode: String = ""
    @State private var newPasscode: String = ""
    @State private var confirmPasscode: String = ""
    @State private var enableBioOnSetup: Bool = true
    @State private var verifying: Bool = false
    @State private var errorMsg: String?
    @State private var didAutoTriggerBio: Bool = false
    @FocusState private var focusedField: Field?

    private enum Field {
        case passcode
        case newPasscode
        case confirmPasscode
    }

    private var bio: BiometricAvailability {
        BiometricAuthService.checkAvailability()
    }

    private var canUseBioNow: Bool {
        state.prodGuardConfigured && state.prodBiometricEnabled && bio.available
    }

    var body: some View {
        VStack(spacing: 0) {
            // 顶部安全头部
            HStack(spacing: 12) {
                ZStack {
                    RoundedRectangle(cornerRadius: 12)
                        .fill(Color.red.opacity(0.14))
                        .frame(width: 44, height: 44)
                    Image(systemName: request.hasDangerousOps ? "exclamationmark.shield.fill" : "lock.shield.fill")
                        .font(.title2)
                        .foregroundStyle(.red)
                }

                VStack(alignment: .leading, spacing: 3) {
                    Text(state.prodGuardConfigured ? "生产环境安全解锁" : "首次设置生产环境专用安全密码")
                        .font(.headline)
                    HStack(spacing: 6) {
                        Text("目标生产库：\(request.targetConn.name)")
                            .font(.caption.weight(.semibold))
                            .foregroundStyle(.red)
                        Text("·")
                            .foregroundStyle(.secondary)
                        Text(request.actionTitle)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                Spacer()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 16)
            .background(Color.red.opacity(0.06))

            Divider()

            VStack(alignment: .leading, spacing: 14) {
                // 操作影响摘要卡片
                VStack(alignment: .leading, spacing: 6) {
                    Label("待授权操作摘要", systemImage: "doc.text.magnifyingglass")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                    Text(request.detailSummary)
                        .font(.callout)
                        .fixedSize(horizontal: false, vertical: true)
                    if request.hasDangerousOps {
                        Label("包含高危变更，请确认影响范围后再解锁执行。", systemImage: "exclamationmark.triangle.fill")
                            .font(.caption.weight(.medium))
                            .foregroundStyle(.red)
                    }
                }
                .padding(12)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))

                if state.prodGuardConfigured {
                    configuredUnlockContent
                } else {
                    firstTimeSetupContent
                }

                if let err = errorMsg {
                    HStack(alignment: .top, spacing: 6) {
                        Image(systemName: "xmark.circle.fill")
                            .foregroundStyle(.red)
                        Text(err)
                            .font(.caption)
                            .foregroundStyle(.red)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            .padding(20)

            Divider()

            HStack {
                if state.prodGuardConfigured {
                    Button {
                        dismiss()
                        state.showingProdSecuritySettingsSheet = true
                    } label: {
                        Label("密码与指纹设置", systemImage: "gearshape")
                    }
                    .buttonStyle(.link)
                    .font(.caption)
                }

                Spacer()

                Button("取消") {
                    dismiss()
                }
                .keyboardShortcut(.cancelAction)
                .disabled(verifying)

                if state.prodGuardConfigured {
                    Button {
                        Task { await unlockWithPasscode() }
                    } label: {
                        if verifying {
                            HStack(spacing: 6) {
                                ProgressView().controlSize(.small)
                                Text("验证中...")
                            }
                        } else {
                            Label("验证密码并继续", systemImage: "lock.open.fill")
                        }
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(.red)
                    .disabled(passcode.isEmpty || verifying)
                } else {
                    Button {
                        Task { await setupAndUnlock() }
                    } label: {
                        if verifying {
                            HStack(spacing: 6) {
                                ProgressView().controlSize(.small)
                                Text("保存并解锁...")
                            }
                        } else {
                            Label("保存密码并解锁执行", systemImage: "checkmark.shield.fill")
                        }
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(.red)
                    .disabled(newPasscode.count < 6 || newPasscode != confirmPasscode || verifying)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 470)
        .onAppear {
            enableBioOnSetup = bio.available
            if canUseBioNow && !didAutoTriggerBio {
                didAutoTriggerBio = true
                Task {
                    try? await Task.sleep(for: .milliseconds(220))
                    await unlockWithBiometric()
                }
            } else {
                focusedField = state.prodGuardConfigured ? .passcode : .newPasscode
            }
        }
    }

    @ViewBuilder
    private var configuredUnlockContent: some View {
        if canUseBioNow {
            Button {
                Task { await unlockWithBiometric() }
            } label: {
                HStack(spacing: 10) {
                    Image(systemName: bio.symbolName)
                        .font(.title3)
                    VStack(alignment: .leading, spacing: 1) {
                        Text("使用 \(bio.displayName) 一键解锁")
                            .font(.callout.weight(.semibold))
                        Text("调用系统生物识别验证，通过后自动签发一次性操作票据")
                            .font(.caption2)
                            .opacity(0.85)
                    }
                    Spacer()
                    if verifying {
                        ProgressView().controlSize(.small)
                    } else {
                        Image(systemName: "chevron.right")
                            .font(.caption)
                    }
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
                .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .disabled(verifying)

            HStack {
                Rectangle().fill(Color.primary.opacity(0.1)).frame(height: 1)
                Text("或输入专用安全密码")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                Rectangle().fill(Color.primary.opacity(0.1)).frame(height: 1)
            }
        }

        VStack(alignment: .leading, spacing: 6) {
            Text("生产专用安全密码")
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
            SecureField("请输入生产专用安全密码（回车立即解锁）", text: $passcode)
                .textFieldStyle(.roundedBorder)
                .focused($focusedField, equals: .passcode)
                .onSubmit {
                    if !passcode.isEmpty && !verifying {
                        Task { await unlockWithPasscode() }
                    }
                }
            if state.prodBiometricEnabled && !bio.available, let reason = bio.unavailableReason {
                Text("当前未检测到可用 Touch ID（\(reason)），请使用专用密码解锁。")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder
    private var firstTimeSetupContent: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("为避免误操作正式库，HarmonyParity 使用独立的「生产专用安全密码」（scrypt 哈希保存在 macOS 系统钥匙串，不落盘明文），并可结合 Touch ID 一键指纹解锁。")
                .font(.caption)
                .foregroundStyle(.secondary)

            VStack(alignment: .leading, spacing: 4) {
                Text("设置专用安全密码（至少 6 位）")
                    .font(.caption.weight(.semibold))
                SecureField("请输入至少 6 位专用安全密码", text: $newPasscode)
                    .textFieldStyle(.roundedBorder)
                    .focused($focusedField, equals: .newPasscode)
            }

            VStack(alignment: .leading, spacing: 4) {
                Text("再次确认密码")
                    .font(.caption.weight(.semibold))
                SecureField("请再次输入相同密码", text: $confirmPasscode)
                    .textFieldStyle(.roundedBorder)
                    .focused($focusedField, equals: .confirmPasscode)
                    .onSubmit {
                        if newPasscode.count >= 6 && newPasscode == confirmPasscode && !verifying {
                            Task { await setupAndUnlock() }
                        }
                    }
                if !confirmPasscode.isEmpty && newPasscode != confirmPasscode {
                    Text("两次输入的密码不一致")
                        .font(.caption2)
                        .foregroundStyle(.red)
                }
            }

            if bio.available {
                Toggle(isOn: $enableBioOnSetup) {
                    Label("同时启用 macOS \(bio.displayName) 快捷解锁（推荐）", systemImage: bio.symbolName)
                        .font(.callout)
                }
                .toggleStyle(.checkbox)
            }
        }
    }

    private func unlockWithBiometric() async {
        guard !verifying else { return }
        verifying = true
        errorMsg = nil
        defer { verifying = false }

        let reason = "验证指纹以解锁生产库「\(request.targetConn.name)」：\(request.actionTitle)"
        switch await BiometricAuthService.authenticate(reason: reason) {
        case .success:
            do {
                let res = try await state.api.unlockProdGuard(
                    targetConnID: request.targetConn.id,
                    action: request.actionCode,
                    biometricVerified: true
                )
                dismiss()
                request.onUnlocked(res.unlockToken)
            } catch {
                errorMsg = error.localizedDescription
                focusedField = .passcode
            }
        case .cancelled:
            focusedField = .passcode
        case .failed(let msg):
            errorMsg = msg
            focusedField = .passcode
        }
    }

    private func unlockWithPasscode() async {
        guard !verifying, !passcode.isEmpty else { return }
        verifying = true
        errorMsg = nil
        defer { verifying = false }

        do {
            let res = try await state.api.unlockProdGuard(
                targetConnID: request.targetConn.id,
                action: request.actionCode,
                passcode: passcode,
                biometricVerified: false
            )
            dismiss()
            request.onUnlocked(res.unlockToken)
        } catch {
            errorMsg = error.localizedDescription
            passcode = ""
            focusedField = .passcode
        }
    }

    private func setupAndUnlock() async {
        guard !verifying else { return }
        guard newPasscode.count >= 6 else {
            errorMsg = "专用安全密码长度不能少于 6 位"
            return
        }
        guard newPasscode == confirmPasscode else {
            errorMsg = "两次输入的密码不一致"
            return
        }
        verifying = true
        errorMsg = nil
        defer { verifying = false }

        do {
            let status = try await state.api.configureProdGuard(
                newPasscode: newPasscode,
                biometricEnabled: bio.available && enableBioOnSetup
            )
            state.prodGuardConfigured = status.configured
            state.prodBiometricEnabled = status.biometricEnabled

            let res = try await state.api.unlockProdGuard(
                targetConnID: request.targetConn.id,
                action: request.actionCode,
                passcode: newPasscode,
                biometricVerified: false
            )
            state.showToast("已启用生产专用安全密码")
            dismiss()
            request.onUnlocked(res.unlockToken)
        } catch {
            errorMsg = error.localizedDescription
        }
    }
}

// MARK: - 生产安全锁设置弹窗（修改专用密码 / 开关 Touch ID）

struct ProdSecuritySettingsSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState

    @State private var currentPasscode: String = ""
    @State private var newPasscode: String = ""
    @State private var confirmPasscode: String = ""
    @State private var biometricEnabled: Bool = true
    @State private var saving: Bool = false
    @State private var errorMsg: String?

    private var bio: BiometricAvailability {
        BiometricAuthService.checkAvailability()
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 10) {
                Image(systemName: "lock.shield.fill")
                    .font(.title2)
                    .foregroundStyle(.red)
                VStack(alignment: .leading, spacing: 2) {
                    Text("生产环境安全锁设置")
                        .font(.headline)
                    Text("涉及生产库的写操作（DDL 变更、数据同步、Redis 迁移与解除只读锁）均通过此密码或指纹验证解锁。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)

            Divider()

            Form {
                Section("当前防护状态") {
                    LabeledContent("专用安全密码") {
                        Text(state.prodGuardConfigured ? "已启用（scrypt 哈希存于系统钥匙串）" : "尚未设置")
                            .foregroundStyle(state.prodGuardConfigured ? .green : .orange)
                    }
                    LabeledContent("macOS 生物识别") {
                        if bio.available {
                            Text("支持 \(bio.displayName)")
                                .foregroundStyle(.green)
                        } else {
                            Text(bio.unavailableReason ?? "当前不可用")
                                .foregroundStyle(.secondary)
                        }
                    }
                    Toggle(isOn: $biometricEnabled) {
                        Label("允许使用 \(bio.displayName) 快捷解锁生产操作", systemImage: bio.symbolName)
                    }
                    .disabled(!bio.available)
                }

                Section(state.prodGuardConfigured ? "身份验证与密码修改" : "设置生产专用安全密码") {
                    if state.prodGuardConfigured {
                        SecureField("当前专用密码（若仅切换指纹且已启用指纹可留空用指纹验证）", text: $currentPasscode)
                    }
                    SecureField(state.prodGuardConfigured ? "新专用密码（留空则不修改密码）" : "新专用密码（至少 6 位）", text: $newPasscode)
                    if !newPasscode.isEmpty || !state.prodGuardConfigured {
                        SecureField("再次确认新密码", text: $confirmPasscode)
                    }
                }

                if let err = errorMsg {
                    Section {
                        Label(err, systemImage: "xmark.circle.fill")
                            .foregroundStyle(.red)
                            .font(.caption)
                    }
                }
            }
            .formStyle(.grouped)

            Divider()

            HStack {
                Spacer()
                Button("取消") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .disabled(saving)

                Button {
                    Task { await saveSettings() }
                } label: {
                    if saving {
                        HStack(spacing: 6) {
                            ProgressView().controlSize(.small)
                            Text("保存中...")
                        }
                    } else {
                        Text("保存设置")
                    }
                }
                .buttonStyle(.borderedProminent)
                .disabled(saving || (!state.prodGuardConfigured && newPasscode.count < 6))
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 520, height: 420)
        .onAppear {
            biometricEnabled = state.prodGuardConfigured ? state.prodBiometricEnabled : bio.available
        }
    }

    private func saveSettings() async {
        errorMsg = nil
        if !newPasscode.isEmpty {
            if newPasscode.count < 6 {
                errorMsg = "专用安全密码长度不能少于 6 位"
                return
            }
            if newPasscode != confirmPasscode {
                errorMsg = "两次输入的新密码不一致"
                return
            }
        } else if !state.prodGuardConfigured {
            errorMsg = "请设置至少 6 位的生产专用安全密码"
            return
        }

        saving = true
        defer { saving = false }

        var bioVerified = false
        if state.prodGuardConfigured && currentPasscode.isEmpty {
            if state.prodBiometricEnabled && bio.available {
                switch await BiometricAuthService.authenticate(reason: "验证指纹以修改生产环境安全锁设置") {
                case .success:
                    bioVerified = true
                case .cancelled:
                    return
                case .failed(let msg):
                    errorMsg = msg
                    return
                }
            } else {
                errorMsg = "请输入当前专用安全密码以验证身份"
                return
            }
        }

        do {
            let status = try await state.api.configureProdGuard(
                currentPasscode: currentPasscode,
                newPasscode: newPasscode,
                biometricEnabled: bio.available && biometricEnabled,
                biometricVerified: bioVerified
            )
            state.prodGuardConfigured = status.configured
            state.prodBiometricEnabled = status.biometricEnabled
            await state.refreshAll()
            state.showToast("生产安全锁设置已更新")
            dismiss()
        } catch {
            errorMsg = error.localizedDescription
        }
    }
}
