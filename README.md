# HarmonyParity

HarmonyParity 是面向 **MySQL、PostgreSQL、Oracle 与 Redis** 的开源同构数据库 **结构对比、数据同步与整库高速克隆** 工具，一套零 CGO 纯 Go 引擎同时驱动 **原生 macOS 桌面应用（Apple Silicon）、Linux 跳板机 Remote Agent 与无头 CLI** 三种形态。

## 当前已实现能力（`v0.5.0`）

- **纯原生 Apple Silicon SwiftUI 桌面应用（`macos/`）**
  - 全简体中文界面与 macOS 原生简体中文系统菜单（`zh-Hans.lproj`），采用原生 `NavigationSplitView` 毛玻璃侧边栏、SF Symbols、`.formStyle(.grouped)` 连接弹窗、原生访达文件导入导出与 `HSplitView` 代码分栏。
  - **引导与诊断**：首页三步上手引导、交互式「使用帮助与操作指南（`⌘?`）」与「检查版本与运行状态（`⇧⌘U`）」；连接弹窗内支持保存前直接「测试连接」。
  - **退出零后台残留**：进程内托管 `harmony-parity-engine`（256-bit 随机令牌 + 严格 `127.0.0.1` 回环绑定 + `--json-ready` 握手 + `--watch-stdin` 看门狗 + 同步退出清理），关闭窗口或 `⌘Q` 后毫秒级彻底退出。
- **连接管理与 Navicat 一键导入**
  - 支持 MySQL、PostgreSQL、Oracle（`go-ora/v2`，免装 Instant Client）、Redis 四库连接管理、实时连通性探测、**一键复制连接**（预填参数并在钥匙串内安全复用原密码/SSH 口令，方便快速切换用户名或端口）与 SSH 跳板机隧道。
  - 支持直接导入 Navicat（含 Navicat Premium Lite）导出的 `.ncx` 文件，Dry-Run 预览并支持当场补填密码或导入后补填，密码统一存入 macOS 系统钥匙串（零明文落盘）。
  - 名称命中生产关键词或标为 `prod` 时自动开启只读锁；涉及生产库的 DDL 变更、数据同步、Redis 迁移与解除只读锁，均通过 **专用安全密码（`scrypt` 哈希存于系统钥匙串）+ macOS Touch ID 指纹** 签发一次性解锁票据验证，顶部工具栏与菜单支持随时配置（`⇧⌘L`），CLI 模式同时兼容 `--confirm-target`。
- **MySQL / PostgreSQL / Oracle 同构结构对比与安全变更**
  - 4 条批量系统字典查询抽取完整元数据（MySQL `INFORMATION_SCHEMA` / PG `pg_catalog` / Oracle `ALL_*`，零 N+1 查询）。
  - 统一 `SchemaIR` 归一化、外键 DAG 拓扑排序（自动拆解循环外键依赖）、三级风险分级（安全 / 警告 / 高危，删表 / 删列默认不勾选），内置 Oracle 专属 DDL 渲染（规避 `ADD COLUMN` 与 `ORA-01442` / `ORA-01451`）。
  - **类 Navicat 表级与逐字段属性可视化对照**：左侧按表搜索筛选并一键整表勾选（三态复选框），右侧展示当前表的字段属性对比表格（高亮数据类型、可空性、默认值、注释、排序规则与自增变化）、索引 / 外键对比与源 / 目标完整建表 DDL 并排对照；确认后一键「整理已选 SQL」弹窗按依赖顺序集中复制、导出 `.sql` 文件或直接执行，执行期间弹出 **逐条实时 SSE 进度弹窗**（支持中途安全中止），完成后可一键「刷新重新对比」或「关闭并锁定旧快照防重复执行」。
- **同步前数据对比、精准选行同步、亿级分片引擎与字段脱敏**
  - **对比并选择数据同步（日常推荐）**：先按所选表范围对比源 / 目标真实数据差异（分片双摘要毫秒跳过一致分片 + O(1) 流式归并），左栏展示表级差异与三态勾选，右栏逐行高亮展示新增 / 修改（橙色对比旧值与新值）/ 删除记录并支持**逐行独立勾选精准写入**；超阈值大表自动截断样本防内存溢出并支持切换整表分片同步，执行期间弹出逐表实时进度弹窗。
  - **整库分片同步 / 高速克隆**：主键游标步进均匀切分、双模式校验（DB 侧双摘要省带宽 / 引擎侧流式归并）、O(1) 内存双指针 Merge Diff；PostgreSQL 同步完毕自动推进关联 Sequence。
  - **可插拔字段脱敏管道（`engine/internal/masker/`）**：内置手机号、邮箱、证件号、姓名、一致性哈希（HMAC-SHA256 / SHA-256 保持跨表关联一致）、置空与固定值 7 种策略；流式同步时零额外内存开销完成脱敏，且自动走流式比对保证二次同步幂等。
  - 支持 SQLite 分片级断点持久化、暂停后一键「断点续跑」、一键「重试失败分片」、独立实时监控弹窗与运行期热调速。
