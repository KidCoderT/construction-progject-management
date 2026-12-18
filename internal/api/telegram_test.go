package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"fieldline/internal/store"
	"fieldline/internal/telegram"
)

func TestTelegram(t *testing.T) {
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
	raj, ed, vee := h.signIn("raj"), h.signIn("eddie"), h.signIn("vee")
	projectID := str(h.expect(201, "POST", "/projects", J{"name": "Tower B", "start": "2026-01-01", "end": "2026-06-01"}, raj).body, "id")
	h.join(projectID, "ed@example.test", seesAllPlans, raj, ed)
	h.join(projectID, "vee@example.test", partOnly, raj, vee)
	milestone := h.expect(201, "POST", "/milestones", J{"projectId": projectID, "name": "Foundation", "due": "2026-06-01", "status": "Upcoming"}, raj).body
	task := h.expect(201, "POST", "/tasks", J{"projectId": projectID, "milestoneId": str(milestone, "id"), "name": "Pour footings", "due": "2026-05-01", "assigneeUserIds": []string{ids["eddie"]}}, raj).body
	h.drain() // Ed is assigned; members change only their own tasks

	bot := &telegram.Client{Store: h.store}
	Reply := func(m telegram.Message) string { return bot.Reply(ctx, m) }
	msg := func(text string, chat int64, kind string) telegram.Message {
		var m telegram.Message
		m.Text, m.Chat.ID, m.Chat.Type = text, chat, kind
		return m
	}
	next := func(want ...string) store.Notice {
		t.Helper()
		select {
		case n := <-h.notices:
			slices.Sort(n.UserIDs)
			slices.Sort(want)
			check(t, slices.Equal(n.UserIDs, want), "notice to %v, want %v: %q", n.UserIDs, want, n.Text)
			return n
		default:
			t.Fatalf("no notice, want one to %v", want)
			return store.Notice{}
		}
	}
	quiet := func() {
		t.Helper()
		select {
		case n := <-h.notices:
			t.Fatalf("unexpected notice to %v: %q", n.UserIDs, n.Text)
		default:
		}
	}

	// Linking: the deep link carries the code; tapping Start sends "/start <code>".
	check(t, h.expect(200, "GET", "/telegram", nil, ed).body.(J)["connected"] == false, "ed starts unlinked")
	link := h.expect(200, "POST", "/telegram/link", nil, ed).body
	code := str(link, "code")
	check(t, len(code) == 8 && str(link, "url") == "https://t.me/fieldline_test_bot?start="+code, "link: %v", link)
	check(t, Reply(msg("/start "+code, 101, "group")) == "", "group chats are ignored")
	check(t, strings.HasPrefix(Reply(msg("/start "+code, 101, "private")), "Connected as Ed"), "deep link links")
	check(t, strings.Contains(Reply(msg("/start "+code, 102, "private")), "invalid"), "a code works once")
	check(t, h.expect(200, "GET", "/telegram", nil, ed).body.(J)["connected"] == true, "ed is linked")
	// Typed by hand, in lower case with a space.
	code = str(h.expect(200, "POST", "/telegram/link", nil, vee).body, "code")
	check(t, strings.HasPrefix(Reply(msg(strings.ToLower(code[:4]+" "+code[4:]), 202, "private")), "Connected as Vee"), "typed code links")
	code = str(h.expect(200, "POST", "/telegram/link", nil, raj).body, "code")
	Reply(msg(code, 303, "private"))

	// Done goes to owners and managers plus the task's assignees. Vee, who
	// sees only her part, isn't assigned, so can't see it, and the actor (ed)
	// is never told about their own change.
	taskID := str(task, "id")
	task = h.expect(200, "PATCH", "/tasks/"+taskID, J{"version": num(task, "version"), "status": "Done"}, ed).body
	n := next(ids["raj"])
	check(t, strings.Contains(n.Text, "Pour footings is done") && strings.Contains(n.Text, "Tower B") && strings.Contains(n.Text, "Ed"), "text: %q", n.Text)
	task = h.expect(200, "PATCH", "/tasks/"+taskID, J{"version": num(task, "version"), "status": "Done", "name": "Pour footings"}, raj).body
	quiet() // still Done: no repeat

	// Assigning tells only the newly assigned.
	task = h.expect(200, "PATCH", "/tasks/"+taskID, J{"version": num(task, "version"), "status": "In progress", "assigneeUserIds": []string{ids["vee"]}}, raj).body
	check(t, strings.Contains(next(ids["vee"]).Text, "Raj assigned you to Pour footings"), "assignment notice")
	task = h.expect(200, "PATCH", "/tasks/"+taskID, J{"version": num(task, "version"), "assigneeUserIds": []string{ids["vee"], ids["eddie"]}}, raj).body
	next(ids["eddie"])
	// Now assigned, Vee hears about Done too.
	h.expect(200, "PATCH", "/tasks/"+taskID, J{"version": num(task, "version"), "status": "Done"}, ed)
	next(ids["vee"], ids["raj"])

	// Milestones go to everyone who sees the whole project.
	var version int // task edits re-sync the milestone deadline and bump its version
	h.db.W.QueryRow(`SELECT version FROM milestones WHERE id = ?`, str(milestone, "id")).Scan(&version)
	h.expect(200, "PATCH", "/milestones/"+str(milestone, "id"), J{"version": version, "status": "Complete"}, raj)
	check(t, strings.Contains(next(ids["eddie"]).Text, "Milestone complete: Foundation"), "milestone notice")

	// Finishing the last blocker tells the waiting task's assignees, except the actor.
	newTask := func(name string, assignees []string, preds ...string) string {
		return str(h.expect(201, "POST", "/tasks", J{"projectId": projectID, "milestoneId": str(milestone, "id"), "name": name, "due": "2026-05-10",
			"assigneeUserIds": assignees, "predecessorTaskIds": preds}, raj).body, "id")
	}
	rebar, forms := newTask("Tie rebar", []string{}), newTask("Set formwork", []string{ids["eddie"]})
	next(ids["eddie"]) // assigned
	newTask("Pour slab", []string{ids["raj"], ids["eddie"], ids["vee"]}, rebar, forms)
	next(ids["eddie"], ids["vee"]) // assigned
	h.expect(200, "PATCH", "/tasks/"+rebar, J{"version": 1, "status": "Done"}, raj)
	quiet() // no assignees, so Ed isn't told; formwork is still open
	h.expect(200, "PATCH", "/tasks/"+forms, J{"version": 1, "status": "Done"}, ed)
	next(ids["raj"])
	n = next(ids["vee"], ids["raj"])
	check(t, n.Text == "🔓 Pour slab can start: everything before it is done\nTower B\n"+h.origin+"/projects/", "unblocked: %q", n.Text)

	// Reminders: once a day from 08:00, each linked assignee gets their open
	// tasks due tomorrow.
	newTask("Strip forms", []string{ids["eddie"]})
	next(ids["eddie"])
	var reminders []store.Notice
	remind := func(at time.Time) {
		t.Helper()
		if err := telegram.SendReminders(ctx, h.store, at, func(n store.Notice) { reminders = append(reminders, n) }); err != nil {
			t.Fatal(err)
		}
	}
	morning := time.Date(2026, 5, 9, 7, 59, 0, 0, time.Local)
	remind(morning)
	check(t, len(reminders) == 0, "nothing before 08:00: %v", reminders)
	remind(morning.Add(time.Minute))
	to := map[string]string{}
	for _, n := range reminders {
		check(t, len(n.UserIDs) == 1, "reminder to %v", n.UserIDs)
		to[n.UserIDs[0]] = n.Text
	}
	check(t, len(reminders) == 3 && len(to) == 3 && to[ids["raj"]] != "" && to[ids["vee"]] != "", "reminders: %v", reminders)
	check(t, to[ids["eddie"]] == "⏰ Due tomorrow\n• Pour slab (Tower B)\n• Strip forms (Tower B)", "ed's reminder: %q", to[ids["eddie"]])
	remind(morning.Add(3 * time.Hour))
	check(t, len(reminders) == 3, "sent twice in a day")

	// /today lists ed's open tasks, soonest first.
	day := func(days int) string { return time.Now().AddDate(0, 0, days).Format(time.DateOnly) }
	for name, due := range map[string]string{"Backfill": day(0), "Cure slab": day(3)} {
		h.expect(201, "POST", "/tasks", J{"projectId": projectID, "milestoneId": str(milestone, "id"), "name": name, "due": due,
			"assigneeUserIds": []string{ids["eddie"]}}, raj)
		next(ids["eddie"])
	}
	later, _ := time.Parse(time.DateOnly, day(3))
	got := Reply(msg("/today", 101, "private"))
	check(t, got == "Your open tasks:\n• Pour slab (Tower B): overdue\n• Strip forms (Tower B): overdue\n• Backfill (Tower B): today\n• Cure slab (Tower B): "+later.Format("Mon 2 Jan"), "/today: %q", got)
	check(t, strings.HasPrefix(Reply(msg("/today", 999, "private")), "This chat isn't connected"), "/today from an unlinked chat")

	// /done: one match is marked Done like in the app; several ask for more.
	got = Reply(msg("/done slab", 101, "private"))
	check(t, got == "Several tasks match. Send a more exact name:\n• Pour slab (Tower B)\n• Cure slab (Tower B)", "ambiguous: %q", got)
	got = Reply(msg("/done strip forms, all stacked", 101, "private"))
	check(t, got == "✅ Strip forms is done", "/done: %q", got)
	check(t, strings.Contains(next(ids["raj"]).Text, "Strip forms is done"), "done notice")
	// A member works only on their part.
	got = Reply(msg("/done Cure slab", 202, "private"))
	check(t, strings.HasPrefix(got, "No open task you can edit"), "a member's /done on someone else's task: %q", got)
	var status string
	h.db.W.QueryRow(`SELECT status FROM tasks WHERE name = 'Cure slab'`).Scan(&status)
	check(t, status == "Not started", "a member changed the task: %s", status)
	quiet()

	// A captioned photo lands on the task its caption names, plus a note.
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
	var fetched string
	bot.MaxBytes = 2048
	bot.Download = func(_ context.Context, fileID string) (io.ReadCloser, error) {
		fetched = fileID
		return io.NopCloser(bytes.NewReader(png)), nil
	}
	var photo telegram.Message
	json.Unmarshal([]byte(`{"chat": {"id": 101, "type": "private"}, "caption": "Backfill, north side compacted",
		"photo": [{"file_id": "small"}, {"file_id": "large"}]}`), &photo)
	got = Reply(photo)
	check(t, got == "📷 Added to Backfill" && fetched == "large", "photo: %q, fetched %q", got, fetched)
	ws := h.expect(200, "GET", "/workspace", nil, ed).body
	backfill := str(find(ws, "tasks", "name", "Backfill"), "id")
	file := find(ws, "files", "parentId", backfill)
	check(t, str(file, "mimeType") == "image/png" && str(file, "originalName") == "telegram-photo.jpg", "photo file: %v", file)
	check(t, str(find(ws, "notes", "parentId", backfill), "body") == "Backfill, north side compacted", "photo note")
	// One notice for the photo and its caption, to the owner: ed is the
	// assignee but sent it.
	n = next(ids["raj"])
	check(t, n.Text == "💬 Ed added telegram-photo.jpg to Backfill\n“Backfill, north side compacted”\nTower B · Foundation\n"+h.origin+"/projects/", "photo notice: %q", n.Text)
	quiet()

	// Notes and files on a task or its subtasks go to owners, managers and
	// assignees, except whoever added them. Vee isn't assigned.
	h.expect(201, "POST", "/tasks/"+backfill+"/notes", J{"body": "Compaction test passed"}, raj)
	check(t, strings.HasPrefix(next(ids["eddie"]).Text, "💬 Raj added a note to Backfill\n“Compaction test passed”\n"), "note notice")
	check(t, h.upload("/tasks/"+backfill+"/files", "report.png", png, raj).status == 201, "upload")
	check(t, strings.HasPrefix(next(ids["eddie"]).Text, "💬 Raj added report.png to Backfill\nTower B"), "file notice")
	subtask := str(h.expect(201, "POST", "/subtasks", J{"taskId": backfill, "name": "Moisture check", "due": "2026-05-01", "ownerAssigneeId": ids["eddie"]}, raj).body, "id")
	h.expect(201, "POST", "/subtasks/"+subtask+"/notes", J{"body": "Dry"}, ed)
	check(t, strings.HasPrefix(next(ids["raj"]).Text, "💬 Ed added a note to Moisture check (Backfill)\n“Dry”\n"), "subtask note notice")
	quiet()
	photo.Chat.ID, photo.Caption = 202, "Pour slab, forms checked"
	check(t, Reply(photo) == "📷 Added to Pour slab", "a member's photo on their task")
	check(t, strings.Contains(next(ids["eddie"], ids["raj"]).Text, "Vee added telegram-photo.jpg to Pour slab"), "photo notice")
	check(t, Reply(msg("/done Pour slab", 202, "private")) == "✅ Pour slab is done", "a member's /done on their task")
	check(t, strings.Contains(next(ids["eddie"], ids["raj"]).Text, "Pour slab is done"), "done notice")
	photo.Caption = ""
	check(t, strings.Contains(Reply(photo), "caption"), "a photo needs a caption")

	// Disconnecting: /stop in Telegram, or the button in the app.
	check(t, strings.HasPrefix(Reply(msg("/stop", 202, "private")), "Disconnected"), "/stop unlinks")
	check(t, h.expect(200, "GET", "/telegram", nil, vee).body.(J)["connected"] == false, "vee unlinked")
	h.expect(204, "DELETE", "/telegram", nil, ed)
	check(t, h.expect(200, "GET", "/telegram", nil, ed).body.(J)["connected"] == false, "ed unlinked")

	// Notices don't depend on a linked chat; the bot looks the chats up.
	chats, err := h.store.TelegramChats(ctx, []string{ids["eddie"], ids["vee"], ids["raj"]})
	check(t, err == nil && slices.Equal(chats, []int64{303}), "chats: %v, %v", chats, err)
	newTask("Seal deck", []string{ids["vee"]})
	next(ids["vee"])
}
