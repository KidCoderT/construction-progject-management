package api_test

import (
	"context"
	"fmt"
	"os"
	"slices"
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
	users := h.expect(200, "GET", "/system/users", nil, root).body
	idOf := func(username string) string { return str(find(users, "users", "username", username), "id") }
	rootID, bossID, crewID := idOf("root"), idOf("boss"), idOf("crew")

	t.Run("last active survives sign-out", func(t *testing.T) {
		h.expect(204, "POST", "/auth/sign-out", nil, h.signIn("crew"))
		r := h.expect(200, "GET", "/system/users", nil, root).body
		check(t, str(find(r, "users", "username", "crew"), "lastSeenAt") != "", "lastSeenAt is empty after sign-out")
	})

	t.Run("members can't see the panel", func(t *testing.T) {
		h.expect(404, "GET", "/admin/users", nil, crew)
		h.expect(404, "GET", "/admin/audit", nil, crew)
		h.expect(404, "PATCH", "/system/users/"+bossID, J{"disabled": true}, crew)
		h.expect(401, "GET", "/admin/users", nil, "")
	})

	t.Run("account actions are for superadmins only", func(t *testing.T) {
		h.expect(404, "GET", "/system/users", nil, boss)
		h.expect(404, "POST", "/system/users", J{"email": "new@example.test", "username": "newbie", "name": "New", "password": password, "platformRole": "member"}, boss)
		h.expect(404, "PATCH", "/system/users/"+crewID, J{"disabled": true}, boss)
		h.expect(404, "POST", "/system/users/"+crewID+"/password", J{"password": password}, boss)
		// The old account routes are gone for everyone.
		h.expect(404, "POST", "/admin/users", J{"email": "new@example.test", "username": "newbie", "name": "New", "password": password, "platformRole": "member"}, root)
		h.expect(404, "PATCH", "/admin/users/"+crewID, J{"disabled": true}, root)
		h.expect(404, "POST", "/admin/users/"+crewID+"/password", J{"password": password}, root)
		r := h.expect(200, "GET", "/system/users", nil, root).body
		check(t, find(r, "users", "username", "crew").(J)["canManage"] == true, "a superadmin manages a member")
		check(t, find(r, "users", "username", "root").(J)["canManage"] == false, "but not themselves")
	})

	t.Run("superadmin creates accounts, admins too", func(t *testing.T) {
		h.expect(201, "POST", "/system/users", J{"email": "new@example.test", "username": "newbie", "name": "New", "password": password, "platformRole": "member"}, root)
		h.signIn("newbie")
		h.expect(201, "POST", "/system/users", J{"email": "a2@example.test", "username": "admin2", "name": "A2", "password": password, "platformRole": "admin"}, root)
		h.expect(201, "POST", "/projects", J{"name": "Customer", "start": "2026-01-01", "end": "2026-02-01"}, h.signIn("admin2"))
	})

	t.Run("nobody changes their own account", func(t *testing.T) {
		h.expect(409, "PATCH", "/system/users/"+rootID, J{"platformRole": "member"}, root)
		h.expect(409, "POST", "/system/users/"+rootID+"/password", J{"password": password}, root)
	})

	t.Run("superadmin promotes, disables and resets", func(t *testing.T) {
		h.expect(204, "PATCH", "/system/users/"+crewID, J{"platformRole": "admin"}, root)
		h.expect(201, "POST", "/projects", J{"name": "Promoted", "start": "2026-01-01", "end": "2026-02-01"}, crew)

		h.expect(204, "PATCH", "/system/users/"+crewID, J{"disabled": true}, root)
		h.expect(401, "GET", "/workspace", nil, crew) // signed out at once
		h.expect(401, "POST", "/auth/sign-in", J{"identifier": "crew", "password": password}, "")
		h.expect(204, "PATCH", "/system/users/"+crewID, J{"disabled": false}, root)

		h.expect(204, "POST", "/system/users/"+crewID+"/password", J{"password": "AnotherLongPassword9"}, root)
		h.expect(401, "POST", "/auth/sign-in", J{"identifier": "crew", "password": password}, "")
		h.expect(200, "POST", "/auth/sign-in", J{"identifier": "crew", "password": "AnotherLongPassword9"}, "")
		h.expect(400, "POST", "/system/users/"+crewID+"/password", J{"password": "short"}, root)
	})

	t.Run("audit log records it, newest first", func(t *testing.T) {
		entries := list(h.expect(200, "GET", "/admin/audit", nil, root).body, "entries")
		var actions []string
		for _, e := range entries {
			actions = append(actions, str(e, "action"))
		}
		got := strings.Join(actions, " ")
		want := "user.password user.enable user.disable project.create user.role project.create user.create user.create user.create user.create user.create"
		check(t, got == want, "audit actions: got %q, want %q", got, want)
		check(t, str(entries[0], "actor") == "Root", "actor name: %v", entries[0])
		check(t, entries[len(entries)-1].(J)["actor"] == nil, "CLI entries have no actor: %v", entries[len(entries)-1])
		check(t, strings.Contains(str(entries[4], "summary"), "Crew <crew@example.test> from member to admin"), "summary: %v", entries[4])
		check(t, str(entries[3], "projectId") != "", "project actions record the project: %v", entries[3])
		check(t, len(list(h.expect(200, "GET", "/admin/audit", nil, boss).body, "entries")) == 0, "an admin owning nothing sees no entries")
		check(t, entries[4].(J)["projectId"] == nil, "account actions have no project: %v", entries[4])
	})
}

