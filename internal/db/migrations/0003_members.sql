-- Members, switches, milestone assignment and task history (step 4 of
-- docs/build-plan.md).
--
-- Project roles become owner, manager and member. A member has two switches:
-- sees_all (reads the whole project, not only their part) and plans (plans
-- their own part, not only updates it). The switches matter only for members.
-- Editors become members with both on, viewers members with both off.

ALTER TABLE project_memberships DROP CONSTRAINT project_memberships_role_check;
ALTER TABLE project_memberships ADD COLUMN sees_all BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE project_memberships ADD COLUMN plans BOOLEAN NOT NULL DEFAULT false;
UPDATE project_memberships SET sees_all = true, plans = true WHERE role = 'editor';
UPDATE project_memberships SET role = 'member' WHERE role IN ('editor', 'viewer');
ALTER TABLE project_memberships ADD CONSTRAINT project_memberships_role_check CHECK (role IN ('owner', 'manager', 'member'));

-- An invitation carries the role and switches the person gets on accepting.
-- assignee_id is the id work is assigned to before the account exists. It is
-- random, not derived from the email, so it reveals nothing and differs
-- between projects. A reissued invitation keeps the expired one's id.
ALTER TABLE invitations DROP CONSTRAINT invitations_role_check;
ALTER TABLE invitations ADD COLUMN sees_all BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE invitations ADD COLUMN plans BOOLEAN NOT NULL DEFAULT false;
UPDATE invitations SET sees_all = true, plans = true WHERE role = 'editor';
UPDATE invitations SET role = 'member' WHERE role IN ('editor', 'viewer');
ALTER TABLE invitations ADD CONSTRAINT invitations_role_check CHECK (role IN ('owner', 'manager', 'member'));
ALTER TABLE invitations ADD COLUMN assignee_id TEXT;
-- One id per project and email, as a reissue would have kept it.
UPDATE invitations i SET assignee_id = 'pending:' || (SELECT min(j.id) FROM invitations j WHERE j.project_id = i.project_id AND j.email = i.email);
-- Subtasks owned by an invited email held the old id, the unsalted SHA-256 of
-- the email in base64url.
UPDATE subtasks s SET owner_assignee_id = i.assignee_id FROM invitations i
WHERE i.project_id = s.project_id
  AND s.owner_assignee_id = 'pending:' || rtrim(translate(encode(sha256(convert_to(i.email, 'UTF8')), 'base64'), '+/', '-_'), '=');
ALTER TABLE invitations ALTER COLUMN assignee_id SET NOT NULL;
CREATE INDEX invitations_assignee_idx ON invitations (assignee_id);

-- A milestone's assignees work on every task under it. Pending rows hold an
-- invited email and move to milestone_assignments on accept, like tasks'.
CREATE TABLE milestone_assignments (
  project_id   TEXT NOT NULL,
  milestone_id TEXT NOT NULL,
  user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at   TEXT NOT NULL,
  PRIMARY KEY (milestone_id, user_id),
  FOREIGN KEY (project_id, milestone_id) REFERENCES milestones (project_id, id) ON DELETE CASCADE
);
CREATE INDEX milestone_assignments_user_idx ON milestone_assignments (user_id, project_id);

CREATE TABLE pending_milestone_assignments (
  project_id   TEXT NOT NULL,
  milestone_id TEXT NOT NULL,
  email        TEXT NOT NULL CHECK (email = lower(trim(email))),
  created_at   TEXT NOT NULL,
  PRIMARY KEY (milestone_id, email),
  FOREIGN KEY (project_id, milestone_id) REFERENCES milestones (project_id, id) ON DELETE CASCADE
);
CREATE INDEX pending_milestone_assignments_email_idx ON pending_milestone_assignments (project_id, email);

-- One row for each change of a task's status or due date, written in the
-- same transaction as the change. old and new are the status or the date
-- (YYYY-MM-DD). via is where the change came from. Rows go with their task.
CREATE TABLE task_events (
  id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  project_id TEXT NOT NULL,
  task_id    TEXT NOT NULL,
  user_id    TEXT REFERENCES users(id) ON DELETE SET NULL,
  kind       TEXT NOT NULL CHECK (kind IN ('status', 'due')),
  old        TEXT,
  new        TEXT,
  at         TEXT NOT NULL,
  via        TEXT NOT NULL CHECK (via IN ('app', 'telegram', 'assistant')),
  FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, id) ON DELETE CASCADE
);
CREATE INDEX task_events_task_idx ON task_events (task_id);
CREATE INDEX task_events_project_at_idx ON task_events (project_id, at);
