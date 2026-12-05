-- ReBench: Reverse Engineering Multi-Agent Streaming Workbench Schema
-- Idempotent initialization: safe to execute on every startup.

CREATE OR REPLACE FUNCTION set_updated_at() RETURNS TRIGGER AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- =====================================================================
-- 1. Tasks
-- =====================================================================
CREATE TABLE IF NOT EXISTS tasks (
    id              BIGSERIAL PRIMARY KEY,
    title           TEXT NOT NULL,
    goal            TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'running'
                      CHECK (status IN ('queued','running','paused','done','failed','timeout')),
    work_dir        TEXT NOT NULL DEFAULT '',
    max_workers     INT  NOT NULL DEFAULT 3,
    max_turns       INT  NOT NULL DEFAULT 200,
    run_timeout_sec INT  NOT NULL DEFAULT 900,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at    TIMESTAMPTZ
);
ALTER TABLE tasks ALTER COLUMN max_turns SET DEFAULT 200;
ALTER TABLE tasks ALTER COLUMN run_timeout_sec SET DEFAULT 900;
DROP TRIGGER IF EXISTS trg_tasks_upd ON tasks;
CREATE TRIGGER trg_tasks_upd BEFORE UPDATE ON tasks
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- 2. Artifact & Symbol Graph (Truth Layer)
-- =====================================================================
CREATE TABLE IF NOT EXISTS samples (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    format      TEXT NOT NULL DEFAULT 'unknown',
    arch        TEXT NOT NULL DEFAULT 'unknown',
    bits        INT  NOT NULL DEFAULT 64,
    entry_va    TEXT NOT NULL DEFAULT '',
    stripped    BOOLEAN NOT NULL DEFAULT false,
    size_bytes  BIGINT NOT NULL DEFAULT 0,
    file_path   TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, sha256)
);
CREATE INDEX IF NOT EXISTS idx_samples_task ON samples(task_id);

CREATE TABLE IF NOT EXISTS symbols (
    id          BIGSERIAL PRIMARY KEY,
    sample_id   BIGINT NOT NULL REFERENCES samples(id) ON DELETE CASCADE,
    parent_id   BIGINT REFERENCES symbols(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('sample','section','module','function','string','const','import','export','struct')),
    name        TEXT NOT NULL,
    va_start    TEXT NOT NULL DEFAULT '',
    va_end      TEXT NOT NULL DEFAULT '',
    size_bytes  BIGINT NOT NULL DEFAULT 0,
    signature   TEXT NOT NULL DEFAULT '',
    dedup_key   TEXT NOT NULL,
    analyzed    BOOLEAN NOT NULL DEFAULT false,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (sample_id, dedup_key)
);
CREATE INDEX IF NOT EXISTS idx_symbols_sample ON symbols(sample_id, kind);
CREATE INDEX IF NOT EXISTS idx_symbols_parent ON symbols(parent_id);
DROP TRIGGER IF EXISTS trg_symbols_upd ON symbols;
CREATE TRIGGER trg_symbols_upd BEFORE UPDATE ON symbols
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS build_artifacts (
    id                  BIGSERIAL PRIMARY KEY,
    task_id             BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    intent_id           BIGINT,
    lang                TEXT NOT NULL,
    source_path         TEXT NOT NULL,
    binary_path         TEXT NOT NULL DEFAULT '',
    compile_cmd         TEXT NOT NULL DEFAULT '',
    compile_ok          BOOLEAN NOT NULL DEFAULT false,
    exit_code           INT NOT NULL DEFAULT -1,
    stdout_preview      TEXT NOT NULL DEFAULT '',
    stderr_preview      TEXT NOT NULL DEFAULT '',
    match_passed        INT NOT NULL DEFAULT 0,
    match_total         INT NOT NULL DEFAULT 0,
    diff_summary        TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_build_artifacts_task ON build_artifacts(task_id);

-- =====================================================================
-- 3. Analysis Reasoning Graph
-- =====================================================================
CREATE TABLE IF NOT EXISTS analysis_nodes (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN ('begin','goal','intent','fact','conclusion','hint')),
    payload         JSONB NOT NULL DEFAULT '{}',
    priority        INT  NOT NULL DEFAULT 0,
    state           TEXT NOT NULL DEFAULT 'open',
    owner           TEXT NOT NULL DEFAULT '',
    blocked_reason  TEXT NOT NULL DEFAULT '',
    delete_reason   TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at    TIMESTAMPTZ,
    CONSTRAINT ck_analysis_node_state CHECK (
        (kind='begin'      AND state IN ('open')) OR
        (kind='goal'       AND state IN ('open','met','abandoned')) OR
        (kind='intent'     AND state IN ('open','running','paused','done','blocked','exhausted','stopped','deleted')) OR
        (kind='fact'       AND state IN ('confirmed','dismissed','origin')) OR
        (kind='conclusion' AND state IN ('confirmed','dismissed')) OR
        (kind='hint'       AND state IN ('active','consumed'))
    )
);
CREATE INDEX IF NOT EXISTS idx_anodes_task_kind ON analysis_nodes(task_id, kind);
CREATE INDEX IF NOT EXISTS idx_anodes_frontier ON analysis_nodes(task_id, priority DESC, id ASC)
    WHERE kind='intent' AND state='open';
