package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

const telegramCodeLifetime = 10 * time.Minute

// Notice is a message for some users. Who gets it is worked out inside the
// transaction that caused it; it is handed to OnNotice after the commit.
// Every notice goes to Telegram; one marked Email is also mailed, under
// Subject.
type Notice struct {
	UserIDs []string
	Text    string
	Subject string
	Email   bool
}

// OnNotice sets where notices go. Without it they are dropped. Set it before
// serving; it is not safe to change while requests run.
func (s *Store) OnNotice(f func(Notice)) { s.onNotice = f }

func (s *Store) emit(notices []Notice) {
	if s.onNotice == nil {
		return
	}
	for _, n := range notices {
		if len(n.UserIDs) > 0 {
			s.onNotice(n)
		}
	}
}

func userIDs(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	return list(ctx, q, scanString, query, args...)
}

// TelegramChats returns the chats linked to the users' enabled accounts.
func (s *Store) TelegramChats(ctx context.Context, userIDs []string) ([]int64, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	return list(ctx, s.db, func(r scanner) (id int64, err error) { return id, r.Scan(&id) },
		`SELECT l.chat_id FROM telegram_links l JOIN users u ON u.id = l.user_id AND u.disabled_at IS NULL
		WHERE l.user_id IN (?`+strings.Repeat(", ?", len(userIDs)-1)+`)`, anys(userIDs)...)
}

// Emails returns the addresses of the users' enabled accounts.
func (s *Store) Emails(ctx context.Context, userIDs []string) ([]string, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	return list(ctx, s.db, scanString, `SELECT email FROM users WHERE disabled_at IS NULL
		AND id IN (?`+strings.Repeat(", ?", len(userIDs)-1)+`)`, anys(userIDs)...)
}

func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func displayName(ctx context.Context, q querier, userID string) string {
	var name string
	q.QueryRowContext(ctx, `SELECT coalesce(nullif(name, ''), username) FROM users WHERE id = ?`, userID).Scan(&name)
	return name
}

// taskContext names a task's project and milestone for a notice.
func taskContext(ctx context.Context, q querier, taskID string) (task, project, milestone string) {
	q.QueryRowContext(ctx, `SELECT t.name, p.name, m.name FROM tasks t JOIN projects p ON p.id = t.project_id
		JOIN milestones m ON m.id = t.milestone_id WHERE t.id = ?`, taskID).Scan(&task, &project, &milestone)
	return
}

// taskFollowers are the project's owners and managers plus the task's
// assignees, except the actor.
func taskFollowers(ctx context.Context, q querier, actorID, projectID, taskID string) ([]string, error) {
	return userIDs(ctx, q, `SELECT user_id FROM project_memberships pm WHERE project_id = ? AND `+holds("pm", PermMembers)+` AND user_id <> ?
		UNION SELECT user_id FROM task_assignments WHERE task_id = ? AND user_id <> ?`, projectID, actorID, taskID, actorID)
}

// taskDoneNotice goes to the task's followers.
func (s *Store) taskDoneNotice(ctx context.Context, q querier, actorID, projectID, taskID string) (Notice, error) {
	ids, err := taskFollowers(ctx, q, actorID, projectID, taskID)
	task, project, milestone := taskContext(ctx, q, taskID)
	return Notice{UserIDs: ids, Text: fmt.Sprintf("✅ %s is done\n%s · %s\nMarked by %s\n%s/projects/",
		task, project, milestone, displayName(ctx, q, actorID), s.origin)}, err
}

// sharedNotice tells a task's followers that the actor added what (a file
// name or "a note") to the task or one of its subtasks, quoting note. Notes
// and files on milestones notify no one.
func (s *Store) sharedNotice(ctx context.Context, q querier, actorID, projectID, parentType, parentID, what, note string) (Notice, error) {
	taskID, subtask := parentID, ""
	switch parentType {
	case "task":
	case "subtask":
		if err := q.QueryRowContext(ctx, `SELECT task_id, name FROM subtasks WHERE id = ?`, parentID).Scan(&taskID, &subtask); err != nil {
			return Notice{}, err
		}
	default:
		return Notice{}, nil
	}
	ids, err := taskFollowers(ctx, q, actorID, projectID, taskID)
	task, project, milestone := taskContext(ctx, q, taskID)
	if subtask != "" {
		task = subtask + " (" + task + ")"
	}
	text := fmt.Sprintf("💬 %s added %s to %s\n", displayName(ctx, q, actorID), what, task)
	if r := []rune(note); len(r) > 300 {
		note = string(r[:300]) + "…"
	}
	if note != "" {
		text += "“" + note + "”\n"
	}
	return Notice{UserIDs: ids, Text: text + fmt.Sprintf("%s · %s\n%s/projects/", project, milestone, s.origin)}, err
}

