# HarmonyParity 架构设计基准

> **定位**：面向 MySQL、PostgreSQL、Oracle 与 Redis 的现代化同构数据库 **结构对比（Schema Diff）、数据同步（Data Sync）与整库克隆（Clone）** 工具。
> **核心指标**：单表百万行、整库上亿行稳定可控，内存占用与数据量解耦（O(1)），兼顾自用效率与开源扩展性。

---

## 1. 系统总体架构与三态运行拓扑

为解决亿级整库同步时「本机公网/VPN 带宽成为致命瓶颈」的问题，系统采用 **核心引擎与 UI 彻底解耦** 的架构。所有核心逻辑 100% 收敛在纯 Go 编译的单文件引擎（`CGO_ENABLED=0`）中，支持三种运行形态无缝复用：

1. **桌面模式（Desktop Mode）**：前端 UI 连接本地启动的 `harmony-parity` 引擎进程，适合日常高频结构对比与中小规模同步。
2. **远程跳板机模式（Remote Agent Mode）**：将同一个 Linux 静态编译的 `harmony-parity` 二进制部署到离数据库最近的内网跳板机/中转机上，本地 UI 连上去可视化编排与监控，**亿级数据走内网千兆/万兆直传**。
3. **无头 CLI 模式（Headless CLI Mode）**：直接读取界面导出的 YAML 任务模板执行对比或同步，适配定时任务与 CI/CD。

```mermaid
flowchart LR
    subgraph Client["客户端交互层"]
        UI["纯原生 SwiftUI macOS App (arm64)"]
        CLI["harmony-parity CLI 命令行"]
    end

    subgraph LocalEngine["本地运行态 (127.0.0.1)"]
        LE["harmony-parity Core Engine (Local Server)"]
        SQLite["本地 SQLite 状态库"]
        Keychain["系统钥匙串 (Keychain / CredMgr)"]
    end

    subgraph RemoteZone["内网 / 云端数据域"]
        Agent["harmony-parity Core Engine (Remote Agent)"]
        SrcDB["源数据库 (MySQL / PG / Oracle / Redis)"]
        DstDB["目标数据库 (同构目标)"]
    end

    UI -->|"HTTP + SSE (Session Token)"| LE
    UI -->|"HTTPS / SSH 转发 (Bearer Token)"| Agent
    CLI -->|"直接调用 Core 包"| LE
    LE --- SQLite
    LE --- Keychain
    LE -->|"直连 / SSH 隧道"| SrcDB
    LE -->|"直连 / SSH 隧道"| DstDB
    Agent -->|"内网直连高速流"| SrcDB
    Agent -->|"内网直连高速流"| DstDB
```

---

## 2. Monorepo 目录结构与开源依赖清单

```text
HarmonyParity/
├── AGENTS.md                       # 项目级规范与工程边界唯一内容源
├── CLAUDE.md                       # 兼容入口（指向 AGENTS.md）
├── README.md                       # 项目当前真实状态与使用方式
├── ROADMAP.md                      # 里程碑进度快照、阻塞与验证记录
├── LICENSE                         # MIT
├── docs/
│   └── architecture.md             # 本架构设计基准
├── engine/                         # 纯 Go 核心引擎（全链路零 CGO）
│   ├── cmd/harmony-parity/               # 单入口：serve / agent / diff / sync / clone / version
│   ├── internal/
│   │   ├── api/                    # HTTP REST API + SSE 实时事件流 + 安全中间件
│   │   ├── config/                 # YAML Job Profile 解析、校验与导出
│   │   ├── tunnel/                 # SSH 跳板机隧道池（保活、断线重连、端口复用）
│   │   ├── secret/                 # 凭证隔离层（OS Keychain + 内存加密容器）
│   │   ├── store/                  # 纯 Go SQLite 持久化与 Schema 迁移
│   │   ├── model/                  # 统一元数据 IR、SchemaDiff、Job/Chunk 领域模型
│   │   ├── schema/                 # 结构对比核心：IR 归一化、树形 Diff、DAG 排序、风险分级
│   │   ├── syncer/                 # 亿级数据同步核心：两级调度、双模式校验、归并、背压、健康熔断
│   │   ├── masker/                 # 可插拔字段脱敏管道（手机号/邮箱/身份证/一致性哈希）
│   │   └── driver/                 # 插件化驱动层：mysql / postgres / redis / oracle
│   └── go.mod
├── macos/                          # 纯原生 Apple Silicon SwiftUI 桌面应用（托管 harmony-parity-engine）
└── scripts/                        # 原生打包与交叉编译脚本（build-macos-app.sh / build-macos-dmg.sh / build-agent-linux.sh）
```

### 核心 Go 依赖与开源协议（已核验零 GPL、零 CGO）

| 用途 | 依赖库 | 开源协议 |
| :--- | :--- | :--- |
| MySQL 驱动 | `github.com/go-sql-driver/mysql` | MPL-2.0 |
| PostgreSQL 驱动 | `github.com/jackc/pgx/v5` | MIT |
| Redis 客户端 | `github.com/redis/go-redis/v9` | BSD-2-Clause |
| Oracle 驱动 | `github.com/sijms/go-ora/v2` | MIT |
| 本地状态库 | `modernc.org/sqlite` | BSD-3-Clause |
| YAML 模板解析 | `gopkg.in/yaml.v3` | MIT / Apache-2.0 |

