-- 0001: core tables for settings and long-running jobs.

CREATE TABLE settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE jobs (
  id          TEXT PRIMARY KEY,
  kind        TEXT NOT NULL,
  lab         TEXT NOT NULL DEFAULT '',
  owner       TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'canceled', 'interrupted')),
  error       TEXT NOT NULL DEFAULT '',
  progress    REAL NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  started_at  INTEGER,
  finished_at INTEGER
) STRICT;

CREATE INDEX jobs_lab_created ON jobs (lab, created_at DESC);
CREATE INDEX jobs_status_owner ON jobs (status, owner);

CREATE TABLE job_events (
  job_id   TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
  seq      INTEGER NOT NULL,
  at       INTEGER NOT NULL,
  level    TEXT NOT NULL,
  step     TEXT NOT NULL DEFAULT '',
  message  TEXT NOT NULL,
  progress REAL,
  status   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (job_id, seq)
) STRICT, WITHOUT ROWID;
