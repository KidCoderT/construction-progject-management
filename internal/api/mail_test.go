package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password, Role: store.Admin},
		{Email: "known@example.test", Username: "known", Name: "Known", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")
	for len(h.mail) > 0 {
		<-h.mail
	}

	res := h.expect(201, "POST", "/projects/"+projectID+"/invitations", J{"email": "new@example.test", "role": "editor"}, raj).body
	select {
	case m := <-h.mail:
		check(t, m.To == "new@example.test", "to: %q", m.To)
		check(t, m.From == "Raj via Fieldline", "from: %q", m.From)
		check(t, strings.Contains(m.Subject, "Tower B"), "subject: %q", m.Subject)
		check(t, strings.Contains(m.Text, str(res, "inviteUrl")), "body lacks the link: %q", m.Text)
		check(t, res.(J)["emailed"] == true, "response should say the link was emailed: %v", res)
		check(t, strings.Contains(m.Text, time.Now().AddDate(0, 0, 7).UTC().Format("2 January 2006")), "body lacks the expiry date: %q", m.Text)
	case <-time.After(2 * time.Second):
		t.Fatal("no invitation email sent")
	}

	// An existing account is added directly, so no email goes out.
	h.expect(201, "POST", "/projects/"+projectID+"/invitations", J{"email": "known@example.test", "role": "viewer"}, raj)
	select {
	case m := <-h.mail:
		t.Fatalf("unexpected email to %q", m.To)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestInviteMailDomain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password, Role: store.Admin},
		{Email: "typo@gmail.con", Username: "typo", Name: "Typo", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")

	r := h.expect(400, "POST", "/projects/"+projectID+"/invitations", J{"email": " New@Gmail.con ", "role": "editor"}, raj).body
	check(t, str(r, "message") == "gmail.con can't receive email. Check the spelling.", "message: %v", r)
	check(t, len(h.domains) == 1 && <-h.domains == "gmail.con", "gmail.con not checked")
	members := h.expect(200, "GET", "/projects/"+projectID+"/members", nil, raj).body
	check(t, len(field(members, "invitations").([]any)) == 0, "a refused invite was stored: %v", members)

	// An existing account on that domain joins without a lookup.
	added := h.expect(201, "POST", "/projects/"+projectID+"/invitations", J{"email": "typo@gmail.con", "role": "viewer"}, raj).body
	check(t, added.(J)["added"] == true, "existing account not added: %v", added)
	check(t, len(h.domains) == 0, "looked up the domain of an existing account")

	h.expect(201, "POST", "/projects/"+projectID+"/invitations", J{"email": "new@example.test", "role": "editor"}, raj)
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
		{Email: "raj@example.test", Username: "raj", Name: "Raj", Password: password, Role: store.Admin},
		{Email: "ed@example.test", Username: "eddie", Name: "Ed", Password: password},
		{Email: "vee@example.test", Username: "vee", Name: "Vee", Password: password},
	} {
		created, err := h.store.CreateUser(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		ids[u.Username] = created.ID
	}
	raj := h.signIn("raj")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")
	for _, email := range []string{"ed@example.test", "vee@example.test", "new@example.test"} {
		h.expect(201, "POST", "/projects/"+projectID+"/invitations", J{"email": email, "role": "editor"}, raj)
	}
	<-h.mail // new@'s invitation
	sum := sha256.Sum256([]byte("new@example.test"))
	pending := "pending:" + base64.RawURLEncoding.EncodeToString(sum[:])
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
