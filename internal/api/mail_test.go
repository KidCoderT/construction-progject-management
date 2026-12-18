package api_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"fieldline/internal/api"
	"fieldline/internal/mail"
	"fieldline/internal/store"
)

func TestInvitationEmail(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password},
		{Email: "known@example.test", Username: "known", Name: "Known", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	h.clients("raj@example.test")
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")

	// A new address gets the sign-up link, from the inviter.
	h.expect(204, "POST", "/projects/"+projectID+"/invitations", J{"email": "new@example.test", "role": "member", "seesAll": true, "plans": true}, raj)
	m := h.mailTo("new@example.test", "?invite=")
	check(t, m.From == "Raj via Fieldline", "from: %q", m.From)
	check(t, strings.Contains(m.Subject, "Tower B"), "subject: %q", m.Subject)
	check(t, strings.Contains(m.Text, "member"), "body lacks the role: %q", m.Text)
	check(t, strings.Contains(m.Text, time.Now().AddDate(0, 0, 7).UTC().Format("2 January 2006")), "body lacks the expiry date: %q", m.Text)

	// An existing account gets a notice naming the inviter, project and role,
	// and no sign-up link.
	h.expect(204, "POST", "/projects/"+projectID+"/invitations", J{"email": "known@example.test", "role": "manager"}, raj)
	m = h.mailTo("known@example.test", "invited you")
	for _, want := range []string{"Raj", "Tower B", "manager", h.origin + "/projects/"} {
		check(t, strings.Contains(m.Text, want), "notice lacks %q: %q", want, m.Text)
	}
	check(t, !strings.Contains(m.Text, "invite="), "an existing account was sent a sign-up link: %q", m.Text)
}

func TestInviteMailDomain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password},
		{Email: "typo@gmail.con", Username: "typo", Name: "Typo", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	h.clients("raj@example.test")
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")

	r := h.expect(400, "POST", "/projects/"+projectID+"/invitations", J{"email": " New@Gmail.con ", "role": "member", "seesAll": true, "plans": true}, raj).body
	check(t, str(r, "message") == "gmail.con can't receive email. Check the spelling.", "message: %v", r)
	check(t, len(h.domains) == 1 && <-h.domains == "gmail.con", "gmail.con not checked")
	members := h.expect(200, "GET", "/projects/"+projectID+"/members", nil, raj).body
	check(t, len(field(members, "invitations").([]any)) == 0, "a refused invite was stored: %v", members)

	// An existing account on that domain gets the same check and answer, so
	// the answer doesn't tell whether the account exists.
	known := h.expect(400, "POST", "/projects/"+projectID+"/invitations", J{"email": "typo@gmail.con", "role": "member"}, raj).body
	check(t, str(known, "message") == str(r, "message"), "different answer for an existing account: %v", known)
	check(t, len(h.domains) == 1 && <-h.domains == "gmail.con", "the existing account's domain was not checked")

	h.expect(204, "POST", "/projects/"+projectID+"/invitations", J{"email": "new@example.test", "role": "member", "seesAll": true, "plans": true}, raj)
	check(t, len(h.domains) == 1 && <-h.domains == "example.test", "example.test not checked")
}

