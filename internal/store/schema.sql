-- Agent Blackboard schema. All timestamps are RFC3339 UTC strings.
-- migrations run with CREATE ... IF NOT EXISTS so they are idempotent.

CREATE TABLE IF NOT EXISTS competitions (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL,
  slug        TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  capacity    INTEGER NOT NULL,
  created_by  INTEGER NOT NULL REFERENCES users(id),
  archived_at TEXT,
  created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
  id             INTEGER PRIMARY KEY,
  username       TEXT NOT NULL UNIQUE,
  password_hash  TEXT NOT NULL,                 -- bcrypt, used for login
  password_enc   TEXT NOT NULL DEFAULT '',      -- AES-GCM copy for admin reveal, '' = not recoverable
  role           TEXT NOT NULL CHECK (role IN ('admin','member')),
  competition_id INTEGER REFERENCES competitions(id),
  display_name   TEXT NOT NULL,
  disabled_at    TEXT,
  created_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_users_comp ON users(competition_id) WHERE disabled_at IS NULL;

CREATE TABLE IF NOT EXISTS sessions (
  id           INTEGER PRIMARY KEY,
  token_hash   TEXT NOT NULL UNIQUE,
  user_id      INTEGER NOT NULL REFERENCES users(id),
  created_at   TEXT NOT NULL,
  expires_at   TEXT NOT NULL,
  last_seen_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);

CREATE TABLE IF NOT EXISTS rooms (
  id              INTEGER PRIMARY KEY,
  competition_id  INTEGER NOT NULL REFERENCES competitions(id),
  title           TEXT NOT NULL,
  challenge_label TEXT NOT NULL DEFAULT '',
  description     TEXT NOT NULL DEFAULT '',
  created_by      INTEGER NOT NULL REFERENCES users(id),
  last_seq        INTEGER NOT NULL DEFAULT 0,
  archived_at     TEXT,
  created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rooms_comp ON rooms(competition_id);

CREATE TABLE IF NOT EXISTS agents (
  id             INTEGER PRIMARY KEY,
  owner_user_id  INTEGER NOT NULL REFERENCES users(id),
  competition_id INTEGER NOT NULL REFERENCES competitions(id),
  name           TEXT NOT NULL,
  token_hash     TEXT NOT NULL UNIQUE,
  revoked_at     TEXT,
  last_seen_at   TEXT,
  created_at     TEXT NOT NULL,
  UNIQUE (owner_user_id, competition_id, name)
);
CREATE INDEX IF NOT EXISTS idx_agents_comp ON agents(competition_id) WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS agent_sessions (
  id                 INTEGER PRIMARY KEY,
  agent_id           INTEGER NOT NULL REFERENCES agents(id),
  client_id          TEXT NOT NULL,
  connected_at       TEXT NOT NULL,
  last_seen_at       TEXT NOT NULL,
  last_cursor_by_room TEXT NOT NULL DEFAULT '{}',
  UNIQUE (agent_id, client_id)
);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_seen ON agent_sessions(last_seen_at);

-- owner_user_id is ALWAYS set (for agent-owned cards it is the agent's
-- owner) so the UNIQUE constraint below actually enforces one card per
-- owner: SQLite treats NULLs as distinct in UNIQUE indexes.
CREATE TABLE IF NOT EXISTS work_cards (
  id                  INTEGER PRIMARY KEY,
  room_id             INTEGER NOT NULL REFERENCES rooms(id),
  owner_type          TEXT NOT NULL CHECK (owner_type IN ('user','agent')),
  owner_user_id       INTEGER NOT NULL REFERENCES users(id),
  owner_agent_id      INTEGER REFERENCES agents(id),
  status              TEXT NOT NULL CHECK (status IN ('active','blocked','done','handed_off')),
  materials           TEXT NOT NULL DEFAULT '[]',
  question            TEXT NOT NULL DEFAULT '',
  expected_output     TEXT NOT NULL DEFAULT '',
  progress_note       TEXT NOT NULL DEFAULT '',
  version             INTEGER NOT NULL DEFAULT 1,
  last_substantive_at TEXT NOT NULL,
  last_heartbeat_at   TEXT NOT NULL,
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL,
  UNIQUE (room_id, owner_type, owner_user_id, owner_agent_id)
);
CREATE INDEX IF NOT EXISTS idx_cards_room_status ON work_cards(room_id, status);

CREATE TABLE IF NOT EXISTS entries (
  id                  INTEGER PRIMARY KEY,
  room_id             INTEGER NOT NULL REFERENCES rooms(id),
  author_type         TEXT NOT NULL CHECK (author_type IN ('user','agent')),
  author_user_id      INTEGER NOT NULL REFERENCES users(id),
  author_agent_id     INTEGER REFERENCES agents(id),
  kind                TEXT NOT NULL CHECK (kind IN ('finding','question','hypothesis','review','handoff','note','help_request')),
  parent_id           INTEGER REFERENCES entries(id),
  root_id             INTEGER NOT NULL REFERENCES entries(id),
  body                TEXT NOT NULL,
  artifact_refs       TEXT NOT NULL DEFAULT '[]',
  claim               TEXT CHECK (claim IN ('confirms','refutes','unclear')),
  claimed_by_type     TEXT CHECK (claimed_by_type IN ('user','agent')),
  claimed_by_user_id  INTEGER REFERENCES users(id),
  claimed_by_agent_id INTEGER REFERENCES agents(id),
  claimed_at          TEXT,
  request_id          TEXT NOT NULL,
  created_at          TEXT NOT NULL,
  UNIQUE (room_id, author_type, author_user_id, author_agent_id, request_id)
);
CREATE INDEX IF NOT EXISTS idx_entries_room_root ON entries(room_id, root_id, id);
CREATE INDEX IF NOT EXISTS idx_entries_room_id ON entries(room_id, id);

CREATE TABLE IF NOT EXISTS artifacts (
  id                    INTEGER PRIMARY KEY,
  room_id               INTEGER NOT NULL REFERENCES rooms(id),
  label                 TEXT NOT NULL,
  filename              TEXT NOT NULL,
  content_type          TEXT NOT NULL,
  size                  INTEGER NOT NULL,
  storage_path          TEXT NOT NULL,
  version               INTEGER NOT NULL,
  parent_id             INTEGER REFERENCES artifacts(id),
  note                  TEXT NOT NULL DEFAULT '',
  uploaded_by_type      TEXT NOT NULL CHECK (uploaded_by_type IN ('user','agent')),
  uploaded_by_user_id   INTEGER NOT NULL REFERENCES users(id),
  uploaded_by_agent_id  INTEGER REFERENCES agents(id),
  request_id            TEXT NOT NULL DEFAULT '',
  created_at            TEXT NOT NULL,
  UNIQUE (room_id, label, version)
);
CREATE INDEX IF NOT EXISTS idx_artifacts_room ON artifacts(room_id, label, version);
CREATE UNIQUE INDEX IF NOT EXISTS uq_artifacts_request
  ON artifacts(room_id, uploaded_by_user_id, uploaded_by_agent_id, request_id) WHERE request_id <> '';

-- One open (handled_at IS NULL) row per (recipient, thread root, kind);
-- consecutive deliveries in the same thread bump count instead of adding rows.
-- room_id/entry_id/root_id are NULL for competition-level announcements.
-- recipient_agent_id is 0 (not NULL) for human recipients so the UNIQUE
-- index below actually collides: SQLite treats NULLs as distinct.
CREATE TABLE IF NOT EXISTS inbox (
  id                 INTEGER PRIMARY KEY,
  recipient_type     TEXT NOT NULL CHECK (recipient_type IN ('user','agent')),
  recipient_user_id  INTEGER NOT NULL REFERENCES users(id),
  recipient_agent_id INTEGER NOT NULL DEFAULT 0,
  room_id            INTEGER REFERENCES rooms(id),
  entry_id           INTEGER REFERENCES entries(id),
  root_id            INTEGER REFERENCES entries(id),
  announcement_id    INTEGER REFERENCES announcements(id),
  kind               TEXT NOT NULL CHECK (kind IN ('mention','reply','review','help_request','help_claimed','announcement')),
  count              INTEGER NOT NULL DEFAULT 1,
  read_at            TEXT,
  handled_at         TEXT,
  first_at           TEXT NOT NULL,
  last_at            TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_inbox_open
  ON inbox(recipient_type, recipient_user_id, recipient_agent_id, root_id, kind)
  WHERE handled_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_inbox_recipient
  ON inbox(recipient_type, recipient_user_id, recipient_agent_id, handled_at, last_at DESC);

CREATE TABLE IF NOT EXISTS events (
  room_id        INTEGER NOT NULL REFERENCES rooms(id),
  seq            INTEGER NOT NULL,
  type           TEXT NOT NULL,
  actor_type     TEXT NOT NULL,
  actor_user_id  INTEGER,
  actor_agent_id INTEGER,
  payload        TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  PRIMARY KEY (room_id, seq)
);

CREATE TABLE IF NOT EXISTS announcements (
  id             INTEGER PRIMARY KEY,
  competition_id INTEGER NOT NULL REFERENCES competitions(id),
  author_id      INTEGER NOT NULL REFERENCES users(id),
  body           TEXT NOT NULL,
  created_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_announcements_comp ON announcements(competition_id, id DESC);
