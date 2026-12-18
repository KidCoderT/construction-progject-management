-- Fieldline schema for PostgreSQL. The app writes every timestamp as RFC 3339
-- UTC text (fixed width, so text order is time order) and dates as YYYY-MM-DD.

CREATE TABLE users (
  id            TEXT PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE CHECK (email = lower(trim(email))),
  username      TEXT NOT NULL UNIQUE CHECK (username = lower(trim(username))),
  name          TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  platform_role TEXT NOT NULL DEFAULT 'member' CHECK (platform_role IN ('superadmin', 'admin', 'member')),
  disabled_at   TEXT,
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL,
  -- Sessions are deleted on sign-out, so "last active" lives on the account.
  last_seen_at  TEXT
);

-- Only the SHA-256 of the session token is stored.
CREATE TABLE sessions (
  token_hash   TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  ip           TEXT NOT NULL DEFAULT '',
  user_agent   TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  expires_at   TEXT NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

-- primary_owner_id is always one of the project's owners. It is NULL only
-- when a project has no owner left; `fieldline project set-owner` fixes that.
-- lead is the free-text label for older projects, and holds the email while
-- the lead's invitation is open; lead_user_id is the lead as a person.
-- An archived project (archived_at) is read-only.
CREATE TABLE projects (
  id                 TEXT PRIMARY KEY,
  name               TEXT NOT NULL,
  location           TEXT NOT NULL DEFAULT '',
  lead               TEXT NOT NULL DEFAULT '',
  start_date         TEXT NOT NULL,
  end_date           TEXT NOT NULL,
  stage              TEXT NOT NULL DEFAULT 'Planning' CHECK (stage IN ('Planning', 'In progress', 'On hold', 'Completed')),
  created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  version            INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL,
  primary_owner_id   TEXT REFERENCES users(id) ON DELETE SET NULL,
  lead_user_id       TEXT REFERENCES users(id) ON DELETE SET NULL,
  archived_at        TEXT
);

-- Every grant, including ownership, is a membership row. A project may have several owners.
CREATE TABLE project_memberships (
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role       TEXT NOT NULL CHECK (role IN ('owner', 'manager', 'editor', 'viewer')),
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, user_id)
);
CREATE INDEX project_memberships_user_idx ON project_memberships (user_id);

CREATE TABLE milestones (
  id          TEXT PRIMARY KEY,
  project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name        TEXT NOT NULL,
  due         TEXT NOT NULL,
  planned_due TEXT,
  status      TEXT NOT NULL DEFAULT 'Upcoming' CHECK (status IN ('Upcoming', 'At risk', 'Complete')),
  version     INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  UNIQUE (project_id, id)
);
CREATE INDEX milestones_project_due_idx ON milestones (project_id, due);

CREATE TABLE tasks (
  id           TEXT PRIMARY KEY,
  project_id   TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  milestone_id TEXT NOT NULL,
  name         TEXT NOT NULL,
  owner_label  TEXT NOT NULL DEFAULT '', -- free-text crew label, never an access grant
  due          TEXT NOT NULL,
  planned_due  TEXT,
  status       TEXT NOT NULL DEFAULT 'Not started' CHECK (status IN ('Not started', 'In progress', 'Blocked', 'Done')),
  completed_at TEXT,
  priority     TEXT NOT NULL DEFAULT 'Normal' CHECK (priority IN ('Normal', 'High', 'Critical')),
  version      INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  UNIQUE (project_id, id),
  FOREIGN KEY (project_id, milestone_id) REFERENCES milestones (project_id, id) ON DELETE CASCADE
);
CREATE INDEX tasks_project_milestone_idx ON tasks (project_id, milestone_id);

