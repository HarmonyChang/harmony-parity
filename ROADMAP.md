# HarmonyParity ROADMAP

> 本文件为项目进度与验证状态快照，记录均使用北京时间（Asia/Shanghai）。

## 当前状态快照

- **当前阶段**：**`HarmonyParity v0.5.0` 已落地打包发布** -- 在四库零 CGO 引擎、原生 SwiftUI 桌面端、类 Navicat 结构对比、字段脱敏、YAML Profile、无头 CLI 与 Remote Agent 基础上，全面升级生产环境专用安全密码 + macOS Touch ID 指纹解锁、全模块统一实时 SSE 执行进度弹窗（含完成后刷新重对比与防重复执行锁定），以及同步前可视化数据对比与按表 / 按行精准选择同步。
- **待开展项**：连接真实 MySQL / PostgreSQL / Oracle / Redis 实例执行端到端实库回归与千万 / 亿级大表压测调优。
- **当前阻塞**：无。

## 里程碑总览

- **已完成 -- M0 工程骨架、原生 SwiftUI 桌面端与 Navicat 导入**
  - [x] 初始化仓库、文档体系、四库纯 Go 连通性驱动、SSH 隧道、OS Keychain 与 SQLite 状态库
  - [x] 落地纯原生 Apple Silicon SwiftUI 桌面应用（`macos/`），清理早期 Wails `desktop/` 与孤立代码
  - [x] 全界面与系统菜单全面简体中文化，新增交互式「使用帮助（`⌘?`）」与「检查版本（`⇧⌘U`）」
  - [x] 修复退出后台残留（Swift 同步清理 + 关窗自动退出 + Go `--watch-stdin` 看门狗）
- **已完成（代码与单测就绪，待实库压测）-- M1 MySQL & PostgreSQL 同构 MVP**
  - [x] MySQL / PostgreSQL 批量元数据抽取、DAG 拓扑结构对比、三级风险 DDL 安全执行
  - [x] 主键游标切分、双模式分片校验、O(1) 内存流式归并、PG `pgx.CopyFrom` / MySQL 批量直灌
  - [x] 并发 Worker Pool、SQLite Checkpoint 持久化、暂停后断点续跑（`resume`）、失败分片一键重试（`retry-failed`）与 PG Sequence 自动推进
- **已完成（代码与单测就绪，待实库验证）-- M2 Redis 专项引擎**
  - [x] 禁用 `KEYS *`、`SCAN` 去重抽样预览、类型冲突与大键预警
  - [x] Pipeline `DUMP` / `RESTORE` 保留毫秒 TTL、超阈值大键自动降级分批集合迁移（`HSCAN` / `SSCAN` / `ZSCAN` / `LRANGE`）与原生界面联调
- **已完成（代码与单测就绪，待实库验证）-- M3 Oracle 纯 Go 同构引擎**
  - [x] `ALL_*` 4 条批量数据字典抽取（零 N+1）与 Oracle 专属 DDL 渲染（规避 `ADD COLUMN` 与 `ORA-01442` / `ORA-01451`）
  - [x] 主键游标切分（兼容 11g 降级）、`ORA_HASH` 双摘要校验、幂等 `MERGE INTO` 事务批写与高速克隆
- **进行中（核心功能与分发产物已就绪，待实库回归压测）-- M4 进阶能力、清理收口与分发**
  - [x] 字段级脱敏管道（`internal/masker/`：手机号 / 邮箱 / 证件号 / 姓名 / 一致性哈希 / 置空 / 固定值）流式接入同步与克隆链路
  - [x] YAML Job Profile 双向导入导出（AST 零明文凭证拦截）、SQLite `/api/v1/profiles` API 与无头 CLI（`diff` / `sync` / `clone` / `profile validate`）
  - [x] Remote Agent 远程任务下发（内存一次性凭据零落盘）与本地透明 SSE / 启停 / 调速代理，验证 Linux `amd64` / `arm64` 零 CGO 静态交叉编译
  - [x] 移除临时 `web/` 目录、`--lan-dev` / `--web-dir` 与旧 Wails 兼容代码；升级原生 SwiftUI 界面至 `v0.4.0` 并产出 `HarmonyParity-0.4.0-arm64.dmg`
  - [ ] 使用真实 MySQL / PostgreSQL / Oracle / Redis 实例做端到端回归测试与千万 / 亿级压测调优

