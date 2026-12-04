-- Who did what, for the admin panel. `summary` is written at the time of the
-- action so it still reads correctly after a project is deleted.
-- actor_user_id is NULL for the command line. The integer id gives a total
-- order, which timestamps can't (Postgres: BIGINT GENERATED ALWAYS AS IDENTITY).
CREATE TABLE audit_log (
  id            INTEGER PRIMARY KEY,
  at            TEXT NOT NULL,
  actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
  action        TEXT NOT NULL,
  summary       TEXT NOT NULL
);

-- Sessions are deleted on sign-out, so "last active" lives on the account.
ALTER TABLE users ADD COLUMN last_seen_at TEXT;
