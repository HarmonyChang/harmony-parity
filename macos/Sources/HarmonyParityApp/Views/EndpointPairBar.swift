import SwiftUI

struct EndpointPairBar: View {
    let connections: [Connection]
    let allowedDialects: Set<Dialect>

    @Binding var sourceConnID: String
    @Binding var targetConnID: String
    @Binding var sourceSchema: String
    @Binding var targetSchema: String
    let sourceSchemas: [String]
    let targetSchemas: [String]
    var prodGuardConfigured: Bool = false
    var prodBiometricEnabled: Bool = false
    var onUnlockTarget: ((Connection) -> Void)? = nil
    var onEditTarget: ((Connection) -> Void)? = nil
    var onOpenSecuritySettings: (() -> Void)? = nil

    private var filtered: [Connection] {
        connections.filter { allowedDialects.contains($0.dialect) }
    }

    private var srcConn: Connection? {
        filtered.first { $0.id == sourceConnID }
    }

    private var dstConn: Connection? {
        filtered.first { $0.id == targetConnID }
    }

    private var dialectMismatch: Bool {
        if let s = srcConn, let d = dstConn { return s.dialect != d.dialect }
        return false
    }

    private var sameConn: Bool {
        !sourceConnID.isEmpty && sourceConnID == targetConnID && sourceSchema == targetSchema
    }

    var body: some View {
        VStack(spacing: 10) {
            HStack(spacing: 12) {
                endpointCard(
                    title: "源库（只读抽取端）",
                    accent: .blue,
                    connID: $sourceConnID,
                    schema: $sourceSchema,
                    schemas: sourceSchemas,
                    selected: srcConn
                )

                Button {
                    let tmpID = sourceConnID
                    sourceConnID = targetConnID
                    targetConnID = tmpID
                } label: {
                    Image(systemName: "arrow.left.arrow.right")
                        .font(.system(size: 13, weight: .semibold))
                        .frame(width: 30, height: 30)
                }
                .buttonStyle(.bordered)
                .help("互换源库与目标库方向")
                .disabled(sourceConnID.isEmpty && targetConnID.isEmpty)

                endpointCard(
                    title: "目标库（写入变更端）",
                    accent: dstConn?.envTag == .prod ? .red : .teal,
                    connID: $targetConnID,
                    schema: $targetSchema,
                    schemas: targetSchemas,
                    selected: dstConn
                )
            }

            if dialectMismatch {
                warningBanner(
                    icon: "exclamationmark.triangle.fill",
                    color: .orange,
                    text: "当前仅支持同构数据库对比与同步，源库与目标库类型必须一致。"
                )
            } else if sameConn {
                warningBanner(
                    icon: "exclamationmark.triangle.fill",
                    color: .orange,
                    text: "源库与目标库指向了同一个实例的同一个库 / 模式，请检查同步方向。"
                )
            }

            if let dst = dstConn, dst.readOnlyLock || dst.envTag == .prod {
                HStack(spacing: 10) {
                    Image(systemName: dst.readOnlyLock ? "lock.shield.fill" : (prodBiometricEnabled ? "touchid" : "key.fill"))
                        .foregroundStyle(.red)
                    Text(dst.readOnlyLock
                        ? "目标端「\(dst.name)」已开启写入只读锁，禁止写入；解除只读锁后才可执行写入\(dst.envTag == .prod ? "（执行前需指纹 / 专用密码解锁）" : "")。"
                        : (prodGuardConfigured
                            ? "生产环境防护：目标端「\(dst.name)」为生产库，执行写入时将弹出安全验证（\(prodBiometricEnabled ? "支持 Touch ID 指纹或专用安全密码" : "专用安全密码")）。"
                            : "生产环境防护：目标端「\(dst.name)」为生产库，首次执行写入时将引导设置专用安全密码（支持 Touch ID 指纹解锁）。"))
                        .font(.caption.weight(.medium))
                        .foregroundStyle(.red)
                    Spacer()
                    if dst.readOnlyLock {
                        if let onUnlock = onUnlockTarget {
                            Button(dst.envTag == .prod ? "验证并解除只读锁" : "解除只读锁") {
                                onUnlock(dst)
                            }
                            .buttonStyle(.borderedProminent)
                            .tint(.red)
                            .controlSize(.small)
                        }
                        if let onEdit = onEditTarget {
                            Button("编辑连接") {
                                onEdit(dst)
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                        }
                    } else if let onSec = onOpenSecuritySettings {
                        Button {
                            onSec()
                        } label: {
                            Label(prodGuardConfigured ? "安全锁设置" : "立即设置密码", systemImage: "lock.shield")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
                .background(Color.red.opacity(0.10), in: RoundedRectangle(cornerRadius: 8))
                .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.red.opacity(0.35), lineWidth: 1))
            }
        }
    }

    private func endpointCard(
        title: String,
        accent: Color,
        connID: Binding<String>,
        schema: Binding<String>,
        schemas: [String],
        selected: Connection?
    ) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(title)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(accent)
                Spacer()
                if let c = selected {
                    Text(c.envTag.shortName)
                        .font(.caption2.weight(.semibold))
                        .foregroundStyle(c.envTag.color)
                        .padding(.horizontal, 6)
                        .padding(.vertical, 1)
                        .background(c.envTag.color.opacity(0.12), in: Capsule())
                }
            }

            HStack(spacing: 8) {
                Picker("连接", selection: connID) {
                    Text("请选择连接...").tag("")
                    ForEach(filtered) { c in
                        Text("[\(c.dialect.displayName)] \(c.name)").tag(c.id)
                    }
                }
                .labelsHidden()
                .frame(maxWidth: .infinity)

                if allowedDialects != [.redis] {
                    Picker("库 / 模式", selection: schema) {
                        if schemas.isEmpty {
                            Text("选择库 / 模式").tag("")
                        } else {
                            ForEach(schemas, id: \.self) { s in
                                Text(s).tag(s)
                            }
                        }
                    }
                    .labelsHidden()
                    .frame(width: 148)
                    .disabled(schemas.isEmpty)
                }
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .stroke(selected?.envTag == .prod && accent == .red ? Color.red.opacity(0.45) : Color.primary.opacity(0.08), lineWidth: 1)
        )
    }

    private func warningBanner(icon: String, color: Color, text: String) -> some View {
        HStack(spacing: 8) {
            Image(systemName: icon).foregroundStyle(color)
            Text(text).font(.caption).foregroundStyle(color)
            Spacer()
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 7)
        .background(color.opacity(0.10), in: RoundedRectangle(cornerRadius: 8))
    }
}
