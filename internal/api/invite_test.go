package api_test

// Step 2 of docs/build-plan.md: an invitation gives access only to the owner
// of the invited mailbox, and only once they agree. The first three tests are
// the reviewers' repros from docs/findings.md (findings 1 and 2), rewritten.

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"fieldline/internal/api"
	"fieldline/internal/db"
	"fieldline/internal/store"
)

func (h *harness) project(owner person, name string, extra J) string {
	h.t.Helper()
	body := J{"name": name, "start": "2026-01-01", "end": "2026-12-31"}
	maps.Copy(body, extra)
	return str(h.expect(201, "POST", "/projects", body, owner.cookie).body, "id")
}

// Finding 1: client A invites the address client B named as lead of a
// confidential project. A gets nothing that lets anyone into B's project: no
// link in the response, B's invitation can't be accepted by A, and even the
// real mailbox owner's sign-up joins only A's project until they accept B's.
func TestInviteLinkTakeover(t *testing.T) {
	h := newHarness(t)
	clientA, clientB := h.newClient(), h.newClient()
	const target = "sub@firm.test"

	pB := h.project(clientB, "B: Hospital wing", J{"leadEmail": target})
	mB := str(h.expect(201, "POST", "/milestones", J{"projectId": pB, "name": "B pricing", "due": "2026-06-01"}, clientB.cookie).body, "id")
	h.expect(201, "POST", "/tasks", J{"projectId": pB, "milestoneId": mB, "name": "B confidential bid", "due": "2026-05-01"}, clientB.cookie)
	leadLink := h.inviteToken(target)
	invB := str(find(h.expect(200, "GET", "/projects/"+pB+"/members", nil, clientB.cookie).body, "invitations", "email", target), "id")

	pA := h.project(clientA, "A: Decoy", nil)
	r := h.expect(204, "POST", "/projects/"+pA+"/invitations", J{"email": target, "role": "member"}, clientA.cookie)
	check(t, r.body == "", "the inviter gets no body, so no link: %v", r.body)
	members := h.expect(200, "GET", "/projects/"+pA+"/members", nil, clientA.cookie).body
	check(t, str(find(members, "invitations", "email", target), "id") != "", "A sees his pending invitation: %v", members)

	// A, signed in as himself, can't take B's invitation.
	h.expect(404, "POST", "/invitations/"+invB+"/accept", nil, clientA.cookie)
	h.expect(404, "POST", "/invitations/"+invB+"/decline", nil, clientA.cookie)
	check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, clientA.cookie).body, "invitations")) == 0, "A sees someone else's invitations")

	// The mailbox owner signs up from A's link: only A's project.
	sub := h.accept(h.inviteToken(target), "Sub", "sub")
	check(t, sub.status == 200, "accept: %v", sub.body)
	ws := h.expect(200, "GET", "/workspace", nil, sub.cookie).body
	check(t, slices.Equal(idsOf(ws, "projects"), []string{pA}), "the sign-up joined only its own project: %v", idsOf(ws, "projects"))
	check(t, find(ws, "projects", "id", pB) == nil, "LEAK: joined client B's project without accepting")
	// B's link can't make a second account for the address.
	check(t, h.accept(leadLink, "Mallory", "mallory").status == 409, "B's link creates nothing once the address has an account")

	// B's invitation waits for the person, who accepts it in the app.
	mine := list(h.expect(200, "GET", "/invitations/mine", nil, sub.cookie).body, "invitations")
	check(t, len(mine) == 1 && str(mine[0], "id") == invB && str(mine[0], "projectName") == "B: Hospital wing" &&
		str(mine[0], "inviterName") == clientB.Name && str(mine[0], "role") == "owner" && str(mine[0], "expiresAt") != "", "mine: %v", mine)
	h.expect(204, "POST", "/invitations/"+invB+"/accept", nil, sub.cookie)
	project := find(h.expect(200, "GET", "/workspace", nil, sub.cookie).body, "projects", "id", pB)
	check(t, str(project, "role") == "owner" && str(project, "leadName") == "Sub", "the real lead is lead and owner after accepting: %v", project)
}

