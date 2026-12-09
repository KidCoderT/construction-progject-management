package api

import (
	"context"
	"log/slog"

	"fieldline/internal/mail"
	"fieldline/internal/store"
)

// Notices is the store's notice hook, wired in cmd/fieldline. Every notice
// goes to telegram, which is nil when the client bot is off. A notice marked
// Email is also mailed to each recipient, in the background and best effort,
// like invitations.
func Notices(st *store.Store, m Mailer, telegram func(store.Notice)) func(store.Notice) {
	return func(n store.Notice) {
		if telegram != nil {
			telegram(n)
		}
		if n.Email && m != nil && m.Enabled() {
			go mailNotice(st, m, n)
		}
	}
}

func mailNotice(st *store.Store, m Mailer, n store.Notice) {
	emails, err := st.Emails(context.Background(), n.UserIDs)
	if err != nil {
		slog.Error("notice email failed", "err", err)
	}
	for _, to := range emails {
		if err := m.Send(mail.Message{To: to, From: mail.NameUpdates, Subject: n.Subject, Text: n.Text + "\n"}); err != nil {
			slog.Error("notice email failed", "err", err, "to", to)
		}
	}
}