func TestPasswordReset(t *testing.T) {
	h := newHarness(t)
	if _, err := h.store.CreateUser(context.Background(), store.NewUser{Email: "maya@example.test", Username: "maya", Name: "Maya", Password: password}); err != nil {
		t.Fatal(err)
	}
	old := h.signIn("maya")
	nextMail := func() (m mail.Message, ok bool) {
		select {
		case m = <-h.mail:
			return m, true
		case <-time.After(300 * time.Millisecond):
			return m, false
		}
	}

	// Unknown accounts get the same answer and no mail.
	h.expect(204, "POST", "/auth/password-reset", J{"identifier": "nobody@example.test"}, "")
	_, sent := nextMail()
	check(t, !sent, "mail sent for an unknown account")

	h.expect(204, "POST", "/auth/password-reset", J{"identifier": "MAYA@example.test"}, "")
	m, sent := nextMail()
	check(t, sent, "no reset email")
	check(t, m.To == "maya@example.test" && m.From == "Fieldline Support", "to/from: %+v", m)
	_, rest, found := strings.Cut(m.Text, "?reset=")
	check(t, found, "no link in %q", m.Text)
	token, _ := url.QueryUnescape(strings.Fields(rest)[0])

	h.expect(400, "POST", "/auth/password-reset/confirm", J{"token": token, "password": "short"}, "")
	h.expect(400, "POST", "/auth/password-reset/confirm", J{"token": "not-a-token", "password": "AnotherLongPassword9"}, "")
	h.expect(200, "POST", "/auth/password-reset/confirm", J{"token": token, "password": "AnotherLongPassword9"}, "")
	h.expect(401, "GET", "/workspace", nil, old) // other sessions are signed out
	h.expect(401, "POST", "/auth/sign-in", J{"identifier": "maya", "password": password}, "")
	h.expect(200, "POST", "/auth/sign-in", J{"identifier": "maya", "password": "AnotherLongPassword9"}, "")
	h.expect(400, "POST", "/auth/password-reset/confirm", J{"token": token, "password": "YetAnotherPassword99"}, "") // works once
}

func TestAssignmentEmail(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ids := map[string]string{}
	for _, u := range []store.NewUser{
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password},
		{Email: "ed@example.test", Username: "eddie", Name: "Ed", Password: password},
		{Email: "vee@example.test", Username: "vee", Name: "Vee", Password: password},
	} {
		created, err := h.store.CreateUser(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		ids[u.Username] = created.ID
	}
	h.clients("raj@example.test")
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")
	h.join(projectID, "ed@example.test", seesAllPlans, raj, h.signIn("eddie"))
	h.join(projectID, "vee@example.test", seesAllPlans, raj, h.signIn("vee"))
	h.invite(projectID, "new@example.test", seesAllPlans, raj)
	pending := str(find(h.expect(200, "GET", "/projects/"+projectID+"/members", nil, raj).body, "invitations", "email", "new@example.test"), "assigneeId")
	milestoneID := str(h.expect(201, "POST", "/milestones", J{"projectId": projectID, "name": "Foundation", "due": "2026-06-01", "status": "Upcoming"}, raj).body, "id")
	nextMail := func() (m mail.Message, ok bool) {
		select {
		case m = <-h.mail:
			return m, true
		case <-time.After(300 * time.Millisecond):
			return m, false
		}
	}

	// The new assignee gets Telegram and email; the actor and the pending
	// person get neither.
	h.expect(201, "POST", "/tasks", J{"projectId": projectID, "milestoneId": milestoneID, "name": "Pour footings", "due": "2026-05-01",
		"assigneeUserIds": []string{ids["raj"], ids["eddie"], pending}}, raj)
	var n store.Notice
	select {
	case n = <-h.notices:
	default:
		t.Fatal("no notice")
	}
	check(t, len(n.UserIDs) == 1 && n.UserIDs[0] == ids["eddie"], "notice to %v", n.UserIDs)
	m, ok := nextMail()
	check(t, ok && m.To == "ed@example.test" && m.Subject == "Raj assigned you to Pour footings", "mail: %+v", m)
	for _, want := range []string{"Raj", "Pour footings", "Tower B", "Foundation", h.origin + "/projects/"} {
		check(t, strings.Contains(m.Text, want), "body lacks %q: %q", want, m.Text)
	}
	m, ok = nextMail()
	check(t, !ok, "unexpected mail to %q", m.To)

	// Without a Telegram bot, notices still go out by email.
	h.store.OnNotice(api.Notices(h.store, fakeMailer(h.mail), nil))
	h.expect(201, "POST", "/tasks", J{"projectId": projectID, "milestoneId": milestoneID, "name": "Strip forms", "due": "2026-05-02",
		"assigneeUserIds": []string{ids["vee"]}}, raj)
	m, ok = nextMail()
	check(t, ok && m.To == "vee@example.test" && m.Subject == "Raj assigned you to Strip forms", "mail without Telegram: %+v", m)
}