// Finding 2: inviting an address that has an account adds nobody, answers
// exactly as for an unknown address, and the admin panel shows no app-wide
// activity of the person.
func TestInviteAccountProbe(t *testing.T) {
	h := newHarness(t)
	clientA, clientB, worker := h.newClient(), h.newClient(), h.newPerson(store.Member)
	pB := h.project(clientB, "B: Tower", nil)
	h.join(pB, worker.Email, seesAllPlans, clientB.cookie, worker.cookie)
	h.expect(200, "GET", "/workspace", nil, worker.cookie)

	pA := h.project(clientA, "A: Probe", nil)
	for len(h.domains) > 0 {
		<-h.domains
	}
	invite := func(email string) resp {
		return h.request("POST", "/projects/"+pA+"/invitations", J{"email": email, "role": "member"}, clientA.cookie)
	}
	hit, miss := invite(worker.Email), invite("nobody@firm.test")
	strip := func(r resp) http.Header { hd := r.header.Clone(); hd.Del("Date"); return hd }
	check(t, hit.status == 204 && hit.status == miss.status && hit.body == miss.body && maps.EqualFunc(strip(hit), strip(miss), slices.Equal[[]string]),
		"known and unknown answer differently: %d %q %v / %d %q %v", hit.status, hit.body, hit.header, miss.status, miss.body, miss.header)
	check(t, len(h.domains) == 2, "both addresses get the mail-domain check: %d", len(h.domains))

	// Not added: A's project is not in the worker's workspace, and A can't
	// act on them as a member.
	ws := h.expect(200, "GET", "/workspace", nil, worker.cookie).body
	check(t, slices.Equal(idsOf(ws, "projects"), []string{pB}), "joined without consent: %v", idsOf(ws, "projects"))
	h.expect(404, "DELETE", "/projects/"+pA+"/members/"+worker.ID, nil, clientA.cookie)
	members := h.expect(200, "GET", "/projects/"+pA+"/members", nil, clientA.cookie).body
	check(t, find(members, "members", "userId", worker.ID) == nil, "listed as a member: %v", members)
	pending := find(members, "invitations", "email", worker.Email)
	check(t, pending != nil && find(members, "invitations", "email", "nobody@firm.test") != nil, "both wait as invitations: %v", members)
	check(t, find(h.expect(200, "GET", "/admin/users", nil, clientA.cookie).body, "users", "id", worker.ID) == nil, "the admin panel lists someone who never joined")

	// After they accept, the panel shows them, but no app-wide activity.
	h.acceptMine(worker.cookie)
	row := find(h.expect(200, "GET", "/admin/users", nil, clientA.cookie).body, "users", "id", worker.ID).(J)
	for _, key := range []string{"lastSeenAt", "createdAt"} {
		_, ok := row[key]
		check(t, !ok, "the admin panel shows %s: %v", key, row)
	}
	root := h.newPerson(store.Superadmin)
	h.expect(200, "GET", "/workspace", nil, root.cookie)
	row = find(h.expect(200, "GET", "/system/users", nil, root.cookie).body, "users", "id", worker.ID).(J)
	check(t, str(row, "lastSeenAt") != "" && str(row, "createdAt") != "", "the System portal keeps them: %v", row)
}

// Inviting an existing account: they are told by notice (Telegram and email),
// work can wait for them, and nothing happens until they accept.
func TestInviteExistingAccount(t *testing.T) {
	h := newHarness(t)
	owner, worker := h.newClient(), h.newPerson(store.Member)
	p := h.project(owner, "Depot", nil)
	m := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, owner.cookie).body, "id")
	for len(h.notices) > 0 {
		<-h.notices
	}
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": worker.Email, "role": "member", "seesAll": true, "plans": true}, owner.cookie)
	n := <-h.notices
	check(t, slices.Equal(n.UserIDs, []string{worker.ID}) && n.Email, "notice to %v", n.UserIDs)
	for _, want := range []string{owner.Name, "Depot", "member"} {
		check(t, strings.Contains(n.Text, want), "notice lacks %q: %q", want, n.Text)
	}
	h.mailTo(worker.Email, "invited you")

	// Work assigned while it is pending moves to them on accept.
	pendingID := str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", worker.Email), "assigneeId")
	task := str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01", "assigneeUserIds": []string{pendingID}}, owner.cookie).body, "id")
	sub := str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "Studs", "due": "2026-05-01", "ownerAssigneeId": pendingID}, owner.cookie).body, "id")
	check(t, len(list(h.expect(200, "GET", "/workspace", nil, worker.cookie).body, "tasks")) == 0, "sees work before accepting")
	h.acceptMine(worker.cookie)
	ws := h.expect(200, "GET", "/workspace", nil, worker.cookie).body
	check(t, slices.Equal(strs(find(ws, "tasks", "id", task), "assigneeUserIds"), []string{worker.ID}), "task moved: %v", find(ws, "tasks", "id", task))
	check(t, str(find(ws, "subtasks", "id", sub), "ownerAssigneeId") == worker.ID, "subtask moved: %v", find(ws, "subtasks", "id", sub))
	project := find(ws, "projects", "id", p)
	check(t, str(project, "role") == "member" && field(project, "seesAll") == true && field(project, "plans") == true, "role: %v", project)
	check(t, len(h.audits(`action = 'invite.accept' AND project_id = '`+p+`'`)) == 1, "accept audited: %v", h.audits(`action LIKE 'invite.%'`))
}

