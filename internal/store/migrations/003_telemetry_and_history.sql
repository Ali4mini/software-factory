ALTER TABLE steps ADD COLUMN cache_read_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE steps ADD COLUMN cache_creation_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE steps ADD COLUMN cache_hits INTEGER NOT NULL DEFAULT 0;

CREATE TABLE tool_calls (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id         TEXT NOT NULL,
  step_id        TEXT,
  plugin         TEXT NOT NULL,
  tool           TEXT NOT NULL,
  status         TEXT NOT NULL, -- ok|error
  error          TEXT NOT NULL DEFAULT '',
  arguments_json TEXT NOT NULL DEFAULT '{}',
  result_preview TEXT NOT NULL DEFAULT '',
  duration_ms    INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL
);

CREATE INDEX idx_tool_calls_run_id ON tool_calls(run_id, id);
CREATE INDEX idx_tool_calls_status ON tool_calls(status, created_at);
CREATE INDEX idx_tool_calls_plugin_tool ON tool_calls(plugin, tool, created_at);

CREATE TABLE llm_requests (
  id                    INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id                TEXT NOT NULL,
  step_id               TEXT,
  provider              TEXT NOT NULL,
  model                 TEXT NOT NULL DEFAULT '',
  path                  TEXT NOT NULL DEFAULT '',
  status_code           INTEGER NOT NULL DEFAULT 0,
  tokens_in             INTEGER NOT NULL DEFAULT 0,
  tokens_out            INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
  cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
  cache_hit             INTEGER NOT NULL DEFAULT 0,
  estimated_cost_usd    REAL NOT NULL DEFAULT 0,
  duration_ms           INTEGER NOT NULL DEFAULT 0,
  error                 TEXT NOT NULL DEFAULT '',
  created_at            TEXT NOT NULL
);

CREATE INDEX idx_llm_requests_run_id ON llm_requests(run_id, id);
CREATE INDEX idx_llm_requests_cache ON llm_requests(cache_hit, created_at);
CREATE INDEX idx_llm_requests_status ON llm_requests(status_code, created_at);
