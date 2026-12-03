import SwiftUI

struct HelpGuideSheetView: View {
    @Environment(\.dismiss) private var dismiss
    @Bindable var state: AppState

    enum Topic: String, CaseIterable, Identifiable {
        case navicat = "导入 Navicat"
        case schemaDiff = "结构对比"
        case dataSync = "数据同步与克隆"
        case faq = "安全与常见问题"

        var id: String { rawValue }
    }

    @State private var topic: Topic = .navicat

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Image(systemName: "questionmark.circle.fill")
                    .font(.title2)
                    .foregroundStyle(.blue)
                VStack(alignment: .leading, spacing: 2) {
                    Text("HarmonyParity 使用帮助与操作指南")
                        .font(.headline)
                    Text("按场景一步步完成连接导入、表结构对比与数据同步。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)

            Divider()

            HStack(spacing: 0) {
                Picker("主题", selection: $topic) {
                    ForEach(Topic.allCases) { t in
                        Text(t.rawValue).tag(t)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 10)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    switch topic {
                    case .navicat:
                        navicatGuide
                    case .schemaDiff:
                        schemaDiffGuide
                    case .dataSync:
                        dataSyncGuide
                    case .faq:
                        faqGuide
                    }
                }
                .padding(20)
            }

            Divider()

            HStack {
                Text("快捷键：新建连接 ⌘N · 导入 Navicat ⇧⌘I · 检查版本 ⇧⌘U · 帮助 ⌘?")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Spacer()
                Button("关闭") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .buttonStyle(.borderedProminent)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 680, height: 540)
    }

    private var navicatGuide: some View {
        VStack(alignment: .leading, spacing: 12) {
            guideStep(
                number: "1",
                title: "在 Navicat 中导出连接配置文件",
                body: "打开 Navicat（免费版即可），在顶部菜单点击「文件 -> 导出连接」，勾选你想迁移的 MySQL / PostgreSQL / Oracle / Redis 连接，保存为一个 .ncx 文件。"
            )
            guideStep(
                number: "2",
                title: "把 .ncx 文件导入 HarmonyParity",
                body: "点击本应用顶部工具栏的「导入 Navicat」按钮（或快捷键 ⇧⌘I），在访达中选中刚保存的 .ncx 文件，预览连接清单并勾选导入。名称含「生产 / prod」的连接会自动开启只读防呆锁。"
            )
            guideStep(
                number: "3",
                title: "补填一次密码并测试连通",
                body: "出于安全与合规原则，HarmonyParity 不破解 Navicat 的私有密码密文。导入完成后，双击左侧列表中的连接，输入一次密码并点击左下角「测试连接」，提示绿色成功后点「保存连接」即可（密码加密存在 macOS 系统钥匙串中）。"
            )

            HStack {
                Button {
                    dismiss()
                    state.showingNavicatImportSheet = true
                } label: {
                    Label("立即导入 Navicat 连接 (.ncx)", systemImage: "square.and.arrow.down")
                }
                .buttonStyle(.borderedProminent)

                Button {
                    dismiss()
                    state.openNewConnection()
                } label: {
                    Label("手动新建连接", systemImage: "plus")
                }
                .buttonStyle(.bordered)
            }
            .padding(.top, 4)
        }
    }

    private var schemaDiffGuide: some View {
        VStack(alignment: .leading, spacing: 12) {
            guideStep(
                number: "1",
                title: "选择源库（基准）与目标库（待变更）",
                body: "进入左侧「数据结构对比」，顶部左侧选源库和库名，右侧选同类型的目标库和库名（点中间 ⇄ 可一键互换方向）。也可以直接在左侧连接列表右键任意连接，选「作为源库 -> 对比结构」。"
            )
            guideStep(
                number: "2",
                title: "左侧按表勾选，右侧逐字段核对属性差异",
                body: "点击右上角「开始结构对比」后，左侧展示所有表对象与状态（新增 / 有变更 / 删表 / 一致），支持整表一键勾选；点击任意表名，右侧立即展开字段对比表格（高亮数据类型、可空性、默认值、注释、排序规则的变化），并可切换查看索引外键与源/目标完整建表 DDL 对照。"
            )
            guideStep(
                number: "3",
                title: "一键整理已选 SQL（复制、导出或执行）",
                body: "勾好要同步的表（也可在右侧精细微调单个字段/索引）后，点击右上角「整理已选 SQL」，即可按外键依赖顺序汇总出干净的变更脚本，支持一键复制、导出为 .sql 文件或直接执行并写入审计日志。"
            )

            Button {
                dismiss()
                state.selectedSection = .schemaDiff
            } label: {
                Label("前往数据结构对比", systemImage: "arrow.left.arrow.right.square")
            }
            .buttonStyle(.borderedProminent)
            .padding(.top, 4)
        }
    }

    private var dataSyncGuide: some View {
        VStack(alignment: .leading, spacing: 12) {
            guideStep(
                number: "1",
                title: "选对作业模式",
                body: "日常增量对齐选「分片差异比对同步」-- 按主键自动切片算校验和，95% 以上未变化数据零传输直接跳过；如果是把一个库完整复制到空库/新库，选「整库原生高速克隆」（自动走 PostgreSQL COPY 或 MySQL 批量直灌）。"
            )
            guideStep(
                number: "2",
                title: "确认安全删除策略",
                body: "默认关闭「同步删除目标库多余行」，只会向目标库新增和更新记录，不会误删目标库已有数据；仅当需要严格镜像一致时才手动打开。"
            )
            guideStep(
                number: "3",
                title: "脱敏管道、断点续跑与 Remote Agent 跳板机",
                body: "生产同步至测试库时可展开「字段级脱敏管道」配置手机号、邮箱、证件号或一致性哈希脱敏；千万/亿级大库可展开「高级性能调优」实时限速，或在「模板、节点与审计」注册 Linux 跳板机 Remote Agent 走内网直传，也能一键导出 YAML 模板交给 harmony-parity sync -f job.yaml 定时调度。"
            )

            Button {
                dismiss()
                state.selectedSection = .dataSync
            } label: {
                Label("前往数据同步与克隆", systemImage: "arrow.triangle.2.circlepath")
            }
            .buttonStyle(.borderedProminent)
            .padding(.top, 4)
        }
    }

    private var faqGuide: some View {
        VStack(alignment: .leading, spacing: 12) {
            faqItem(
                q: "为什么目标库选了生产连接后，「执行 / 开始同步」按钮是灰色的？如何解除只读锁？",
                a: "生产环境连接默认开启「写入只读锁」防手抖。有三种快捷解除方式：1) 直接点击页面红色警示条右侧的「解除只读锁」按钮；2) 在左侧连接列表右键该连接 ->「解除只读锁（允许写入）」；3) 双击连接打开编辑弹窗关闭「开启写入只读锁」并保存。解除后，生产目标写入前仍需输入完整连接名二次确认。"
            )
            faqItem(
                q: "目前 4 种数据库各自支持到什么程度？",
                a: "MySQL、PostgreSQL 与 Oracle（纯 Go 免装 Instant Client）均已完整支持连接测试、结构对比、安全变更脚本执行、高速分片数据同步与断点续跑；Redis 已完整支持渐进扫描对比预览、Pipeline 迁移与超阈值大键自动拆分迁移。"
            )
            faqItem(
                q: "我的数据库密码安全吗？",
                a: "密码、SSH 登录密码和私钥口令全部加密存入 macOS 系统钥匙串（Keychain），本地 SQLite 数据库只存连接地址与审计记录，不落盘任何明文密码。"
            )
            faqItem(
                q: "如何使用无头命令行 (CLI) 配合定时任务或 CI/CD？",
                a: "在数据同步页配置好规则后点击「存为 YAML 模板」，再于「模板、节点与审计」页导出 .yaml 文件。模板不含任何明文密码，直接在终端执行 harmony-parity diff -f job.yaml 或 harmony-parity sync -f job.yaml 即可自动读取本机钥匙串（或 CI 环境变量 HARMONY_PARITY_SRC_PASSWORD / HARMONY_PARITY_DST_PASSWORD）执行。"
            )
            faqItem(
                q: "退出 HarmonyParity 后还会在后台驻留吗？",
                a: "不会。关闭窗口或按 ⌘Q 退出时，内置同步引擎会通过标准输入管道看门狗与同步清理信号在毫秒内优雅落盘退出，不留后台进程。"
            )
        }
    }

    private func guideStep(number: String, title: String, body: String) -> some View {
        HStack(alignment: .top, spacing: 12) {
            Text(number)
                .font(.callout.bold())
                .foregroundStyle(.white)
                .frame(width: 24, height: 24)
                .background(Color.accentColor, in: Circle())
            VStack(alignment: .leading, spacing: 4) {
                Text(title).font(.headline)
                Text(body)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
    }

    private func faqItem(q: String, a: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(q).font(.callout.weight(.semibold))
            Text(a)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
    }
}
