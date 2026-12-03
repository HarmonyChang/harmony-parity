#!/usr/bin/env swift
import AppKit
import CoreGraphics
import Foundation

// HarmonyParity 扁平极光矢量图标生成器（严格对齐 HarmonyTerm / Harmony Merge 家族规范）
// 参数基准：9.5% 留白、0.225 圆角、#131B22 -> #0B1015 深海墨蓝底、#38BDF8@28% 细描边、#2DD4BF -> #38BDF8 极光青蓝渐变

func nsColor(hex: UInt32, alpha: CGFloat = 1.0) -> NSColor {
    let r = CGFloat((hex >> 16) & 0xFF) / 255.0
    let g = CGFloat((hex >> 8) & 0xFF) / 255.0
    let b = CGFloat(hex & 0xFF) / 255.0
    return NSColor(srgbRed: r, green: g, blue: b, alpha: alpha)
}

func renderIcon(size: CGFloat) -> NSBitmapImageRep {
    let px = Int(size)
    let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: px,
        pixelsHigh: px,
        bitsPerSample: 8,
        samplesPerPixel: 4,
        hasAlpha: true,
        isPlanar: false,
        colorSpaceName: .deviceRGB,
        bytesPerRow: 0,
        bitsPerPixel: 0
    )!
    rep.size = NSSize(width: size, height: size)

    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    guard let ctx = NSGraphicsContext.current?.cgContext else {
        fatalError("无法创建 CGContext")
    }

    ctx.setAllowsAntialiasing(true)
    ctx.setShouldAntialias(true)

    let colorSpace = CGColorSpaceCreateDeviceRGB()

    // 1. macOS 标准圆角矩形画布内缩（与 HarmonyTerm / Harmony Merge 一致：9.5% 留白 + 0.225 圆角）
    let inset = size * 0.095
    let box = CGRect(x: inset, y: inset, width: size - inset * 2, height: size - inset * 2)
    let radius = box.width * 0.225
    let squirclePath = CGPath(roundedRect: box, cornerWidth: radius, cornerHeight: radius, transform: nil)

    // 2. 深海墨蓝背景渐变（完全对齐 HarmonyTerm Aurora 主题）
    ctx.saveGState()
    ctx.addPath(squirclePath)
    ctx.clip()

    let bgGradient = CGGradient(
        colorsSpace: colorSpace,
        colors: [nsColor(hex: 0x131B22).cgColor, nsColor(hex: 0x0B1015).cgColor] as CFArray,
        locations: [0.0, 1.0]
    )!
    ctx.drawLinearGradient(
        bgGradient,
        start: CGPoint(x: box.midX, y: box.maxY),
        end: CGPoint(x: box.midX, y: box.minY),
        options: []
    )

    // 极淡的中心极光环境微光
    let ambientGlow = CGGradient(
        colorsSpace: colorSpace,
        colors: [
            nsColor(hex: 0x2DD4BF, alpha: 0.13).cgColor,
            nsColor(hex: 0x38BDF8, alpha: 0.05).cgColor,
            nsColor(hex: 0x0B1015, alpha: 0.0).cgColor
        ] as CFArray,
        locations: [0.0, 0.48, 1.0]
    )!
    ctx.drawRadialGradient(
        ambientGlow,
        startCenter: CGPoint(x: box.midX, y: box.midY),
        startRadius: 0,
        endCenter: CGPoint(x: box.midX, y: box.midY),
        endRadius: box.width * 0.45,
        options: []
    )
    ctx.restoreGState()

    // 3. 外圈 1px 极光细描边（与 HarmonyTerm 一致：size * 0.008）
    ctx.saveGState()
    let borderWidth = max(1.0, size * 0.008)
    ctx.addPath(squirclePath)
    ctx.setStrokeColor(nsColor(hex: 0x38BDF8, alpha: 0.28).cgColor)
    ctx.setLineWidth(borderWidth)
    ctx.strokePath()
    ctx.restoreGState()

    // 4. 数学精确 G1 相切双轨对等环（∞ Parity Loop）
    // r = 0.142 使图形在 Dock 中与 Harmony Merge / HarmonyTerm 具有完全一致的视觉重量
    let r = box.width * 0.142
    let d = r * sqrt(2.0)
    let strokeWidth = box.width * 0.084
    let midX = box.midX
    let midY = box.midY
    let leftCenter = CGPoint(x: midX - d, y: midY)
    let rightCenter = CGPoint(x: midX + d, y: midY)

    let diagOffset = r / sqrt(2.0)
    let pTopLeft = CGPoint(x: midX - diagOffset, y: midY + diagOffset)
    let pBotLeft = CGPoint(x: midX - diagOffset, y: midY - diagOffset)
    let pBotRight = CGPoint(x: midX + diagOffset, y: midY - diagOffset)

    // 完整闭合 ∞ 路径（底层完整绘制）
    let fullLoop = CGMutablePath()
    fullLoop.move(to: pBotRight)
    fullLoop.addArc(
        center: rightCenter,
        radius: r,
        startAngle: -3.0 * .pi / 4.0,
        endAngle: 3.0 * .pi / 4.0,
        clockwise: false
    )
    fullLoop.addLine(to: pBotLeft)
    fullLoop.addArc(
        center: leftCenter,
        radius: r,
        startAngle: -.pi / 4.0,
        endAngle: .pi / 4.0,
        clockwise: true
    )
    fullLoop.addLine(to: pBotRight)
    fullLoop.closeSubpath()

    // 顶层跨越斜段（从左上切点穿过圆心至右下切点）
    let overBridge = CGMutablePath()
    overBridge.move(to: pTopLeft)
    overBridge.addLine(to: pBotRight)

    let markLeft = leftCenter.x - r - strokeWidth * 0.5
    let markRight = rightCenter.x + r + strokeWidth * 0.5

    let markGradient = CGGradient(
        colorsSpace: colorSpace,
        colors: [
            nsColor(hex: 0x2DD4BF).cgColor,
            nsColor(hex: 0x22D3EE).cgColor,
            nsColor(hex: 0x38BDF8).cgColor,
            nsColor(hex: 0x60A5FA).cgColor
        ] as CFArray,
        locations: [0.0, 0.36, 0.72, 1.0]
    )!

    // 使用独立透明图层绘制：先画完整 ∞ 渐变，再沿顶层斜段精确透明挖空平行立体缝隙，最后补绘顶层跨越桥段
    ctx.saveGState()
    ctx.setShadow(
        offset: .zero,
        blur: box.width * 0.036,
        color: nsColor(hex: 0x38BDF8, alpha: 0.28).cgColor
    )
    ctx.beginTransparencyLayer(auxiliaryInfo: nil)

    // 4a. 底层完整 ∞ 极光渐变
    let strokedLoop = fullLoop.copy(strokingWithWidth: strokeWidth, lineCap: .round, lineJoin: .round, miterLimit: 4)
    ctx.saveGState()
    ctx.addPath(strokedLoop)
    ctx.clip()
    ctx.drawLinearGradient(
        markGradient,
        start: CGPoint(x: markLeft, y: midY + r),
        end: CGPoint(x: markRight, y: midY - r),
        options: [.drawsBeforeStartLocation, .drawsAfterEndLocation]
    )
    ctx.restoreGState()

    // 4b. 沿顶层斜段做平行透明裁切，形成极其利落的立体穿插留白缝隙（宽度 = 1.62 * strokeWidth）
    ctx.saveGState()
    ctx.setBlendMode(.clear)
    ctx.addPath(overBridge)
    ctx.setLineWidth(strokeWidth * 1.62)
    ctx.setLineCap(.butt)
    ctx.strokePath()
    ctx.restoreGState()

    // 4c. 补绘顶层跨越桥段（沿用相同坐标系的极光渐变，过渡丝滑无断层，并在中心增加高光提亮）
    let strokedBridge = overBridge.copy(strokingWithWidth: strokeWidth, lineCap: .round, lineJoin: .round, miterLimit: 4)
    ctx.saveGState()
    ctx.addPath(strokedBridge)
    ctx.clip()
    ctx.drawLinearGradient(
        markGradient,
        start: CGPoint(x: markLeft, y: midY + r),
        end: CGPoint(x: markRight, y: midY - r),
        options: [.drawsBeforeStartLocation, .drawsAfterEndLocation]
    )
    // 中心跨越段柔和高光，凸显上下穿插层次
    let bridgeHighlight = CGGradient(
        colorsSpace: colorSpace,
        colors: [
            nsColor(hex: 0xFFFFFF, alpha: 0.0).cgColor,
            nsColor(hex: 0xE0F2FE, alpha: 0.36).cgColor,
            nsColor(hex: 0xFFFFFF, alpha: 0.0).cgColor
        ] as CFArray,
        locations: [0.0, 0.5, 1.0]
    )!
    ctx.drawLinearGradient(
        bridgeHighlight,
        start: pTopLeft,
        end: pBotRight,
        options: []
    )
    ctx.restoreGState()

    ctx.endTransparencyLayer()
    ctx.restoreGState()

    NSGraphicsContext.restoreGraphicsState()
    return rep
}

let args = CommandLine.arguments
let outPNGPath = args.count > 1 ? args[1] : "macos/Resources/AppIcon-1024.png"
let rep = renderIcon(size: 1024)
guard let pngData = rep.representation(using: .png, properties: [:]) else {
    fputs("导出 PNG 失败\n", stderr)
    exit(1)
}
let outURL = URL(fileURLWithPath: outPNGPath)
try FileManager.default.createDirectory(at: outURL.deletingLastPathComponent(), withIntermediateDirectories: true)
try pngData.write(to: outURL)
print("已生成矢量图标: \(outURL.path) (\(pngData.count) bytes)")
