package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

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
