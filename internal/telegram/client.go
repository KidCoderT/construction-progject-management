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
// and messages and the morning reminders are handled in the background until
// ctx ends.
func ServeClient(ctx context.Context, b *Bot, st *store.Store) {
	st.OnNotice(func(n store.Notice) { go deliver(b, st, n) })
	go func() {
		tick := time.NewTicker(15 * time.Minute)
		defer tick.Stop()
		for {
			if err := SendReminders(ctx, st, time.Now(), func(n store.Notice) { deliver(b, st, n) }); err != nil {
				slog.Error("telegram reminders failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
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

const remindersKey = "telegram_reminders_day"

// SendReminders sends tomorrow's due-date reminders once a day, from 08:00 in
// now's time zone. The day is recorded before sending, so a restart or the
// next tick never sends twice.
// ponytail: a crash mid-send loses the rest of that day's reminders. Add an
// outbox if they must survive one.
func SendReminders(ctx context.Context, st *store.Store, now time.Time, send func(store.Notice)) error {
	today := now.Format(time.DateOnly)
	if now.Hour() < 8 {
		return nil
	}
	if last, err := st.Setting(ctx, remindersKey); err != nil || last == today {
		return err
	}
	if err := st.SetSetting(ctx, remindersKey, today); err != nil {
		return err
	}
	notices, err := st.DueReminders(ctx, now.AddDate(0, 0, 1).Format(time.DateOnly))
	for _, n := range notices {
		send(n)
	}
	return err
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
