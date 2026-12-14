# ReBench<picture><img align="right" src="./assets/readme/mascot.png" width="34%" alt="ReBench Mascot" /></picture>

**让多 Agent 协同逆向分析，可控、可审计、可交付。**

双图推理驱动的流式逆向工程工作台。<br>
Go · Next.js · TypeScript · PostgreSQL · GDB PTY · MCP

<p>
  <a href="#快速开始"><img alt="Release v0.2.0" src="./assets/readme/badges/release.svg"></a>
  <a href="#技术栈与语言"><img alt="Go 1.22+" src="./assets/readme/badges/go.svg"></a>
  <a href="#技术栈与语言"><img alt="Next.js 15 TypeScript" src="./assets/readme/badges/nextjs.svg"></a>
  <a href="#技术栈与语言"><img alt="PostgreSQL 16" src="./assets/readme/badges/postgres.svg"></a>
  <a href="./LICENSE"><img alt="License GPL-3.0" src="./assets/readme/badges/license.svg"></a>
</p>

将二进制样本分析拆解为 **Planner 双图规划** 与 **隔离 Worker 无状态执行**，统一调度 `GDB PTY`、Docker / WSL2 沙箱、OpenAI / Anthropic 模型与 `IDA Pro` / `x64dbg` MCP 工具。

内置三级安全拦截与红线审计、SSE 实时活动流、中英双语 WebUI 工作台与交互式 Markdown 交付报告，支持编译为单个可执行文件开箱运行。

