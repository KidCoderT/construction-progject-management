package api_test

import (
	"context"
	"strings"
	"testing"

	"fieldline/internal/store"
)

func TestAdmin(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "root@example.test", Username: "root", Name: "Root", Password: password, Role: store.Superadmin},
		{Email: "boss@example.test", Username: "boss", Name: "Boss", Password: password, Role: store.Admin},
		{Email: "crew@example.test", Username: "crew", Name: "Crew", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	root, boss, crew := h.signIn("root"), h.signIn("boss"), h.signIn("crew")
	users := h.expect(200, "GET", "/admin/users", nil, root).body
	idOf := func(username string) string { return str(find(users, "users", "username", username), "id") }
	rootID, bossID, crewID := idOf("root"), idOf("boss"), idOf("crew")

	t.Run("last active survives sign-out", func(t *testing.T) {
		h.expect(204, "POST", "/auth/sign-out", nil, h.signIn("crew"))
		r := h.expect(200, "GET", "/admin/users", nil, root).body
		check(t, str(find(r, "users", "username", "crew"), "lastSeenAt") != "", "lastSeenAt is empty after sign-out")
	})

	t.Run("members can't see the panel", func(t *testing.T) {
		h.expect(404, "GET", "/admin/users", nil, crew)
		h.expect(404, "GET", "/admin/audit", nil, crew)
		h.expect(404, "PATCH", "/admin/users/"+bossID, J{"disabled": true}, crew)
		h.expect(401, "GET", "/admin/users", nil, "")
	})

	t.Run("admins manage only members", func(t *testing.T) {
		r := h.expect(200, "GET", "/admin/users", nil, boss).body
		check(t, find(r, "users", "username", "crew").(J)["canManage"] == true, "admin should manage a member")
		check(t, find(r, "users", "username", "root").(J)["canManage"] == false, "admin must not manage a superadmin")
		h.expect(403, "PATCH", "/admin/users/"+rootID, J{"disabled": true}, boss)
		h.expect(403, "PATCH", "/admin/users/"+crewID, J{"platformRole": "admin"}, boss)
		h.expect(403, "POST", "/admin/users", J{"email": "a2@example.test", "username": "admin2", "name": "A2", "password": password, "platformRole": "admin"}, boss)
		h.expect(201, "POST", "/admin/users", J{"email": "new@example.test", "username": "newbie", "name": "New", "password": password, "platformRole": "member"}, boss)
		h.signIn("newbie")
	})

	t.Run("nobody changes their own account", func(t *testing.T) {
		h.expect(409, "PATCH", "/admin/users/"+rootID, J{"platformRole": "member"}, root)
		h.expect(409, "POST", "/admin/users/"+bossID+"/password", J{"password": password}, boss)
	})

	t.Run("superadmin promotes, disables and resets", func(t *testing.T) {
		h.expect(204, "PATCH", "/admin/users/"+crewID, J{"platformRole": "admin"}, root)
		h.expect(201, "POST", "/projects", J{"name": "Promoted", "start": "2026-01-01", "end": "2026-02-01"}, crew)

		h.expect(204, "PATCH", "/admin/users/"+crewID, J{"disabled": true}, root)
		h.expect(401, "GET", "/workspace", nil, crew) // signed out at once
		h.expect(401, "POST", "/auth/sign-in", J{"identifier": "crew", "password": password}, "")
		h.expect(204, "PATCH", "/admin/users/"+crewID, J{"disabled": false}, root)

		h.expect(204, "POST", "/admin/users/"+crewID+"/password", J{"password": "AnotherLongPassword9"}, root)
		h.expect(401, "POST", "/auth/sign-in", J{"identifier": "crew", "password": password}, "")
		h.expect(200, "POST", "/auth/sign-in", J{"identifier": "crew", "password": "AnotherLongPassword9"}, "")
		h.expect(400, "POST", "/admin/users/"+crewID+"/password", J{"password": "short"}, root)
	})

	t.Run("audit log records it, newest first", func(t *testing.T) {
		entries := list(h.expect(200, "GET", "/admin/audit", nil, boss).body, "entries")
		var actions []string
		for _, e := range entries {
			actions = append(actions, str(e, "action"))
		}
		got := strings.Join(actions, " ")
		want := "user.password user.enable user.disable project.create user.role user.create user.create user.create user.create"
		check(t, got == want, "audit actions: got %q, want %q", got, want)
		check(t, str(entries[0], "actor") == "Root", "actor name: %v", entries[0])
		check(t, entries[len(entries)-1].(J)["actor"] == nil, "CLI entries have no actor: %v", entries[len(entries)-1])
		check(t, strings.Contains(str(entries[4], "summary"), "Crew <crew@example.test> from member to admin"), "summary: %v", entries[4])
		check(t, str(entries[3], "projectId") != "", "project actions record the project: %v", entries[3])
		check(t, entries[4].(J)["projectId"] == nil, "account actions have no project: %v", entries[4])
	})
}
