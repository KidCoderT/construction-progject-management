package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestRolesMigration upgrades a database that was migrated to 0004 and already holds data.
func TestRolesMigration(t *testing.T) {
	ctx := context.Background()
	d, err := Open(filepath.Join(t.TempDir(), "old.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := d.W.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`)
	for i, name := range []string{"0001_init.sql", "0002_audit_log.sql", "0003_password_resets.sql", "0004_telegram.sql"} {
		body, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
		exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, i+1, Now())
	}

	now := Now()
	for _, u := range []string{"ann", "bob", "cat"} {
		exec(`INSERT INTO users (id, email, username, name, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?, '', ?, ?)`, u, u+"@example.test", u, u, now, now)
	}
	project := func(id, creator string, members ...[2]string) {
		exec(`INSERT INTO projects (id, name, start_date, end_date, created_by_user_id, created_at, updated_at) VALUES (?, ?, '2026-01-01', '2026-12-31', ?, ?, ?)`, id, id, creator, now, now)
		for i, m := range members {
			exec(`INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`, id, m[0], m[1], Time(time.Unix(int64(i), 0)))
		}
	}
	project("kept", "ann", [2]string{"bob", "owner"}, [2]string{"ann", "owner"}) // creator still an owner
	project("demoted", "ann", [2]string{"ann", "editor"}, [2]string{"cat", "owner"}, [2]string{"bob", "owner"})
	project("ownerless", "ann", [2]string{"bob", "viewer"})
	exec(`INSERT INTO invitations (id, project_id, email, role, token_hash, expires_at, created_at) VALUES ('i1', 'kept', 'new@example.test', 'viewer', 'h1', ?, ?)`, now, now)

	applied, err := d.Migrate(ctx)
	if err != nil || len(applied) == 0 || applied[0] != "0005_roles.sql" {
		t.Fatalf("migrate: %v %v", applied, err)
	}
	for project, want := range map[string]string{"kept": "ann", "demoted": "cat", "ownerless": ""} {
		var got *string
		d.R.QueryRow(`SELECT primary_owner_id FROM projects WHERE id = ?`, project).Scan(&got)
		if (got == nil) != (want == "") || (got != nil && *got != want) {
			t.Errorf("%s: primary owner %v, want %q", project, got, want)
		}
	}
	var members, invites int
	d.R.QueryRow(`SELECT count(*) FROM project_memberships`).Scan(&members)
	d.R.QueryRow(`SELECT count(*) FROM invitations`).Scan(&invites)
	if members != 6 || invites != 1 {
		t.Errorf("rows kept: %d memberships, %d invitations", members, invites)
	}
	exec(`UPDATE project_memberships SET role = 'manager' WHERE project_id = 'kept' AND user_id = 'bob'`)
	exec(`INSERT INTO invitations (id, project_id, email, role, token_hash, expires_at, created_at) VALUES ('i2', 'demoted', 'lead@example.test', 'owner', 'h2', ?, ?)`, now, now)
	if _, err := d.W.Exec(`INSERT INTO invitations (id, project_id, email, role, token_hash, expires_at, created_at) VALUES ('i3', 'kept', 'new@example.test', 'editor', 'h3', ?, ?)`, now, now); err == nil {
		t.Error("a second open invitation for the same email was accepted")
	}
	if _, err := d.W.Exec(`UPDATE project_memberships SET role = 'boss'`); err == nil {
		t.Error("an unknown role was accepted")
	}
	exec(`UPDATE projects SET lead_user_id = 'cat' WHERE id = 'demoted'`)
	exec(`DELETE FROM users WHERE id = 'ann'`)
	var dangling int
	d.R.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&dangling)
	if dangling != 0 {
		t.Errorf("%d foreign key violations", dangling)
	}
	var indexes int
	d.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN ('project_memberships_user_idx',
		'invitations_project_idx', 'invitations_email_idx', 'invitations_open_project_email_uq')`).Scan(&indexes)
	if indexes != 4 {
		t.Errorf("%d of 4 indexes recreated", indexes)
	}
}
