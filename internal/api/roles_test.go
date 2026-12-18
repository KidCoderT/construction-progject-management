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

// TestRoles walks the grant table and the owner rules, once for each kind
// of person: the primary owner, a co-owner, a manager, a member who sees all
// and plans, and a member who sees and updates only their part.
// TestMemberSwitches covers all four switch combinations.
func TestRoles(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	n := 0
	newPerson := h.newPerson
	primary := h.newClient()
	p := str(h.expect(201, "POST", "/projects", J{"name": "Roles", "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body, "id")
	// join adds a new account to the project with role, as the primary owner would.
	owner := store.Grant{Role: store.Owner}
	join := func(g store.Grant) person {
		t.Helper()
		w := newPerson(store.Member)
		if g.Role != store.Owner {
			h.storeJoin(primary.User, p, w.User, g)
			return w
		}
		h.storeJoin(primary.User, p, w.User, asManager)
		if _, err := h.store.SetMemberRole(ctx, primary.ID, p, w.ID, owner); err != nil {
			t.Fatal(err)
		}
		return w
	}
	coOwner, manager, planner, crew := join(owner), join(asManager), join(seesAllPlans), join(partOnly)
	everyone := []person{primary, coOwner, manager, planner, crew}
	other := join(seesAllPlans)

	milestone := func() string {
		return str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, primary.cookie).body, "id")
	}
	m := milestone()
	taskFor := func(assignee string) string {
		return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01",
			"assigneeUserIds": []string{assignee}}, primary.cookie).body, "id")
	}
	task := func() string { return taskFor(crew.ID) }
	othersTask := func() string {
		return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Roof", "due": "2026-05-01",
			"assigneeUserIds": []string{other.ID}}, primary.cookie).body, "id")
	}
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
	subtask := func() string {
		return str(h.expect(201, "POST", "/subtasks", J{"taskId": task(), "name": "Studs", "due": "2026-05-01", "ownerAssigneeId": crew.ID}, primary.cookie).body, "id")
	}
	// A note or file sits on a task in its author's part.
	note := func(author string) string {
		id := db.NewID()
		h.sql(`INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, 'task', ?, 'Note', ?, ?)`, id, p, taskFor(author), author, db.Now())
		return id
	}
	file := func(uploader string) string {
		id := db.NewID()
		h.sql(`INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
			VALUES (?, ?, 'task', ?, 'plan.png', 'image/png', 0, ?, ?)`, id, p, taskFor(uploader), uploader, db.Now())
		return id
	}
	trashed := func(table, id string) string {
		h.sql(`UPDATE `+table+` SET deleted_at = ?, deleted_by_user_id = ? WHERE id = ?`, db.Now(), other.ID, id)
		return id
	}
	email := func() string { n++; return fmt.Sprintf("new%d@example.test", n) }
	invitation := func(g store.Grant) string {
		res, err := h.store.Invite(ctx, primary.User, p, store.InviteInput{Email: email(), Grant: g})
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
		want [5]int // primary owner, co-owner, manager, planner, crew
	}{
		{"add a task", func(w person) resp {
			return h.request("POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "New", "due": "2026-05-01"}, w.cookie)
		}, [5]int{201, 201, 201, 403, 403}},
		{"edit a task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+task(), J{"version": 1, "name": "Renamed"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"add a subtask", func(w person) resp {
			return h.request("POST", "/subtasks", J{"taskId": task(), "name": "New", "due": "2026-05-01", "ownerAssigneeId": w.ID}, w.cookie)
		}, [5]int{201, 201, 201, 403, 403}},
		{"edit a subtask", func(w person) resp {
			return h.request("PATCH", "/subtasks/"+subtask(), J{"version": 1, "name": "Renamed"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"update the status of the crew's task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+task(), J{"version": 1, "status": "In progress"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 200}},
		{"update the status of the crew's subtask", func(w person) resp {
			return h.request("PATCH", "/subtasks/"+subtask(), J{"version": 1, "status": "Done"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 200}},
		{"add a note to the crew's task", func(w person) resp {
			return h.request("POST", "/tasks/"+task()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 403, 201}},
		{"add a note to the crew's subtask", func(w person) resp {
			return h.request("POST", "/subtasks/"+subtask()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 403, 201}},
		{"add a photo to the crew's task", func(w person) resp { return h.upload("/tasks/"+task()+"/files", "site.png", png, w.cookie) }, [5]int{201, 201, 201, 403, 201}},
		{"update the status of someone else's task", func(w person) resp {
			return h.request("PATCH", "/tasks/"+othersTask(), J{"version": 1, "status": "In progress"}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"add a note to someone else's task", func(w person) resp {
			return h.request("POST", "/tasks/"+othersTask()+"/notes", J{"body": "Checked"}, w.cookie)
		}, [5]int{201, 201, 201, 403, 403}},
		{"add a photo to someone else's task", func(w person) resp { return h.upload("/tasks/"+othersTask()+"/files", "site.png", png, w.cookie) }, [5]int{201, 201, 201, 403, 403}},
		{"add a file to a milestone", func(w person) resp { return h.upload("/milestones/"+m+"/files", "plan.png", png, w.cookie) }, [5]int{201, 201, 201, 403, 403}},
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
		{"assign a milestone", func(w person) resp {
			return h.request("PATCH", "/milestones/"+milestone(), J{"version": 1, "assigneeUserIds": []string{crew.ID}}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"delete a milestone", func(w person) resp { return h.request("DELETE", "/milestones/"+milestone(), nil, w.cookie) }, [5]int{204, 204, 204, 403, 403}},
		{"edit project details", func(w person) resp {
			return h.request("PATCH", "/projects/"+p, J{"version": version(), "location": "Site " + w.Username}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"list members", func(w person) resp { return h.request("GET", "/projects/"+p+"/members", nil, w.cookie) }, [5]int{200, 200, 200, 200, 403}},
		{"invite a member", func(w person) resp {
			return h.request("POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "member", "seesAll": true}, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"cancel a member's invitation", func(w person) resp {
			return h.request("DELETE", "/projects/"+p+"/invitations/"+invitation(partOnly), nil, w.cookie)
		}, [5]int{204, 204, 204, 403, 403}},
		{"change a member's switches", func(w person) resp {
			return h.request("PATCH", "/projects/"+p+"/members/"+join(seesAllPlans).ID, J{"role": "member", "seesAll": false, "plans": true}, w.cookie)
		}, [5]int{200, 200, 200, 403, 403}},
		{"remove a member", func(w person) resp { return remove(join(partOnly), w) }, [5]int{204, 204, 204, 403, 403}},
		{"invite a manager", func(w person) resp {
			return h.request("POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "manager"}, w.cookie)
		}, [5]int{204, 204, 403, 403, 403}},
		{"cancel a manager's invitation", func(w person) resp {
			return h.request("DELETE", "/projects/"+p+"/invitations/"+invitation(asManager), nil, w.cookie)
		}, [5]int{204, 204, 403, 403, 403}},
		{"make a member a manager", func(w person) resp { return setRole(join(seesAllPlans), "manager", w) }, [5]int{200, 200, 403, 403, 403}},
		{"make a member an owner", func(w person) resp { return setRole(join(seesAllPlans), "owner", w) }, [5]int{200, 403, 403, 403, 403}},
		{"make a manager an owner", func(w person) resp { return setRole(join(asManager), "owner", w) }, [5]int{200, 403, 403, 403, 403}},
		{"change a manager", func(w person) resp { return setRole(join(asManager), "member", w) }, [5]int{200, 200, 403, 403, 403}},
		{"remove a manager", func(w person) resp { return remove(join(asManager), w) }, [5]int{204, 204, 403, 403, 403}},
		{"demote a co-owner", func(w person) resp { return setRole(join(owner), "manager", w) }, [5]int{200, 403, 403, 403, 403}},
		{"remove a co-owner", func(w person) resp { return remove(join(owner), w) }, [5]int{204, 403, 403, 403, 403}},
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
			return h.request("POST", "/projects/"+p+"/primary-owner", J{"userId": join(owner).ID}, w.cookie)
		}, [5]int{404, 404, 404, 404, 404}}, // gone: the workspace owner is the primary owner
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for i, w := range everyone {
				if row.want[i] == skip {
					continue
				}
				if r := row.do(w); r.status != row.want[i] {
					t.Errorf("%s: got %d, want %d: %v", []string{"primary owner", "co-owner", "manager", "planner", "crew"}[i], r.status, row.want[i], r.body)
				}
			}
		})
	}

	outsider := newPerson(store.Member)
	t.Run("a member who sees only their part changes only the status of their own work", func(t *testing.T) {
		id := task()
		h.expect(403, "PATCH", "/tasks/"+id, J{"version": 1, "status": "Done", "due": "2026-05-02"}, crew.cookie)
		h.expect(403, "PATCH", "/tasks/"+id, J{"version": 1, "assigneeUserIds": []string{}}, crew.cookie)
		done := h.expect(200, "PATCH", "/tasks/"+id, J{"version": 1, "status": "Done"}, crew.cookie).body
		check(t, str(done, "completedAt") != "", "a crew completes their task: %v", done)

		// Owning one subtask of a task opens the task and that subtask, not its siblings.
		parent := othersTask()
		mine := str(h.expect(201, "POST", "/subtasks", J{"taskId": parent, "name": "Mine", "due": "2026-05-01", "ownerAssigneeId": crew.ID}, primary.cookie).body, "id")
		sibling := str(h.expect(201, "POST", "/subtasks", J{"taskId": parent, "name": "Theirs", "due": "2026-05-01", "ownerAssigneeId": other.ID}, primary.cookie).body, "id")
		h.expect(200, "PATCH", "/subtasks/"+mine, J{"version": 1, "status": "Done"}, crew.cookie)
		h.expect(403, "PATCH", "/subtasks/"+mine, J{"version": 2, "crewLabel": "Mine now"}, crew.cookie)
		h.expect(403, "PATCH", "/subtasks/"+sibling, J{"version": 1, "status": "Done"}, crew.cookie)
		h.expect(403, "POST", "/subtasks/"+sibling+"/notes", J{"body": "Not mine"}, crew.cookie)
		h.expect(201, "POST", "/tasks/"+parent+"/notes", J{"body": "Mine is done"}, crew.cookie)
		h.expect(404, "PATCH", "/tasks/"+parent, J{"version": 1, "status": "Done"}, outsider.cookie)
	})

	t.Run("everyone sees every milestone; only viewers miss others' tasks", func(t *testing.T) {
		ms, others := milestone(), othersTask()
		for _, w := range everyone {
			ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
			check(t, find(ws, "milestones", "id", ms) != nil, "%s sees the milestone", w.Username)
			check(t, (find(ws, "tasks", "id", others) != nil) == (w.ID != crew.ID), "%s and someone else's task", w.Username)
		}
	})

	t.Run("each project lists what the caller's role allows", func(t *testing.T) {
		all := []string{"seeAll", "plan", "tasks", "delete", "milestones", "project", "members", "owners", "archive"}
		want := [][]string{append(slices.Clone(all), "coOwners"), all, all[:7], {"seeAll", "plan"}, {}}
		for i, w := range everyone {
			project := find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "projects", "id", p)
			check(t, field(project, "permissions") != nil && slices.Equal(strs(project, "permissions"), want[i]), "%s: %v", w.Username, project)
		}
		created := h.expect(201, "POST", "/projects", J{"name": "Mine", "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body
		check(t, slices.Equal(strs(created, "permissions"), want[0]), "create: %v", created)
		updated := h.expect(200, "PATCH", "/projects/"+p, J{"version": version(), "location": "Yard"}, manager.cookie).body
		check(t, slices.Equal(strs(updated, "permissions"), all[:7]), "update: %v", updated)
	})

	t.Run("viewers see every milestone, and whether their tasks are blocked", func(t *testing.T) {
		empty := milestone()
		file := h.upload("/milestones/"+empty+"/files", "plan.png", png, primary.cookie)
		check(t, file.status == 201, "upload: %v", file.body)
		mine, before := task(), othersTask()
		linked := h.expect(200, "PATCH", "/tasks/"+mine, J{"version": 1, "predecessorTaskIds": []string{before}}, primary.cookie).body
		check(t, field(linked, "blocked") == true, "the response says blocked: %v", linked)

		ws := h.expect(200, "GET", "/workspace", nil, crew.cookie).body
		check(t, find(ws, "milestones", "id", empty) != nil && find(ws, "milestones", "id", m) != nil, "every milestone: %v", idsOf(ws, "milestones"))
		check(t, find(ws, "files", "id", str(file.body, "id")) == nil, "files on a milestone without their tasks stay hidden")
		h.expect(404, "GET", "/files/"+str(file.body, "id"), nil, crew.cookie)
		got := find(ws, "tasks", "id", mine)
		check(t, field(got, "blocked") == true && len(strs(got, "predecessorTaskIds")) == 0, "blocked by a task the crew can't see: %v", got)

		h.expect(200, "PATCH", "/tasks/"+before, J{"version": 1, "status": "Done"}, primary.cookie)
		got = find(h.expect(200, "GET", "/workspace", nil, crew.cookie).body, "tasks", "id", mine)
		check(t, field(got, "blocked") == false, "unblocked once the predecessor is done: %v", got)
	})

	t.Run("non-members get 404", func(t *testing.T) {
		h.expect(404, "PATCH", "/projects/"+p, J{"version": version(), "name": "Mine"}, outsider.cookie)
		h.expect(404, "POST", "/projects/"+p+"/primary-owner", J{"userId": outsider.ID}, outsider.cookie)
		h.expect(404, "PATCH", "/projects/"+p+"/members/"+planner.ID, J{"role": "member"}, outsider.cookie)
	})

	t.Run("invitations never carry the owner role", func(t *testing.T) {
		h.expect(400, "POST", "/projects/"+p+"/invitations", J{"email": email(), "role": "owner"}, primary.cookie)
	})

	t.Run("a co-owner can step down or leave", func(t *testing.T) {
		w := join(owner)
		h.expect(200, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "manager"}, w.cookie)
		h.expect(403, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "owner"}, w.cookie)
		w = join(owner)
		h.expect(204, "DELETE", "/projects/"+p+"/members/"+w.ID, nil, w.cookie)
		h.expect(404, "GET", "/projects/"+p+"/members", nil, w.cookie)
		w = join(asManager)
		h.expect(403, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "member"}, w.cookie)
	})

	t.Run("the primary owner can't hand the title to a co-owner", func(t *testing.T) {
		h.expect(404, "POST", "/projects/"+p+"/primary-owner", J{"userId": coOwner.ID}, primary.cookie)
		project := find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", p)
		check(t, str(project, "primaryOwnerId") == primary.ID, "still the workspace owner: %v", project)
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
			grant store.Grant
		}{{manager, asManager}, {planner, seesAllPlans}} {
			h.storeJoin(primary.User, id, w.User, w.grant)
		}
		v := num(self, "version")
		h.expect(200, "PATCH", "/projects/"+id, J{"version": v, "location": "North", "leadEmail": primary.Email}, manager.cookie)
		h.expect(403, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": planner.Email}, manager.cookie)
		h.expect(400, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": "not-an-email"}, primary.cookie)
		changed := h.expect(200, "PATCH", "/projects/"+id, J{"version": v + 1, "leadEmail": planner.Email}, primary.cookie).body
		check(t, field(changed, "leadUserId") == nil && roleIn(id, planner.ID) == "member", "the planner is asked first: %v", changed)
		h.acceptMine(planner.cookie)
		changed = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", id)
		check(t, str(changed, "leadUserId") == planner.ID && roleIn(id, planner.ID) == "owner", "the planner became lead and co-owner: %v", changed)
		changed = h.expect(200, "PATCH", "/projects/"+id, J{"version": num(changed, "version"), "leadEmail": manager.Email}, primary.cookie).body
		h.acceptMine(manager.cookie)
		changed = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", id)
		check(t, str(changed, "leadUserId") == manager.ID && roleIn(id, manager.ID) == "owner" && roleIn(id, planner.ID) == "owner", "the previous lead stays a co-owner: %v", changed)
		cleared := h.expect(200, "PATCH", "/projects/"+id, J{"version": num(changed, "version"), "leadEmail": ""}, primary.cookie).body
		check(t, field(cleared, "leadUserId") == nil && str(cleared, "leadName") == "", "lead removed: %v", cleared)
		var audited int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'project.lead'`).Scan(&audited)
		check(t, audited == 6, "lead changes audited: %d", audited)
	})

	t.Run("fieldline workspace set-owner hands every project to someone", func(t *testing.T) {
		create := func(name string) string {
			return str(h.expect(201, "POST", "/projects", J{"name": name, "start": "2026-01-01", "end": "2026-12-31"}, primary.cookie).body, "id")
		}
		id := create("Orphan")
		h.storeJoin(primary.User, id, crew.User, partOnly)
		workspace := primary.Username + " builders"

		w, u, err := h.store.SetWorkspaceOwner(ctx, nil, workspace, crew.Username)
		check(t, err == nil && u.ID == crew.ID && w.OwnerID == crew.ID, "by name: %v", err)
		project := find(h.expect(200, "GET", "/workspace", nil, crew.cookie).body, "projects", "id", id)
		check(t, str(project, "role") == "owner" && str(project, "primaryOwnerId") == crew.ID, "the crew member owns the project: %v", project)
		check(t, roleOf(h, p, crew.ID, crew.cookie) == "owner", "and every other project in the workspace")
		_, _, err = h.store.SetWorkspaceOwner(ctx, nil, w.ID, primary.Email)
		check(t, err == nil, "by id and email: %v", err)
		project = find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", id)
		check(t, str(project, "primaryOwnerId") == primary.ID, "handed back: %v", project)
		check(t, roleOf(h, id, crew.ID, primary.cookie) == "owner", "the previous owner stays a co-owner")
		var audited int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'workspace.owner' AND actor_user_id IS NULL AND workspace_id = ?`, w.ID).Scan(&audited)
		check(t, audited == 2, "owner changes audited: %d", audited)

		h.workspace(outsider.Email, "Twin", 0, 0)
		h.workspace(outsider.Email, "Twin", 0, 0)
		_, _, err = h.store.SetWorkspaceOwner(ctx, nil, "Twin", crew.Username)
		check(t, isStatus(err, 400), "ambiguous name: %v", err)
		_, _, err = h.store.SetWorkspaceOwner(ctx, nil, "Nowhere", crew.Username)
		check(t, isStatus(err, 404), "unknown workspace: %v", err)
		_, _, err = h.store.SetWorkspaceOwner(ctx, nil, w.ID, "nobody")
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
