package telegram

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"time"

	"fieldline/internal/store"
)

// Reply answers one message to the client bot. Messages in groups are
// ignored (""), so a code pasted in a group chat links nothing.
func Reply(ctx context.Context, st *store.Store, m Message) string {
	if m.Chat.Type != "private" {
		return ""
	}
	text := strings.TrimSpace(m.Text)
	switch {
	case text == "/start" || text == "/help":
		return "Hi! I send Fieldline updates: finished tasks, completed milestones and new assignments.\n\n" +
			"To connect, open Fieldline, choose Connect Telegram, and tap the link (or send me the code it shows)."
	case text == "/stop":
		if ok, err := st.UnlinkTelegramChat(ctx, m.Chat.ID); err != nil {
			slog.Error("telegram unlink failed", "err", err)
			return "Something went wrong. Try again in a minute."
		} else if !ok {
			return "This chat isn't connected to Fieldline."
		}
		return "Disconnected. You won't get Fieldline updates here any more."
	case strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "/start "):
		return "I know /start, /stop and /help."
	}
	u, err := st.LinkTelegram(ctx, text, m.Chat.ID)
	if err != nil {
		if se, ok := err.(*store.Error); ok {
			return se.Msg + ". Get a new one from Fieldline: Connect Telegram."
		}
		slog.Error("telegram link failed", "err", err)
		return "Something went wrong. Try again in a minute."
	}
	return "Connected as " + cmp.Or(u.Name, u.Username) + " ✅\nYou'll get updates here when tasks are finished, milestones complete or you're assigned work. Send /stop to disconnect."
}

// ServeClient starts the client bot: store notices are delivered from now on,
// and messages are answered in the background until ctx ends.
func ServeClient(ctx context.Context, b *Bot, st *store.Store) {
	st.OnNotice(func(n store.Notice) { go deliver(b, st, n) })
	go func() {
		err := b.Poll(ctx, func(m Message) {
			if reply := Reply(ctx, st, m); reply != "" {
				if err := b.Send(ctx, m.Chat.ID, reply); err != nil {
					slog.Warn("telegram reply failed", "err", err)
				}
			}
		})
		if err != nil {
			slog.Error("telegram client bot stopped", "err", err)
		}
	}()
}

// deliver sends one notice to each chat, best effort. A chat that blocked the
// bot is unlinked.
// ponytail: fire-and-forget like email; a lost message on restart is
// accepted. Add an outbox table if delivery must survive restarts.
func deliver(b *Bot, st *store.Store, n store.Notice) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, chat := range n.ChatIDs {
		err := b.Send(ctx, chat, n.Text)
		switch {
		case Blocked(err):
			st.UnlinkTelegramChat(ctx, chat)
		case err != nil:
			slog.Error("telegram notice failed", "err", err)
		}
	}
}
