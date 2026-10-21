-- 0003: AIOps: problems correlated from findings, AI analyses, approval-gated
-- changes and the audit log of every tool call.

CREATE TABLE problems (
  id          TEXT PRIMARY KEY,
  target      TEXT NOT NULL,
  key         TEXT NOT NULL,
  namespace   TEXT NOT NULL DEFAULT '',
  title       TEXT NOT NULL,
  severity    TEXT NOT NULL CHECK (severity IN ('critical', 'warning', 'info')),
  status      TEXT NOT NULL CHECK (status IN ('open', 'analyzing', 'rca-ready', 'resolved', 'closed')),
  findings    TEXT NOT NULL,
  first_seen  INTEGER NOT NULL,
  last_seen   INTEGER NOT NULL,
  resolved_at INTEGER,
  updated_at  INTEGER NOT NULL
) STRICT;

CREATE INDEX problems_target_status ON problems (target, status);
CREATE INDEX problems_target_key ON problems (target, key, last_seen);

CREATE TABLE analyses (
  id            TEXT PRIMARY KEY,
  problem_id    TEXT REFERENCES problems (id) ON DELETE CASCADE,
  target        TEXT NOT NULL,
  question      TEXT NOT NULL DEFAULT '',
  provider      TEXT NOT NULL,
  model         TEXT NOT NULL,
  status        TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed')),
  report        TEXT,
  transcript    TEXT,
  input_tokens  INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  error         TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  finished_at   INTEGER
) STRICT;

CREATE INDEX analyses_problem ON analyses (problem_id, created_at);

CREATE TABLE approvals (
  id          TEXT PRIMARY KEY,
  analysis_id TEXT REFERENCES analyses (id) ON DELETE CASCADE,
  target      TEXT NOT NULL,
  tool        TEXT NOT NULL,
  arguments   TEXT NOT NULL,
  summary     TEXT NOT NULL,
  diff        TEXT NOT NULL DEFAULT '',
  rollback    TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'applied', 'failed', 'expired')),
  result      TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  decided_at  INTEGER,
  decided_by  TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX approvals_status ON approvals (status, created_at);

CREATE TABLE audit (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  at        INTEGER NOT NULL,
  actor     TEXT NOT NULL,
  target    TEXT NOT NULL,
  tool      TEXT NOT NULL,
  arguments TEXT NOT NULL,
  outcome   TEXT NOT NULL CHECK (outcome IN ('ok', 'error', 'denied', 'pending')),
  detail    TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX audit_at ON audit (at);
