package telegram

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"fieldline/internal/store"
)

// Client answers messages to the client bot. Photos are saved like
// uploads, capped at MaxBytes and fetched with Download.
type Client struct {
	Store    *store.Store
	MaxBytes int64
	Download func(ctx context.Context, fileID string) (io.ReadCloser, error)
}

// Reply answers one message. Messages in groups are ignored (""), so a code
// pasted in a group chat links nothing.
func (c *Client) Reply(ctx context.Context, m Message) string {
	if m.Chat.Type != "private" {
		return ""
	}
	if len(m.Photo) > 0 {
		return c.photo(ctx, m)
	}
	text := strings.TrimSpace(m.Text)
	command, arg, _ := strings.Cut(text, " ")
	switch {
	case text == "/start" || text == "/help":
		return "Hi! I send Fieldline updates: finished tasks, completed milestones, new assignments, tasks you can start, new notes and files, " +
			"and each morning what's due tomorrow.\n\n" +
			"To connect, open Fieldline, choose Connect Telegram, and tap the link (or send me the code it shows).\n\n" +
			"Once connected:\n/today: your open tasks\n/done <task>: mark a task done\n/stop: disconnect\n" +
			"Send a photo captioned with a task's name to add it to that task, with the caption as a note."
	case command == "/today":
		return c.today(ctx, m.Chat.ID)
	case command == "/done":
		return c.done(ctx, m.Chat.ID, strings.TrimSpace(arg))
	case text == "/stop":
		if ok, err := c.Store.UnlinkTelegramChat(ctx, m.Chat.ID); err != nil {
			slog.Error("telegram unlink failed", "err", err)
			return "Something went wrong. Try again in a minute."
		} else if !ok {
			return "This chat isn't connected to Fieldline."
		}
		return "Disconnected. You won't get Fieldline updates here any more."
	case strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "/start "):
		return "I know /today, /done, /stop and /help."
	}
	u, err := c.Store.LinkTelegram(ctx, text, m.Chat.ID)
	if err != nil {
		if se, ok := err.(*store.Error); ok {
			return se.Msg + ". Get a new one from Fieldline: Connect Telegram."
		}
		slog.Error("telegram link failed", "err", err)
		return "Something went wrong. Try again in a minute."
	}
	return "Connected as " + cmp.Or(u.Name, u.Username) + " ✅\nYou'll get updates here when tasks are finished, milestones complete or you're assigned work. Send /help for what else I can do."
}

// today lists the user's open tasks, soonest first.
func (c *Client) today(ctx context.Context, chatID int64) string {
	u, err := c.Store.ChatUser(ctx, chatID)
	if err != nil {
		return failed(err)
	}
	tasks, err := c.Store.OpenTasks(ctx, u.ID)
	if err != nil {
		return failed(err)
	}
	if len(tasks) == 0 {
		return "Nothing open assigned to you 🎉"
	}
	const limit = 15
	today := time.Now().Format(time.DateOnly)
	var b strings.Builder
	b.WriteString("Your open tasks:")
	for _, t := range tasks[:min(limit, len(tasks))] {
		due, _ := time.Parse(time.DateOnly, t.Due)
		when := due.Format("Mon 2 Jan")
		switch {
		case t.Due < today:
			when = "overdue"
		case t.Due == today:
			when = "today"
		}
		fmt.Fprintf(&b, "\n• %s (%s): %s", t.Name, t.Project, when)
	}
	if len(tasks) > limit {
		fmt.Fprintf(&b, "\n…and %d more in Fieldline", len(tasks)-limit)
	}
	return b.String()
}

// done marks the task the user names as Done through the same store call as
// the app, so roles, the version check and notices all apply.
func (c *Client) done(ctx context.Context, chatID int64, name string) string {
	if name == "" {
		return "Send /done and the task's name, e.g. /done Pour footings"
	}
	u, t, reply := c.task(ctx, chatID, name)
	if reply != "" {
		return reply
	}
	status := "Done"
	if _, err := c.Store.UpdateTask(ctx, u.ID, t.ID, store.TaskPatch{Status: &status, Version: t.Version, Via: "telegram"}); err != nil {
		return failed(err)
	}
	return "✅ " + t.Name + " is done"
}

