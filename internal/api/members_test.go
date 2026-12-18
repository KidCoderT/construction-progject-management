package api_test

// Step 4 of docs/build-plan.md: project roles are owner, manager and member.
// A member has two switches: sees the whole project, and plans their own part.
// Milestones can be assigned like tasks, pending assignee ids come from the
// invitation row (finding 9), and status and due changes are recorded.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fieldline/internal/db"
	"fieldline/internal/store"
	"fieldline/internal/telegram"
)

// crew adds a new account to project p as a member with the two switches,
// invited by inviter and accepted in the app.
func (h *harness) crew(p string, inviter person, seesAll, plans bool) person {
	h.t.Helper()
	w := h.newPerson(store.Member)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": w.Email, "role": "member", "seesAll": seesAll, "plans": plans}, inviter.cookie)
	h.acceptMine(w.cookie)
	h.drain()
	return w
}

// drain drops the notices emitted so far.
func (h *harness) drain() {
	for len(h.notices) > 0 {
		<-h.notices
	}
}

// nextNotice waits briefly for the next notice the store emits.
func (h *harness) nextNotice() store.Notice {
	h.t.Helper()
	select {
	case n := <-h.notices:
		return n
	case <-time.After(2 * time.Second):
		h.t.Fatal("no notice")
		return store.Notice{}
	}
}

// version reads the current version of a task or milestone from the owner's workspace.
func (h *harness) version(owner person, kind, id string) float64 {
	h.t.Helper()
	return num(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, kind, "id", id), "version")
}

func (h *harness) milestone(owner person, p, name string, extra ...J) string {
	h.t.Helper()
	body := J{"projectId": p, "name": name, "due": "2026-06-01"}
	for _, e := range extra {
		for k, v := range e {
			body[k] = v
		}
	}
	return str(h.expect(201, "POST", "/milestones", body, owner.cookie).body, "id")
}

func (h *harness) task(owner person, p, m, name string, assignees ...string) string {
	h.t.Helper()
	return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": name, "due": "2026-05-01",
		"assigneeUserIds": append([]string{}, assignees...)}, owner.cookie).body, "id")
}

// oldPendingID is the pending id before step 4: an unsalted hash of the email.
func oldPendingID(email string) string {
	sum := sha256.Sum256([]byte(email))
	return "pending:" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// TestMemberSwitches checks each of the four switch combinations for what a
// member can read, update, plan, and never do.
func TestMemberSwitches(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Switches", J{"location": "North yard"})
	frame, roof := h.milestone(owner, p, "Frame"), h.milestone(owner, p, "Roof")
	for _, c := range []struct{ seesAll, plans bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("sees all %v, plans %v", c.seesAll, c.plans), func(t *testing.T) {
			w := h.crew(p, owner, c.seesAll, c.plans)
			mine, others := h.task(owner, p, frame, "Mine "+w.Username, w.ID), h.task(owner, p, frame, "Others "+w.Username, owner.ID)
			mySub := str(h.expect(201, "POST", "/subtasks", J{"taskId": mine, "name": "Set out", "due": "2026-04-20", "ownerAssigneeId": w.ID}, owner.cookie).body, "id")
			h.drain()
			unless := func(yes bool, ok int) int {
				if yes {
					return ok
				}
				return 403
			}
			v := func(id string) float64 { return h.version(owner, "tasks", id) }

			// Read: every milestone; someone else's work only when they see all.
			ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
			project := find(ws, "projects", "id", p)
			check(t, str(project, "role") == "member" && field(project, "seesAll") == c.seesAll && field(project, "plans") == c.plans, "project: %v", project)
			perms := strs(project, "permissions")
			check(t, slices.Contains(perms, "seeAll") == c.seesAll && slices.Contains(perms, "plan") == c.plans &&
				!slices.Contains(perms, "tasks") && !slices.Contains(perms, "delete") && !slices.Contains(perms, "members"), "permissions: %v", perms)
			check(t, (str(project, "location") == "North yard") == c.seesAll, "project details: %v", project)
			check(t, find(ws, "milestones", "id", frame) != nil && find(ws, "milestones", "id", roof) != nil, "every milestone: %v", idsOf(ws, "milestones"))
			check(t, (find(ws, "tasks", "id", others) != nil) == c.seesAll, "someone else's task: %v", idsOf(ws, "tasks"))
			level := map[bool]string{true: "edit", false: "update"}[c.plans]
			check(t, str(find(ws, "tasks", "id", mine), "access") == level, "their task: %v", find(ws, "tasks", "id", mine))
			check(t, str(find(ws, "subtasks", "id", mySub), "access") == level, "their subtask: %v", find(ws, "subtasks", "id", mySub))
			if c.seesAll {
				check(t, str(find(ws, "tasks", "id", others), "access") == "read", "someone else's task is read-only: %v", find(ws, "tasks", "id", others))
			}
			check(t, field(find(ws, "milestones", "id", frame), "canAddTasks") == c.plans && field(find(ws, "milestones", "id", roof), "canAddTasks") == false,
				"milestones a member may plan in: %v", list(ws, "milestones"))
			h.expect(unless(c.seesAll, 200), "GET", "/projects/"+p+"/members", nil, w.cookie)

			// Update: status, notes and files on their own work.
			h.expect(200, "PATCH", "/tasks/"+mine, J{"version": v(mine), "status": "In progress"}, w.cookie)
			h.expect(200, "PATCH", "/subtasks/"+mySub, J{"version": 1, "status": "Done"}, w.cookie)
			h.expect(201, "POST", "/tasks/"+mine+"/notes", J{"body": "Started"}, w.cookie)
			h.expect(201, "POST", "/subtasks/"+mySub+"/notes", J{"body": "Set out"}, w.cookie)
			check(t, h.upload("/tasks/"+mine+"/files", "site.png", png, w.cookie).status == 201, "photo on their task")

			// Plan: only with the plans switch on.
			h.expect(unless(c.plans, 200), "PATCH", "/tasks/"+mine, J{"version": v(mine), "name": "Renamed " + w.Username, "due": "2026-05-03", "priority": "High"}, w.cookie)
			// A planner links only to tasks they see; to them, others is unknown.
			link := map[bool]int{true: 200, false: 400}[c.seesAll]
			h.expect(unless(c.plans, link), "PATCH", "/tasks/"+mine, J{"version": v(mine), "predecessorTaskIds": []string{others}}, w.cookie)
			h.expect(unless(c.plans, 200), "PATCH", "/subtasks/"+mySub, J{"version": 2, "name": "Set out again", "due": "2026-04-21"}, w.cookie)
			r := h.request("POST", "/subtasks", J{"taskId": mine, "name": "Studs", "due": "2026-04-25"}, w.cookie)
			check(t, r.status == unless(c.plans, 201), "add a subtask: %v", r)
			if r.status == 201 {
				check(t, str(r.body, "ownerAssigneeId") == w.ID, "the subtask is theirs: %v", r.body)
			}
			r = h.request("POST", "/tasks", J{"projectId": p, "milestoneId": frame, "name": "Planned " + w.Username, "due": "2026-05-04"}, w.cookie)
			check(t, r.status == unless(c.plans, 201), "add a task under their milestone: %v", r)
			if r.status == 201 {
				check(t, slices.Equal(strs(r.body, "assigneeUserIds"), []string{w.ID}), "the new task is theirs: %v", r.body)
			}
			h.expect(403, "POST", "/tasks", J{"projectId": p, "milestoneId": roof, "name": "Elsewhere", "due": "2026-05-04"}, w.cookie)
			h.expect(403, "PATCH", "/tasks/"+mine, J{"version": v(mine), "milestoneId": roof}, w.cookie)

			// Never: someone else's task, deletes, assignees, milestones, people.
			h.expect(403, "PATCH", "/tasks/"+others, J{"version": v(others), "status": "Done"}, w.cookie)
			h.expect(403, "POST", "/tasks/"+others+"/notes", J{"body": "Not mine"}, w.cookie)
			check(t, h.upload("/tasks/"+others+"/files", "site.png", png, w.cookie).status == 403, "photo on someone else's task")
			h.expect(403, "POST", "/subtasks", J{"taskId": others, "name": "Not mine", "due": "2026-04-25"}, w.cookie)
			h.expect(403, "PATCH", "/tasks/"+mine, J{"version": v(mine), "assigneeUserIds": []string{w.ID, owner.ID}}, w.cookie)
			h.expect(403, "PATCH", "/subtasks/"+mySub, J{"version": 3, "ownerAssigneeId": owner.ID}, w.cookie)
			h.expect(403, "POST", "/tasks", J{"projectId": p, "milestoneId": frame, "name": "For someone else", "due": "2026-05-04", "assigneeUserIds": []string{owner.ID}}, w.cookie)
			h.expect(403, "DELETE", "/subtasks/"+mySub, nil, w.cookie)
			h.expect(403, "DELETE", "/tasks/"+mine, nil, w.cookie)
			h.expect(403, "POST", "/milestones", J{"projectId": p, "name": "Mine", "due": "2026-06-01"}, w.cookie)
			h.expect(403, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "name": "Mine"}, w.cookie)
			h.expect(403, "DELETE", "/milestones/"+roof, nil, w.cookie)
			check(t, h.upload("/milestones/"+frame+"/files", "plan.png", png, w.cookie).status == 403, "file on a milestone")
			h.expect(403, "POST", "/projects/"+p+"/invitations", J{"email": "x" + w.Email, "role": "member"}, w.cookie)
			h.expect(403, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "member", "seesAll": true, "plans": true}, w.cookie)
			h.expect(403, "PATCH", "/projects/"+p, J{"version": num(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p), "version"), "name": "Mine"}, w.cookie)
		})
	}
}

