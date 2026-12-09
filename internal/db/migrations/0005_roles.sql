-- Project roles gain "manager", and each project gets one primary owner.
-- SQLite can't alter a CHECK constraint, so project_memberships and
-- invitations are rebuilt. Nothing references either table.

CREATE TABLE project_memberships_new (
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role       TEXT NOT NULL CHECK (role IN ('owner', 'manager', 'editor', 'viewer')),
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, user_id)
);
INSERT INTO project_memberships_new (project_id, user_id, role, created_at)
  SELECT project_id, user_id, role, created_at FROM project_memberships;
DROP TABLE project_memberships;
ALTER TABLE project_memberships_new RENAME TO project_memberships;
CREATE INDEX project_memberships_user_idx ON project_memberships (user_id);

-- 'owner' is only for a project lead who hasn't signed up yet.
CREATE TABLE invitations_new (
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
INSERT INTO invitations_new (id, project_id, email, name, role, token_hash, invited_by_user_id, expires_at, accepted_at, accepted_by_user_id, revoked_at, created_at)
  SELECT id, project_id, email, name, role, token_hash, invited_by_user_id, expires_at, accepted_at, accepted_by_user_id, revoked_at, created_at FROM invitations;
DROP TABLE invitations;
ALTER TABLE invitations_new RENAME TO invitations;
CREATE INDEX invitations_project_idx ON invitations (project_id);
CREATE INDEX invitations_email_idx ON invitations (email);
CREATE UNIQUE INDEX invitations_open_project_email_uq ON invitations (project_id, email)
  WHERE accepted_at IS NULL AND revoked_at IS NULL;

-- The primary owner is always one of the project's owners. It is NULL only
-- when a project has no owner left; `fieldline project set-owner` fixes that.
ALTER TABLE projects ADD COLUMN primary_owner_id TEXT REFERENCES users(id) ON DELETE SET NULL;
UPDATE projects SET primary_owner_id = coalesce(
  (SELECT m.user_id FROM project_memberships m WHERE m.project_id = projects.id AND m.user_id = projects.created_by_user_id AND m.role = 'owner'),
  (SELECT m.user_id FROM project_memberships m WHERE m.project_id = projects.id AND m.role = 'owner' ORDER BY m.created_at, m.user_id LIMIT 1));

-- The project lead as a person. The free-text lead stays as the label for
-- older projects, and holds the email while the lead's invitation is open.
ALTER TABLE projects ADD COLUMN lead_user_id TEXT REFERENCES users(id) ON DELETE SET NULL;
