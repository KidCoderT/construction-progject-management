-- The project an audit entry is about, so an admin sees only their own
-- projects' entries. NULL for account-level actions and for entries written
-- before this migration, which only superadmins see. No foreign key: the id
-- stays after the project is deleted, and so does the entry.
ALTER TABLE audit_log ADD COLUMN project_id TEXT;
CREATE INDEX audit_log_project_idx ON audit_log (project_id);