// TestAdminScope: an admin sees only the projects they own, the people in
// them and their audit entries. A superadmin sees everything.
func TestAdminScope(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "root@example.test", Username: "root", Name: "Root", Password: password, Role: store.Superadmin},
		{Email: "ann@example.test", Username: "ann", Name: "Ann", Password: password, Role: store.Admin},
		{Email: "bob@example.test", Username: "bob", Name: "Bob", Password: password, Role: store.Admin},
		{Email: "crew@example.test", Username: "crew", Name: "Crew", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	root, ann, bob := h.signIn("root"), h.signIn("ann"), h.signIn("bob")
	project := func(name, cookie string) string {
		return str(h.expect(201, "POST", "/projects", J{"name": name, "start": "2026-01-01", "end": "2026-12-31"}, cookie).body, "id")
	}
	add := func(p, email, role, cookie string) {
		h.expect(201, "POST", "/projects/"+p+"/invitations", J{"email": email, "role": role}, cookie)
	}
	annP, bobP := project("Ann's", ann), project("Bob's", bob)
	add(annP, "crew@example.test", "editor", ann)
	add(annP, "root@example.test", "viewer", ann)
	add(bobP, "crew@example.test", "viewer", bob)

	usernames := func(cookie string) []string {
		var out []string
		for _, u := range list(h.expect(200, "GET", "/admin/users", nil, cookie).body, "users") {
			out = append(out, str(u, "username"))
		}
		slices.Sort(out)
		return out
	}
	audit := func(cookie, query string) []any {
		return list(h.expect(200, "GET", "/admin/audit"+query, nil, cookie).body, "entries")
	}
	projectsIn := func(entries []any) []string {
		var out []string
		for _, e := range entries {
			if !slices.Contains(out, fmt.Sprint(field(e, "projectId"))) {
				out = append(out, fmt.Sprint(field(e, "projectId")))
			}
		}
		slices.Sort(out)
		return out
	}

	t.Run("an admin sees the people in their projects, but no superadmin", func(t *testing.T) {
		check(t, slices.Equal(usernames(ann), []string{"ann", "crew"}), "ann sees %v", usernames(ann))
		check(t, slices.Equal(usernames(bob), []string{"bob", "crew"}), "bob sees %v", usernames(bob))
		check(t, len(usernames(root)) == 4, "root sees everyone: %v", usernames(root))
		crew := find(h.expect(200, "GET", "/admin/users", nil, ann).body, "users", "username", "crew")
		check(t, len(list(crew, "projects")) == 1 && str(list(crew, "projects")[0], "id") == annP && str(list(crew, "projects")[0], "role") == "editor",
			"ann sees only crew's role in her project: %v", crew)
		crew = find(h.expect(200, "GET", "/admin/users", nil, root).body, "users", "username", "crew")
		check(t, len(list(crew, "projects")) == 2, "root sees all of crew's projects: %v", crew)
	})

	t.Run("an admin sees only their projects' audit entries", func(t *testing.T) {
		check(t, slices.Equal(projectsIn(audit(ann, "")), []string{annP}), "ann's entries: %v", projectsIn(audit(ann, "")))
		check(t, slices.Equal(projectsIn(audit(bob, "")), []string{bobP}), "bob's entries: %v", projectsIn(audit(bob, "")))
		check(t, len(audit(ann, "?project="+bobP)) == 0, "filtering by another admin's project shows nothing")
		all := projectsIn(audit(root, ""))
		check(t, slices.Contains(all, annP) && slices.Contains(all, bobP) && slices.Contains(all, "<nil>"), "root sees everything, account entries too: %v", all)
	})

	t.Run("a co-owner sees the project too", func(t *testing.T) {
		add(annP, "bob@example.test", "manager", ann)
		check(t, len(audit(bob, "?project="+annP)) == 0, "a manager isn't an owner")
		bobID := str(find(h.expect(200, "GET", "/admin/users", nil, root).body, "users", "username", "bob"), "id")
		h.expect(200, "PATCH", "/projects/"+annP+"/members/"+bobID, J{"role": "owner"}, ann)
		check(t, len(audit(bob, "?project="+annP)) > 0, "a co-owner sees the project's entries")
		check(t, slices.Contains(usernames(bob), "ann"), "and its people: %v", usernames(bob))
	})

	t.Run("paging and filters", func(t *testing.T) {
		all := audit(root, "")
		page := audit(root, "?limit=2")
		check(t, len(page) == 2 && num(page[0], "id") == num(all[0], "id"), "first page: %v", page)
		next := audit(root, fmt.Sprintf("?limit=2&before=%d", int(num(page[1], "id"))))
		check(t, len(next) == 2 && num(next[0], "id") == num(all[2], "id"), "second page: %v", next)
		for _, e := range audit(root, "?user="+str(find(h.expect(200, "GET", "/admin/users", nil, root).body, "users", "username", "bob"), "id")) {
			check(t, str(e, "actor") == "Bob", "filtered by actor: %v", e)
		}
		h.expect(400, "GET", "/admin/audit?limit=0", nil, root)
		h.expect(400, "GET", "/admin/audit?limit=501", nil, root)
		h.expect(400, "GET", "/admin/audit?before=x", nil, root)
	})
}