DROP TRIGGER IF EXISTS trg_anodes_upd ON analysis_nodes;
CREATE TRIGGER trg_anodes_upd BEFORE UPDATE ON analysis_nodes
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS analysis_edges (
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    src_id      BIGINT NOT NULL REFERENCES analysis_nodes(id) ON DELETE CASCADE,
    dst_id      BIGINT NOT NULL REFERENCES analysis_nodes(id) ON DELETE CASCADE,
    rel         TEXT NOT NULL CHECK (rel IN ('spawns','derived_from','yields','proves')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, src_id, rel, dst_id),
    CONSTRAINT ck_aedge_noself CHECK (src_id <> dst_id)
);
CREATE INDEX IF NOT EXISTS idx_aedges_src ON analysis_edges(src_id, rel);
CREATE INDEX IF NOT EXISTS idx_aedges_dst ON analysis_edges(dst_id, rel);

CREATE TABLE IF NOT EXISTS analysis_anchors (
    node_id     BIGINT NOT NULL REFERENCES analysis_nodes(id) ON DELETE CASCADE,
    symbol_id   BIGINT NOT NULL REFERENCES symbols(id) ON DELETE CASCADE,
    PRIMARY KEY (node_id, symbol_id)
);
CREATE INDEX IF NOT EXISTS idx_aanchor_symbol ON analysis_anchors(symbol_id);

CREATE TABLE IF NOT EXISTS task_constraints (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('allow','deny')),
    text        TEXT NOT NULL,
    origin      TEXT NOT NULL DEFAULT 'user',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_tconstraints_task ON task_constraints(task_id);

