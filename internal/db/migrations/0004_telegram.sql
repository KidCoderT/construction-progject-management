-- A user's Telegram chat for notifications. One chat per account and one
-- account per chat; linking again replaces the old row.
CREATE TABLE telegram_links (
  user_id   TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  chat_id   INTEGER NOT NULL UNIQUE,
  linked_at TEXT NOT NULL
);

-- One-time "Connect Telegram" codes. Only the code's SHA-256 is stored.
CREATE TABLE telegram_link_codes (
  code_hash  TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL
);
CREATE INDEX telegram_link_codes_user_idx ON telegram_link_codes(user_id);

-- Small server-wide values, e.g. the chat that receives developer alerts.
CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