func TestSystem(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "root@example.test", Username: "root", Name: "Root", Password: password, Role: store.Superadmin},
		{Email: "ann@example.test", Username: "ann", Name: "Ann", Password: password, Role: store.Admin},
		{Email: "crew@example.test", Username: "crew", Name: "Crew", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	root, ann, crew := h.signIn("root"), h.signIn("ann"), h.signIn("crew")
	p := str(h.expect(201, "POST", "/projects", J{"name": "Depot", "start": "2026-01-01", "end": "2026-12-31"}, ann).body, "id")
	milestone := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, ann).body, "id")
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
	check(t, h.upload("/milestones/"+milestone+"/files", "plan.png", png, ann).status == 201, "upload")

	t.Run("only superadmins see the System routes", func(t *testing.T) {
		for _, cookie := range []string{ann, crew} {
			h.expect(404, "GET", "/system/status", nil, cookie)
			h.expect(404, "GET", "/system/audit", nil, cookie)
			h.expect(404, "GET", "/system/users", nil, cookie)
			h.expect(404, "POST", "/system/projects/"+p+"/owner", J{"user": "crew"}, cookie)
		}
	})

	t.Run("status", func(t *testing.T) {
		st := h.expect(200, "GET", "/system/status", nil, root).body
		check(t, num(st, "accounts") == 3 && num(st, "projects") == 1 && num(st, "files") == 1, "counts: %v", st)
		check(t, num(st, "filesBytes") == float64(len(png)), "files size: %v", st)
		check(t, num(st, "databaseBytes") > 0 && num(st, "uptimeSeconds") >= 0, "sizes: %v", st)
		_, ok := st.(J)["version"]
		check(t, ok, "version: %v", st)
	})

	t.Run("a superadmin sets a project's owner", func(t *testing.T) {
		h.expect(404, "POST", "/system/projects/nowhere/owner", J{"user": "crew"}, root)
		h.expect(404, "POST", "/system/projects/"+p+"/owner", J{"user": "nobody"}, root)
		h.expect(204, "POST", "/system/projects/"+p+"/owner", J{"user": "crew@example.test"}, root)
		project := find(h.expect(200, "GET", "/workspace", nil, crew).body, "projects", "id", p)
		check(t, str(project, "role") == "owner" && str(project, "primaryOwnerId") != "", "crew owns the project: %v", project)
		e := list(h.expect(200, "GET", "/admin/audit?project="+p+"&limit=1", nil, ann).body, "entries")[0]
		check(t, str(e, "action") == "project.owner" && str(e, "actor") == "Root" && !strings.Contains(str(e, "summary"), "command line"),
			"the old owner sees who did it: %v", e)
	})

	t.Run("the full audit log", func(t *testing.T) {
		entries := list(h.expect(200, "GET", "/system/audit", nil, root).body, "entries")
		check(t, entries[len(entries)-1].(J)["projectId"] == nil && str(entries[0], "projectId") == p, "account and project entries: %v", entries)
	})
}

