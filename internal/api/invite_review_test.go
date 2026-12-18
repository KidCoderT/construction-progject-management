package api_test

// Tests from the independent review of the invitation rework.

import (
	"slices"
	"sync"
	"testing"
	"time"

	"fieldline/internal/db"
	"fieldline/internal/store"
)

// A lead invitation that is declined, revoked or expired leaves the email in
// projects.lead. Any later accept in that project, e.g. of a viewer
// invitation a manager sent, then makes the person the lead.
func TestInviteClosedLeadInvitationNeverMakesLead(t *testing.T) {
	for _, how := range []string{"declined", "revoked", "expired"} {
		t.Run(how, func(t *testing.T) {
			h := newHarness(t)
			owner, manager, x := h.newPerson(store.Admin), h.newPerson(store.Member), h.newPerson(store.Member)
			p := h.project(owner, "Lead "+how, J{"leadEmail": x.Email})
			h.join(p, manager.Email, "manager", owner.cookie, manager.cookie)
			leadInv := str(find(h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie).body, "invitations", "email", x.Email), "id")
			switch how {
			case "declined":
				h.expect(204, "POST", "/invitations/"+leadInv+"/decline", nil, x.cookie)
			case "revoked":
				h.expect(204, "DELETE", "/projects/"+p+"/invitations/"+leadInv, nil, owner.cookie)
			case "expired":
				h.sql(`UPDATE invitations SET expires_at = ? WHERE id = ?`, db.Time(time.Now().Add(-time.Second)), leadInv)
			}
			// A manager (who may not change the lead) invites x as a viewer.
			h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": x.Email, "role": "viewer"}, manager.cookie)
			h.acceptMine(x.cookie)
			proj := find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p)
			role := str(find(h.expect(200, "GET", "/workspace", nil, x.cookie).body, "projects", "id", p), "role")
			t.Logf("after %s lead invite + viewer accept: x role=%q, project leadUserId=%v leadName=%q leadEmail=%q",
				how, role, field(proj, "leadUserId"), str(proj, "leadName"), str(proj, "leadEmail"))
			check(t, field(proj, "leadUserId") != x.ID,
				"x never accepted the lead invitation (%s) but is now lead: leadUserId=%v leadName=%q, role=%q",
				how, field(proj, "leadUserId"), str(proj, "leadName"), role)
		})
	}
}

// The decline entry the inviter sees carries no actor, so it never names the
// declining account.
func TestInviteDeclineAuditHasNoActor(t *testing.T) {
	h := newHarness(t)
	inviter, w := h.newPerson(store.Admin), h.newPerson(store.Member)
	h.sql(`UPDATE users SET name = 'Secret Real Name' WHERE id = ?`, w.ID)
	p := h.project(inviter, "Probe", nil)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": w.Email, "role": "viewer"}, inviter.cookie)
	id := str(list(h.expect(200, "GET", "/invitations/mine", nil, w.cookie).body, "invitations")[0], "id")
	h.expect(204, "POST", "/invitations/"+id+"/decline", nil, w.cookie)

	entries := list(h.expect(200, "GET", "/admin/audit?project="+p+"&limit=50", nil, inviter.cookie).body, "entries")
	for _, e := range entries {
		t.Logf("inviter's audit view: action=%s actor=%v summary=%q", str(e, "action"), field(e, "actor"), str(e, "summary"))
	}
	e := find(map[string]any{"entries": entries}, "entries", "action", "invite.decline")
	check(t, e == nil || field(e, "actor") == nil,
		"the inviter sees the declining account's name: actor=%v summary=%q", field(e, "actor"), str(e, "summary"))
}

// Two concurrent accepts of one invitation make one membership.
func TestInviteConcurrentAccept(t *testing.T) {
	h := newHarness(t)
	owner, w := h.newPerson(store.Admin), h.newPerson(store.Member)
	p := h.project(owner, "Race", nil)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": w.Email, "role": "viewer"}, owner.cookie)
	id := str(list(h.expect(200, "GET", "/invitations/mine", nil, w.cookie).body, "invitations")[0], "id")
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = h.request("POST", "/invitations/"+id+"/accept", nil, w.cookie).status
		}()
	}
	wg.Wait()
	var n, accepts int
	h.db.R.QueryRow(`SELECT count(*) FROM project_memberships WHERE project_id = ? AND user_id = ?`, p, w.ID).Scan(&n)
	h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'invite.accept' AND project_id = ?`, p).Scan(&accepts)
	t.Logf("codes %v memberships %d accept audits %d", codes, n, accepts)
	check(t, n == 1 && slices.Contains(codes, 204) && accepts == 1, "codes %v memberships %d audits %d", codes, n, accepts)
}

// Case and whitespace in the invited address still bind to the one account,
// and a look-alike address can't take it.
func TestInviteEmailCaseAndSpaces(t *testing.T) {
	h := newHarness(t)
	owner, w := h.newPerson(store.Admin), h.newPerson(store.Member)
	p := h.project(owner, "Case", nil)
	h.expect(204, "POST", "/projects/"+p+"/invitations", J{"email": "  " + toUpper(w.Email) + " ", "role": "viewer"}, owner.cookie)
	h.expect(409, "POST", "/projects/"+p+"/invitations", J{"email": w.Email, "role": "viewer"}, owner.cookie)
	mine := list(h.expect(200, "GET", "/invitations/mine", nil, w.cookie).body, "invitations")
	check(t, len(mine) == 1, "mine: %v", mine)
	h.acceptMine(w.cookie)
	check(t, slices.Equal(idsOf(h.expect(200, "GET", "/workspace", nil, w.cookie).body, "projects"), []string{p}), "not joined")
}

func toUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// Changing the lead withdraws the earlier lead's invitation.
func TestInviteLeadChangeWithdrawsOldInvitation(t *testing.T) {
	h := newHarness(t)
	owner, x, y := h.newPerson(store.Admin), h.newPerson(store.Member), h.newPerson(store.Member)
	p := h.project(owner, "Lead swap", J{"leadEmail": x.Email})
	v := num(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p), "version")
	h.expect(200, "PATCH", "/projects/"+p, J{"version": v, "leadEmail": y.Email}, owner.cookie)
	check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, x.cookie).body, "invitations")) == 0, "the former lead still holds an invitation")
	h.acceptMine(y.cookie)
	proj := find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p)
	check(t, field(proj, "leadUserId") == y.ID, "the new lead isn't lead: %v", field(proj, "leadUserId"))
	check(t, len(idsOf(h.expect(200, "GET", "/workspace", nil, x.cookie).body, "projects")) == 0, "the former lead joined")
}