-- owner_assignee_id is a user id or a pending-invitation id ("pending:<hash>").
CREATE TABLE subtasks (
  id                TEXT PRIMARY KEY,
  project_id        TEXT NOT NULL,
  task_id           TEXT NOT NULL,
  name              TEXT NOT NULL CHECK (length(trim(name)) > 0),
  due               TEXT,
  owner_assignee_id TEXT,
  crew_label        TEXT NOT NULL DEFAULT '',
  status            TEXT NOT NULL DEFAULT 'Not started' CHECK (status IN ('Not started', 'In progress', 'Blocked', 'Done')),
  version           INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL,
  FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX subtasks_task_idx ON subtasks (project_id, task_id, created_at);
CREATE INDEX subtasks_owner_idx ON subtasks (owner_assignee_id);

CREATE TABLE task_assignments (
  project_id TEXT NOT NULL,
  task_id    TEXT NOT NULL,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  PRIMARY KEY (task_id, user_id),
  FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX task_assignments_user_idx ON task_assignments (user_id, project_id);

-- Tokens are stored only as SHA-256 hashes. 'owner' is only for a project
-- lead who has not signed up yet.
CREATE TABLE invitations (
  id                  TEXT PRIMARY KEY,
  project_id          TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  email               TEXT NOT NULL CHECK (email = lower(trim(email))),
  name                TEXT NOT NULL DEFAULT '',
  role                TEXT NOT NULL CHECK (role IN ('owner', 'manager', 'editor', 'viewer')),
  token_hash          TEXT NOT NULL UNIQUE,
  invited_by_user_id  TEXT REFERENCES users(id) ON DELETE SET NULL,
  expires_at          TEXT NOT NULL,
  accepted_at         TEXT,
  accepted_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  revoked_at          TEXT,
  created_at          TEXT NOT NULL
);
CREATE INDEX invitations_project_idx ON invitations (project_id);
CREATE INDEX invitations_email_idx ON invitations (email);
CREATE UNIQUE INDEX invitations_open_project_email_uq ON invitations (project_id, email)
  WHERE accepted_at IS NULL AND revoked_at IS NULL;

-- Work assigned to an invited email before the account exists. Acceptance
-- moves these rows into task_assignments in the same transaction.
CREATE TABLE pending_task_assignments (
  project_id TEXT NOT NULL,
  task_id    TEXT NOT NULL,
  email      TEXT NOT NULL CHECK (email = lower(trim(email))),
  created_at TEXT NOT NULL,
  PRIMARY KEY (task_id, email),
  FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX pending_task_assignments_email_idx ON pending_task_assignments (project_id, email);

-- Deleted notes and files stay restorable for 3 days before a purge removes them.
CREATE TABLE notes (
  id                 TEXT PRIMARY KEY,
  project_id         TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  parent_type        TEXT NOT NULL CHECK (parent_type IN ('task', 'subtask')),
  parent_id          TEXT NOT NULL,
  body               TEXT NOT NULL CHECK (length(trim(body)) > 0),
  author_user_id     TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_at         TEXT NOT NULL,
  deleted_at         TEXT,
  deleted_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL
);
CREATE INDEX notes_parent_idx ON notes (parent_type, parent_id);
CREATE INDEX notes_project_idx ON notes (project_id);

-- The row id is also the on-disk file name; original_name is display-only.
CREATE TABLE attachments (
  id                 TEXT PRIMARY KEY,
  project_id         TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  parent_type        TEXT NOT NULL CHECK (parent_type IN ('task', 'milestone')),
  parent_id          TEXT NOT NULL,
  original_name      TEXT NOT NULL,
  mime_type          TEXT NOT NULL,
  size_bytes         BIGINT NOT NULL CHECK (size_bytes >= 0),
  uploaded_user_id   TEXT REFERENCES users(id) ON DELETE SET NULL,
  created_at         TEXT NOT NULL,
  deleted_at         TEXT,
  deleted_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL
);
CREATE INDEX attachments_parent_idx ON attachments (parent_type, parent_id);
CREATE INDEX attachments_project_idx ON attachments (project_id);

-- task_id depends on predecessor_task_id. Both are forced into one project.
CREATE TABLE task_dependencies (
  project_id          TEXT NOT NULL,
  task_id             TEXT NOT NULL,
  predecessor_task_id TEXT NOT NULL,
  created_at          TEXT NOT NULL,
  PRIMARY KEY (task_id, predecessor_task_id),
  FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE,
  FOREIGN KEY (project_id, predecessor_task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX task_dependencies_predecessor_idx ON task_dependencies (project_id, predecessor_task_id);

-- Who did what, for the admin panel. `summary` is written at the time of the
-- action so it still reads correctly after a project is deleted.
-- actor_user_id is NULL for the command line. The id gives a total order,
-- which timestamps can't. project_id is the project the entry is about, NULL
-- for account-level actions; no foreign key, so it outlives the project.
CREATE TABLE audit_log (
  id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at            TEXT NOT NULL,
  actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  action        TEXT NOT NULL,
  summary       TEXT NOT NULL,
  project_id    TEXT
);
CREATE INDEX audit_log_project_idx ON audit_log (project_id);

-- One-time "forgot password" links. Only the token's SHA-256 is stored. A
-- password change from any path deletes the account's rows, so a link works
-- once and dies when the password changes some other way.
CREATE TABLE password_resets (
  token_hash TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX password_resets_user_idx ON password_resets (user_id);

-- A user's Telegram chat for notifications. One chat per account and one
-- account per chat; linking again replaces the old row.
CREATE TABLE telegram_links (
  user_id   TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  chat_id   BIGINT NOT NULL UNIQUE,
  linked_at TEXT NOT NULL
);

-- One-time "Connect Telegram" codes. Only the code's SHA-256 is stored.
CREATE TABLE telegram_link_codes (
  code_hash  TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL
);
CREATE INDEX telegram_link_codes_user_idx ON telegram_link_codes (user_id);

-- Small server-wide values, e.g. the chat that receives developer alerts.
CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