// TestMilestoneAssignment: a milestone's assignees work on every task under
// it, including tasks added later, and a planning member adds tasks only
// under milestones that are theirs.
func TestMilestoneAssignment(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Milestones", nil)
	manager := h.newPerson(store.Member)
	h.join(p, manager.Email, asManager, owner.cookie, manager.cookie)
	w, planner := h.crew(p, owner, false, false), h.crew(p, owner, false, true)
	frame, roof := h.milestone(owner, p, "Frame"), h.milestone(owner, p, "Roof")
	before, elsewhere := h.task(owner, p, frame, "Before"), h.task(owner, p, roof, "Elsewhere")
	h.drain()

	m := h.expect(200, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "assigneeUserIds": []string{w.ID}}, manager.cookie).body
	check(t, slices.Equal(strs(m, "assigneeUserIds"), []string{w.ID}), "assigned: %v", m)
	n := h.nextNotice()
	check(t, slices.Equal(n.UserIDs, []string{w.ID}) && n.Email && strings.Contains(n.Text, "assigned you to") && strings.Contains(n.Text, "Frame"), "notice: %+v", n)
	h.expect(403, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "assigneeUserIds": []string{w.ID, planner.ID}}, w.cookie)
	after := h.task(owner, p, frame, "After")

	ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
	check(t, sameSet(idsOf(ws, "tasks"), []string{before, after}), "every task under the milestone: %v", idsOf(ws, "tasks"))
	check(t, slices.Equal(strs(find(ws, "milestones", "id", frame), "assigneeUserIds"), []string{w.ID}), "their milestone: %v", find(ws, "milestones", "id", frame))
	for _, id := range []string{before, after} {
		h.expect(200, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "status": "Done"}, w.cookie)
		h.expect(201, "POST", "/tasks/"+id+"/notes", J{"body": "Checked"}, w.cookie)
	}
	h.expect(403, "PATCH", "/tasks/"+elsewhere, J{"version": 1, "status": "Done"}, w.cookie)
	ows := h.expect(200, "GET", "/workspace", nil, owner.cookie).body
	check(t, slices.Equal(strs(find(ows, "milestones", "id", frame), "assigneeUserIds"), []string{w.ID}), "the owner sees the assignee")

	// A milestone created with an assignee; its member plans under it.
	h.drain()
	fitOut := h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Fit-out", "due": "2026-07-01", "assigneeUserIds": []string{planner.ID}}, owner.cookie).body
	check(t, slices.Equal(strs(fitOut, "assigneeUserIds"), []string{planner.ID}), "created with an assignee: %v", fitOut)
	n = h.nextNotice()
	check(t, slices.Equal(n.UserIDs, []string{planner.ID}) && strings.Contains(n.Text, "Fit-out"), "notice: %+v", n)
	planned := h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": str(fitOut, "id"), "name": "Planned", "due": "2026-06-20"}, planner.cookie).body
	check(t, slices.Equal(strs(planned, "assigneeUserIds"), []string{planner.ID}), "assigned to the planner: %v", planned)
	h.expect(403, "POST", "/tasks", J{"projectId": p, "milestoneId": roof, "name": "Not theirs", "due": "2026-06-20"}, planner.cookie)
	id := str(planned, "id")
	// Frame becomes theirs too once it holds one of their tasks, but only
	// owners and managers move a task to another milestone.
	h.expect(200, "PATCH", "/tasks/"+before, J{"version": h.version(owner, "tasks", before), "assigneeUserIds": []string{planner.ID}}, owner.cookie)
	h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": frame, "name": "Also planned", "due": "2026-06-20"}, planner.cookie)
	h.expect(403, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "milestoneId": frame}, planner.cookie)
	h.expect(200, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "milestoneId": str(fitOut, "id"), "name": "Planned, same milestone"}, planner.cookie)
	h.expect(200, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "milestoneId": frame}, manager.cookie)

	// A planning member who sees only their part keeps the links they can't see.
	h.expect(200, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "predecessorTaskIds": []string{elsewhere}}, owner.cookie)
	pws := h.expect(200, "GET", "/workspace", nil, planner.cookie).body
	check(t, len(strs(find(pws, "tasks", "id", id), "predecessorTaskIds")) == 0 && field(find(pws, "tasks", "id", id), "blocked") == true, "a hidden link: %v", find(pws, "tasks", "id", id))
	h.expect(200, "PATCH", "/tasks/"+id, J{"version": h.version(owner, "tasks", id), "name": "Planned, renamed", "predecessorTaskIds": []string{}}, planner.cookie)
	check(t, slices.Equal(strs(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "tasks", "id", id), "predecessorTaskIds"), []string{elsewhere}), "the member's edit dropped a link they can't see")

	// Clearing the assignees takes the milestone's tasks out of the member's part.
	h.expect(200, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "assigneeUserIds": []string{}}, owner.cookie)
	check(t, len(list(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "tasks")) == 0, "nothing left for the member")
	h.expect(403, "PATCH", "/tasks/"+after, J{"version": h.version(owner, "tasks", after), "status": "In progress"}, w.cookie)

	// Removing a member drops their milestone assignments.
	h.expect(200, "PATCH", "/milestones/"+roof, J{"version": h.version(owner, "milestones", roof), "assigneeUserIds": []string{w.ID}}, owner.cookie)
	h.expect(204, "DELETE", "/projects/"+p+"/members/"+w.ID, nil, owner.cookie)
	check(t, len(strs(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "milestones", "id", roof), "assigneeUserIds")) == 0, "removed with the member")
}

