import AppKit
import SwiftUI

// MARK: - 1. 结构变更实时执行进度弹窗

struct SchemaApplyProgressSheetView: View {
    let snapshot: SchemaApplySnapshot
    let isCancelling: Bool
    let onCancelRun: () -> Void
    let onClose: () -> Void
    let onRefreshAndRecompare: () -> Void

    @State private var expandedItemIDs: Set<String> = []
    @State private var copiedHint: String?

    private var isRunning: Bool { !snapshot.isFinished }

    private var pendingOrSkippedCount: Int {
        if isRunning {
            return max(0, snapshot.totalCount - snapshot.appliedCount - snapshot.failedCount)
        }
        return snapshot.skippedCount
    }

    var body: some View {
        VStack(spacing: 0) {
            // 顶部状态栏
            HStack(spacing: 12) {
                statusHeaderIcon
                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 8) {
                        Text(headerTitle)
                            .font(.headline)
                        Text(LocalizationHelper.jobStatus(snapshot.status))
                            .font(.caption2.weight(.semibold))
                            .foregroundStyle(statusColor)
                            .padding(.horizontal, 7)
                            .padding(.vertical, 2)
                            .background(statusColor.opacity(0.14), in: Capsule())
                    }
                    Text("目标库：\(snapshot.targetName).\(snapshot.targetSchema) · 共 \(snapshot.totalCount) 条 DDL 语句 · 耗时 \(formatDuration(snapshot.elapsedMS))")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                if isRunning && snapshot.currentIndex > 0 {
                    Text("正在执行第 \(snapshot.currentIndex) / \(snapshot.totalCount) 条")
                        .font(.system(.caption, design: .monospaced).weight(.semibold))
                        .foregroundStyle(.blue)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)
            .background(statusColor.opacity(0.06))

            Divider()

            // 总进度条与指标卡片
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    ProgressView(value: min(100, max(0, snapshot.progressPct)), total: 100)
                        .tint(snapshot.status == "FAILED" ? .red : (snapshot.status == "DONE" ? .green : .accentColor))
                    Text(String(format: "%.0f%%", snapshot.progressPct))
                        .font(.system(.callout, design: .monospaced).weight(.semibold))
                        .frame(width: 44, alignment: .trailing)
                }

                HStack(spacing: 16) {
                    progressMetric("总语句", "\(snapshot.totalCount)", .primary)
                    progressMetric("已成功", "\(snapshot.appliedCount)", .green)
                    progressMetric("失败", "\(snapshot.failedCount)", snapshot.failedCount > 0 ? .red : .secondary)
                    progressMetric(isRunning ? "待执行" : "已跳过", "\(pendingOrSkippedCount)", .secondary)
                    Spacer()
                    if let hint = copiedHint {
                        Text(hint)
                            .font(.caption2)
                            .foregroundStyle(.blue)
                    }
                }

                if let errSummary = snapshot.errorSummary, !errSummary.isEmpty {
                    HStack(alignment: .top, spacing: 8) {
                        Image(systemName: snapshot.status == "CANCELLED" ? "hand.raised.fill" : "exclamationmark.triangle.fill")
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                        Text(errSummary)
                            .font(.caption)
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer()
                        Button("复制报错") {
                            copyToClipboard(errSummary, label: "已复制报错详情")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                    }
                    .padding(10)
                    .background((snapshot.status == "CANCELLED" ? Color.orange : Color.red).opacity(0.09), in: RoundedRectangle(cornerRadius: 8))
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            // 逐条 SQL 实时执行明细
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(spacing: 0) {
                        ForEach(Array(snapshot.items.enumerated()), id: \.element.id) { idx, item in
                            if idx > 0 { Divider() }
                            statementRow(index: idx + 1, item: item)
                                .id(item.id)
                        }
                    }
                }
                .background(Color(nsColor: .textBackgroundColor))
                .onChange(of: snapshot.currentIndex) { _, newIdx in
                    if newIdx > 0 && newIdx <= snapshot.items.count {
                        withAnimation(.easeOut(duration: 0.2)) {
                            proxy.scrollTo(snapshot.items[newIdx - 1].id, anchor: .center)
                        }
                    }
                }
            }

            Divider()

            // 底部动作区：执行中允许安全中止；完成后提供「关闭」与「刷新重新对比」
            HStack(spacing: 10) {
                if isRunning {
                    HStack(spacing: 6) {
                        ProgressView().controlSize(.small)
                        Text("正在按外键拓扑序逐条执行，遇错自动停止保护...")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button(role: .destructive) {
                        onCancelRun()
                    } label: {
                        Label(isCancelling ? "正在中止..." : "中止后续语句", systemImage: "stop.circle")
                    }
                    .buttonStyle(.bordered)
                    .disabled(isCancelling)
                } else {
                    Text(snapshot.status == "DONE"
                        ? "全部变更已落地并归档至审计日志，建议刷新重新对比确认最新表结构。"
                        : "已停止执行，当前旧对比快照已锁定防重复执行。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button("关闭") {
                        onClose()
                    }
                    .keyboardShortcut(.cancelAction)

                    Button {
                        onRefreshAndRecompare()
                    } label: {
                        Label("刷新重新对比", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(.borderedProminent)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 820, height: 580)
        .interactiveDismissDisabled(isRunning)
    }

    @ViewBuilder
    private var statusHeaderIcon: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 10)
                .fill(statusColor.opacity(0.14))
                .frame(width: 40, height: 40)
            if isRunning {
                ProgressView().controlSize(.regular)
            } else {
                Image(systemName: snapshot.status == "DONE" ? "checkmark.circle.fill" : (snapshot.status == "CANCELLED" ? "stop.circle.fill" : "xmark.octagon.fill"))
                    .font(.title2)
                    .foregroundStyle(statusColor)
            }
        }
    }

    private var headerTitle: String {
        switch snapshot.status {
        case "RUNNING": return "正在执行结构变更 SQL"
        case "DONE": return "结构变更全部执行完成"
        case "CANCELLED": return "结构变更已中止"
        default: return "结构变更执行中断"
        }
    }

    private var statusColor: Color {
        switch snapshot.status {
        case "DONE": return .green
        case "FAILED": return .red
        case "CANCELLED": return .orange
        default: return .blue
        }
    }

    private func statementRow(index: Int, item: SchemaApplyItemState) -> some View {
        let isExpanded = expandedItemIDs.contains(item.id) || item.status == "FAILED"
        let rowBg: Color = {
            switch item.status {
            case "RUNNING": return Color.blue.opacity(0.08)
            case "FAILED": return Color.red.opacity(0.08)
            default: return Color.clear
            }
        }()

        return VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 10) {
                Text("#\(index)")
                    .font(.system(.caption2, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .frame(width: 28, alignment: .trailing)

                itemStatusIcon(item.status)
                    .frame(width: 18)

                Text("[\(LocalizationHelper.ddlAction(item.action))] \(item.objectName)")
                    .font(.system(.callout, design: .monospaced).weight(item.status == "RUNNING" || item.status == "FAILED" ? .semibold : .regular))
                    .lineLimit(1)

                Text(item.riskLevel.label)
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(item.riskLevel.color)
                    .padding(.horizontal, 6)
                    .padding(.vertical, 1)
                    .background(item.riskLevel.color.opacity(0.14), in: Capsule())

                Spacer()

                if item.elapsedMS > 0 || item.status == "SUCCESS" || item.status == "FAILED" {
                    Text(formatDuration(item.elapsedMS))
                        .font(.system(.caption2, design: .monospaced))
                        .foregroundStyle(.secondary)
                }

                Text(LocalizationHelper.jobStatus(item.status))
                    .font(.caption2.weight(.medium))
                    .foregroundStyle(itemStatusColor(item.status))
                    .frame(width: 48, alignment: .trailing)

                Button {
                    if expandedItemIDs.contains(item.id) {
                        expandedItemIDs.remove(item.id)
                    } else {
                        expandedItemIDs.insert(item.id)
                    }
                } label: {
                    Image(systemName: isExpanded ? "chevron.up" : "chevron.down")
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
                .help("展开或收起 SQL 语句")
            }

            if isExpanded {
                VStack(alignment: .leading, spacing: 6) {
                    HStack(alignment: .top) {
                        Text(item.sql)
                            .font(.system(size: 11.5, design: .monospaced))
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Button {
                            copyToClipboard(item.sql, label: "已复制第 #\(index) 条 SQL")
                        } label: {
                            Image(systemName: "doc.on.doc")
                                .font(.caption2)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                    }
                    .padding(8)
                    .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 6))

                    if let err = item.error, !err.isEmpty {
                        Text("错误详情：\(err)")
                            .font(.caption)
                            .foregroundStyle(.red)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .padding(.leading, 56)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 9)
        .background(rowBg)
    }

    @ViewBuilder
    private func itemStatusIcon(_ status: String) -> some View {
        switch status {
        case "RUNNING":
            ProgressView().controlSize(.mini)
        case "SUCCESS":
            Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
        case "FAILED":
            Image(systemName: "xmark.circle.fill").foregroundStyle(.red)
        case "SKIPPED", "CANCELLED":
            Image(systemName: "minus.circle.fill").foregroundStyle(.secondary.opacity(0.6))
        default:
            Image(systemName: "circle").foregroundStyle(.tertiary)
        }
    }

    private func itemStatusColor(_ status: String) -> Color {
        switch status {
        case "RUNNING": return .blue
        case "SUCCESS": return .green
        case "FAILED": return .red
        case "CANCELLED": return .orange
        default: return .secondary
        }
    }

    private func progressMetric(_ label: String, _ value: String, _ color: Color) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            Text(value).font(.system(.callout, design: .monospaced).weight(.semibold)).foregroundStyle(color)
        }
    }

    private func copyToClipboard(_ text: String, label: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
        copiedHint = label
        Task {
            try? await Task.sleep(for: .seconds(2.5))
            if copiedHint == label { copiedHint = nil }
        }
    }

    private func formatDuration(_ ms: Int64) -> String {
        if ms < 1000 { return "\(ms) ms" }
        return String(format: "%.2f 秒", Double(ms) / 1000.0)
    }
}

// MARK: - 2. 数据同步 / 整库克隆实时执行进度弹窗

struct DataSyncProgressSheetView: View {
    let sourceLabel: String
    let targetLabel: String
    let modeLabel: String
    let executorLabel: String
    let progress: JobProgressEvent
    @Binding var maxRowsPerSec: Double
    let onThrottleCommit: (Int64) -> Void
    let onPause: () -> Void
    let onCancel: () -> Void
    let onResume: () -> Void
    let onRetryFailed: () -> Void
    let onMinimize: () -> Void
    let onClose: () -> Void
    let onRefreshTables: () -> Void

    private var isRunning: Bool { progress.status == "RUNNING" }
    private var isFinished: Bool { ["DONE", "FAILED", "CANCELLED", "PAUSED"].contains(progress.status) }

    private var statusColor: Color {
        switch progress.status {
        case "DONE": return .green
        case "FAILED": return .red
        case "PAUSED", "CANCELLED": return .orange
        default: return .blue
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                ZStack {
                    RoundedRectangle(cornerRadius: 10)
                        .fill(statusColor.opacity(0.14))
                        .frame(width: 40, height: 40)
                    if isRunning {
                        ProgressView().controlSize(.regular)
                    } else {
                        Image(systemName: progress.status == "DONE" ? "checkmark.circle.fill" : (progress.status == "FAILED" ? "xmark.octagon.fill" : "pause.circle.fill"))
                            .font(.title2)
                            .foregroundStyle(statusColor)
                    }
                }

                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 8) {
                        Text("\(modeLabel) · \(LocalizationHelper.jobStatus(progress.status))")
                            .font(.headline)
                        Text(executorLabel)
                            .font(.caption2.weight(.medium))
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, 6)
                            .padding(.vertical, 1)
                            .background(Color.primary.opacity(0.06), in: Capsule())
                    }
                    Text("\(sourceLabel)  ->  \(targetLabel)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                Spacer()
                Text(String(format: "%.1f%%", progress.progressPct))
                    .font(.system(.title3, design: .monospaced).bold())
                    .foregroundStyle(statusColor)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)
            .background(statusColor.opacity(0.06))

            Divider()

            VStack(alignment: .leading, spacing: 16) {
                VStack(alignment: .leading, spacing: 6) {
                    ProgressView(value: min(100, max(0, progress.progressPct)), total: 100)
                        .tint(statusColor)
                    HStack {
                        Text("分片进度：\(progress.doneChunks) / \(progress.totalChunks) 片\(progress.totalTables > 0 ? "（共 \(progress.totalTables) 张表）" : "")")
                            .font(.system(.caption, design: .monospaced))
                            .foregroundStyle(.secondary)
                        Spacer()
                        Text("实时速率：\(progress.rowsPerSec) 行/秒")
                            .font(.system(.caption, design: .monospaced).weight(.semibold))
                            .foregroundStyle(.blue)
                    }
                }

                // 统计卡片网格
                HStack(spacing: 12) {
                    metricCard("新增行", "\(progress.insertedRows)", .green)
                    metricCard("更新行", "\(progress.updatedRows)", .blue)
                    metricCard("删除行", "\(progress.deletedRows)", progress.deletedRows > 0 ? .orange : .secondary)
                    metricCard("失败分片", "\(progress.failedChunks)", progress.failedChunks > 0 ? .red : .secondary)
                }

                // 运行中热调速控制
                if isRunning {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Label("运行期实时限速保护", systemImage: "speedometer")
                                .font(.caption.weight(.semibold))
                            Spacer()
                            Text("\(Int(maxRowsPerSec)) 行/秒")
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                        }
                        Slider(value: $maxRowsPerSec, in: 2000...300000, step: 2000) { editing in
                            if !editing {
                                onThrottleCommit(Int64(maxRowsPerSec))
                            }
                        }
                    }
                    .padding(12)
                    .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                }

                // 实时状态日志消息
                if let msg = progress.message, !msg.isEmpty {
                    VStack(alignment: .leading, spacing: 4) {
                        Text("最新执行状态")
                            .font(.caption2.weight(.semibold))
                            .foregroundStyle(.secondary)
                        Text(msg)
                            .font(.system(.caption, design: .monospaced))
                            .foregroundStyle(progress.status == "FAILED" ? .red : .primary)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(12)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background((progress.status == "FAILED" ? Color.red.opacity(0.08) : Color(nsColor: .textBackgroundColor)), in: RoundedRectangle(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
                }
            }
            .padding(20)

            Divider()

            HStack(spacing: 10) {
                if isRunning {
                    Button {
                        onMinimize()
                    } label: {
                        Label("收起至后台继续", systemImage: "arrow.down.right.and.arrow.up.left")
                    }
                    .buttonStyle(.bordered)

                    Spacer()

                    Button {
                        onPause()
                    } label: {
                        Label("暂停（保留断点）", systemImage: "pause.fill")
                    }
                    .buttonStyle(.bordered)

                    Button(role: .destructive) {
                        onCancel()
                    } label: {
                        Label("终止任务", systemImage: "stop.fill")
                    }
                    .buttonStyle(.bordered)
                } else {
                    if progress.status == "PAUSED" {
                        Button {
                            onResume()
                        } label: {
                            Label("断点续跑", systemImage: "play.fill")
                        }
                        .buttonStyle(.borderedProminent)
                    } else if progress.status == "FAILED" {
                        Button {
                            onRetryFailed()
                        } label: {
                            Label("重试失败分片", systemImage: "arrow.clockwise.circle")
                        }
                        .buttonStyle(.borderedProminent)
                    }

                    Spacer()

                    Button("关闭") {
                        onClose()
                    }
                    .keyboardShortcut(.cancelAction)

                    Button {
                        onRefreshTables()
                    } label: {
                        Label("刷新表清单", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(.bordered)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 620)
        .interactiveDismissDisabled(isRunning)
    }

    private func metricCard(_ label: String, _ value: String, _ color: Color) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(label)
                .font(.caption2)
                .foregroundStyle(.secondary)
            Text(value)
                .font(.system(.title3, design: .monospaced).bold())
                .foregroundStyle(color)
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }
}

// MARK: - 3. Redis 键空间迁移实时执行进度弹窗

struct RedisSyncProgressSheetView: View {
    let snapshot: RedisSyncSnapshot
    let isCancelling: Bool
    let onCancelRun: () -> Void
    let onClose: () -> Void
    let onRefreshPreview: () -> Void

    private var isRunning: Bool { !snapshot.isFinished }

    private var statusColor: Color {
        switch snapshot.status {
        case "DONE": return snapshot.failedKeys == 0 ? .green : .orange
        case "FAILED": return .red
        case "CANCELLED": return .orange
        default: return .blue
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                ZStack {
                    RoundedRectangle(cornerRadius: 10)
                        .fill(statusColor.opacity(0.14))
                        .frame(width: 40, height: 40)
                    if isRunning {
                        ProgressView().controlSize(.regular)
                    } else {
                        Image(systemName: snapshot.status == "DONE" ? "checkmark.circle.fill" : (snapshot.status == "CANCELLED" ? "stop.circle.fill" : "xmark.octagon.fill"))
                            .font(.title2)
                            .foregroundStyle(statusColor)
                    }
                }

                VStack(alignment: .leading, spacing: 2) {
                    Text(isRunning ? "正在执行 Redis 键空间安全迁移" : "Redis 迁移\(LocalizationHelper.jobStatus(snapshot.status))")
                        .font(.headline)
                    Text("\(snapshot.srcName)  ->  \(snapshot.dstName) · 匹配模式：\(snapshot.pattern)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Text(formatDuration(snapshot.elapsedMS))
                    .font(.system(.callout, design: .monospaced).weight(.semibold))
                    .foregroundStyle(.secondary)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)
            .background(statusColor.opacity(0.06))

            Divider()

            VStack(alignment: .leading, spacing: 14) {
                if isRunning {
                    HStack(spacing: 10) {
                        ProgressView()
                            .progressViewStyle(.linear)
                        Text("SCAN 渐进迁移中")
                            .font(.caption)
                            .foregroundStyle(.blue)
                    }
                }

                LazyVGrid(columns: [GridItem(.flexible()), GridItem(.flexible()), GridItem(.flexible())], spacing: 10) {
                    statCard("已扫描键", "\(snapshot.scannedKeys)", .primary)
                    statCard("成功同步", "\(snapshot.syncedKeys)", .green)
                    statCard("大键安全拆分", "\(snapshot.bigKeysSplit)", .blue)
                    statCard("跳过已存在", "\(snapshot.skippedExisting)", .secondary)
                    statCard("跳过已过期", "\(snapshot.skippedExpired)", .secondary)
                    statCard("失败键数", "\(snapshot.failedKeys)", snapshot.failedKeys > 0 ? .red : .secondary)
                }

                if let err = snapshot.error, !err.isEmpty {
                    HStack(alignment: .top, spacing: 8) {
                        Image(systemName: "exclamationmark.triangle.fill")
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                        Text(err)
                            .font(.caption)
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                            .textSelection(.enabled)
                    }
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background((snapshot.status == "CANCELLED" ? Color.orange : Color.red).opacity(0.09), in: RoundedRectangle(cornerRadius: 8))
                }
            }
            .padding(20)

            Divider()

            HStack(spacing: 10) {
                if isRunning {
                    Text("全链路禁用 KEYS *，按批渐进同步并自动拆分超阈值大键。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button(role: .destructive) {
                        onCancelRun()
                    } label: {
                        Label(isCancelling ? "正在中止..." : "中止迁移", systemImage: "stop.circle")
                    }
                    .buttonStyle(.bordered)
                    .disabled(isCancelling)
                } else {
                    Text("执行结果已归档至审计日志。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button("关闭") {
                        onClose()
                    }
                    .keyboardShortcut(.cancelAction)

                    Button {
                        onRefreshPreview()
                    } label: {
                        Label("刷新重新扫描对比", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(.borderedProminent)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 580)
        .interactiveDismissDisabled(isRunning)
    }

    private func statCard(_ label: String, _ value: String, _ color: Color) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            Text(value).font(.system(.title3, design: .monospaced).bold()).foregroundStyle(color)
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }

    private func formatDuration(_ ms: Int64) -> String {
        if ms < 1000 { return "\(ms) ms" }
        return String(format: "%.2f 秒", Double(ms) / 1000.0)
    }
}

// MARK: - 4. 精准数据同步（按表 / 按行）实时执行进度弹窗

struct DataApplyProgressSheetView: View {
    let snapshot: DataApplySnapshot
    let isCancelling: Bool
    let onCancelRun: () -> Void
    let onClose: () -> Void
    let onRefreshAndRecompare: () -> Void

    @State private var copiedHint: String?

    private var isRunning: Bool { !snapshot.isFinished }

    private var statusColor: Color {
        switch snapshot.status {
        case "DONE": return .green
        case "FAILED": return .red
        case "CANCELLED": return .orange
        default: return .blue
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                ZStack {
                    RoundedRectangle(cornerRadius: 10)
                        .fill(statusColor.opacity(0.14))
                        .frame(width: 40, height: 40)
                    if isRunning {
                        ProgressView().controlSize(.regular)
                    } else {
                        Image(systemName: snapshot.status == "DONE" ? "checkmark.circle.fill" : (snapshot.status == "CANCELLED" ? "stop.circle.fill" : "xmark.octagon.fill"))
                            .font(.title2)
                            .foregroundStyle(statusColor)
                    }
                }

                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 8) {
                        Text(isRunning ? "正在同步已选数据" : "精准数据同步\(LocalizationHelper.jobStatus(snapshot.status))")
                            .font(.headline)
                        Text(LocalizationHelper.jobStatus(snapshot.status))
                            .font(.caption2.weight(.semibold))
                            .foregroundStyle(statusColor)
                            .padding(.horizontal, 7)
                            .padding(.vertical, 2)
                            .background(statusColor.opacity(0.14), in: Capsule())
                    }
                    Text("\(snapshot.srcName) -> \(snapshot.dstName).\(snapshot.dstSchema) · 共 \(snapshot.totalTables) 张表 · 耗时 \(formatDuration(snapshot.elapsedMS))")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                if isRunning, let cur = snapshot.currentTable, !cur.isEmpty {
                    Text("正在写入：\(cur)")
                        .font(.system(.caption, design: .monospaced).weight(.semibold))
                        .foregroundStyle(.blue)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)
            .background(statusColor.opacity(0.06))

            Divider()

            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    ProgressView(value: min(100, max(0, snapshot.progressPct)), total: 100)
                        .tint(statusColor)
                    Text(String(format: "%.0f%%", snapshot.progressPct))
                        .font(.system(.callout, design: .monospaced).weight(.semibold))
                        .frame(width: 44, alignment: .trailing)
                }

                HStack(spacing: 18) {
                    metricItem("已完成表", "\(snapshot.doneTables) / \(snapshot.totalTables)", .primary)
                    metricItem("已新增行", "\(snapshot.insertedRows)", .green)
                    metricItem("已修改行", "\(snapshot.updatedRows)", .orange)
                    metricItem("已删除行", "\(snapshot.deletedRows)", snapshot.deletedRows > 0 ? .red : .secondary)
                    if snapshot.failedTables > 0 {
                        metricItem("失败表", "\(snapshot.failedTables)", .red)
                    }
                    Spacer()
                    if let hint = copiedHint {
                        Text(hint).font(.caption2).foregroundStyle(.blue)
                    }
                }

                if let err = snapshot.errorSummary, !err.isEmpty {
                    HStack(alignment: .top, spacing: 8) {
                        Image(systemName: snapshot.status == "CANCELLED" ? "hand.raised.fill" : "exclamationmark.triangle.fill")
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                        Text(err)
                            .font(.caption)
                            .foregroundStyle(snapshot.status == "CANCELLED" ? .orange : .red)
                            .textSelection(.enabled)
                        Spacer()
                        Button("复制报错") {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(err, forType: .string)
                            copiedHint = "已复制报错"
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                    }
                    .padding(10)
                    .background((snapshot.status == "CANCELLED" ? Color.orange : Color.red).opacity(0.09), in: RoundedRectangle(cornerRadius: 8))
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            ScrollView {
                LazyVStack(spacing: 0) {
                    ForEach(Array(snapshot.tables.enumerated()), id: \.element.id) { idx, tbl in
                        if idx > 0 { Divider() }
                        VStack(alignment: .leading, spacing: 5) {
                            HStack(spacing: 10) {
                                tableStatusIcon(tbl.status)
                                    .frame(width: 18)
                                Text(tbl.tableName)
                                    .font(.system(.callout, design: .monospaced).weight(tbl.status == "RUNNING" || tbl.status == "FAILED" ? .semibold : .regular))
                                Text(tbl.mode == "full_table" ? "整表分片" : "精准选行")
                                    .font(.caption2.weight(.medium))
                                    .foregroundStyle(tbl.mode == "full_table" ? .purple : .blue)
                                    .padding(.horizontal, 6)
                                    .padding(.vertical, 1)
                                    .background((tbl.mode == "full_table" ? Color.purple : Color.blue).opacity(0.12), in: Capsule())
                                Spacer()
                                Text("+\(tbl.insertedRows)  ~\(tbl.updatedRows)  -\(tbl.deletedRows)")
                                    .font(.system(.caption, design: .monospaced))
                                    .foregroundStyle(.secondary)
                                if tbl.elapsedMS > 0 || tbl.status == "DONE" || tbl.status == "FAILED" {
                                    Text(formatDuration(tbl.elapsedMS))
                                        .font(.system(.caption2, design: .monospaced))
                                        .foregroundStyle(.secondary)
                                        .frame(width: 66, alignment: .trailing)
                                }
                                Text(LocalizationHelper.jobStatus(tbl.status))
                                    .font(.caption2.weight(.semibold))
                                    .foregroundStyle(tableStatusColor(tbl.status))
                                    .frame(width: 48, alignment: .trailing)
                            }
                            if let err = tbl.error, !err.isEmpty {
                                Text("错误详情：\(err)")
                                    .font(.caption)
                                    .foregroundStyle(.red)
                                    .textSelection(.enabled)
                                    .padding(.leading, 28)
                            }
                        }
                        .padding(.horizontal, 18)
                        .padding(.vertical, 9)
                        .background(tbl.status == "RUNNING" ? Color.blue.opacity(0.07) : (tbl.status == "FAILED" ? Color.red.opacity(0.07) : Color.clear))
                    }
                }
            }
            .background(Color(nsColor: .textBackgroundColor))

            Divider()

            HStack(spacing: 10) {
                if isRunning {
                    HStack(spacing: 6) {
                        ProgressView().controlSize(.small)
                        Text("正在按表分批写入目标库并自动留痕审计日志...")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button(role: .destructive) {
                        onCancelRun()
                    } label: {
                        Label(isCancelling ? "正在中止..." : "中止后续同步", systemImage: "stop.circle")
                    }
                    .buttonStyle(.bordered)
                    .disabled(isCancelling)
                } else {
                    Text(snapshot.status == "DONE"
                        ? "已选数据全部同步完成，建议刷新重新对比确认最新数据状态。"
                        : "同步已结束，旧数据对比快照已锁定防重复执行。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button("关闭") {
                        onClose()
                    }
                    .keyboardShortcut(.cancelAction)

                    Button {
                        onRefreshAndRecompare()
                    } label: {
                        Label("刷新重新对比", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(.borderedProminent)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
        }
        .frame(width: 760, height: 520)
        .interactiveDismissDisabled(isRunning)
    }

    @ViewBuilder
    private func tableStatusIcon(_ status: String) -> some View {
        switch status {
        case "RUNNING": ProgressView().controlSize(.mini)
        case "DONE": Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
        case "FAILED": Image(systemName: "xmark.circle.fill").foregroundStyle(.red)
        case "SKIPPED", "CANCELLED": Image(systemName: "minus.circle.fill").foregroundStyle(.secondary.opacity(0.6))
        default: Image(systemName: "circle").foregroundStyle(.tertiary)
        }
    }

    private func tableStatusColor(_ status: String) -> Color {
        switch status {
        case "RUNNING": return .blue
        case "DONE": return .green
        case "FAILED": return .red
        case "CANCELLED": return .orange
        default: return .secondary
        }
    }

    private func metricItem(_ label: String, _ value: String, _ color: Color) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            Text(value).font(.system(.callout, design: .monospaced).weight(.semibold)).foregroundStyle(color)
        }
    }

    private func formatDuration(_ ms: Int64) -> String {
        if ms < 1000 { return "\(ms) ms" }
        return String(format: "%.2f 秒", Double(ms) / 1000.0)
    }
}