## 最近完成

- `2026-12-12 15:22` 发布 `v0.5.0`：
  - 生产环境写入防呆升级为「专用安全密码（`scrypt` 哈希存于系统钥匙串）+ macOS Touch ID 指纹」统一解锁弹窗与一次性票据（`prod_unlock_token`），移除手动输入连接名，新增顶部「生产安全锁（`⇧⌘L`）」设置面板（CLI 保持兼容 `--confirm-target`）；
  - 结构对比、数据同步与 Redis 迁移统一升级为异步 SSE 实时进度弹窗，支持中途安全中止，执行结束后提供「刷新重新对比」与「关闭（并锁定旧快照防误重复执行）」；
  - 新增「对比并选数据同步」工作区（分片摘要短路 + 流式逐行归并 + 变更字段橙色高亮对照 + 按表/按行独立勾选无损强类型写入 + 大表截断保护与整表分片切换），并修复连续切换库名时的表清单扫描竞态。
- `2026-12-03 16:01` 统一开源协议为 MIT（与远端 GitHub 仓库及 `HarmonyTerm` 保持一致，同步更新 `LICENSE`、项目文档、`Info.plist` 与版本检查面板），正式安装签名版 `HarmonyParity.app` 至 `/Applications/HarmonyParity.app` 并清理旧 `DBParity` 备份目录与临时构建包。
- `2026-12-03 14:52` 升级应用图标为「Harmony 全家桶同款扁平极光矢量版」：新增可复现 CoreGraphics 渲染脚本 `scripts/generate-macos-icon.swift`，严格对齐 `HarmonyTerm` / `Harmony Merge` 的 9.5% 留白、0.225 圆角、`#131B22 -> #0B1015` 深海墨蓝渐变、`#38BDF8` 细描边与 `#2DD4BF -> #60A5FA` 极光青蓝渐变，绘制带平行立体穿插缝隙的数学相切双轨对等环，并重编 `iconfile.icns`、`HarmonyParity.app` 与 DMG。
- `2026-12-03 14:41` 整体品牌更名为 `harmony-parity` / `HarmonyParity`：迁移仓库目录、Go 模块路径（`github.com/HarmonyChang/harmony-parity/engine`）、CLI 入口（`cmd/harmony-parity`）、HTTP 令牌头（`X-HarmonyParity-Token`）、SwiftUI 工程（`HarmonyParityApp`）、`Bundle ID`（`com.harmonychang.harmonyparity`）、钥匙串服务名（`com.harmonychang.harmonyparity.secrets`）与全部打包脚本；同时内置旧 `DBParity` SQLite 状态库与系统钥匙串凭证的自动无感迁移，确保已有连接与密码零丢失。
- `2026-12-02 11:46` 为结构对比与数据同步统一补齐「全选」及不安全项确认提示：结构对比左栏增加「全选」，检测到高危项（删表/删列/无默认值 NOT NULL/主键变更等）时弹窗列出风险项确认是否全选或仅选安全项；数据同步新增 `/api/v1/jobs/preview-tables` 同步表清单与风险检查面板（区分安全表、无主键警告表与缺表/缺列高危表），同样支持「全选 · 选安全项 · 全不选」与不安全项确认弹窗。
- `2026-12-02 10:25` 增强 MySQL 连接兼容性与报错可见性：默认对齐 Navicat 的 `TLSConfig = "preferred"`（支持强制 TLS、自签证书与 `caching_sha2_password`）并在老版 MySQL 5.6/5.7 TLS 握手失败时自动回退明文，同时启用 cleartext/old 密码插件兼容、Navicat SSL 导入默认 `SkipVerify`、SSH 跳板机 PAM `keyboard-interactive` 认证与 `Ping` 变量容错；修复首页卡片与连接弹窗截断底层报错详情的问题并新增「复制报错」按钮。
- `2026-12-02 09:49` 重构结构对比为类 Navicat 表级与逐字段可视化对照体验：后端扩展 `TableDiff` / `ColumnDiff` / `IndexDiff` / `ForeignKeyDiff`（精确定位变化属性并绑定 DDL ID）；原生界面左侧改为表级筛选与三态整表勾选，右侧改为字段属性对比表 + 索引/外键对比 + 源/目标建表 DDL 并排对照，并新增「整理已选 SQL」汇总弹窗支持复制、导出 `.sql` 或直接执行。
- `2026-12-02 09:14` 优化连接管理体验：新增「复制连接」功能（侧边栏右键与首页卡片直达，后端 `clone_secrets_from_id` 在钥匙串内安全复用原密码与 SSH 口令）；在目标端红色警示条、侧边栏右键菜单与首页卡片增加一键「解除只读锁 / 开启只读锁」（同时修复非生产只读锁无警示条的问题）；Navicat `.ncx` 导入预览列表新增行内可选密码补填框。
- `2026-12-02 08:40` 交付 `v0.4.0`（M4 核心能力与分发收口）：落地可插拔字段脱敏管道、YAML Job Profile 安全导入导出、无头 CLI（`diff` / `sync` / `clone` / `profile validate`）与 Remote Agent 远程任务下发和透明代理；移除临时 `web/` 目录及 `--lan-dev` 开关；升级原生 SwiftUI 桌面端并生成 `DBParity-0.4.0-arm64.dmg` 与 Linux `amd64` / `arm64` 静态 Agent 二进制。
- `2026-12-01 23:02` 交付 `v0.3.0`：补齐 M1 断点续跑（`resume` / `retry-failed`）、修复进度协程数据竞态、实现 PG Sequence 自动推进；落地 M2 Redis 扫描对比预览与大键安全拆分迁移引擎；落地 M3 Oracle 纯 Go 批量元数据抽取、专属 DDL 渲染与 `MERGE INTO` 同步引擎；原生 SwiftUI 界面全面接入四库与断点续跑面板。
- `2026-12-01 21:44` 清理旧 Wails `desktop/`、修复退出后台残留（同步清理 + `--watch-stdin` 看门狗）、全界面简体中文化并新增使用帮助与版本检查。
- `2026-12-01 21:30` 全面切换至纯原生 Apple Silicon SwiftUI 应用（`macos/`）。