-- Cross-wakeup persistent planner todolist
CREATE TABLE IF NOT EXISTS planner_todos (
    task_id     BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    items       JSONB NOT NULL DEFAULT '[]',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- =====================================================================
-- 4. Single-Source Streaming Activity Log
-- =====================================================================
CREATE TABLE IF NOT EXISTS activity (
    id                  BIGSERIAL PRIMARY KEY,
    task_id             BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    node_id             BIGINT REFERENCES analysis_nodes(id) ON DELETE SET NULL,
    worker              TEXT NOT NULL DEFAULT '',
    kind                TEXT NOT NULL,
    tool                TEXT NOT NULL DEFAULT '',
    tool_use_id         TEXT NOT NULL DEFAULT '',
    is_error            BOOLEAN NOT NULL DEFAULT false,
    summary             TEXT NOT NULL DEFAULT '',
    detail              TEXT NOT NULL DEFAULT '',
    metadata            JSONB NOT NULL DEFAULT '{}',
    input_tokens        INTEGER,
    output_tokens       INTEGER,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_act_task_id ON activity(task_id, id);
CREATE INDEX IF NOT EXISTS idx_act_node    ON activity(task_id, node_id, id);
CREATE INDEX IF NOT EXISTS idx_act_worker  ON activity(task_id, worker, id);

-- =====================================================================
-- 5. Guard & Intercept Rules + Pending Approvals + Audit
-- =====================================================================
CREATE TABLE IF NOT EXISTS intercept_rules (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    tool_name   TEXT NOT NULL,
    pattern     TEXT NOT NULL,
    is_regex    BOOLEAN NOT NULL DEFAULT true,
    action      TEXT NOT NULL CHECK (action IN ('allow','deny','ask')),
    priority    INT  NOT NULL DEFAULT 100,
    enabled     BOOLEAN NOT NULL DEFAULT true,
    builtin     BOOLEAN NOT NULL DEFAULT false,
    description TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS intercept_pending (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    intent_id   BIGINT,
    worker      TEXT NOT NULL DEFAULT '',
    tool_name   TEXT NOT NULL,
    tool_input  JSONB NOT NULL DEFAULT '{}',
    rule_name   TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','denied','timeout')),
    decided_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    decided_at  TIMESTAMPTZ
);
ALTER TABLE intercept_pending ALTER COLUMN task_id DROP NOT NULL;
CREATE INDEX IF NOT EXISTS idx_ipending_task ON intercept_pending(task_id, status);

CREATE TABLE IF NOT EXISTS intercept_audit (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT,
    intent_id   BIGINT,
    worker      TEXT NOT NULL DEFAULT '',
    tool_name   TEXT NOT NULL,
    action      TEXT NOT NULL,
    rule_name   TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL DEFAULT '',
    command     TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_iaudit_task ON intercept_audit(task_id, id DESC);

-- =====================================================================
-- 6. External MCP Servers (IDA Pro, x64dbg, etc.)
-- =====================================================================
CREATE TABLE IF NOT EXISTS mcp_servers (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    transport   TEXT NOT NULL CHECK (transport IN ('stdio','http','sse')),
    command     TEXT NOT NULL DEFAULT '',
    args        JSONB NOT NULL DEFAULT '[]',
    url         TEXT NOT NULL DEFAULT '',
    env         JSONB NOT NULL DEFAULT '{}',
    headers     JSONB NOT NULL DEFAULT '{}',
    enabled     BOOLEAN NOT NULL DEFAULT true,
    builtin     BOOLEAN NOT NULL DEFAULT false,
    status      TEXT NOT NULL DEFAULT 'unknown',
    last_error  TEXT NOT NULL DEFAULT '',
    tools_cache JSONB NOT NULL DEFAULT '[]',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_mcp_servers_upd ON mcp_servers;
CREATE TRIGGER trg_mcp_servers_upd BEFORE UPDATE ON mcp_servers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- 7. Graphical LLM Profiles & Runtime Settings
-- =====================================================================
CREATE TABLE IF NOT EXISTS llm_profiles (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    provider    TEXT NOT NULL DEFAULT 'openai' CHECK (provider IN ('openai','openai_responses','anthropic')),
    base_url    TEXT NOT NULL DEFAULT '',
    api_key     TEXT NOT NULL DEFAULT '',
    model       TEXT NOT NULL DEFAULT '',
    max_tokens  INT  NOT NULL DEFAULT 4096,
    is_active   BOOLEAN NOT NULL DEFAULT false,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_provider_check;
ALTER TABLE llm_profiles ADD CONSTRAINT llm_profiles_provider_check
    CHECK (provider IN ('openai','openai_responses','anthropic'));
DROP TRIGGER IF EXISTS trg_llm_profiles_upd ON llm_profiles;
CREATE TRIGGER trg_llm_profiles_upd BEFORE UPDATE ON llm_profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS settings (
    key         TEXT PRIMARY KEY,
    value       JSONB NOT NULL DEFAULT '{}',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS commander_messages (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    role        TEXT NOT NULL CHECK (role IN ('user','assistant')),
    agent_kind  TEXT NOT NULL DEFAULT 'claudecode',
    content     TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_cmd_msg_task ON commander_messages(COALESCE(task_id, 0), id);

-- =====================================================================
-- 8. Persistent LLM Token Usage Telemetry
-- =====================================================================
CREATE TABLE IF NOT EXISTS token_usage (
    id                 BIGSERIAL PRIMARY KEY,
    task_id            BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    worker             TEXT NOT NULL DEFAULT '',
    model              TEXT NOT NULL DEFAULT '',
    provider           TEXT NOT NULL DEFAULT '',
    cache_hit_tokens   BIGINT NOT NULL DEFAULT 0,
    cache_miss_tokens  BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    total_tokens       BIGINT NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_token_usage_created ON token_usage(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_token_usage_task ON token_usage(task_id);
