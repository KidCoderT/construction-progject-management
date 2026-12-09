package store

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// ImportLegacy copies a database written by the old Node/Better Auth server
// into this (empty, migrated) database. The source is only read.
//
// ponytail: SQLite-to-SQLite through ATTACH, so it uses strftime. It runs
// once per install; the Postgres move gets its own export path.
func (s *Store) ImportLegacy(ctx context.Context, from string) (string, error) {
	if _, err := os.Stat(from); err != nil {
		return "", err
	}
	if n, err := s.CountUsers(ctx); err != nil || n > 0 {
		return "", fmt.Errorf("the target database must be empty (it has %d accounts)", n)
	}
	conn, err := s.db.W.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS legacy`, from); err != nil {
		return "", err
	}
	defer conn.ExecContext(context.Background(), `DETACH DATABASE legacy`)

	// Timestamps: Better Auth wrote unix seconds, drizzle wrote "YYYY-MM-DD HH:MM:SS",
	// invitations wrote unix milliseconds. Everything becomes RFC 3339 UTC.
	text := func(col string) string { return `replace(` + col + `, ' ', 'T') || 'Z'` }
	secs := func(col string) string { return `strftime('%Y-%m-%dT%H:%M:%SZ', ` + col + `, 'unixepoch')` }
	millis := func(col string) string { return `strftime('%Y-%m-%dT%H:%M:%SZ', ` + col + ` / 1000, 'unixepoch')` }

	steps := []string{
		// The first project owner (or the first account) is the superadmin;
		// other project owners become admins; everyone else is a member.
		`INSERT INTO users (id, email, username, name, password_hash, platform_role, disabled_at, created_at, updated_at)
		 SELECT u.id, lower(trim(u.email)), lower(trim(u.username)), coalesce(nullif(trim(u.name), ''), u.username),
		        coalesce((SELECT a.password FROM legacy.account a WHERE a.user_id = u.id AND a.provider_id = 'credential'), ''),
		        CASE
		          WHEN u.id = coalesce((SELECT owner_user_id FROM legacy.projects ORDER BY created_at LIMIT 1),
		                               (SELECT id FROM legacy.user ORDER BY created_at LIMIT 1)) THEN 'superadmin'
		          WHEN EXISTS (SELECT 1 FROM legacy.projects p WHERE p.owner_user_id = u.id) THEN 'admin'
		          ELSE 'member' END,
		        CASE WHEN u.banned THEN ` + secs("u.updated_at") + ` END, ` + secs("u.created_at") + `, ` + secs("u.updated_at") + `
		 FROM legacy.user u`,
		`INSERT INTO projects (id, name, location, lead, start_date, end_date, stage, created_by_user_id, primary_owner_id, version, created_at, updated_at)
		 SELECT id, name, location, lead, start, "end", stage, owner_user_id, owner_user_id, version, ` + text("created_at") + `, ` + text("updated_at") + ` FROM legacy.projects`,
		`INSERT INTO project_memberships (project_id, user_id, role, created_at)
		 SELECT id, owner_user_id, 'owner', ` + text("created_at") + ` FROM legacy.projects`,
		`INSERT INTO project_memberships (project_id, user_id, role, created_at)
		 SELECT project_id, user_id, role, ` + text("created_at") + ` FROM legacy.project_memberships WHERE true ON CONFLICT DO NOTHING`,
		`INSERT INTO milestones (id, project_id, name, due, planned_due, status, version, created_at, updated_at)
		 SELECT id, project_id, name, due, planned_due, status, version, ` + text("created_at") + `, ` + text("updated_at") + ` FROM legacy.milestones`,
		`INSERT INTO tasks (id, project_id, milestone_id, name, owner_label, due, planned_due, status, completed_at, priority, version, created_at, updated_at)
		 SELECT id, project_id, milestone_id, name, owner_label, due, planned_due, status, ` + text("completed_at") + `, priority, version, ` + text("created_at") + `, ` + text("updated_at") + ` FROM legacy.tasks`,
		`INSERT INTO subtasks (id, project_id, task_id, name, due, owner_assignee_id, crew_label, status, version, created_at, updated_at)
		 SELECT id, project_id, task_id, name, due, owner_assignee_id, crew_label, status, version, ` + text("created_at") + `, ` + text("updated_at") + ` FROM legacy.subtasks`,
		`INSERT INTO task_assignments (project_id, task_id, user_id, created_at)
		 SELECT project_id, task_id, user_id, ` + text("created_at") + ` FROM legacy.task_assignments`,
		`INSERT INTO task_dependencies (project_id, task_id, predecessor_task_id, created_at)
		 SELECT project_id, task_id, predecessor_task_id, ` + text("created_at") + ` FROM legacy.task_dependencies`,
		// Token hashes use the same SHA-256 hex, so open invitation links keep working.
		`INSERT INTO invitations (id, project_id, email, name, role, token_hash, invited_by_user_id, expires_at, accepted_at, accepted_by_user_id, revoked_at, created_at)
		 SELECT id, project_id, email, username, role, token_hash, invited_by_user_id, ` + millis("expires_at") + `, ` + millis("accepted_at") + `,
		        accepted_by_user_id, ` + millis("revoked_at") + `, ` + text("created_at") + ` FROM legacy.invitations`,
		`INSERT INTO pending_task_assignments (project_id, task_id, email, created_at)
		 SELECT project_id, task_id, email, ` + text("created_at") + ` FROM legacy.pending_task_assignments`,
		`INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at)
		 SELECT id, project_id, parent_type, parent_id, body, author_user_id, ` + text("created_at") + ` FROM legacy.notes`,
		`INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
		 SELECT id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, ` + text("created_at") + ` FROM legacy.attachments`,
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	for _, q := range steps {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			table := strings.Fields(q)[2]
			return "", fmt.Errorf("import %s: %w (is the old database fully migrated?)", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("Imported:")
	for _, table := range []string{"users", "projects", "project_memberships", "milestones", "tasks", "subtasks", "task_assignments",
		"task_dependencies", "invitations", "pending_task_assignments", "notes", "attachments"} {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, " %s=%d", table, n)
	}
	b.WriteString("\nSessions were not copied: everyone signs in again once. Keep FILES_DIR pointing at the same folder.")
	return b.String(), nil
}