// Accept and decline act only on the signed-in person's own open invitation.
func TestAcceptDeclineInvitation(t *testing.T) {
	h := newHarness(t)
	owner, worker, other := h.newClient(), h.newPerson(store.Member), h.newPerson(store.Member)
	p := h.project(owner, "Depot", nil)
	m := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, owner.cookie).body, "id")
	invite := func(email string, g store.Grant) (id, pendingID string) {
		h.expect(204, "POST", "/projects/"+p+"/invitations", inviteBody(email, g), owner.cookie)
		inv := find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", email)
		return str(inv, "id"), str(inv, "assigneeId")
	}

	t.Run("someone else's invitation is 404", func(t *testing.T) {
		id, _ := invite(worker.Email, partOnly)
		check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, other.cookie).body, "invitations")) == 0, "other sees worker's invitation")
		h.expect(404, "POST", "/invitations/"+id+"/accept", nil, other.cookie)
		h.expect(404, "POST", "/invitations/"+id+"/decline", nil, other.cookie)
		h.expect(404, "POST", "/invitations/"+id+"/accept", nil, owner.cookie)
		h.expect(401, "POST", "/invitations/"+id+"/accept", nil, "")
		h.expect(404, "POST", "/invitations/nowhere/accept", nil, worker.cookie)
		check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, worker.cookie).body, "invitations")) == 1, "still open for worker")
		h.expect(204, "DELETE", "/projects/"+p+"/invitations/"+id, nil, owner.cookie)
	})

	t.Run("a revoked or expired invitation is gone", func(t *testing.T) {
		check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, worker.cookie).body, "invitations")) == 0, "revoked one listed")
		var revoked string
		h.db.R.QueryRow(`SELECT id FROM invitations WHERE email = ? AND revoked_at IS NOT NULL`, worker.Email).Scan(&revoked)
		h.expect(404, "POST", "/invitations/"+revoked+"/accept", nil, worker.cookie)
		h.expect(404, "POST", "/invitations/"+revoked+"/decline", nil, worker.cookie)

		id, _ := invite(worker.Email, partOnly)
		h.sql(`UPDATE invitations SET expires_at = ? WHERE id = ?`, db.Time(time.Now().Add(-time.Second)), id)
		check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, worker.cookie).body, "invitations")) == 0, "expired one listed")
		h.expect(404, "POST", "/invitations/"+id+"/accept", nil, worker.cookie)
		h.expect(404, "POST", "/invitations/"+id+"/decline", nil, worker.cookie)
	})

	t.Run("declining closes it and clears its pending work", func(t *testing.T) {
		id, pendingID := invite(worker.Email, seesAllPlans)
		task := str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01", "assigneeUserIds": []string{pendingID}}, owner.cookie).body, "id")
		sub := h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "Studs", "due": "2026-05-01", "ownerAssigneeId": pendingID}, owner.cookie).body
		h.expect(204, "POST", "/invitations/"+id+"/decline", nil, worker.cookie)
		h.expect(404, "POST", "/invitations/"+id+"/accept", nil, worker.cookie)
		check(t, len(idsOf(h.expect(200, "GET", "/workspace", nil, worker.cookie).body, "projects")) == 0, "joined by declining")
		members := h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body
		check(t, find(members, "invitations", "id", id) == nil, "still pending: %v", members)
		ws := h.expect(200, "GET", "/workspace", nil, owner.cookie).body
		check(t, len(strs(find(ws, "tasks", "id", task), "assigneeUserIds")) == 0, "pending assignment kept: %v", find(ws, "tasks", "id", task))
		got := find(ws, "subtasks", "id", str(sub, "id"))
		check(t, field(got, "ownerAssigneeId") == nil && num(got, "version") == num(sub, "version")+1, "pending subtask owner kept: %v", got)
		check(t, len(h.audits(`action = 'invite.decline' AND project_id = '`+p+`'`)) == 1, "decline audited: %v", h.audits(`action LIKE 'invite.%'`))
		// Declined, they can be invited again.
		invite(worker.Email, seesAllPlans)
		h.acceptMine(worker.cookie)
		check(t, slices.Equal(idsOf(h.expect(200, "GET", "/workspace", nil, worker.cookie).body, "projects"), []string{p}), "accepted the new one")
	})
}

