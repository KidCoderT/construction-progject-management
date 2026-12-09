-- Deleted notes and files stay restorable for 3 days before a purge removes
-- them. An archived project is read-only.
ALTER TABLE notes ADD COLUMN deleted_at TEXT;
ALTER TABLE notes ADD COLUMN deleted_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE attachments ADD COLUMN deleted_at TEXT;
ALTER TABLE attachments ADD COLUMN deleted_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE projects ADD COLUMN archived_at TEXT;