// unblockedNotices go to the assignees, except the actor, of each open
// task whose last unfinished predecessor is doneID. Run it after the update.
func (s *Store) unblockedNotices(ctx context.Context, q querier, actorID, doneID string) ([]Notice, error) {
	next, err := list(ctx, q, scanPair, `SELECT t.id, t.name FROM task_dependencies d JOIN tasks t ON t.id = d.task_id
		WHERE d.predecessor_task_id = ? AND t.status <> 'Done' AND NOT EXISTS (SELECT 1 FROM task_dependencies o
		  JOIN tasks p ON p.id = o.predecessor_task_id WHERE o.task_id = t.id AND p.status <> 'Done')`, doneID)
	if err != nil {
		return nil, err
	}
	_, project, _ := taskContext(ctx, q, doneID)
	var notices []Notice
	for _, t := range next {
		ids, err := userIDs(ctx, q, `SELECT user_id FROM task_assignments WHERE task_id = ? AND user_id <> ?`, t[0], actorID)
		if err != nil {
			return nil, err
		}
		// Never name the finished task: an assignee may not be allowed to see it.
		notices = append(notices, Notice{UserIDs: ids, Text: fmt.Sprintf("🔓 %s can start: everything before it is done\n%s\n%s/projects/", t[1], project, s.origin)})
	}
	return notices, nil
}

// assignedNotice tells the people newly assigned to a task or milestone
// (kind), except the actor, by Telegram and email. Pending people aren't in
// after: their invitation covers them.
func (s *Store) assignedNotice(ctx context.Context, q querier, actorID, kind, id string, before, after []string) (Notice, error) {
	var added []string
	for _, user := range after {
		if user != actorID && !slices.Contains(before, user) {
			added = append(added, user)
		}
	}
	if len(added) == 0 {
		return Notice{}, nil
	}
	var what, where string
	if kind == "task" {
		task, project, milestone := taskContext(ctx, q, id)
		what, where = task, project+" · "+milestone
	} else {
		q.QueryRowContext(ctx, `SELECT m.name, p.name FROM milestones m JOIN projects p ON p.id = m.project_id WHERE m.id = ?`, id).Scan(&what, &where)
		what = "the milestone " + what
	}
	actor := displayName(ctx, q, actorID)
	return Notice{UserIDs: added, Email: true, Subject: fmt.Sprintf("%s assigned you to %s", actor, what),
		Text: fmt.Sprintf("📋 %s assigned you to %s\n%s\n%s/projects/", actor, what, where, s.origin)}, nil
}

// milestoneDoneNotice goes to everyone who sees the whole project, except the actor.
func (s *Store) milestoneDoneNotice(ctx context.Context, q querier, actorID string, m *Milestone) (Notice, error) {
	ids, err := userIDs(ctx, q, `SELECT user_id FROM project_memberships pm
		WHERE project_id = ? AND user_id <> ? AND `+holds("pm", PermSeeAll), m.ProjectID, actorID)
	var project string
	q.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, m.ProjectID).Scan(&project)
	return Notice{UserIDs: ids, Text: fmt.Sprintf("🏁 Milestone complete: %s\n%s\nMarked by %s\n%s/projects/",
		m.Name, project, displayName(ctx, q, actorID), s.origin)}, err
}

// DueReminders gives each user with a linked chat one notice listing their
// open tasks due on day (YYYY-MM-DD). Users with nothing due get none.
func (s *Store) DueReminders(ctx context.Context, day string) ([]Notice, error) {
	type row struct {
		user, task, project string
	}
	rows, err := list(ctx, s.db, func(r scanner) (x row, err error) { return x, r.Scan(&x.user, &x.task, &x.project) },
		`SELECT l.user_id, t.name, p.name FROM telegram_links l JOIN users u ON u.id = l.user_id AND u.disabled_at IS NULL
		JOIN task_assignments a ON a.user_id = l.user_id JOIN tasks t ON t.id = a.task_id JOIN projects p ON p.id = t.project_id
		WHERE t.due = ? AND t.status <> 'Done' AND p.archived_at IS NULL ORDER BY l.user_id, p.name, t.name`, day)
	var notices []Notice
	for _, x := range rows {
		if len(notices) == 0 || notices[len(notices)-1].UserIDs[0] != x.user {
			notices = append(notices, Notice{UserIDs: []string{x.user}, Text: "⏰ Due tomorrow"})
		}
		notices[len(notices)-1].Text += fmt.Sprintf("\n• %s (%s)", x.task, x.project)
	}
	return notices, err
}

// --- bot commands -------------------------------------------------------------

// TaskRef is a task as the bot shows it.
type TaskRef struct {
	ID, Name, Project, Due string
	Version                int
}

// taskRefFrom leaves out archived projects.
const taskRefFrom = `SELECT t.id, t.name, p.name, t.due, t.version FROM tasks t JOIN projects p ON p.id = t.project_id AND p.archived_at IS NULL`

func scanTaskRef(r scanner) (t TaskRef, err error) {
	return t, r.Scan(&t.ID, &t.Name, &t.Project, &t.Due, &t.Version)
}

