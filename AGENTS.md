---
name: "HarmonyParity 项目开发规范"
description: "HarmonyParity 项目的架构边界、目录约定、验证入口与安全红线"
---

# HarmonyParity 项目规范

## 1. 项目定位

HarmonyParity 是面向 **MySQL、PostgreSQL、Oracle 与 Redis** 的开源同构数据库 **结构对比（Schema Diff）、数据同步（Data Sync）与整库克隆（Clone）** 工具。核心目标是在单表百万行、整库上亿行场景下保持 **O(1) 内存占用、断点续传、零明文凭证与生产级防呆**，并支持一套引擎复用 **本地桌面 / 远程跳板机 Agent / 无头 CLI** 三种运行形态。

## 2. 核心目录与职责

| 目录 / 文件 | 职责边界 |
| :--- | :--- |
| `macos/` | 纯原生 Apple Silicon（arm64）SwiftUI macOS 桌面应用（`HarmonyParity.app`），进程内托管 `harmony-parity-engine` 并通过本地回环 API / SSE 通信 |
| `engine/` | 纯 Go 核心引擎（全链路 `CGO_ENABLED=0`，单二进制编译），承载所有数据库连接、元数据解析、Diff、同步算法、字段脱敏、YAML Profile、无头 CLI、Remote Agent 代理、SSH 隧道、SQLite 状态机与 HTTP / SSE API |
| `scripts/` | 构建与分发脚本（`build-macos-app.sh`、`build-macos-dmg.sh`、`build-agent-linux.sh`） |
| `docs/` | 长期技术文档，架构基准见 `docs/architecture.md` |
| `deploy/` | 本地多库测试与压测参考配置，仅由用户按需手动启动 |
| `.tmp/` | 任务临时文件目录（已加入 `.gitignore`），正式代码不得依赖 |

### 依赖方向约束

- Go 内部包严格单向依赖：`cmd` / `internal/api` -> `internal/config` & `internal/schema` & `internal/syncer` -> `internal/masker` & `internal/driver` & `internal/store` & `internal/tunnel` & `internal/secret` -> `internal/model`。
- 禁止在关系型数据库驱动与 Redis 驱动之间强行共享不适配的统一表模型接口；统一通过 `internal/driver/contracts.go` 的能力拆分接口扩展。

## 3. 文档指针与维护入口

- `AGENTS.md`：项目规范唯一内容源（`CLAUDE.md` 仅为兼容入口）。
- `docs/architecture.md`：三态拓扑、驱动接口、分片校验算法、SQLite 状态模型、API 协议与四库避坑清单。
- `README.md`：仅记录当前已实现能力与可直接执行的命令，不堆砌未落地规划。
- `ROADMAP.md`：当前里程碑进度、待办、阻塞项与按北京时间倒序记录的完成/验证历史。

## 4. 验证入口

- 后端引擎测试与零 CGO 构建（在 `engine/` 目录）：
  - `CGO_ENABLED=0 go vet ./...`
  - `go test -count=1 -race ./...`
  - `CGO_ENABLED=0 go build -o bin/harmony-parity ./cmd/harmony-parity`
- Linux Remote Agent 静态交叉编译：
  - `./scripts/build-agent-linux.sh`（产物：`engine/bin/harmony-parity-linux-amd64` 与 `engine/bin/harmony-parity-linux-arm64`）
- 原生 macOS SwiftUI 应用构建与 DMG 打包（Apple Silicon arm64）：
  - `./scripts/build-macos-app.sh`（产物：`macos/build/HarmonyParity.app`）
  - `./scripts/build-macos-dmg.sh`（产物：`macos/build/HarmonyParity-<version>-arm64.dmg` 及 `.sha256`）

## 5. 项目特有红线

1. **零明文凭证**：数据库密码、SSH 私钥口令与 Remote Agent Token 严禁以明文写入 SQLite、YAML 模板、日志文件或浏览器 `localStorage`；本地存储必须走系统钥匙串，仅保留 `secret_ref`。
2. **数据库驱动与引擎零 CGO 硬约束**：`engine/` 不得引入强制依赖 CGO 或外部动态库（如 Oracle Instant Client / `libpq` / `libsqlite3`）的必选依赖，确保 `harmony-parity` 核心引擎与 Linux 跳板机 Agent 始终可 `CGO_ENABLED=0` 单文件静态分发。
3. **开源协议合规**：禁止引入 GPL / AGPL 强传染许可证依赖，保持与本项目 `MIT` 协议兼容。
4. **生产库写入防呆**：任何 `env_tag = prod` 的连接默认启用只读锁；作为写入目标端执行 DDL、数据同步或 Redis 迁移时，后端 API 必须二次校验一次性 `prod_unlock_token`（桌面端通过专用安全密码或 macOS Touch ID 指纹解锁签发）或兼容无头 CLI 的 `confirm_target_name`，且必须经过 Dry-Run 预览，禁止绕过。
5. **Redis 与大表安全底线**：Redis 严禁执行 `KEYS *`，必须使用 `SCAN` 与大 Key 拆分保护；关系型千万级大表严禁使用 `LIMIT offset, size` 深分页与全表拉入内存比对。
6. **本地监听安全**：Local Engine 默认仅绑定 `127.0.0.1`，启用随机 `SessionToken` 与 `Host`/`Origin` 校验，防止跨站请求伪造与 DNS Rebinding。
