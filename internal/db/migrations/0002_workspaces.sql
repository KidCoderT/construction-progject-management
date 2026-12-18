-- Workspaces, payments, project slots and storage (step 3 of docs/build-plan.md).
--
-- Every project now belongs to a workspace. The data before this migration is
-- test data, so existing projects are deleted rather than assigned: the
-- delete cascades to everything in them. Their files stay on disk as orphans;
-- recreate the database and FILES_DIR to start clean. Audit entries are kept.

DELETE FROM projects;

-- A client's workspace. Its owner is the primary owner of every project in
-- it. slots_used only goes up: archiving or deleting a project keeps its slot.
CREATE TABLE workspaces (
  id            TEXT PRIMARY KEY,
  name          TEXT NOT NULL,
  owner_user_id TEXT NOT NULL REFERENCES users(id),
  slots_used    INTEGER NOT NULL DEFAULT 0 CHECK (slots_used >= 0),
  created_at    TEXT NOT NULL
);
CREATE INDEX workspaces_owner_idx ON workspaces (owner_user_id);

-- Append-only. A mistake is fixed with a correcting row, which may carry
-- negative slots or storage_bytes. A workspace's slots and storage allowance
-- are the sums of its rows. provider and provider_ref are for a payment
-- gateway later and stay empty until then. received_on is YYYY-MM-DD.
CREATE TABLE payments (
  id                  TEXT PRIMARY KEY,
  workspace_id        TEXT NOT NULL REFERENCES workspaces(id),
  amount_minor        BIGINT NOT NULL DEFAULT 0,
  currency            CHAR(3) NOT NULL,
  method              TEXT NOT NULL CHECK (method IN ('bank', 'upi', 'cheque', 'cash', 'comp', 'gateway')),
  reference           TEXT NOT NULL DEFAULT '',
  note                TEXT NOT NULL DEFAULT '',
  slots               INTEGER NOT NULL DEFAULT 0,
  storage_bytes       BIGINT NOT NULL DEFAULT 0,
  received_on         TEXT NOT NULL,
  recorded_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  provider            TEXT NOT NULL DEFAULT '',
  provider_ref        TEXT NOT NULL DEFAULT '',
  created_at          TEXT NOT NULL
);
CREATE INDEX payments_workspace_idx ON payments (workspace_id);

ALTER TABLE projects ADD COLUMN workspace_id TEXT NOT NULL REFERENCES workspaces(id);
CREATE INDEX projects_workspace_idx ON projects (workspace_id);

-- The workspace an entry is about, kept after deletes like project_id.
ALTER TABLE audit_log ADD COLUMN workspace_id TEXT;
CREATE INDEX audit_log_workspace_idx ON audit_log (workspace_id);

-- The platform admin role is gone: owning a workspace is what lets a client
-- create projects.
UPDATE users SET platform_role = 'member' WHERE platform_role = 'admin';
ALTER TABLE users DROP CONSTRAINT users_platform_role_check;
ALTER TABLE users ADD CONSTRAINT users_platform_role_check CHECK (platform_role IN ('superadmin', 'member'));