// photo adds the largest size of a photo to the task its caption names, with
// the caption as a note, in one store call so followers get one notice.
func (c *Client) photo(ctx context.Context, m Message) string {
	caption := strings.TrimSpace(m.Caption)
	if caption == "" {
		return "Send the photo again with a caption that starts with the task's name, e.g. \"Pour footings, east side done\"."
	}
	u, t, reply := c.task(ctx, m.Chat.ID, caption)
	if reply != "" {
		return reply
	}
	largest := m.Photo[len(m.Photo)-1]
	projectID, err := c.Store.UploadTarget(ctx, u.ID, "task", t.ID)
	if err != nil {
		return failed(err)
	}
	body, err := c.Download(ctx, largest.FileID)
	if err != nil {
		return failed(err)
	}
	defer body.Close()
	a, err := c.Store.SaveFile(body, "telegram-photo.jpg", c.MaxBytes)
	if err != nil {
		return failed(err)
	}
	a.ProjectID, a.ParentType, a.ParentID = projectID, "task", t.ID
	if err := c.Store.AddAttachment(ctx, u.ID, a, caption); err != nil {
		os.Remove(c.Store.FilePath(a.ID))
		return failed(err)
	}
	return "📷 Added to " + t.Name
}

// task finds the one open task that text names for the chat's user. If
// there isn't exactly one, reply says why.
func (c *Client) task(ctx context.Context, chatID int64, text string) (u *store.User, t store.TaskRef, reply string) {
	u, err := c.Store.ChatUser(ctx, chatID)
	if err != nil {
		return nil, t, failed(err)
	}
	tasks, err := c.Store.MatchTasks(ctx, u.ID, text)
	switch {
	case err != nil:
		return nil, t, failed(err)
	case len(tasks) == 0:
		return nil, t, "No open task you can edit matches \"" + text + "\". Send /today for your tasks."
	case len(tasks) > 1:
		var b strings.Builder
		b.WriteString("Several tasks match. Send a more exact name:")
		for _, m := range tasks[:min(5, len(tasks))] {
			fmt.Fprintf(&b, "\n• %s (%s)", m.Name, m.Project)
		}
		return nil, t, b.String()
	}
	return u, tasks[0], ""
}

// failed turns an error into a reply. Store errors are written for users;
// anything else is logged.
func failed(err error) string {
	if se, ok := err.(*store.Error); ok {
		return se.Msg
	}
	slog.Error("telegram reply failed", "err", err)
	return "Something went wrong. Try again in a minute."
}

// ServeClient starts the client bot: messages and the morning reminders are
// handled in the background until ctx ends. Store notices reach it through
// Deliver.
func ServeClient(ctx context.Context, b *Bot, c *Client) {
	st := c.Store
	go func() {
		tick := time.NewTicker(15 * time.Minute)
		defer tick.Stop()
		for {
			if err := SendReminders(ctx, st, time.Now(), func(n store.Notice) { Deliver(b, st, n) }); err != nil {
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
		if err := b.SetCommands(ctx); err != nil {
			slog.Warn("telegram setMyCommands failed", "err", err)
		}
		err := b.Poll(ctx, func(m Message) {
			if reply := c.Reply(ctx, m); reply != "" {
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

// Deliver sends a notice to its users' linked chats, best effort. A chat that
// blocked the bot is unlinked.
// ponytail: fire-and-forget like email; a lost message on restart is
// accepted. Add an outbox table if delivery must survive restarts.
func Deliver(b *Bot, st *store.Store, n store.Notice) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	chats, err := st.TelegramChats(ctx, n.UserIDs)
	if err != nil {
		slog.Error("telegram notice failed", "err", err)
	}
	for _, chat := range chats {
		err := b.Send(ctx, chat, n.Text)
		switch {
		case Blocked(err):
			st.UnlinkTelegramChat(ctx, chat)
		case err != nil:
			slog.Error("telegram notice failed", "err", err)
		}
	}
}