// ChatUser returns the enabled account linked to chatID.
func (s *Store) ChatUser(ctx context.Context, chatID int64) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM telegram_links l JOIN users u ON u.id = l.user_id
		WHERE l.chat_id = ? AND u.disabled_at IS NULL`, chatID).Scan)
	return u, notFoundIf(err, "This chat isn't connected to Fieldline. Send /start for how to connect.")
}

// OpenTasks lists the tasks in the user's part that aren't Done, soonest first.
func (s *Store) OpenTasks(ctx context.Context, userID string) ([]TaskRef, error) {
	return list(ctx, s.db, scanTaskRef, taskRefFrom+memberOf("t.project_id", false)+`
		WHERE t.status <> 'Done' AND `+mineTask("t", "pm.user_id")+` ORDER BY t.due, t.name`, userID)
}

// MatchTasks finds the open tasks the user may work on that text names, ignoring
// case: the name contains text, or text starts with the name ("/done Pour
// slab, all good"). Exact names win over partial matches.
// ponytail: filters every open task the user can edit in Go, which keeps
// LIKE escaping and Unicode case out of SQL. Move it into SQL if that list
// gets large.
func (s *Store) MatchTasks(ctx context.Context, userID, text string) ([]TaskRef, error) {
	open, err := list(ctx, s.db, scanTaskRef, taskRefFrom+memberOf("t.project_id", false)+` WHERE t.status <> 'Done'
		AND (`+holds("pm", PermTasks)+` OR `+mineTask("t", "pm.user_id")+`) ORDER BY t.due, t.name`, userID)
	if err != nil {
		return nil, err
	}
	text = strings.ToLower(strings.TrimSpace(text))
	var exact, partial []TaskRef
	for _, t := range open {
		switch name := strings.ToLower(t.Name); {
		case name == text:
			exact = append(exact, t)
		case strings.Contains(name, text) || strings.HasPrefix(text, name):
			partial = append(partial, t)
		}
	}
	if len(exact) > 0 {
		return exact, nil
	}
	return partial, nil
}

// --- linking ------------------------------------------------------------------

// NormalizeTelegramCode accepts a code as typed ("abcd efgh", "/start ABCDEFGH").
func NormalizeTelegramCode(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "/start"))
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
}

// NewTelegramCode makes an 8-character one-time code (base32, about 40 bits)
// that links the user's Telegram chat. It replaces the user's older codes.
// ponytail: short so it can be typed; the 10-minute life and the per-user
// rate limit in the API keep guessing out of reach.
func (s *Store) NewTelegramCode(ctx context.Context, userID string) (string, error) {
	code := rand.Text()[:8]
	now := time.Now()
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_link_codes WHERE user_id = ? OR expires_at <= ?`, userID, db.Time(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO telegram_link_codes (code_hash, user_id, expires_at) VALUES (?, ?, ?)`,
			auth.HashToken(code), userID, db.Time(now.Add(telegramCodeLifetime)))
		return err
	})
	return code, err
}

// LinkTelegram consumes a code and links chatID to its account, replacing any
// earlier link of that account or of that chat.
func (s *Store) LinkTelegram(ctx context.Context, code string, chatID int64) (*User, error) {
	var u *User
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		var err error
		row := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM telegram_link_codes c JOIN users u ON u.id = c.user_id
			WHERE c.code_hash = ? AND c.expires_at > ? AND u.disabled_at IS NULL`, auth.HashToken(NormalizeTelegramCode(code)), db.Now())
		if u, err = scanUser(row.Scan); errors.Is(err, sql.ErrNoRows) {
			return fail(400, "That code is invalid or has expired")
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_link_codes WHERE user_id = ?`, u.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_links WHERE user_id = ? OR chat_id = ?`, u.ID, chatID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO telegram_links (user_id, chat_id, linked_at) VALUES (?, ?, ?)`, u.ID, chatID, db.Now()); err != nil {
			return err
		}
		return audit(ctx, tx, u.ID, "", "user.telegram", "%s connected Telegram", describe(ctx, tx, u.ID))
	})
	return u, err
}

// TelegramLinked reports whether the user has a linked chat.
func (s *Store) TelegramLinked(ctx context.Context, userID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM telegram_links WHERE user_id = ?`, userID).Scan(&n)
	return n > 0, err
}

// UnlinkTelegram removes the user's link.
func (s *Store) UnlinkTelegram(ctx context.Context, userID string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		if ok, err := changed(tx.ExecContext(ctx, `DELETE FROM telegram_links WHERE user_id = ?`, userID)); err != nil || !ok {
			return err
		}
		return audit(ctx, tx, userID, "", "user.telegram", "%s disconnected Telegram", describe(ctx, tx, userID))
	})
}

// UnlinkTelegramChat removes the link of a chat (the user sent /stop or
// blocked the bot). It reports whether there was one.
func (s *Store) UnlinkTelegramChat(ctx context.Context, chatID int64) (bool, error) {
	var userID string
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		if err := tx.QueryRowContext(ctx, `DELETE FROM telegram_links WHERE chat_id = ? RETURNING user_id`, chatID).Scan(&userID); err != nil {
			return err
		}
		return audit(ctx, tx, userID, "", "user.telegram", "%s disconnected Telegram", describe(ctx, tx, userID))
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// --- settings -----------------------------------------------------------------

// Setting reads a server-wide value; a missing key is "".
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	})
}
