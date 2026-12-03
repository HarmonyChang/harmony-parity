#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_BUNDLE="$ROOT_DIR/macos/build/HarmonyParity.app"

echo "[1/4] 编译 Apple Silicon 纯 Go 核心引擎 (CGO_ENABLED=0, arm64)..."
(
  cd "$ROOT_DIR/engine"
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "-s -w" -o bin/harmony-parity ./cmd/harmony-parity
)

echo "[2/4] 编译原生 SwiftUI macOS 桌面应用 (arm64 Release)..."
SWIFT_BIN_DIR="$(
  cd "$ROOT_DIR/macos"
  swift build -c release --arch arm64 >&2
  swift build -c release --arch arm64 --show-bin-path
)"

echo "[3/4] 组装 HarmonyParity.app（原生 SwiftUI 主程序 + 内置 Go 引擎 + 应用图标）..."
rm -rf "$APP_BUNDLE"
mkdir -p "$APP_BUNDLE/Contents/MacOS" "$APP_BUNDLE/Contents/Resources"

cp "$SWIFT_BIN_DIR/HarmonyParity" "$APP_BUNDLE/Contents/MacOS/HarmonyParity"
cp "$ROOT_DIR/engine/bin/harmony-parity" "$APP_BUNDLE/Contents/MacOS/harmony-parity-engine"
chmod +x "$APP_BUNDLE/Contents/MacOS/HarmonyParity" "$APP_BUNDLE/Contents/MacOS/harmony-parity-engine"

cp "$ROOT_DIR/macos/Resources/Info.plist" "$APP_BUNDLE/Contents/Info.plist"
mkdir -p "$APP_BUNDLE/Contents/Resources/zh-Hans.lproj"
touch "$APP_BUNDLE/Contents/Resources/zh-Hans.lproj/Localizable.strings"
if [[ -f "$ROOT_DIR/macos/Resources/iconfile.icns" ]]; then
  cp "$ROOT_DIR/macos/Resources/iconfile.icns" "$APP_BUNDLE/Contents/Resources/iconfile.icns"
fi

echo "[4/4] 本地 ad-hoc 签名与完整性校验..."
codesign --force --deep --sign - "$APP_BUNDLE"
codesign --verify --deep --strict "$APP_BUNDLE"

echo "构建完成: $APP_BUNDLE"