- **Redis 专项键空间扫描对比与大键安全迁移**
  - 全链路禁用 `KEYS *`，基于 `SCAN` + 去重窗口 + Pipeline 预览缺失键、类型冲突与超阈值大键；普通键走 Pipeline `DUMP` / `RESTORE` 精确保留剩余毫秒 TTL，超阈值大键自动降级为分批集合迁移（`HSCAN` / `SSCAN` / `ZSCAN` / `LRANGE`），执行过程支持 SSE 实时计数弹窗与中途取消，完成后支持一键刷新重新扫描对比。
- **YAML 任务模板与无头 CLI 模式**
  - 桌面端可一键将同步配置（含脱敏规则与 Agent 选择）存为模板并导出 / 导入 `.yaml`，内置 AST 级安全校验严禁 YAML 出现明文密码或令牌。
  - 命令行支持 `harmony-parity diff`、`harmony-parity sync`（含 `--resume` / `--retry-failed`）、`harmony-parity clone` 与 `harmony-parity profile validate`，自动读取本机钥匙串，或通过 `HARMONY_PARITY_SRC_PASSWORD` / `HARMONY_PARITY_DST_PASSWORD` 环境变量接入 CI / 定时任务。
- **Remote Agent 远程跳板机任务代理**
  - 同一份代码可 `CGO_ENABLED=0` 静态交叉编译为 Linux `amd64` / `arm64` 单文件部署至内网跳板机；桌面端注册节点并 Ping 探测后即可一键下发任务，亿级数据走内网高速直传，连接凭据仅随单次任务驻留 Agent 内存并在结束后自动销毁，前端透明接收 SSE 实时进度与限速 / 启停控制。

## 快速使用（Apple Silicon macOS）

环境要求：Apple Silicon Mac（macOS 14+）、Xcode / Swift 5.10+、Go 1.24+。

```bash
# 编译并签名原生应用包
./scripts/build-macos-app.sh
open macos/build/HarmonyParity.app

# 生成可分发压缩 DMG 安装镜像（含 SHA-256 校验文件）
./scripts/build-macos-dmg.sh
```

## 无头 CLI 与 Linux Remote Agent 示例

```bash
# 离线校验 YAML 任务模板（自动拦截明文密码字段）
./engine/bin/harmony-parity profile validate -f job.yaml

# 结构对比预览（Dry-Run）与安全变更执行
./engine/bin/harmony-parity diff -f job.yaml
./engine/bin/harmony-parity diff -f job.yaml --apply --confirm-target <prod-conn-name>

# 数据同步、整库克隆与中断后断点续跑
./engine/bin/harmony-parity sync -f job.yaml
./engine/bin/harmony-parity sync --resume <job-id> --retry-failed
./engine/bin/harmony-parity clone -f job.yaml

# 静态交叉编译 Linux 跳板机单文件并在跳板机启动
./scripts/build-agent-linux.sh
./engine/bin/harmony-parity-linux-amd64 agent --listen 0.0.0.0:18421 --token <at-least-16-chars-secret>
```

## 验证命令

```bash
# Go 核心引擎静态检查、全量竞态单测与零 CGO 构建
cd engine && CGO_ENABLED=0 go vet ./... && go test -count=1 -race ./... && CGO_ENABLED=0 go build -o bin/harmony-parity ./cmd/harmony-parity

# Linux Remote Agent 零 CGO 静态交叉编译
./scripts/build-agent-linux.sh

# 原生 SwiftUI macOS App 与 DMG 镜像构建校验
./scripts/build-macos-dmg.sh
```

## 文档导航

- 项目规范与红线：`AGENTS.md`
- 详细架构设计：`docs/architecture.md`
- 里程碑进度与验证历史：`ROADMAP.md`

## 开源协议

本项目基于 [MIT](LICENSE) 协议开源。