---

## 3. 核心驱动接口与三大关系型快照差异

驱动层采用 **基础连接接口（`Connector` / `Session`）+ 能力拆分接口** 模式：
- 关系型数据库（MySQL / PostgreSQL / Oracle）实现：`SchemaInspector`、`ChunkSplitter`、`DataReader`、`FastWriter`、`HealthProber`。
- Redis 独立实现：`KVSyncSession`（`ScanKeys`、`InspectKeyBatch`、`SyncKeyBatch`）。

### 多协程一致读快照策略

- **PostgreSQL**：主控事务执行 `REPEATABLE READ` + `pg_export_snapshot()`，所有并发 Worker 挂载 `SET TRANSACTION SNAPSHOT '<id>'`，零锁表且多协程严格一致。
- **Oracle**：主控获取 `CURRENT_SCN`，所有并发 Worker 以 `AS OF SCN <scn>` 读取，零锁表且多协程严格一致。
- **MySQL**：默认采用 **线上无锁安全模式**（各分片独立一致性读 + 完成后可选二次追平复核），禁止默认加全局读锁；从库或维护窗口下可选严格快照模式。

---

## 4. 核心算法设计

### 4.1 结构对比（Schema Diff）

1. **批量字典抽取**：单次 5--8 条系统字典查询拉取完整 Schema，严禁按表 N+1 查询。
2. **语义归一化**：按用户勾选的忽略项标准化 `SchemaIR`（自增值、注释、隐式显示宽度等）。
3. **DAG 拓扑排序**：按 `Enum / Sequence -> 父表 -> 子表外键 -> 索引 -> 视图 -> 触发器 / 存储过程` 排序；遇到循环外键引用时自动拆分为「先建表 -> 后补 `ALTER TABLE ADD CONSTRAINT`」。
4. **三级风险护栏**：`SAFE` / `WARN` / `DANGEROUS`（`DROP TABLE`、`DROP COLUMN`、字段类型缩窄等默认标红且取消勾选）。

### 4.2 亿级数据同步（Data Sync）

- **两级调度**：`Table Scheduler + Chunk Worker Pool`，按主键游标探边采样均匀切分为每片 2 万--5 万行（Oracle 全量克隆可按 `ROWID` 物理块切分），消除单表长尾。
- **双模式校验**：
  - **省带宽模式（默认）**：DB 侧计算分片 `COUNT(*)` + 顺序无关双摘要（`BIT_XOR` + `SUM`，编码时纳入 `ISNULL` 位图防 `NULL` 与 `''` 碰撞），一致分片零传输跳过。
  - **省源库 CPU 模式**：限速流式拉取，在 Go 引擎侧多线程计算 `xxHash64`。
- **流式归并 + 有界背压**：差异片按主键升序双指针 Merge Join 产出 `INSERT` / `UPDATE` / `DELETE`，经脱敏管道进入固定容量有界 Channel，内存恒定在 100--250 MB。
- **自适应限速与源库熔断**：令牌桶支持运行期动态调速；`HealthProber` 每 3 秒探测活跃线程与复制延迟，越线减半、超限暂停、恢复后 AIMD 线性爬坡。

---

## 5. SQLite 本地状态与 API 安全模型

- **核心表（7 张）**：`connections`、`agents`、`profiles`、`jobs`、`job_tables`、`job_chunks`、`audit_logs`。`job_chunks` 持久化每片上下界、游标与校验和，支撑任意时刻断点续传。
- **核心 REST + SSE 路由（`/api/v1`）**：`/health`、`/connections`（含 `/test`）、`/agents`、`/schema-diff`（`/analyze` / `/apply`）、`/jobs`（含 `pause`/`resume`/`cancel`/`retry-failed`/`throttle` 与 SSE `/events`）、`/profiles`（含 YAML 导入导出）、`/audit-logs`。
- **安全防呆**：仅绑定 `127.0.0.1` + 256-bit 随机 `SessionToken` + `Host`/`Origin` 白名单；`env_tag = prod` 默认只读锁，写入前强校验 `confirm_target_name`。

---

## 6. 里程碑规划

- **M0**：仓库骨架、文档体系、SQLite 状态库、凭证隔离、SSH 隧道池、四库连通性探测、React 极简工作台与 Wails v2 原生桌面 App（`HarmonyParity.app`）。
- **M1**：MySQL & PostgreSQL 同构结构对比（Monaco Diff + DAG 排序 + 风险拦截）、主键均匀切片、双模式数据对比与高速同步、断点续传。
- **M2**：Redis 专项扫描对比与大 Key 迁移 + Linux 跳板机 Remote Agent 模式。
- **M3**：Oracle 同构结构对比与高速数据同步（`go-ora/v2`、`ROWID` 切片、`AS OF SCN`、LOB/Sequence/触发器）。
- **M4**：Windows 安装包、macOS DMG 分发、YAML CLI、内置脱敏插件与亿级压测基准，开源发布。
