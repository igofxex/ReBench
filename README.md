# ReBench

Multi-agent reverse-engineering streaming workbench with dual-graph reasoning (`Planner` / isolated `Worker` pool), interactive `Claude Code` & `MainAgent` commanders, `GDB` PTY & Docker sandbox execution, graphical `LLM` / `MCP` (IDA Pro, x64dbg) / `Guard` configuration, and an interactive Markdown delivery studio.

## Architecture

- **Go Backend (`cmd/rebench`, `agent`, `db`, `guard`, `mcp`, `sandbox`, `server`)**
  - Dual-graph task scheduling (`goals`, `intents`, `facts`, `conclusions`, `hints`, `build_artifacts`) stored in PostgreSQL 16.
  - Per-intent isolated execution workspaces (`i<intent_id>`) and clean stateless worker runs.
  - Three-tier guard & permission modes (`full_auto`, `balanced`, `strict`) with persistent `PreToolUse` / `PostToolUse` audit logs and mandatory redlines.
  - Real-time SSE activity streaming with cursor replay.
  - Built-in MCP client supporting `stdio`, Streamable HTTP, and SSE transports.
- **Next.js Static Web UI (`web/`, embedded via `webui/`)**
  - Single-binary deployment (`build.bat` / `build.sh` embeds `web/out` into `rebench`).
  - Bilingual UI (`zh` / `en`) and modular resizable workbench panes.
  - Interactive Report & Delivery studio (`/tasks/report`) and Claude Code Commander console (`/commander`).

## Quick Start

### 1. Prerequisites

- Go 1.22+
- Node.js 20+ & npm (for building the frontend UI)
- PostgreSQL 16 (or Docker / WSL2 to run `postgres:16-alpine`)
- Optional RE toolchain (Linux / WSL2): `build-essential`, `gdb`, `binutils`, `file`, `python3`

### 2. Configure Environment (Optional)

Copy `.env.example` to `.env` or `config.example.json` to `config.json`, or configure LLM endpoints, API keys, MCP servers (IDA Pro / x64dbg), and Claude Code endpoints directly inside the Web UI under **System** settings after startup.

```bash
cp .env.example .env
```

### 3. Build Single Executable

**Windows:**
```cmd
build.bat
start.bat
```

**Linux / macOS:**
```bash
./build.sh
./scripts/start.sh
```

Then open `http://127.0.0.1:8787`.

### 4. Run Verification Suite

```bash
./scripts/verify_all.sh
```