// TestCoOwners: only the primary owner makes or removes co-owners, including
// by naming someone else as lead. A co-owner may still step down or leave.
func TestCoOwners(t *testing.T) {
	h := newHarness(t)
	primary := h.newClient()
	p := h.project(primary, "Owners", nil)
	add := func(g store.Grant) person {
		w := h.newPerson(store.Member)
		h.join(p, w.Email, g, primary.cookie, w.cookie)
		return w
	}
	setRole := func(target person, body J, actor person) resp {
		return h.request("PATCH", "/projects/"+p+"/members/"+target.ID, body, actor.cookie)
	}
	coOwner, other, second := add(asManager), add(asManager), add(asManager)
	check(t, setRole(coOwner, J{"role": "owner"}, primary).status == 200, "the primary owner makes a co-owner")
	check(t, setRole(other, J{"role": "owner"}, coOwner).status == 403, "a co-owner makes a co-owner")
	check(t, setRole(second, J{"role": "owner"}, primary).status == 200, "a second co-owner")
	check(t, setRole(second, J{"role": "manager"}, coOwner).status == 403, "a co-owner demotes a co-owner")
	check(t, h.request("DELETE", "/projects/"+p+"/members/"+second.ID, nil, coOwner.cookie).status == 403, "a co-owner removes a co-owner")
	check(t, h.request("DELETE", "/projects/"+p+"/members/"+second.ID, nil, primary.cookie).status == 204, "the primary owner removes a co-owner")
	member := h.crew(p, primary, true, true)
	check(t, setRole(member, J{"role": "owner"}, coOwner).status == 403, "a co-owner promotes a member to owner")
	check(t, setRole(other, J{"role": "member", "seesAll": true, "plans": false}, coOwner).status == 200, "a co-owner still changes managers")

	version := func() float64 {
		return num(find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", p), "version")
	}
	check(t, h.request("PATCH", "/projects/"+p, J{"version": version(), "leadEmail": member.Email}, coOwner.cookie).status == 403, "a co-owner names someone else as lead")
	check(t, h.request("PATCH", "/projects/"+p, J{"version": version(), "leadEmail": coOwner.Email}, coOwner.cookie).status == 200, "a co-owner names themselves")
	check(t, h.request("PATCH", "/projects/"+p, J{"version": version(), "leadEmail": member.Email}, primary.cookie).status == 200, "the primary owner names someone else")
	check(t, setRole(coOwner, J{"role": "manager"}, coOwner).status == 200, "a co-owner steps down")
	perms := strs(find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", p), "permissions")
	check(t, slices.Contains(perms, "coOwners"), "the primary owner's permissions: %v", perms)
	check(t, !slices.Contains(strs(find(h.expect(200, "GET", "/workspace", nil, other.cookie).body, "projects", "id", p), "permissions"), "coOwners"), "nobody else's")
}

// TestInvitationGrant: an invitation carries the role and both switches, and
// they apply when it is accepted. Managers change a member's switches later.
func TestInvitationGrant(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Grants", nil)
	manager := h.newPerson(store.Member)
	h.join(p, manager.Email, asManager, owner.cookie, manager.cookie)
	grantOf := func(v any) [3]any { return [3]any{str(v, "role"), field(v, "seesAll"), field(v, "plans")} }

	w := h.newPerson(store.Member)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": w.Email, "role": "member", "seesAll": true, "plans": false}, manager.cookie)
	inv := find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", w.Email)
	check(t, grantOf(inv) == [3]any{"member", true, false}, "invitation: %v", inv)
	h.acceptMine(w.cookie)
	check(t, grantOf(find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "projects", "id", p)) == [3]any{"member", true, false}, "accepted in the app")
	check(t, grantOf(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "members", "userId", w.ID)) == [3]any{"member", true, false}, "people list")

	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": "new.member@example.test", "role": "member", "seesAll": false, "plans": true}, owner.cookie)
	r := h.accept(h.inviteToken("new.member@example.test"), "New Member", "newmember")
	check(t, r.status == 200, "sign up: %v", r)
	check(t, grantOf(find(h.expect(200, "GET", "/workspace", nil, r.cookie).body, "projects", "id", p)) == [3]any{"member", false, true}, "accepted through the sign-up link")

	changed := h.expect(200, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "member", "seesAll": false, "plans": true}, manager.cookie).body
	check(t, grantOf(changed) == [3]any{"member", false, true}, "changed: %v", changed)
	check(t, grantOf(find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "projects", "id", p)) == [3]any{"member", false, true}, "the member's view follows")
	var audited int
	h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'member.role' AND project_id = ?`, p).Scan(&audited)
	check(t, audited == 1, "switch change audited: %d", audited)

	for _, role := range []string{"editor", "viewer", "owner", "boss"} {
		h.expect(400, "POST", "/projects/"+p+"/invitations", J{"email": role + "@example.test", "role": role}, owner.cookie)
	}
	h.expect(400, "PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "viewer"}, owner.cookie)
	h.expect(403, "POST", "/projects/"+p+"/invitations", J{"email": "boss@example.test", "role": "manager"}, manager.cookie)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": "boss@example.test", "role": "manager"}, owner.cookie)
}

// TestPendingMilestoneAssignments: a milestone assigned to an invited email
// moves to the person on accept, and goes on revoke and decline.
func TestPendingMilestoneAssignments(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Pending", nil)
	frame := h.milestone(owner, p, "Frame")
	task := h.task(owner, p, frame, "Walls")
	pendingIDOf := func(email string) string {
		return str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", email), "assigneeId")
	}
	assign := func(ids ...string) any {
		return h.expect(200, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "assigneeUserIds": append([]string{}, ids...)}, owner.cookie).body
	}
	count := func(table string) (n int) {
		h.db.R.QueryRow(`SELECT count(*) FROM `+table+` WHERE milestone_id = ?`, frame).Scan(&n)
		return n
	}

	token, _ := h.invite(p, "future@example.test", partOnly, owner.cookie)
	future := pendingIDOf("future@example.test")
	check(t, slices.Equal(strs(assign(future), "assigneeUserIds"), []string{future}), "assigned before sign-up")
	r := h.accept(token, "Future", "future1")
	check(t, r.status == 200, "accept: %v", r)
	ws := h.expect(200, "GET", "/workspace", nil, r.cookie).body
	userID := str(field(h.expect(200, "GET", "/session", nil, r.cookie).body, "user"), "id")
	check(t, slices.Equal(strs(find(ws, "milestones", "id", frame), "assigneeUserIds"), []string{userID}), "moved to the person: %v", find(ws, "milestones", "id", frame))
	check(t, slices.Equal(idsOf(ws, "tasks"), []string{task}), "their part: %v", idsOf(ws, "tasks"))
	check(t, count("pending_milestone_assignments") == 0 && count("milestone_assignments") == 1, "pending rows moved")

	_, revoked := h.invite(p, "gone@example.test", partOnly, owner.cookie)
	assign(userID, pendingIDOf("gone@example.test"))
	h.expect(204, "DELETE", "/projects/"+p+"/invitations/"+revoked, nil, owner.cookie)
	check(t, slices.Equal(strs(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "milestones", "id", frame), "assigneeUserIds"), []string{userID}), "revoking drops it")

	x := h.newPerson(store.Member)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": x.Email, "role": "member"}, owner.cookie)
	assign(userID, pendingIDOf(x.Email))
	mine := list(h.expect(200, "GET", "/invitations/mine", nil, x.cookie).body, "invitations")
	h.expect(204, "POST", "/invitations/"+str(mine[0], "id")+"/decline", nil, x.cookie)
	check(t, slices.Equal(strs(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "milestones", "id", frame), "assigneeUserIds"), []string{userID}), "declining drops it")
	check(t, count("pending_milestone_assignments") == 0, "no pending rows left")
}

// TestPendingIDs is finding 9: a pending assignee id must not be derivable
// from the invited email, and must differ between projects. Work assigned
// to an invitation that expires and is reissued still carries over.
func TestPendingIDs(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	pA, pB := h.project(owner, "Hash A", nil), h.project(owner, "Hash B", nil)
	const secret = "rival.bidder@competitor.test"
	pendingID := func(p string) string {
		return str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", secret), "assigneeId")
	}
	h.expect(204, "POST", "/projects/"+pA+"/invitations", J{"email": secret, "role": "member"}, owner.cookie)
	h.expect(204, "POST", "/projects/"+pB+"/invitations", J{"email": secret, "role": "member"}, owner.cookie)
	h.inviteToken(secret) // both sign-up mails are read, so the reissued link is the next one
	h.inviteToken(secret)
	idA, idB := pendingID(pA), pendingID(pB)
	check(t, strings.HasPrefix(idA, "pending:") && strings.HasPrefix(idB, "pending:") && idA != idB, "one email, two projects: %q %q", idA, idB)
	check(t, idA != oldPendingID(secret) && idB != oldPendingID(secret), "the id is the hash of the email")

	// The review's repro: a member who sees a pending subtask owner can't
	// confirm a guessed address offline.
	w := h.crew(pA, owner, false, false)
	m := h.milestone(owner, pA, "M")
	task := h.task(owner, pA, m, "T", w.ID, idA)
	sub := str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "S", "due": "2026-05-01", "ownerAssigneeId": idA}, owner.cookie).body, "id")
	h.expect(403, "GET", "/projects/"+pA+"/members", nil, w.cookie)
	seen := str(find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "subtasks", "id", sub), "ownerAssigneeId")
	check(t, seen != oldPendingID(secret), "the member confirms the invited address from %q", seen)

	// Expiry and reissue keep the id and the work: task, subtask and milestone.
	h.expect(200, "PATCH", "/milestones/"+m, J{"version": h.version(owner, "milestones", m), "assigneeUserIds": []string{idA}}, owner.cookie)
	h.sql(`UPDATE invitations SET expires_at = ? WHERE project_id = ? AND email = ?`, db.Time(time.Now().Add(-time.Second)), pA, secret)
	token, _ := h.invite(pA, secret, partOnly, owner.cookie)
	check(t, pendingID(pA) == idA, "the reissued invitation keeps the id: %q", pendingID(pA))
	r := h.accept(token, "Rival", "rival")
	check(t, r.status == 200, "accept: %v", r)
	userID := str(field(h.expect(200, "GET", "/session", nil, r.cookie).body, "user"), "id")
	ows := h.expect(200, "GET", "/workspace", nil, owner.cookie).body
	check(t, sameSet(strs(find(ows, "tasks", "id", task), "assigneeUserIds"), []string{w.ID, userID}), "task: %v", find(ows, "tasks", "id", task))
	check(t, str(find(ows, "subtasks", "id", sub), "ownerAssigneeId") == userID, "subtask: %v", find(ows, "subtasks", "id", sub))
	check(t, slices.Equal(strs(find(ows, "milestones", "id", m), "assigneeUserIds"), []string{userID}), "milestone: %v", find(ows, "milestones", "id", m))
	check(t, pendingID(pB) == idB, "the other project's invitation is untouched")
}

// TestTaskEvents: each change of a task's status or due date is recorded in
// the same transaction, with who made it and through what; nothing else is.
func TestTaskEvents(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := h.newClient()
	p := h.project(owner, "History", nil)
	m := h.milestone(owner, p, "Frame")
	w := h.crew(p, owner, false, false)
	task := h.task(owner, p, m, "Pour slab", w.ID)
	events := func() []string {
		t.Helper()
		rows, err := h.db.R.Query(`SELECT kind, coalesce(old, ''), coalesce(new, ''), coalesce(user_id, ''), via, project_id, at FROM task_events WHERE task_id = ? ORDER BY id`, task)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var kind, old, new, user, via, project, at string
			if err := rows.Scan(&kind, &old, &new, &user, &via, &project, &at); err != nil {
				t.Fatal(err)
			}
			check(t, project == p && at != "", "event row: %s %s", project, at)
			who := map[string]string{w.ID: "member", owner.ID: "owner"}[user]
			out = append(out, fmt.Sprintf("%s %s→%s %s %s", kind, old, new, who, via))
		}
		return out
	}
	want := []string{}
	expectEvents := func(more ...string) {
		t.Helper()
		want = append(want, more...)
		got := events()
		check(t, slices.Equal(got, want), "events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	v := func() float64 { return h.version(owner, "tasks", task) }
	expectEvents() // creating a task records nothing

	h.expect(200, "PATCH", "/tasks/"+task, J{"version": v(), "status": "In progress"}, w.cookie)
	expectEvents("status Not started→In progress member app")
	h.expect(200, "PATCH", "/tasks/"+task, J{"version": v(), "name": "Pour the slab", "priority": "High", "owner": "Concrete", "status": "In progress"}, owner.cookie)
	expectEvents()
	h.expect(200, "PATCH", "/tasks/"+task, J{"version": v(), "due": "2026-05-10"}, owner.cookie)
	expectEvents("due 2026-05-01→2026-05-10 owner app")
	sub := h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "Cure", "due": "2026-05-20", "ownerAssigneeId": w.ID}, owner.cookie).body
	expectEvents("due 2026-05-10→2026-05-20 owner app")
	h.expect(200, "PATCH", "/subtasks/"+str(sub, "id"), J{"version": num(sub, "version"), "status": "Done"}, w.cookie)
	expectEvents() // a subtask's status isn't the task's
	h.expect(204, "DELETE", "/subtasks/"+str(sub, "id"), nil, owner.cookie)
	expectEvents("due 2026-05-20→2026-05-10 owner app")

	// Through Telegram.
	bot := &telegram.Client{Store: h.store}
	code := str(h.expect(200, "POST", "/telegram/link", nil, w.cookie).body, "code")
	var msg telegram.Message
	msg.Chat.ID, msg.Chat.Type, msg.Text = 404, "private", code
	check(t, strings.HasPrefix(bot.Reply(ctx, msg), "Connected"), "linked")
	msg.Text = "/done Pour the slab"
	check(t, bot.Reply(ctx, msg) == "✅ Pour the slab is done", "/done")
	expectEvents("status In progress→Done member telegram")
	h.expect(200, "PATCH", "/tasks/"+task, J{"version": v(), "status": "Done"}, owner.cookie)
	expectEvents() // still Done

	h.expect(204, "DELETE", "/tasks/"+task, nil, owner.cookie)
	var left int
	h.db.R.QueryRow(`SELECT count(*) FROM task_events WHERE task_id = ?`, task).Scan(&left)
	check(t, left == 0, "events outlive their task: %d", left)
}

// TestMembersMigration applies 0003 to data written under the old roles:
// editors become members with both switches on, viewers with both off, for
// memberships and invitations alike.
func TestMembersMigration(t *testing.T) {
	d := emptyDatabase(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Apply the migrations before step 4: pretend 0003 already ran.
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`)
	exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (3, ?)`, db.Now())
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	for _, u := range []string{"own", "man", "ed", "vee", "x"} {
		exec(`INSERT INTO users (id, email, username, name, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?, 'x', ?, ?)`, u, u+"@example.test", u, u, now, now)
	}
	exec(`INSERT INTO workspaces (id, name, owner_user_id, created_at) VALUES ('w', 'W', 'own', ?)`, now)
	exec(`INSERT INTO projects (id, workspace_id, name, start_date, end_date, primary_owner_id, created_at, updated_at) VALUES ('p', 'w', 'P', '2026-01-01', '2026-12-31', 'own', ?, ?)`, now, now)
	for user, role := range map[string]string{"own": "owner", "man": "manager", "ed": "editor", "vee": "viewer"} {
		exec(`INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES ('p', ?, ?, ?)`, user, role, now)
	}
	for email, role := range map[string]string{"new.ed@example.test": "editor", "new.vee@example.test": "viewer", "new.man@example.test": "manager"} {
		exec(`INSERT INTO invitations (id, project_id, email, role, token_hash, expires_at, created_at) VALUES (?, 'p', ?, ?, ?, '2099-01-01T00:00:00Z', ?)`, db.NewID(), email, role, db.NewID(), now)
	}
	exec(`INSERT INTO milestones (id, project_id, name, due, created_at, updated_at) VALUES ('m', 'p', 'M', '2026-06-01', ?, ?)`, now, now)
	exec(`INSERT INTO tasks (id, project_id, milestone_id, name, due, created_at, updated_at) VALUES ('t', 'p', 'm', 'T', '2026-05-01', ?, ?)`, now, now)
	exec(`INSERT INTO subtasks (id, project_id, task_id, name, owner_assignee_id, created_at, updated_at) VALUES ('s', 'p', 't', 'S', ?, ?, ?)`, oldPendingID("new.vee@example.test"), now, now)

	exec(`DELETE FROM schema_migrations WHERE version = 3`)
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	grant := func(query, key string) string {
		t.Helper()
		var role string
		var seesAll, plans bool
		if err := d.QueryRowContext(ctx, query, key).Scan(&role, &seesAll, &plans); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %v %v", role, seesAll, plans)
	}
	for user, want := range map[string]string{"own": "owner", "man": "manager", "ed": "member true true", "vee": "member false false"} {
		got := grant(`SELECT role, sees_all, plans FROM project_memberships WHERE user_id = ?`, user)
		check(t, got == want || strings.HasPrefix(got, want+" "), "membership %s: %s, want %s", user, got, want)
	}
	for email, want := range map[string]string{"new.ed@example.test": "member true true", "new.vee@example.test": "member false false", "new.man@example.test": "manager"} {
		got := grant(`SELECT role, sees_all, plans FROM invitations WHERE email = ?`, email)
		check(t, got == want || strings.HasPrefix(got, want+" "), "invitation %s: %s, want %s", email, got, want)
	}
	var pending, owner string
	d.QueryRowContext(ctx, `SELECT assignee_id FROM invitations WHERE email = 'new.vee@example.test'`).Scan(&pending)
	d.QueryRowContext(ctx, `SELECT owner_assignee_id FROM subtasks WHERE id = 's'`).Scan(&owner)
	check(t, strings.HasPrefix(pending, "pending:") && pending != oldPendingID("new.vee@example.test") && owner == pending, "pending id %q, subtask owner %q", pending, owner)
	_, err := d.ExecContext(ctx, `INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES ('p', 'x', 'editor', ?)`, now)
	check(t, err != nil, "the old roles are refused")
}

// TestSubtaskHolderDoesNotPlan: a task held only through a subtask the member
// owns is theirs to see and update, never to plan, even with plans on, and no
// member moves a task to another milestone.
func TestSubtaskHolderDoesNotPlan(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Move", nil)
	frame, roof := h.milestone(owner, p, "Frame"), h.milestone(owner, p, "Roof")
	alice, bob := h.crew(p, owner, false, false), h.crew(p, owner, false, false)
	w := h.crew(p, owner, false, true)
	h.expect(200, "PATCH", "/milestones/"+frame, J{"version": h.version(owner, "milestones", frame), "assigneeUserIds": []string{alice.ID}}, owner.cookie)
	h.expect(200, "PATCH", "/milestones/"+roof, J{"version": h.version(owner, "milestones", roof), "assigneeUserIds": []string{w.ID}}, owner.cookie)
	task := h.task(owner, p, frame, "Bob's walls", bob.ID)
	s1 := str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "W's bit", "due": "2026-04-20", "ownerAssigneeId": w.ID}, owner.cookie).body, "id")
	s2 := str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "Bob's bit", "due": "2026-04-21", "ownerAssigneeId": bob.ID}, owner.cookie).body, "id")
	v := func() float64 { return h.version(owner, "tasks", task) }

	ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
	check(t, str(find(ws, "tasks", "id", task), "access") == "update", "a task held through a subtask: %v", find(ws, "tasks", "id", task))
	check(t, str(find(ws, "subtasks", "id", s1), "access") == "edit", "their own subtask: %v", find(ws, "subtasks", "id", s1))
	check(t, find(ws, "subtasks", "id", s2) == nil, "a sibling subtask stays hidden")

	h.expect(403, "PATCH", "/tasks/"+task, J{"version": v(), "milestoneId": roof}, w.cookie)
	h.expect(403, "PATCH", "/tasks/"+task, J{"version": v(), "name": "Renamed"}, w.cookie)
	h.expect(403, "PATCH", "/tasks/"+task, J{"version": v(), "predecessorTaskIds": []string{}}, w.cookie)
	h.expect(403, "POST", "/subtasks", J{"taskId": task, "name": "More", "due": "2026-04-22"}, w.cookie)
	h.expect(403, "PATCH", "/subtasks/"+s2, J{"version": 1, "name": "W renamed Bob's bit"}, w.cookie)
	h.expect(403, "PATCH", "/subtasks/"+s2, J{"version": 1, "status": "Done"}, w.cookie)
	h.expect(200, "PATCH", "/tasks/"+task, J{"version": v(), "status": "In progress"}, w.cookie)
	h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "Started my bit"}, w.cookie)
	h.expect(200, "PATCH", "/subtasks/"+s1, J{"version": 1, "name": "W's bit, renamed", "status": "Done"}, w.cookie)
	check(t, find(h.expect(200, "GET", "/workspace", nil, alice.cookie).body, "tasks", "id", task) != nil, "the task stays in Alice's part")

	// Even a task directly theirs stays under its milestone.
	mine := h.task(owner, p, roof, "Mine", w.ID)
	h.expect(403, "PATCH", "/tasks/"+mine, J{"version": h.version(owner, "tasks", mine), "milestoneId": frame}, w.cookie)
	h.expect(200, "PATCH", "/tasks/"+mine, J{"version": h.version(owner, "tasks", mine), "milestoneId": roof, "name": "Mine, renamed"}, w.cookie)
}

// TestAuthorDeletesOnlyInPart: a member deletes their own note or file only
// while its task is in their part.
func TestAuthorDeletesOnlyInPart(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Authors", nil)
	m := h.milestone(owner, p, "Frame")
	w := h.crew(p, owner, false, false)
	task := h.task(owner, p, m, "Pour", w.ID)
	note := func() string {
		return str(h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "Poured"}, w.cookie).body, "id")
	}
	file := func() string { return str(h.upload("/tasks/"+task+"/files", "site.png", png, w.cookie).body, "id") }
	h.expect(204, "DELETE", "/notes/"+note(), nil, w.cookie)
	h.expect(204, "DELETE", "/files/"+file(), nil, w.cookie)

	n, f := note(), file()
	h.expect(200, "PATCH", "/tasks/"+task, J{"version": h.version(owner, "tasks", task), "assigneeUserIds": []string{owner.ID}}, owner.cookie)
	check(t, find(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "tasks", "id", task) == nil, "setup: the task is out of W's part")
	h.expect(403, "POST", "/tasks/"+task+"/notes", J{"body": "more"}, w.cookie)
	h.expect(403, "DELETE", "/notes/"+n, nil, w.cookie)
	h.expect(403, "DELETE", "/files/"+f, nil, w.cookie)
	var deleted int
	h.db.R.QueryRow(`SELECT count(*) FROM notes WHERE id = ? AND deleted_at IS NOT NULL`, n).Scan(&deleted)
	check(t, deleted == 0, "the note was deleted")
}

// TestUnblockedNoticeNamesOnlyTheNextTask: "can start" never names the
// finished predecessor, which its reader may not see.
func TestUnblockedNoticeNamesOnlyTheNextTask(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Notices", nil)
	m := h.milestone(owner, p, "Frame")
	w := h.crew(p, owner, false, false)
	hidden := h.task(owner, p, m, "Secret demolition of unit 4", owner.ID)
	mine := h.task(owner, p, m, "Paint unit 5", w.ID)
	h.expect(200, "PATCH", "/tasks/"+mine, J{"version": h.version(owner, "tasks", mine), "predecessorTaskIds": []string{hidden}}, owner.cookie)
	h.drain()
	h.expect(200, "PATCH", "/tasks/"+hidden, J{"version": h.version(owner, "tasks", hidden), "status": "Done"}, owner.cookie)
	for {
		if n := h.nextNotice(); slices.Contains(n.UserIDs, w.ID) {
			check(t, n.Text == "🔓 Paint unit 5 can start: everything before it is done\nNotices\n"+h.origin+"/projects/", "notice to W: %q", n.Text)
			return
		}
	}
}

// TestHiddenPredecessorIDs: a member who sees only their part gets only the
// links they can see, in every response, and links only to tasks they see.
func TestHiddenPredecessorIDs(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Links", nil)
	m := h.milestone(owner, p, "Frame")
	w := h.crew(p, owner, false, true)
	hidden := h.task(owner, p, m, "Hidden", owner.ID)
	mine := h.task(owner, p, m, "Mine", w.ID)
	v := func() float64 { return h.version(owner, "tasks", mine) }
	r := h.expect(200, "PATCH", "/tasks/"+mine, J{"version": v(), "predecessorTaskIds": []string{hidden}}, owner.cookie)
	check(t, slices.Equal(strs(r.body, "predecessorTaskIds"), []string{hidden}), "the owner sees the link: %v", r.body)

	r = h.expect(200, "PATCH", "/tasks/"+mine, J{"version": v(), "status": "In progress"}, w.cookie)
	check(t, len(strs(r.body, "predecessorTaskIds")) == 0 && field(r.body, "blocked") == true, "W's PATCH response: %v", r.body)
	h.expect(400, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Probe", "due": "2026-05-01", "predecessorTaskIds": []string{hidden}}, w.cookie)
	h.expect(400, "PATCH", "/tasks/"+mine, J{"version": v(), "predecessorTaskIds": []string{hidden}}, w.cookie)
	r = h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "After mine", "due": "2026-05-01", "predecessorTaskIds": []string{mine}}, w.cookie)
	check(t, slices.Equal(strs(r.body, "predecessorTaskIds"), []string{mine}), "a link they see: %v", r.body)
	r = h.expect(200, "PATCH", "/tasks/"+mine, J{"version": v(), "predecessorTaskIds": []string{}}, w.cookie)
	check(t, len(strs(r.body, "predecessorTaskIds")) == 0, "W's PATCH response: %v", r.body)
	check(t, slices.Equal(strs(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "tasks", "id", mine), "predecessorTaskIds"), []string{hidden}), "W's edit kept the hidden link")
}

// TestPlansOffWorksEverySubtaskOfTheirTask: a member changes the status of
// every subtask under a task directly theirs, whoever owns it, but not under
// a task they hold only through a subtask.
func TestPlansOffWorksEverySubtaskOfTheirTask(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Subtasks", nil)
	m := h.milestone(owner, p, "Frame")
	w := h.crew(p, owner, false, false)
	subtask := func(task, name, ownerID string) string {
		return str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": name, "due": "2026-04-20", "ownerAssigneeId": ownerID}, owner.cookie).body, "id")
	}
	theirs := subtask(h.task(owner, p, m, "Walls", w.ID), "Owner's check", owner.ID)
	h.expect(200, "PATCH", "/subtasks/"+theirs, J{"version": 1, "status": "Done"}, w.cookie)
	h.expect(403, "PATCH", "/subtasks/"+theirs, J{"version": 2, "name": "Renamed"}, w.cookie)

	held := h.task(owner, p, m, "Roof", owner.ID)
	own, sibling := subtask(held, "W's bit", w.ID), subtask(held, "Owner's bit", owner.ID)
	h.expect(200, "PATCH", "/subtasks/"+own, J{"version": 1, "status": "Done"}, w.cookie)
	h.expect(403, "PATCH", "/subtasks/"+sibling, J{"version": 1, "status": "Done"}, w.cookie)
}

// TestInviteRevokedWithInviter: lowering someone's role, removing them, or
// their leaving revokes the invitations they sent there, as by hand.
func TestInviteRevokedWithInviter(t *testing.T) {
	h := newHarness(t)
	primary := h.newClient()
	p := h.project(primary, "Inviter", nil)
	m := h.milestone(primary, p, "Frame")
	coOwner := func() person {
		co := h.newPerson(store.Member)
		h.join(p, co.Email, asManager, primary.cookie, co.cookie)
		h.expect(200, "PATCH", "/projects/"+p+"/members/"+co.ID, J{"role": "owner"}, primary.cookie)
		return co
	}
	invite := func(by person, role string) person {
		x := h.newPerson(store.Member)
		h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": x.Email, "role": role}, by.cookie)
		return x
	}
	open := func(x person) int {
		return len(list(h.expect(200, "GET", "/invitations/mine", nil, x.cookie).body, "invitations"))
	}

	// Demoted: the invitation and the work held for it go, audited.
	co := coOwner()
	x, kept := invite(co, "manager"), invite(primary, "member")
	pending := str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, primary.cookie).body, "invitations", "email", x.Email), "assigneeId")
	h.task(primary, p, m, "For X", pending)
	h.expect(200, "PATCH", "/projects/"+p+"/members/"+co.ID, J{"role": "member"}, primary.cookie)
	check(t, open(x) == 0 && open(kept) == 1, "after the demotion: x %d, kept %d", open(x), open(kept))
	var held int
	h.db.R.QueryRow(`SELECT count(*) FROM pending_task_assignments WHERE project_id = ?`, p).Scan(&held)
	check(t, held == 0, "pending work left: %d", held)
	check(t, len(h.audits(`action = 'invite.revoke' AND actor_user_id = '`+primary.ID+`' AND summary LIKE '%`+x.Email+`%'`)) == 1, "audited")

	// Raised: nothing goes.
	h.expect(200, "PATCH", "/projects/"+p+"/members/"+co.ID, J{"role": "manager"}, primary.cookie)
	y := invite(co, "member")
	h.expect(200, "PATCH", "/projects/"+p+"/members/"+co.ID, J{"role": "owner"}, primary.cookie)
	check(t, open(y) == 1, "a raise kept the invitation")

	// Leaving, and being removed.
	h.expect(204, "DELETE", "/projects/"+p+"/members/"+co.ID, nil, co.cookie)
	check(t, open(y) == 0, "the invitation outlived its inviter's leaving")
	co = coOwner()
	z := invite(co, "member")
	h.expect(204, "DELETE", "/projects/"+p+"/members/"+co.ID, nil, primary.cookie)
	check(t, open(z) == 0, "the invitation outlived its inviter's removal")
}

// TestOnlyPrimaryRevokesOwnerInvite: an owner (lead) invitation makes a
// co-owner, so only the primary owner withdraws it.
func TestOnlyPrimaryRevokesOwnerInvite(t *testing.T) {
	h := newHarness(t)
	primary := h.newClient()
	p := h.project(primary, "Lead", nil)
	co := h.newPerson(store.Member)
	h.join(p, co.Email, asManager, primary.cookie, co.cookie)
	h.expect(200, "PATCH", "/projects/"+p+"/members/"+co.ID, J{"role": "owner"}, primary.cookie)
	version := func() float64 {
		return num(find(h.expect(200, "GET", "/workspace", nil, primary.cookie).body, "projects", "id", p), "version")
	}
	h.expect(200, "PATCH", "/projects/"+p, J{"version": version(), "leadEmail": "new.lead@example.test"}, primary.cookie)
	invites := func() []any {
		return list(h.expect(200, "GET", "/projects/"+p+"/members", nil, co.cookie).body, "invitations")
	}
	inv := str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, co.cookie).body, "invitations", "email", "new.lead@example.test"), "id")
	h.expect(403, "DELETE", "/projects/"+p+"/invitations/"+inv, nil, co.cookie)
	// Nor by changing the lead, which withdraws it.
	h.expect(403, "PATCH", "/projects/"+p, J{"version": version(), "leadEmail": ""}, co.cookie)
	h.expect(403, "PATCH", "/projects/"+p, J{"version": version(), "leadEmail": co.Email}, co.cookie)
	check(t, len(invites()) == 1, "the invitation went: %v", invites())
	h.expect(204, "DELETE", "/projects/"+p+"/invitations/"+inv, nil, primary.cookie)
	// With none pending, a co-owner names themselves lead.
	h.expect(200, "PATCH", "/projects/"+p, J{"version": version(), "leadEmail": co.Email}, co.cookie)
}

// TestMilestoneFilesFollowPart: a member who sees only their part reads the
// files of a milestone holding work in their part, and no other milestone's.
func TestMilestoneFilesFollowPart(t *testing.T) {
	h := newHarness(t)
	owner := h.newClient()
	p := h.project(owner, "Plans", nil)
	frame, roof := h.milestone(owner, p, "Frame"), h.milestone(owner, p, "Roof")
	w := h.crew(p, owner, false, false)
	h.task(owner, p, frame, "Mine", w.ID)
	h.task(owner, p, roof, "Not mine", owner.ID)
	ours := str(h.upload("/milestones/"+frame+"/files", "site-plan.png", png, owner.cookie).body, "id")
	other := str(h.upload("/milestones/"+roof+"/files", "roof-plan.png", png, owner.cookie).body, "id")
	ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
	check(t, find(ws, "files", "id", ours) != nil && find(ws, "files", "id", other) == nil, "milestone files: %v", list(ws, "files"))
	h.expect(200, "GET", "/files/"+ours, nil, w.cookie)
	h.expect(404, "GET", "/files/"+other, nil, w.cookie)
}

// TestMemberAttacksHold: probes a member might try, each refused without
// telling them anything, and concurrent identical updates recorded once.
func TestMemberAttacksHold(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := h.newClient()
	p, q := h.project(owner, "Holds", nil), h.project(owner, "Other", nil)
	m, mq := h.milestone(owner, p, "Frame"), h.milestone(owner, q, "Elsewhere")
	w := h.crew(p, owner, false, true)
	manager := h.newPerson(store.Member)
	h.join(p, manager.Email, asManager, owner.cookie, manager.cookie)
	h.expect(200, "PATCH", "/milestones/"+m, J{"version": h.version(owner, "milestones", m), "assigneeUserIds": []string{w.ID}}, owner.cookie)
	hiddenM := h.milestone(owner, p, "Hidden")
	hidden := h.task(owner, p, hiddenM, "Hidden task", owner.ID)

	// Version conflicts on a hidden task: 403 before the version check.
	check(t, h.request("PATCH", "/tasks/"+hidden, J{"version": 99, "status": "Done"}, w.cookie).status == 403, "version oracle")
	// Cross-project milestone; moving into a hidden milestone.
	check(t, h.request("POST", "/tasks", J{"projectId": p, "milestoneId": mq, "name": "X", "due": "2026-05-01"}, w.cookie).status == 400, "other project's milestone")
	check(t, h.request("POST", "/tasks", J{"projectId": q, "milestoneId": mq, "name": "X", "due": "2026-05-01"}, w.cookie).status == 404, "other project")
	mine := h.task(owner, p, m, "Mine", w.ID)
	check(t, h.request("PATCH", "/tasks/"+mine, J{"version": h.version(owner, "tasks", mine), "milestoneId": hiddenM}, w.cookie).status == 403, "move to another milestone")
	check(t, h.request("POST", "/subtasks", J{"taskId": hidden, "name": "S", "due": "2026-05-01"}, w.cookie).status == 403, "subtask on hidden task")
	check(t, h.request("PATCH", "/tasks/"+mine, J{"version": h.version(owner, "tasks", mine), "assigneeUserIds": []string{w.ID}}, w.cookie).status == 403, "assignees")
	// Self-promotion and a manager making a manager.
	check(t, h.request("PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "member", "seesAll": true, "plans": true}, w.cookie).status == 403, "member self")
	check(t, h.request("PATCH", "/projects/"+p+"/members/"+manager.ID, J{"role": "owner"}, manager.cookie).status == 403, "manager self")
	check(t, h.request("PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": "manager"}, manager.cookie).status == 403, "manager makes manager")
	check(t, h.request("PATCH", "/projects/"+p+"/members/"+owner.ID, J{"role": "member"}, manager.cookie).status == 409, "primary owner")
	for _, role := range []string{"viewer", "editor"} {
		check(t, h.request("PATCH", "/projects/"+p+"/members/"+w.ID, J{"role": role}, owner.cookie).status == 400, "set %s", role)
	}
	// A pending id from another project.
	h.expect(204, "POST", "/projects/"+q+"/invitations", J{"email": "pend@example.test", "role": "member"}, owner.cookie)
	pid := str(find(h.expect(200, "GET", "/projects/"+q+"/members", nil, owner.cookie).body, "invitations", "email", "pend@example.test"), "assigneeId")
	check(t, h.request("POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "X", "due": "2026-05-01", "assigneeUserIds": []string{pid}}, owner.cookie).status == 400, "pending id across projects")
	// Telegram /done on a hidden task.
	bot := &telegram.Client{Store: h.store}
	code := str(h.expect(200, "POST", "/telegram/link", nil, w.cookie).body, "code")
	var msg telegram.Message
	msg.Chat.ID, msg.Chat.Type, msg.Text = 77, "private", code
	bot.Reply(ctx, msg)
	msg.Text = "/done Hidden task"
	check(t, strings.HasPrefix(bot.Reply(ctx, msg), "No open task"), "/done hidden")
	msg.Text = "/today"
	check(t, !strings.Contains(bot.Reply(ctx, msg), "Hidden"), "/today hidden")
	// task_events: concurrent identical updates record one event.
	v := h.version(owner, "tasks", mine)
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = h.request("PATCH", "/tasks/"+mine, J{"version": v, "status": "Done"}, w.cookie).status
		}()
	}
	wg.Wait()
	var n int
	h.db.R.QueryRow(`SELECT count(*) FROM task_events WHERE task_id = ?`, mine).Scan(&n)
	check(t, n == 1, "concurrent: codes %v, events %d", codes, n)
	// Archived: a member's status change is 409.
	h.expect(204, "POST", "/projects/"+p+"/archive", nil, owner.cookie)
	var cur int
	h.db.R.QueryRow(`SELECT version FROM tasks WHERE id = ?`, mine).Scan(&cur)
	ar := h.request("PATCH", "/tasks/"+mine, J{"version": cur, "status": "In progress"}, w.cookie)
	check(t, ar.status == 409, "archived: %d %v", ar.status, ar.body)
}
