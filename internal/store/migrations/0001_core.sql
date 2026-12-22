-- Times are Unix milliseconds, UTC.
CREATE TABLE devices (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('glasses', 'phone', 'console')),
  token_hash TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  seen_at INTEGER,
  revoked_at INTEGER
);

CREATE TABLE pair_codes (
  code_hash TEXT PRIMARY KEY,
  expires_at INTEGER NOT NULL,
  used_at INTEGER
);

-- The answer to every operation that changed something, kept for seven days.
CREATE TABLE receipts (
  device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  request_id TEXT NOT NULL,
  digest TEXT NOT NULL,
  answer TEXT,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (device_id, request_id)
) WITHOUT ROWID;
CREATE INDEX receipts_age ON receipts(created_at);

-- Plans that were started. Plans live in memory: after a restart only this tells
-- one that may have been carried out from one that nobody confirmed.
CREATE TABLE started_plans (
  id TEXT PRIMARY KEY,
  started_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE kv (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE projects (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  dir TEXT NOT NULL UNIQUE,
  aliases TEXT NOT NULL DEFAULT '[]',
  used_at INTEGER,
  created_at INTEGER NOT NULL,
  removed_at INTEGER
);

CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  -- What asked for the task: a request or plan id. It makes a repeat harmless.
  origin TEXT NOT NULL UNIQUE,
  agent TEXT NOT NULL,
  project_id TEXT NOT NULL REFERENCES projects(id),
  title TEXT NOT NULL,
  state TEXT NOT NULL,
  activity TEXT NOT NULL DEFAULT '',
  thread TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  ended_at INTEGER,
  dismissed_at INTEGER
);
CREATE INDEX tasks_recent ON tasks(updated_at DESC);

-- Text for the agent: the task itself and every follow-up.
CREATE TABLE task_inbox (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  origin TEXT NOT NULL UNIQUE,
  text TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  sent_at INTEGER
);

CREATE TABLE task_log (
  task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,
  text TEXT NOT NULL,
  PRIMARY KEY (task_id, seq)
) WITHOUT ROWID;

CREATE TABLE task_requests (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  body TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  closed_at INTEGER,
  choice TEXT
);
CREATE INDEX task_requests_open ON task_requests(task_id) WHERE closed_at IS NULL;

CREATE TABLE chats (
  id TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  closed_at INTEGER
);

CREATE TABLE chat_messages (
  id TEXT PRIMARY KEY,
  chat_id TEXT NOT NULL REFERENCES chats(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  origin TEXT UNIQUE,
  role TEXT NOT NULL,
  text TEXT NOT NULL,
  state TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  at INTEGER NOT NULL,
  UNIQUE (chat_id, seq)
);

CREATE TABLE conversations (
  id TEXT PRIMARY KEY,
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  translate INTEGER NOT NULL DEFAULT 0,
  captions TEXT NOT NULL DEFAULT '[]',
  summary TEXT
);

CREATE TABLE notes (
  n INTEGER PRIMARY KEY,
  id TEXT NOT NULL UNIQUE,
  text TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE VIRTUAL TABLE notes_text USING fts5(text, content='notes', content_rowid='n', tokenize='unicode61 remove_diacritics 2');
CREATE TRIGGER notes_added AFTER INSERT ON notes BEGIN
  INSERT INTO notes_text(rowid, text) VALUES (new.n, new.text);
END;
CREATE TRIGGER notes_removed AFTER DELETE ON notes BEGIN
  INSERT INTO notes_text(notes_text, rowid, text) VALUES ('delete', old.n, old.text);
END;
CREATE TRIGGER notes_changed AFTER UPDATE OF text ON notes BEGIN
  INSERT INTO notes_text(notes_text, rowid, text) VALUES ('delete', old.n, old.text);
  INSERT INTO notes_text(rowid, text) VALUES (new.n, new.text);
END;

CREATE TABLE reminders (
  id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  due_at INTEGER,
  done_at INTEGER,
  alerted_at INTEGER,
  created_at INTEGER NOT NULL
);
CREATE INDEX reminders_open ON reminders(due_at) WHERE done_at IS NULL;

CREATE TABLE calendar_events (
  source TEXT NOT NULL,
  id TEXT NOT NULL,
  body TEXT NOT NULL,
  start_at INTEGER NOT NULL,
  end_at INTEGER NOT NULL,
  PRIMARY KEY (source, id)
) WITHOUT ROWID;
CREATE INDEX calendar_window ON calendar_events(source, start_at);

-- Pop-ups waiting for the Even App to fetch them.
CREATE TABLE alerts (
  id TEXT PRIMARY KEY,
  topic TEXT NOT NULL,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  received_at INTEGER
);
CREATE INDEX alerts_waiting ON alerts(expires_at) WHERE received_at IS NULL;
