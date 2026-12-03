#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="$ROOT_DIR/engine/bin"
mkdir -p "$OUT_DIR"

echo "[1/2] 静态交叉编译 Linux amd64 Remote Agent / CLI (CGO_ENABLED=0)..."
(
  cd "$ROOT_DIR/engine"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o "$OUT_DIR/harmony-parity-linux-amd64" ./cmd/harmony-parity
)

echo "[2/2] 静态交叉编译 Linux arm64 Remote Agent / CLI (CGO_ENABLED=0)..."
(
  cd "$ROOT_DIR/engine"
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "-s -w" -o "$OUT_DIR/harmony-parity-linux-arm64" ./cmd/harmony-parity
)

ls -lh "$OUT_DIR"/harmony-parity-linux-*