func TestDeleteProject(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "root@example.test", Username: "root", Name: "Root", Password: password, Role: store.Superadmin},
		{Email: "ann@example.test", Username: "ann", Name: "Ann", Password: password, Role: store.Admin},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	root, ann := h.signIn("root"), h.signIn("ann")
	p := str(h.expect(201, "POST", "/projects", J{"name": "Depot", "start": "2026-01-01", "end": "2026-12-31"}, ann).body, "id")

	t.Run("owners can't delete a project", func(t *testing.T) {
		h.expect(404, "DELETE", "/projects/"+p, nil, ann)
		h.expect(404, "DELETE", "/system/projects/"+p, nil, ann)
	})

	t.Run("a superadmin deletes only an archived project, with its files", func(t *testing.T) {
		milestone := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, ann).body, "id")
		up := h.upload("/milestones/"+milestone+"/files", "b.png", []byte{137, 80, 78, 71, 13, 10, 26, 10}, ann)
		check(t, up.status == 201, "upload")
		path := h.store.FilePath(str(up.body, "id"))

		h.expect(409, "DELETE", "/system/projects/"+p, nil, root)
		h.expect(204, "POST", "/projects/"+p+"/archive", nil, ann)
		h.expect(404, "DELETE", "/system/projects/nowhere", nil, root)
		h.expect(404, "GET", "/system/projects", nil, ann)
		listed := find(h.expect(200, "GET", "/system/projects", nil, root).body, "projects", "id", p)
		check(t, str(listed, "primaryOwner") == "Ann" && str(listed, "archivedAt") != "" && num(listed, "files") == 1, "listed: %v", listed)
		h.expect(204, "DELETE", "/system/projects/"+p, nil, root) // root isn't a member
		_, err := os.Stat(path)
		check(t, os.IsNotExist(err), "file removed from disk")
		check(t, find(h.expect(200, "GET", "/workspace", nil, ann).body, "projects", "id", p) == nil, "project gone")
		e := list(h.expect(200, "GET", "/system/audit?limit=1", nil, root).body, "entries")[0]
		check(t, str(e, "action") == "project.delete" && str(e, "projectId") == p && str(e, "actor") == "Root", "audited: %v", e)
	})
}
