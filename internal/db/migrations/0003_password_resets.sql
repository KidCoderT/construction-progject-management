-- One-time "forgot password" links. Only the token's SHA-256 is stored. A
-- password change from any path deletes the account's rows, so a link works
-- once and dies when the password changes some other way.
CREATE TABLE password_resets (
  token_hash TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX password_resets_user_idx ON password_resets(user_id);
