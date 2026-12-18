package api_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"fieldline/internal/db"
	"fieldline/internal/store"
)

type person struct {
	*store.User
	cookie string
}

// newPerson creates an account with a session.
func (h *harness) newPerson(role store.PlatformRole) person {
	h.t.Helper()
	ctx := context.Background()
	name := "p" + strings.ReplaceAll(db.NewID(), "-", "")[:12]
	u, err := h.store.CreateUser(ctx, store.NewUser{Email: name + "@example.test", Username: name, Name: name, Password: password, Role: role})
	if err != nil {
		h.t.Fatal(err)
	}
	token, err := h.store.CreateSession(ctx, u.ID, "", "")
	if err != nil {
		h.t.Fatal(err)
	}
	return person{u, "fl_session=" + token}
}

// TestRoles walks the role table and the owner rules in
// docs/next-features-plan.md, once for each kind of member.
func TestRoles(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	n := 0
	newPerson := h.newPerson
	primary := newPerson(store.Admin)
	p := str(h.expect(201, "POST", "/projects", J{"name": "Roles", "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body, "id")
	// join adds a new account to the project with role, as the primary owner would.
	join := func(role store.Role) person {
		t.Helper()
		w := newPerson(store.Member)
		first := role
		if role == store.Owner {
			first = store.Manager
		}
		h.storeJoin(primary.User, p, w.User, first)
		if role == store.Owner {
			if _, err := h.store.SetMemberRole(ctx, primary.ID, p, w.ID, store.Owner); err != nil {
				t.Fatal(err)
			}
		}
		return w
	}
	coOwner, manager, editor, viewer := join(store.Owner), join(store.Manager), join(store.Editor), join(store.Viewer)
	everyone := []person{primary, coOwner, manager, editor, viewer}
	other := join(store.Editor)

	milestone := func() string {
		return str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, primary.cookie).body, "id")
	}
	m := milestone()
	task := func() string {
		return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01",
			"assigneeUserIds": []string{viewer.ID}}, primary.cookie).body, "id")
	}
	othersTask := func() string {
		return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Roof", "due": "2026-05-01",
			"assigneeUserIds": []string{other.ID}}, primary.cookie).body, "id")
	}
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
	subtask := func() string {
		return str(h.expect(201, "POST", "/subtasks", J{"taskId": task(), "name": "Studs", "due": "2026-05-01", "ownerAssigneeId": viewer.ID}, primary.cookie).body, "id")
	}
	note := func(author string) string {
		id := db.NewID()
		h.sql(`INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, 'task', ?, 'Note', ?, ?)`, id, p, task(), author, db.Now())
		return id
	}
	file := func(uploader string) string {
		id := db.NewID()
		h.sql(`INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
			VALUES (?, ?, 'task', ?, 'plan.png', 'image/png', 0, ?, ?)`, id, p, task(), uploader, db.Now())
		return id
	}
	trashed := func(table, id string) string {
		h.sql(`UPDATE `+table+` SET deleted_at = ?, deleted_by_user_id = ? WHERE id = ?`, db.Now(), other.ID, id)
		return id
	}
	email := func() string { n++; return fmt.Sprintf("new%d@example.test", n) }
	invitation := func(role store.Role) string {
		res, err := h.store.Invite(ctx, primary.User, p, store.InviteInput{Email: email(), Role: role})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	version := func() int {
		var v int
		h.db.R.QueryRow(`SELECT version FROM projects WHERE id = ?`, p).Scan(&v)
		return v
	}
	setRole := func(target person, role string, w person) resp {
		return h.request("PATCH", "/projects/"+p+"/members/"+target.ID, J{"role": role}, w.cookie)
	}
	remove := func(target person, w person) resp {
		return h.request("DELETE", "/projects/"+p+"/members/"+target.ID, nil, w.cookie)
	}

	const skip = 0
	rows := []struct {
		name string
		do   func(w person) resp
		want [5]int // primary owner, co-owner, manager, editor, viewer
	}{
		{"add a task", func(w person) resp {
			return h.request("POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "New", "due": "2026-05-01"}, w.cookie)
		}, [5]int{201, 201, 201, 201, 403}},
		{"edit a task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+task(), J{"version": 1, "name": "Renamed"}, w.cookie)
		}, [5]int{200, 200, 200, 200, 403}},
		{"add a subtask", func(w person) resp {
			return h.request("POST", "/subtasks", J{"taskId": task(), "name": "New", "due": "2026-05-01", "ownerAssigneeId": w.ID}, w.cookie)
		}, [5]int{201, 201, 201, 201, 403}},
		{"edit a subtask", func(w person) resp {
			return h.request("PATCH", "/subtasks/"+subtask(), J{"version": 1, "name": "Renamed"}, w.cookie)
		}, [5]int{200, 200, 200, 200, 403}},
		{"update the status of their task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+task(), J{"version": 1, "status": "In progress"}, w.cookie)
		}, [5]int{200, 200, 200, 200, 200}},
		{"update the status of their subtask", func(w person) resp {
			return h.request("PATCH", "/subtasks/"+subtask(), J{"version": 1, "status": "Done"}, w.cookie)
		}, [5]int{200, 200, 200, 200, 200}},
		{"add a note to their task", func(w person) resp {
			return h.request("POST", "/tasks/"+task()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 201, 201}},
		{"add a note to their subtask", func(w person) resp {
			return h.request("POST", "/subtasks/"+subtask()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 201, 201}},
		{"add a photo to their task", func(w person) resp { return h.upload("/tasks/"+task()+"/files", "site.png", png, w.cookie) }, [5]int{201, 201, 201, 201, 201}},
		{"update the status of someone else's task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+othersTask(), J{"version": 1, "status": "In progress"}, w.cookie)
		}, [5]int{200, 200, 200, 200, 403}},
		{"add a note to someone else's task", func(w person) resp {
			return h.request("POST", "/tasks/"+othersTask()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 201, 403}},
		{"add a photo to someone else's task", func(w person) resp { return h.upload("/tasks/"+othersTask()+"/files", "site.png", png, w.cookie) }, [5]int{201, 201, 201, 201, 403}},
		{"add a file to a milestone", func(w person) resp { return h.upload("/milestones/"+m+"/files", "plan.png", png, w.cookie) }, [5]int{201, 201, 201, 201, 403}},
		{"delete their own note", func(w person) resp { return h.request("DELETE", "/notes/"+note(w.ID), nil, w.cookie) }, [5]int{204, 204, 204, 204, 204}},
		{"delete their own file", func(w person) resp { return h.request("DELETE", "/files/"+file(w.ID), nil, w.cookie) }, [5]int{204, 204, 204, 204, 204}},
		{"delete someone else's note", func(w person) resp { return h.request("DELETE", "/notes/"+note(other.ID), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"delete someone else's file", func(w person) resp { return h.request("DELETE", "/files/"+file(other.ID), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"restore someone else's note", func(w person) resp {
			return h.request("POST", "/notes/"+trashed("notes", note(other.ID))+"/restore", nil, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"restore someone else's file", func(w person) resp {
			return h.request("POST", "/files/"+trashed("attachments", file(other.ID))+"/restore", nil, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"list recently deleted notes and files", func(w person) resp { return h.request("GET", "/projects/"+p+"/deleted", nil, w.cookie) }, [5]int{200, 200, 200, 403, 403}},
		{"delete a task", func(w person) resp { return h.request("DELETE", "/tasks/"+task(), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"delete a subtask", func(w person) resp { return h.request("DELETE", "/subtasks/"+subtask(), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"add a milestone", func(w person) resp {
			return h.request("POST", "/milestones", J{"projectId": p, "name": "New", "due": "2026-06-01"}, w.cookie)
		}, [5]int{201, 201, 201, 403, 403}},
		{"edit a milestone", func(w person) resp {
			return h.request("PATCH", "/milestones/"+milestone(), J{"version": 1, "name": "Renamed"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"delete a milestone", func(w person) resp { return h.request("DELETE", "/milestones/"+milestone(), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"edit project details", func(w person) resp {
			return h.request("PATCH", "/projects/"+p, J{"version": version(), "location": "Site " + w.Username}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"list members", func(w person) resp { return h.request("GET", "/projects/"+p+"/members", nil, w.cookie) }, [5]int{200, 200, 200, 200, 403}},
		{"invite an editor", func(w person) resp {
			return h.request("POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "editor"}, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"cancel a viewer's invitation", func(w person) resp {
			return h.request("DELETE", "/projects/"+p+"/invitations/"+invitation(store.Viewer), nil, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"change an editor to a viewer", func(w person) resp { return setRole(join(store.Editor), "viewer", w) }, [5]int{200, 200, 200, 403, 403}},
		{"remove a viewer", func(w person) resp { return remove(join(store.Viewer), w) }, [5]int{204, 204, 204, 403, 403}},
		{"invite a manager", func(w person) resp {
			return h.request("POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "manager"}, w.cookie)
		}, [5]int{204, 204, 403, 403, 403}},
		{"cancel a manager's invitation", func(w person) resp {
			return h.request("DELETE", "/projects/"+p+"/invitations/"+invitation(store.Manager), nil, w.cookie)
		}, [5]int{204, 204, 403, 403, 403}},
		{"make an editor a manager", func(w person) resp { return setRole(join(store.Editor), "manager", w) }, [5]int{200, 200, 403, 403, 403}},
		{"make an editor an owner", func(w person) resp { return setRole(join(store.Editor), "owner", w) }, [5]int{200, 200, 403, 403, 403}},
		{"change a manager", func(w person) resp { return setRole(join(store.Manager), "editor", w) }, [5]int{200, 200, 403, 403, 403}},
		{"remove a manager", func(w person) resp { return remove(join(store.Manager), w) }, [5]int{204, 204, 403, 403, 403}},
		{"demote a co-owner", func(w person) resp { return setRole(join(store.Owner), "manager", w) }, [5]int{200, 403, 403, 403, 403}},
		{"remove a co-owner", func(w person) resp { return remove(join(store.Owner), w) }, [5]int{204, 403, 403, 403, 403}},
		{"demote the primary owner", func(w person) resp { return setRole(primary, "manager", w) }, [5]int{409, 409, 409, 403, 403}},
		{"remove the primary owner", func(w person) resp { return remove(primary, w) }, [5]int{409, 409, 409, 403, 403}},
		{"archive the project", func(w person) resp {
			r := h.request("POST", "/projects/"+p+"/archive", nil, w.cookie)
			h.expect(204, "POST", "/projects/"+p+"/unarchive", nil, primary.cookie)
			return r
		}, [5]int{204, 204, 403, 403, 403}},
		{"unarchive the project", func(w person) resp {
			h.expect(204, "POST", "/projects/"+p+"/archive", nil, primary.cookie)
			r := h.request("POST", "/projects/"+p+"/unarchive", nil, w.cookie)
			h.expect(204, "POST", "/projects/"+p+"/unarchive", nil, primary.cookie)
			return r
		}, [5]int{204, 204, 403, 403, 403}},
		{"hand over the primary title", func(w person) resp {
			return h.request("POST", "/projects/"+p+"/primary-owner", J{"userId": join(store.Owner).ID}, w.cookie)
		}, [5]int{skip, 403, 403, 403, 403}}, // the primary owner's handover is below
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for i, w := range everyone {
				if row.want[i] == skip {
					continue
				}
				if r := row.do(w); r.status != row.want[i] {
					t.Errorf("%s: got %d, want %d: %v", []string{"primary owner", "co-owner", "manager", "editor", "viewer"}[i], r.status, row.want[i], r.body)
				}
			}
		})
	}

	outsider := newPerson(store.Member)
	t.Run("a viewer changes only the status of their own work", func(t *testing.T) {
		id := task()
		h.expect(403, "PATCH", "/tasks/"+id, J{"version": 1, "status": "Done", "due": "2026-05-02"}, viewer.cookie)
		h.expect(403, "PATCH", "/tasks/"+id, J{"version": 1, "assigneeUserIds": []string{}}, viewer.cookie)
		done := h.expect(200, "PATCH", "/tasks/"+id, J{"version": 1, "status": "Done"}, viewer.cookie).body
		check(t, str(done, "completedAt") != "", "a viewer completes their task: %v", done)

		// Owning one subtask of a task opens the task and that subtask, not its siblings.
		parent := othersTask()
		mine := str(h.expect(201, "POST", "/subtasks", J{"taskId": parent, "name": "Mine", "due": "2026-05-01", "ownerAssigneeId": viewer.ID}, primary.cookie).body, "id")
		sibling := str(h.expect(201, "POST", "/subtasks", J{"taskId": parent, "name": "Theirs", "due": "2026-05-01", "ownerAssigneeId": other.ID}, primary.cookie).body, "id")
		h.expect(200, "PATCH", "/subtasks/"+mine, J{"version": 1, "status": "Done"}, viewer.cookie)
		h.expect(403, "PATCH", "/subtasks/"+mine, J{"version": 2, "crewLabel": "Mine now"}, viewer.cookie)
		h.expect(403, "PATCH", "/subtasks/"+sibling, J{"version": 1, "status": "Done"}, viewer.cookie)
		h.expect(403, "POST", "/subtasks/"+sibling+"/notes", J{"body": "Not mine"}, viewer.cookie)
		h.expect(201, "POST", "/tasks/"+parent+"/notes", J{"body": "Mine is done"}, viewer.cookie)
		h.expect(404, "PATCH", "/tasks/"+parent, J{"version": 1, "status": "Done"}, outsider.cookie)
	})

	t.Run("everyone sees every milestone; only viewers miss others' tasks", func(t *testing.T) {
		ms, others := milestone(), othersTask()
		for _, w := range everyone {
			ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
			check(t, find(ws, "milestones", "id", ms) != nil, "%s sees the milestone", w.Username)
			check(t, (find(ws, "tasks", "id", others) != nil) == (w.ID != viewer.ID), "%s and someone else's task", w.Username)
		}
	})

	t.Run("each project lists what the caller's role allows", func(t *testing.T) {
		all := []string{"tasks", "delete", "milestones", "project", "members", "owners", "archive"}
		want := [][]string{all, all, all[:5], {"tasks"}, {}}
		for i, w := range everyone {
			project := find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "projects", "id", p)
			check(t, field(project, "permissions") != nil && slices.Equal(strs(project, "permissions"), want[i]), "%s: %v", w.Username, project)
		}
		created := h.expect(201, "POST", "/projects", J{"name": "Mine", "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body
		check(t, slices.Equal(strs(created, "permissions"), all), "create: %v", created)
		updated := h.expect(200, "PATCH", "/projects/"+p, J{"version": version(), "location": "Yard"}, manager.cookie).body
		check(t, slices.Equal(strs(updated, "permissions"), all[:5]), "update: %v", updated)
	})

	t.Run("viewers see every milestone, and whether their tasks are blocked", func(t *testing.T) {
		empty := milestone()
		file := h.upload("/milestones/"+empty+"/files", "plan.png", png, primary.cookie)
		check(t, file.status == 201, "upload: %v", file.body)
		mine, before := task(), othersTask()
		linked := h.expect(200, "PATCH", "/tasks/"+mine, J{"version": 1, "predecessorTaskIds": []string{before}}, primary.cookie).body
		check(t, field(linked, "blocked") == true, "the response says blocked: %v", linked)

		ws := h.expect(200, "GET", "/workspace", nil, viewer.cookie).body
		check(t, find(ws, "milestones", "id", empty) != nil && find(ws, "milestones", "id", m) != nil, "every milestone: %v", idsOf(ws, "milestones"))
		check(t, find(ws, "files", "id", str(file.body, "id")) == nil, "files on a milestone without their tasks stay hidden")
		h.expect(404, "GET", "/files/"+str(file.body, "id"), nil, viewer.cookie)
		got := find(ws, "tasks", "id", mine)
		check(t, field(got, "blocked") == true && len(strs(got, "predecessorTaskIds")) == 0, "blocked by a task the viewer can't see: %v", got)

		h.expect(200, "PATCH", "/tasks/"+before, J{"version": 1, "status": "Done"}, primary.cookie)
		got = find(h.expect(200, "GET", "/workspace", nil, viewer.cookie).body, "tasks", "id", mine)
		check(t, field(got, "blocked") == false, "unblocked once the predecessor is done: %v", got)
	})

	t.Run("non-members get 404", func(t *testing.T) {
		h.expect(404, "PATCH", "/projects/"+p, J{"version": version(), "name": "Mine"}, outsider.cookie)
		h.expect(404, "POST", "/projects/"+p+"/primary-owner", J{"userId": outsider.ID}, outsider.cookie)
		h.expect(404, "PATCH", "/projects/"+p+"/members/"+editor.ID, J{"role": "viewer"}, outsider.cookie)
	})

	t.Run("invitations never carry the owner role", func(t *testing.T) {
		h.expect(400, "POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "owner"}, primary.cookie)
	})

	t.Run("a co-owner can step down or leave", func(t *testing.T) {
		w := join(store.Owner)
		h.expect(200, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "manager"}, w.cookie)
		h.expect(403, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "owner"}, w.cookie)
		w = join(store.Owner)
		h.expect(204, "DELETE", "/projects/"+p+"/members/"+w.ID, nil, w.cookie)
		h.expect(404, "GET", "/projects/"+p+"/members", nil, w.cookie)
		w = join(store.Manager)
		h.expect(403, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "editor"}, w.cookie)
	})

	t.Run("the primary owner hands the title to a co-owner", func(t *testing.T) {
		h.expect(400, "POST", "/projects/"+p+"/primary-owner", J{"userId": editor.ID}, primary.cookie)
		h.expect(400, "POST", "/projects/"+p+"/primary-owner", J{"userId": primary.ID}, primary.cookie)
		h.expect(400, "POST", "/projects/"+p+"/primary-owner", J{"userId": outsider.ID}, primary.cookie)
		h.expect(204, "POST", "/projects/"+p+"/primary-owner", J{"userId": coOwner.ID}, primary.cookie)
		project := find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", p)
		check(t, str(project, "primaryOwnerId") == coOwner.ID && str(project, "role") == "owner", "after handover: %v", project)
		// The old primary owner is now a co-owner, so the new one can demote them, not the other way round.
		h.expect(409, "PATCH", "/projects/"+p+"/members/"+coOwner.ID, J{"role": "manager"}, primary.cookie)
		h.expect(403, "POST", "/projects/"+p+"/primary-owner", J{"userId": coOwner.ID}, primary.cookie)
		h.expect(204, "POST", "/projects/"+p+"/primary-owner", J{"userId": primary.ID}, coOwner.cookie)
		var audited int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'project.owner'`).Scan(&audited)
		check(t, audited == 2, "handovers audited: %d", audited)
	})

	t.Run("the project lead is a person who becomes a co-owner after accepting", func(t *testing.T) {
		create := func(lead string) any {
			return h.expect(201, "POST", "/projects", J{"name": "Lead " + lead, "start": "2026-01-01", "end": "2026-12-31", "leadEmail": lead}, primary.cookie).body
		}
		roleIn := func(projectID, userID string) string {
			return str(find(h.expect(200, "GET", "/projects/"+projectID+"/members", nil, primary.cookie).body, "members", "userId", userID), "role")
		}
		self := create(primary.Email)
		check(t, str(self, "leadUserId") == primary.ID && str(self, "leadName") == primary.Name && field(self, "leadInvite") == nil, "creator as lead: %v", self)

		// An account named as lead is told, and is a co-owner only once they accept.
		lead := newPerson(store.Member)
		for len(h.notices) > 0 {
			<-h.notices
		}
		withAccount := create(lead.Email)
		n := <-h.notices
		check(t, slices.Equal(n.UserIDs, []string{lead.ID}) && n.Email && strings.Contains(n.Text, primary.Name) && strings.Contains(n.Text, "Lead "+lead.Email) && strings.Contains(n.Text, "owner"), "lead notice: %+v", n)
		check(t, str(withAccount, "lead") == lead.Email && field(withAccount, "leadUserId") == nil && str(withAccount, "leadName") == "" && str(withAccount, "leadEmail") == lead.Email, "lead waits: %v", withAccount)
		check(t, roleIn(str(withAccount, "id"), lead.ID) == "", "not a member before accepting")
		h.expect(400, "POST", "/projects", J{"name": "Typo lead", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": "site@gmail.con"}, primary.cookie)
		h.acceptMine(lead.cookie)
		accepted := find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", str(withAccount, "id"))
		check(t, str(accepted, "leadUserId") == lead.ID && str(accepted, "leadName") == lead.Name && str(accepted, "lead") == "" && str(accepted, "primaryOwnerId") == primary.ID, "account as lead: %v", accepted)
		check(t, roleIn(str(withAccount, "id"), lead.ID) == "owner", "the lead is a co-owner")

		// A lead without an account gets the sign-up link by email.
		pending := create("site.lead@example.test")
		check(t, str(pending, "lead") == "site.lead@example.test" && field(pending, "leadUserId") == nil && field(pending, "leadInvite") == nil, "pending lead: %v", pending)
		check(t, h.accept(h.inviteToken("site.lead@example.test"), "Site Lead", "sitelead").status == 200, "lead accepts")
		accepted = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", str(pending, "id"))
		check(t, str(accepted, "leadName") == "Site Lead" && str(accepted, "lead") == "", "lead after signup: %v", accepted)
		check(t, roleIn(str(pending, "id"), str(accepted, "leadUserId")) == "owner", "the new account is a co-owner")
		h.expect(400, "POST", "/projects", J{"name": "Bad lead", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": "not-an-email"}, primary.cookie)

		// Members named as lead accept too, and then become owners.
		id := str(self, "id")
		for _, w := range []struct {
			person
			role store.Role
		}{{manager, store.Manager}, {editor, store.Editor}} {
			h.storeJoin(primary.User, id, w.User, w.role)
		}
		v := num(self, "version")
		h.expect(200, "PATCH", "/projects/"+id, J{"version": v, "location": "North", "leadEmail": primary.Email}, manager.cookie)
		h.expect(403, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": editor.Email}, manager.cookie)
		h.expect(400, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": "not-an-email"}, primary.cookie)
		changed := h.expect(200, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": editor.Email}, primary.cookie).body
		check(t, field(changed, "leadUserId") == nil && roleIn(id, editor.ID) == "editor", "the editor is asked first: %v", changed)
		h.acceptMine(editor.cookie)
		changed = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", id)
		check(t, str(changed, "leadUserId") == editor.ID && roleIn(id, editor.ID) == "owner", "editor became lead and co-owner: %v", changed)
		changed = h.expect(200, "PATCH", "/projects/"+id, J{"version": num(changed, "version"), "leadEmail": manager.Email}, primary.cookie).body
		h.acceptMine(manager.cookie)
		changed = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", id)
		check(t, str(changed, "leadUserId") == manager.ID && roleIn(id, manager.ID) == "owner" && roleIn(id, editor.ID) == "owner", "the previous lead stays a co-owner: %v", changed)
		cleared := h.expect(200, "PATCH", "/projects/"+id, J{"version": num(changed, "version"), "leadEmail": ""}, primary.cookie).body
		check(t, field(cleared, "leadUserId") == nil && str(cleared, "leadName") == "", "lead removed: %v", cleared)
		var audited int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'project.lead'`).Scan(&audited)
		check(t, audited == 6, "lead changes audited: %d", audited)
	})

	t.Run("fieldline project set-owner recovers a project", func(t *testing.T) {
		create := func(name string) string {
			return str(h.expect(201, "POST", "/projects", J{"name": name, "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body, "id")
		}
		id := create("Orphan")
		h.storeJoin(primary.User, id, viewer.User, store.Viewer)
		// The primary owner's account is gone.
		h.sql(`DELETE FROM project_memberships WHERE project_id = ? AND user_id = ?`, id, primary.ID)
		h.sql(`UPDATE projects SET primary_owner_id = NULL WHERE id = ?`, id)

		p, u, err := h.store.RecoverOwner(ctx, nil, "Orphan", viewer.Username)
		check(t, err == nil && u.ID == viewer.ID && p.ID == id, "by name: %v", err)
		project := find(h.expect(200, "GET", "/workspace", nil, viewer.cookie).body, "projects", "id", id)
		check(t, str(project, "role") == "owner" && str(project, "primaryOwnerId") == viewer.ID, "viewer recovered the project: %v", project)
		_, _, err = h.store.RecoverOwner(ctx, nil, id, outsider.Email)
		check(t, err == nil, "by id and email: %v", err)
		project = find(h.expect(200, "GET", "/workspace", nil, outsider.cookie).body, "projects", "id", id)
		check(t, str(project, "role") == "owner" && str(project, "primaryOwnerId") == outsider.ID, "an outsider joins as primary owner: %v", project)
		check(t, roleOf(h, id, viewer.ID, outsider.cookie) == "owner", "the previous primary owner stays a co-owner")
		var audited int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'project.owner' AND actor_user_id IS NULL`).Scan(&audited)
		check(t, audited == 2, "recoveries audited: %d", audited)

		create("Twin")
		create("Twin")
		_, _, err = h.store.RecoverOwner(ctx, nil, "Twin", viewer.Username)
		check(t, isStatus(err, 400), "ambiguous name: %v", err)
		_, _, err = h.store.RecoverOwner(ctx, nil, "Nowhere", viewer.Username)
		check(t, isStatus(err, 404), "unknown project: %v", err)
		_, _, err = h.store.RecoverOwner(ctx, nil, id, "nobody")
		check(t, isStatus(err, 404), "unknown account: %v", err)
	})
}

func roleOf(h *harness, projectID, userID, cookie string) string {
	return str(find(h.expect(200, "GET", "/projects/"+projectID+"/members", nil, cookie).body, "members", "userId", userID), "role")
}

func isStatus(err error, status int) bool {
	var e *store.Error
	return errors.As(err, &e) && e.Status == status
}
