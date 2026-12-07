package api_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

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
