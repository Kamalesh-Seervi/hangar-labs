-- 0002: labs and the modules installed in them.

CREATE TABLE labs (
  name           TEXT PRIMARY KEY,
  blueprint_path TEXT NOT NULL DEFAULT '',
  spec           TEXT NOT NULL,
  provider       TEXT NOT NULL,
  cluster_name   TEXT NOT NULL,
  kubeconfig     TEXT NOT NULL,
  http_port      INTEGER NOT NULL DEFAULT 0,
  https_port     INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL CHECK (status IN ('creating', 'ready', 'degraded', 'stopped', 'failed', 'destroying')),
  message        TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
) STRICT;

CREATE TABLE lab_modules (
  lab         TEXT NOT NULL REFERENCES labs (name) ON DELETE CASCADE,
  module      TEXT NOT NULL,
  version     TEXT NOT NULL DEFAULT '',
  config_hash TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL CHECK (status IN ('installed', 'failed', 'skipped')),
  message     TEXT NOT NULL DEFAULT '',
  updated_at  INTEGER NOT NULL,
  PRIMARY KEY (lab, module)
) STRICT, WITHOUT ROWID;