**[快速开始](#快速开始)** · **[使用指南](#使用指南)**<br>
[技术栈与语言](#技术栈与语言) · [架构链路](#架构链路) · [开源协议](#开源协议) · [免责声明](#免责声明)

<sub>Windows x64 · Linux x64 / arm64 · macOS · Docker / WSL2</sub>

<br clear="both" />

> [!CAUTION]
> **合规与安全声明：** ReBench 仅面向**已获明确合法授权**的二进制安全研究、教学实验、CTF 竞赛、恶意代码分析与自有软件调试。**严禁**将本项目用于任何未授权的商业软件破解、绕过授权/DRM 保护、制作破解补丁或侵权逆向。软件按“现状”提供，一切违规使用引发的法律责任均由使用者自行承担，详见[免责声明](#免责声明)。
>
> **Disclaimer:** ReBench is intended strictly for authorized security research, education, malware analysis, and debugging of software you own or have explicit permission to inspect. Unauthorized software cracking or license bypass is strictly prohibited. Provided “as is” without warranty.

## 核心能力

| 维度 | 能力 |
| --- | --- |
| 双图规划调度 | 基于 PostgreSQL 16 持久化 `goals`、`intents`、`facts`、`conclusions`、`hints` 与 `build_artifacts`，由事件驱动的 `Planner` 持续推进分析前沿 |
| 隔离无状态执行 | 每个探索意图分配独立隔离工作区（`i<intent_id>`），结合资源受限沙箱（Docker / WSL2）与 `GDB PTY` 动态调试并支持差分构建验证 |
| 多模式指挥面 | 内置任务级 `MainAgent` 与 `/commander` 交互式 `Claude Code` 超级指挥台，支持 OpenAI Chat / Responses API 与 Anthropic Messages API |
| 三级 Guard 审计 | 提供 `full_auto`、`balanced`、`strict` 三档权限策略，配合 `PreToolUse` / `PostToolUse` 钩子、强制红线阻断与 WebUI 人工审批队列 |
| MCP 工具生态 | 原生集成 `stdio`、Streamable HTTP 与 `SSE` 传输协议，可图形化接入并探活 `IDA Pro`、`x64dbg` 等外部逆向工具链 |
| 单体交付工作台 | 内嵌 Next.js 15 静态前端（`webui` `go:embed`），提供 SSE 游标回放、分模型 Token 遥测与 `/tasks/report` 交互式 Markdown 交付工坊 |

## 技术栈与语言

项目采用 **Go + TypeScript** 前后端一体嵌入架构，核心语言与模块划分如下：

| 语言 / 技术 | 版本与栈 | 职责范围 | 主要目录 |
| --- | --- | --- | --- |
| **Go** | Go 1.22+ (`pgx/v5`, `creack/pty`) | 后端主程序、双图调度引擎、LLM 路由、Guard 安全网关、MCP 客户端、沙箱运行时与 HTTP/SSE 服务 | [`cmd/rebench`](cmd/rebench)、[`agent`](agent)、[`db`](db)、[`guard`](guard)、[`mcp`](mcp)、[`sandbox`](sandbox)、[`server`](server)、[`webui`](webui) |
| **TypeScript / React** | TypeScript 5.8 · Next.js 15 · React 19 · Tailwind CSS 4 | 中英双语可视化工作台、Live Trace 面板、系统设置与报告工坊（静态导出后内嵌至 Go 二进制） | [`web`](web) |
| **SQL** | PostgreSQL 16 | 双图节点与边、符号覆盖、构建产物、拦截审计、MCP/LLM 配置与 Token 消耗持久化 | [`db/schema.sql`](db/schema.sql) |
| **C / Python 3** | GCC / Python 3 | L1 基准测试靶标编译与差分验证测试向量生成 | [`benchmarks/l1_cipher`](benchmarks/l1_cipher) |
| **Batch / Shell** | Windows `.bat` · POSIX Bash | 单体构建打包、WSL2 PostgreSQL 容器自启与全量门禁测试脚本 | [`build.bat`](build.bat)、[`build.sh`](build.sh)、[`start.bat`](start.bat)、[`scripts`](scripts) |

## 架构链路

<p align="center">
  <img src="./assets/readme/runtime-map.svg" width="100%" alt="ReBench 运行链路：任务从指挥面与 PostgreSQL 双图状态出发，经 Planner 调度与 Guard 三级拦截，分发至隔离 Worker、GDB PTY、Docker 沙箱与 MCP 外部工具，最终经 SSE 流与嵌入式 WebUI 交付。" />
</p>

规划控制面（`Planner`）不直接承担耗时分析，仅维护目标与待办清单；具体静态反汇编、动态调试与重建验证均下沉至隔离的 `Worker` 与 `Guard` 安全边界内执行。

## 快速开始

### 1. 环境准备

- **Go 1.22+**（后端编译与测试）
- **Node.js 20+ & npm**（构建 `web/` 静态前端）
- **PostgreSQL 16**（可直接使用 Docker 运行 `postgres:16-alpine`；Windows 使用 `start.bat` 时若未检测到 `127.0.0.1:5435`，会自动尝试通过 WSL2 Docker 启动 `rebench-pg` 容器）
- **可选逆向与沙箱工具链（Linux / WSL2）**：`docker`、`build-essential`、`gdb`、`binutils`、`file`、`python3`

### 2. 配置方式（可选）

既可在启动前通过文件预设，也可启动后直接进入 WebUI **System** 页面图形化配置：

```bash
# 方式 A：环境变量配置（推荐，支持 PostgreSQL DSN、OpenAI / Anthropic 与 MCP 自动注入）
cp .env.example .env

# 方式 B：JSON 配置文件
cp config.example.json config.json
```

### 3. 构建并启动

**Windows（单文件打包并一键启动）：**

```cmd
build.bat
start.bat
```

如需停止后台运行的 `rebench.exe`，可执行 `stop.bat`。

**Linux / macOS（构建单二进制或源码直跑）：**

```bash
# 构建嵌入式单文件 ./rebench
./build.sh
./rebench

# 或开发模式下直接运行
./scripts/start.sh
```

服务默认监听 `http://127.0.0.1:8787`，启动后在浏览器打开即可进入工作台。

## 使用指南

### WebUI 功能入口

| 路由 | 页面 | 主要用途 |
| --- | --- | --- |
| `/` | 工作台总览 | 查看全局任务态势、环境健康度与分模型 Token 消耗统计 |
| `/tasks` & `/tasks/detail` | 任务与双图工作台 | 上传/指定样本、设定分析目标与约束、实时观测 Planner/Worker Trace 并人工介入（Chat / Steer） |
| `/tasks/report` | 报告交付工坊 | 基于已验证 `facts` 与 `conclusions` 生成并审阅交互式 Markdown 交付报告 |
| `/commander` | Claude Code 指挥台 | 通过兼容 Anthropic Messages 协议的交互式控制台统筹跨任务调度 |
| `/system/llm` | 模型配置 | 管理 OpenAI Chat、OpenAI Responses 与 Anthropic 模型配置档并在线连通性测试 |
| `/system/mcp` | MCP 工具桥 | 配置并探活 `IDA Pro`（`stdio`）或 `x64dbg`（HTTP / SSE）等外部逆向服务器 |
| `/system/intercept` | Guard 安全策略 | 切换 `full_auto` / `balanced` / `strict` 模式、管理自定义拦截规则并审批高危操作 |
| `/system/deps` & `/system/settings` | 依赖与系统设置 | 巡检并一键自动补全 WSL2 及逆向工具链依赖（IDA 除外）、配置 Commander 端点及执行旧库兼容迁移 |

### 常用 CLI 参数

```bash
rebench [flags]
rebench version
rebench repair-deps [-no-docker-image] [-json]
rebench migrate -from "<源库DSN>" -to "<目标库DSN>" -mode replace|merge
```

| 参数 | 默认值 / 环境变量 | 说明 |
| --- | --- | --- |
| `-addr` | `:8787` (`REBENCH_ADDR`) | HTTP 与 WebUI 监听地址 |
| `-dsn` | `REBENCH_PG_DSN` | PostgreSQL 16 连接串 |
| `-workdir` | `./data/work` (`REBENCH_WORKDIR`) | 任务工作区与样本隔离根目录 |
| `-ui-dir` | `./web/out` (`REBENCH_UI_DIR`) | 外部静态前端目录；缺省时自动回退至内嵌 `webui` |
| `-docker` | `true` | 优先使用 Docker 隔离沙箱执行命令与验证 |
| `-auto-deps` | `false` (`REBENCH_AUTO_DEPS`) | 启动时自动补全缺失 WSL2 与工具链依赖（IDA 除外） |
| `-model` | `REBENCH_MODEL` | 覆盖默认 LLM 模型名称 |
| `-max-turns` | `200` | 单个 Worker 意图的最大对话轮次 |
| `-run-timeout` | `900s` | 单个 Worker 意图的执行超时上限 |
| `-open` | Windows 双击默认开启 | 启动后自动在默认浏览器打开 WebUI |

### 数据库自动升级与迁移

`rebench` 启动时会自动对旧版 PostgreSQL 表结构执行原地兼容升级（包含 `token_usage` 遥测表、可空 `intercept_pending.task_id`、内置 Guard 规则标准化以及历史活动 Token 回填）。如需跨库整库克隆或无冲突合并，可使用 CLI 或 WebUI **System → Settings → Database Compatibility & Legacy Migration**：

```bash
# 完整镜像克隆（保留原始任务、符号与产物 ID）
rebench migrate -from "postgres://rebench:rebench_pass@127.0.0.1:5436/rebench?sslmode=disable" -to "postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable" -mode replace

# 冲突安全合并（保留目标库现有记录并自动重映射导入 ID）
rebench migrate -from "postgres://..." -to "postgres://..." -mode merge
```

### 测试与全量验证

```bash
# 依次构建 L1 基准样本、执行 go build / go vet 与带竞态检测的全套单测/集成/安全/E2E 测试
./scripts/verify_all.sh
```

## 开源协议

> [!IMPORTANT]
> 本项目采用 **[GNU General Public License v3.0 (GPL-3.0)](LICENSE)** 强传染性开源协议发布。

使用、修改或再分发本项目源码及构建产物时，必须遵守以下要求：

1. **衍生作品必须开源**：任何基于 ReBench 修改、二次开发或将其作为组成部分打包分发的衍生作品，均须同样以 **GPL-3.0** 协议公开完整对应源代码。
2. **保留版权与修改声明**：再分发时必须完整保留原始版权声明、[`LICENSE`](LICENSE) 文本，并明确标注对原始代码的修改记录。
3. **禁止闭源商业捆绑**：不得在未履行 GPL-3.0 源码公开义务的情况下，将本项目或其修改版本以闭源专有软件形式对外提供或售卖。

## 免责声明

请在使用 ReBench 之前仔细阅读并完全理解以下条款；下载、编译、部署或运行本项目即视为您已无条件同意本声明的全部内容：

1. **合法用途限定**：ReBench 是面向自动化软件工程与二进制分析研究的多 Agent 实验平台，仅可用于**已取得合法所有权或明确书面授权**的程序分析、漏洞挖掘与修复验证、恶意代码研究、CTF 赛题研究及计算机安全教学。
2. **严禁用于软件破解与违法行为**：**严禁**任何个人或组织利用本项目（包括但不限于其自动化分析、动态调试、代码重建或 MCP 联动能力）从事未授权的商业软件破解、注册机/补丁生成、付费墙或 DRM/反调试保护绕过、反编译窃取商业源代码、开发恶意程序或危害计算机信息系统安全的行为。
3. **安全边界自查责任**：尽管系统内置了 `Guard` 三级拦截与红线审计机制，该机制仅作为工程防护辅助，不构成对分析目标合法性的法律背书；使用者须自行核验样本来源与分析授权的合法性。
4. **无担保与责任豁免**：依据 GNU GPL-3.0 协议第 15 条及第 16 条，本软件按“现状”（AS IS）提供，不附带任何明示或暗示的适销性、特定用途适用性或不侵权担保。在任何情况下，项目作者及贡献者均不对因使用或无法使用本软件、或因第三方滥用本软件所导致的任何直接、间接、附带或衍生损害及法律后果承担任何责任；所有风险与法律责任均由使用者自行承担。

<details>
<summary>English Disclaimer Summary</summary>

ReBench is provided strictly for lawful security research, education, malware analysis, CTF challenges, and debugging of software for which you hold ownership or explicit authorization. You must NOT use this project for unauthorized software cracking, license/DRM circumvention, intellectual property theft, or any unlawful activity. Per Sections 15 and 16 of the GNU GPL v3.0, this software is provided “AS IS” without warranty of any kind, and the authors accept no liability for any misuse or damages arising from its use.

</details>
