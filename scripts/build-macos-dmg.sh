#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_BUNDLE="$ROOT_DIR/macos/build/HarmonyParity.app"
PLIST="$ROOT_DIR/macos/Resources/Info.plist"
VERSION="$(/usr/libexec/PlistBuddy -c "Print :CFBundleShortVersionString" "$PLIST")"
DMG_PATH="$ROOT_DIR/macos/build/HarmonyParity-${VERSION}-arm64.dmg"
STAGE_DIR="$ROOT_DIR/.tmp/dmg-stage-$$"

cleanup() {
  rm -rf "$STAGE_DIR"
}
trap cleanup EXIT

"$ROOT_DIR/scripts/build-macos-app.sh"

echo "[5/6] 准备 DMG 镜像目录并创建 /Applications 拖放安装快捷方式..."
mkdir -p "$STAGE_DIR"
cp -R "$APP_BUNDLE" "$STAGE_DIR/HarmonyParity.app"
ln -s /Applications "$STAGE_DIR/Applications"

echo "[6/6] 生成压缩 macOS DMG 安装镜像 ($DMG_PATH)..."
rm -f "$DMG_PATH" "${DMG_PATH}.sha256"
hdiutil create \
  -volname "HarmonyParity ${VERSION}" \
  -srcfolder "$STAGE_DIR" \
  -ov \
  -format UDZO \
  "$DMG_PATH"

(
  cd "$(dirname "$DMG_PATH")"
  shasum -a 256 "$(basename "$DMG_PATH")" > "$(basename "$DMG_PATH").sha256"
)

echo "DMG 构建完成: $DMG_PATH"
cat "${DMG_PATH}.sha256"