## 最近验证

- `2026-12-12 15:22` **验证对象**：`v0.5.0` 全量 Go 竞态单测（含新增 `TestProdGuardPasscodeAndSingleUseUnlockToken`、`TestSchemaApplyRunBroadcastLifecycle`、`TestCompareTableDataAndSelectiveApply`、`TestCompareTableDataTruncatesLargeDiffSafely`）、Linux `amd64` / `arm64` 零 CGO 静态 Agent、原生 SwiftUI `HarmonyParity.app` 与 `HarmonyParity-0.5.0-arm64.dmg` 编译签名及实库 SQL 执行验证；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-agent-linux.sh`、`./scripts/build-macos-dmg.sh`、`codesign --verify --deep --strict`、本机安装重启与用户实测执行 SQL；**结果**：全部通过（零编译告警、零数据竞态，内置引擎版本 `harmony-parity 0.5.0`，`HarmonyParity.app` PID 45601 已启动）。
- `2026-12-03 16:01` **验证对象**：MIT 协议同步后 `HarmonyParity.app` 与 `HarmonyParity-0.4.0-arm64.dmg` 重编签名、本机正式安装、旧 `DBParity` 备份目录逐字节核对清理及源码密钥扫描；**方式**：执行 `./scripts/build-macos-dmg.sh`、`ditto` 安装至 `/Applications/HarmonyParity.app`、`codesign --verify --deep --strict`、`cmp -s` 比对状态库及密钥正则扫描；**结果**：全部通过（零编译告警、签名校验通过、无敏感凭证泄露，`HarmonyParity.app` PID 14843 已启动）。
- `2026-12-03 14:52` **验证对象**：新版扁平极光矢量图标三兄弟视觉一致性审核、全尺寸 `iconfile.icns` 打包、`HarmonyParity.app` 签名与 `HarmonyParity-0.4.0-arm64.dmg` 重编重启；**方式**：渲染 1024×1024 PNG 并与 `Harmony Merge`、`HarmonyTerm` 拼图核验，`iconutil` 打包 `.icns`，执行 `./scripts/build-macos-dmg.sh` 并重启 `HarmonyParity.app`；**结果**：全部通过（`codesign --verify --deep --strict` 通过，`HarmonyParity.app` PID 8894 已启动）。
- `2026-12-03 14:41` **验证对象**：更名 `harmony-parity` / `HarmonyParity` 后全量 29 项 Go `-race` 测试、Linux `amd64` / `arm64` 零 CGO 静态代理编译、`HarmonyParity.app` 签名、`HarmonyParity-0.4.0-arm64.dmg` 打包、CLI 版本输出及自动启动；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-agent-linux.sh`、`./scripts/build-macos-dmg.sh`、`harmony-parity version` 并打开 `HarmonyParity.app`；**结果**：全部通过（零告警、零数据竞态，`HarmonyParity.app` PID 7558 已启动）。
- `2026-12-02 11:46` **验证对象**：同步表风险分级单测（`TestClassifySyncTablesRiskLevels`）、全量 29 项 Go `-race` 测试及新版 `DBParity.app` / `DBParity-0.4.0-arm64.dmg` 编译签名与自动重启；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-macos-dmg.sh` 并重启 `DBParity.app`；**结果**：全部通过（零数据竞态、零 Swift 编译告警，`DBParity.app` PID 88230 已启动）。
- `2026-12-02 10:25` **验证对象**：MySQL 驱动 TLS 协商/回退与认证兼容单测（`internal/driver/mysql`）、全量 28 项 Go `-race` 测试及新版 `DBParity.app` / `DBParity-0.4.0-arm64.dmg` 编译签名与自动重启；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-macos-dmg.sh` 并重启 `DBParity.app`；**结果**：全部通过（零数据竞态、零 Swift 编译告警，`DBParity.app` PID 68578 已启动）。
- `2026-12-02 09:49` **验证对象**：结构对比表级/字段级详细差异单测（`TestDiffSchemasTableAndColumnVisualDetails`）、全量 26 项 Go `-race` 测试及新版 `DBParity.app` / `DBParity-0.4.0-arm64.dmg` 编译签名；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...` 与 `./scripts/build-macos-dmg.sh`；**结果**：全部通过（零数据竞态、零 Swift 编译告警、`codesign --verify --deep --strict` 通过）。
- `2026-12-02 09:14` **验证对象**：复制连接钥匙串凭证复用单测（`TestDuplicateConnectionClonesSecretsWithoutLeak`）、全量 25 项 Go `-race` 测试及新版 `DBParity.app` / `DBParity-0.4.0-arm64.dmg` 编译签名；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...` 与 `./scripts/build-macos-dmg.sh`；**结果**：全部通过（零数据竞态、零 Swift 编译告警、`codesign --verify --deep --strict` 通过）。
- `2026-12-02 08:40` **验证对象**：`engine/` 全量 24 项无缓存竞态单测（覆盖 `api` / `config` / `masker` / `importer` / `schema` / `store` / `syncer` / `redis`）、无头 CLI 冒烟测试、Linux `amd64` / `arm64` 零 CGO 静态交叉编译、原生 `DBParity.app` `v0.4.0` 签名与 `DBParity-0.4.0-arm64.dmg` 镜像打包；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-agent-linux.sh`、`./scripts/build-macos-dmg.sh` 及 CLI 安全拦截实测（验证拦截 YAML 明文 `password` 字段与非回环 `serve` 地址）；**结果**：全部通过（零数据竞态、零 Swift 编译告警，产出 13 MB 压缩 DMG、5.0 MB 原生主程序、32 MB 内置引擎及 33 MB / 32 MB Linux 静态 Agent）。
- `2026-12-01 23:02` **验证对象**：`engine/` 全量无缓存竞态单测（16 项）与原生 `DBParity.app` `v0.3.0` 编译签名；**方式**：执行 `CGO_ENABLED=0 go vet ./...`、`go test -count=1 -race ./...`、`./scripts/build-macos-app.sh` 与 `codesign --verify --deep --strict`；**结果**：全部通过。
- `2026-12-01 21:44` **验证对象**：Go 引擎 `--watch-stdin` 管道关闭零残留退出；**方式**：模拟标准输入管道关闭实测；**结果**：通过（退出码 0，`pgrep` 零残留）。