// A sign-up link for an address that already has an account creates nothing:
// the person signs in and accepts there.
func TestInviteLinkForExistingAccount(t *testing.T) {
	h := newHarness(t)
	owner, root := h.newClient(), h.newPerson(store.Superadmin)
	p := h.project(owner, "Depot", nil)
	token, id := h.invite(p, "late@example.test", seesAllPlans, owner.cookie)
	// A superadmin creates the account meanwhile; that joins nothing either.
	h.expect(201, "POST", "/system/users", J{"email": "late@example.test", "username": "late", "name": "Late", "password": password, "platformRole": "member"}, root.cookie)
	late := h.signIn("late")
	check(t, len(idsOf(h.expect(200, "GET", "/workspace", nil, late).body, "projects")) == 0, "account creation accepted an invitation")

	r := h.expect(409, "GET", "/invitations/"+token, nil, "")
	check(t, strings.Contains(str(r.body, "message"), "Sign in"), "message: %v", r.body)
	r = h.accept(token, "Mallory", "mallory")
	check(t, r.status == 409 && r.cookie == "" && strings.Contains(str(r.body, "message"), "Sign in"), "accept: %v", r)
	h.expect(401, "POST", "/auth/sign-in", J{"identifier": "mallory", "password": password}, "")
	var accounts int
	h.db.R.QueryRow(`SELECT count(*) FROM users WHERE email = 'late@example.test'`).Scan(&accounts)
	check(t, accounts == 1, "accounts for the address: %d", accounts)

	mine := list(h.expect(200, "GET", "/invitations/mine", nil, late).body, "invitations")
	check(t, len(mine) == 1 && str(mine[0], "id") == id, "mine: %v", mine)
	h.acceptMine(late)
	check(t, slices.Equal(idsOf(h.expect(200, "GET", "/workspace", nil, late).body, "projects"), []string{p}), "joined after accepting")
}

// Inviting needs a mailer, because the link goes out only by email.
func TestInviteWithoutMailer(t *testing.T) {
	h := newHarness(t, func(o *api.Options) { o.Mailer = nil })
	owner, worker := h.newClient(), h.newPerson(store.Member)
	p := h.project(owner, "Depot", nil)
	for _, email := range []string{"new@example.test", worker.Email} {
		r := h.expect(503, "POST", "/projects/"+p+"/invitations", J{"email": email, "role": "member", "seesAll": true, "plans": true}, owner.cookie)
		check(t, strings.Contains(str(r.body, "message"), "email"), "message: %v", r.body)
	}
	h.expect(503, "POST", "/projects", J{"name": "Led", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": "lead@example.test"}, owner.cookie)
	v := num(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p), "version")
	h.expect(503, "PATCH", "/projects/"+p, J{"version": v, "leadEmail": worker.Email}, owner.cookie)
	// Naming yourself, or nobody, sends nothing.
	h.expect(201, "POST", "/projects", J{"name": "Mine", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": owner.Email}, owner.cookie)
	h.expect(200, "PATCH", "/projects/"+p, J{"version": v, "leadEmail": ""}, owner.cookie)
	var open int
	h.db.R.QueryRow(`SELECT count(*) FROM invitations`).Scan(&open)
	check(t, open == 0, "invitations stored: %d", open)
}

// Naming a lead answers the same whether or not the address has an account.
func TestLeadAnswersAlike(t *testing.T) {
	h := newHarness(t)
	owner, known := h.newClient(), h.newPerson(store.Member)
	fields := func(email string) []any {
		p := h.expect(201, "POST", "/projects", J{"name": "Lead", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": email}, owner.cookie).body
		_, hasInvite := p.(J)["leadInvite"]
		return []any{str(p, "lead") == email, field(p, "leadUserId"), field(p, "leadName"), str(p, "leadEmail") == email, hasInvite}
	}
	k, u := fields(known.Email), fields("unknown@example.test")
	check(t, slices.Equal(k, u) && k[0] == true, "known %v, unknown %v", k, u)
}
