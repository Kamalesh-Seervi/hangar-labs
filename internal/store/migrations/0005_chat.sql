-- 0005: conversations with the AI agent from the dashboard's Ask page.

CREATE TABLE conversations (
  id         TEXT PRIMARY KEY,
  title      TEXT NOT NULL,
  target     TEXT NOT NULL,
  provider   TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
) STRICT;

CREATE INDEX conversations_updated ON conversations (updated_at DESC);

CREATE TABLE messages (
  id              TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
  role            TEXT NOT NULL CHECK (role IN ('user', 'assistant', 'error')),
  content         TEXT NOT NULL,
  steps           TEXT NOT NULL DEFAULT '[]',
  model           TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL
) STRICT;

CREATE INDEX messages_conversation ON messages (conversation_id, created_at);
