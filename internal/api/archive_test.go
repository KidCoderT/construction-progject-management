package api_test

import (
	"context"
	"strings"
	"testing"

	"fieldline/internal/telegram"
)

func TestArchive(t *testing.T) {
	f := newFixture(t)
	h, owner, editor, viewer := f.h, f.owner, f.editor, f.viewer
	ctx := context.Background()
	p := f.project

	// Everything the writes below act on exists before the archive.
	subtask := str(h.expect(201, "POST", "/subtasks", J{"taskId": f.task, "name": "Studs", "due": "2026-05-01", "ownerAssigneeId": viewer.ID}, owner.cookie).body, "id")
	note := str(h.expect(201, "POST", "/tasks/"+f.task+"/notes", J{"body": "Mine"}, viewer.cookie).body, "id")
	file := f.upload("/tasks/"+f.task, viewer)
	trashedNote := str(h.expect(201, "POST", "/tasks/"+f.task+"/notes", J{"body": "Gone"}, owner.cookie).body, "id")
	trashedFile := f.upload("/tasks/"+f.task, owner)
	h.expect(204, "DELETE", "/notes/"+trashedNote, nil, owner.cookie)
	h.expect(204, "DELETE", "/files/"+trashedFile, nil, owner.cookie)
	_, invitation := h.invite(p, "open@example.test", "viewer", owner.cookie)
	// An invitee to this project and another one.
	token, _ := h.invite(p, "late@example.test", "editor", owner.cookie)
	other := str(h.expect(201, "POST", "/projects", J{"name": "Other", "start": "2026-01-01", "end": "2026-12-31"}, owner.cookie).body, "id")
	otherToken, _ := h.invite(other, "late@example.test", "editor", owner.cookie)
	// The viewer's chat is linked, and their task is due tomorrow.
	code, err := h.store.NewTelegramCode(ctx, viewer.ID)
	if err == nil {
		_, err = h.store.LinkTelegram(ctx, code, 42)
	}
	if err != nil {
		t.Fatal(err)
	}
	bot := &telegram.Client{Store: h.store}
	reply := func(text string) string {
		var m telegram.Message
		m.Text, m.Chat.ID, m.Chat.Type = text, 42, "private"
		return bot.Reply(ctx, m)
	}
	check(t, strings.Contains(reply("/today"), "Walls"), "/today before the archive")
	reminders, err := h.store.DueReminders(ctx, "2026-05-01")
	check(t, err == nil && len(reminders) == 1, "a reminder before the archive: %v %v", reminders, err)

	h.expect(403, "POST", "/projects/"+p+"/archive", nil, editor.cookie)
	h.expect(204, "POST", "/projects/"+p+"/archive", nil, owner.cookie)

	t.Run("every write is refused", func(t *testing.T) {
		writes := []struct {
			method, path string
			body         any
			w            person
		}{
			{"POST", "/projects/" + p + "/archive", nil, owner},
			{"PATCH", "/projects/" + p, J{"version": 1, "name": "Renamed"}, owner},
			{"POST", "/projects/" + p + "/invitations", J{"email": "new@example.test", "role": "editor"}, owner},
			{"DELETE", "/projects/" + p + "/invitations/" + invitation, nil, owner},
			{"PATCH", "/projects/" + p + "/members/" + editor.ID, J{"role": "viewer"}, owner},
			{"DELETE", "/projects/" + p + "/members/" + editor.ID, nil, owner},
			{"POST", "/projects/" + p + "/primary-owner", J{"userId": editor.ID}, owner},
			{"POST", "/milestones", J{"projectId": p, "name": "New", "due": "2026-06-01"}, owner},
			{"PATCH", "/milestones/" + f.milestone, J{"version": 1, "name": "Renamed"}, owner},
			{"DELETE", "/milestones/" + f.milestone, nil, owner},
			{"POST", "/tasks", J{"projectId": p, "milestoneId": f.milestone, "name": "New", "due": "2026-05-01"}, owner},
			{"PATCH", "/tasks/" + f.task, J{"version": 1, "status": "Done"}, owner},
			{"PATCH", "/tasks/" + f.task, J{"version": 1, "status": "Done"}, viewer},
			{"DELETE", "/tasks/" + f.task, nil, owner},
			{"POST", "/tasks/" + f.task + "/notes", J{"body": "Late"}, viewer},
			{"POST", "/subtasks", J{"taskId": f.task, "name": "New", "due": "2026-05-01", "ownerAssigneeId": viewer.ID}, owner},
			{"PATCH", "/subtasks/" + subtask, J{"version": 1, "status": "Done"}, viewer},
			{"DELETE", "/subtasks/" + subtask, nil, owner},
			{"POST", "/subtasks/" + subtask + "/notes", J{"body": "Late"}, viewer},
			{"DELETE", "/notes/" + note, nil, viewer},
			{"DELETE", "/files/" + file, nil, viewer},
			{"POST", "/notes/" + trashedNote + "/restore", nil, owner},
			{"POST", "/files/" + trashedFile + "/restore", nil, owner},
		}
		for _, wr := range writes {
			r := h.request(wr.method, wr.path, wr.body, wr.w.cookie)
			check(t, r.status == 409 && str(r.body, "message") == "Project is archived", "%s %s: %d %v", wr.method, wr.path, r.status, r.body)
		}
		for _, parent := range []string{"/tasks/" + f.task, "/milestones/" + f.milestone} {
			r := h.upload(parent+"/files", "site.png", png, owner.cookie)
			check(t, r.status == 409, "upload to %s: %d %v", parent, r.status, r.body)
		}
		check(t, strings.HasPrefix(reply("/done Walls"), "No open task you can edit matches"), "/done: %q", reply("/done Walls"))
	})

	t.Run("reads still work, and the workspace hides the project unless asked", func(t *testing.T) {
		for _, w := range []person{owner, viewer} {
			ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
			check(t, find(ws, "projects", "id", p) == nil && find(ws, "memberships", "projectId", p) == nil, "%s: archived project listed", w.Username)
			check(t, find(ws, "tasks", "id", f.task) == nil && find(ws, "milestones", "id", f.milestone) == nil, "%s: archived work listed", w.Username)
			ws = h.expect(200, "GET", "/workspace?archived=1", nil, w.cookie).body
			check(t, str(find(ws, "projects", "id", p), "archivedAt") != "", "%s: archived project with ?archived=1: %v", w.Username, list(ws, "projects"))
			check(t, find(ws, "tasks", "id", f.task) != nil, "%s: archived work with ?archived=1", w.Username)
			h.expect(200, "GET", "/files/"+file, nil, w.cookie)
		}
		check(t, field(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", other), "archivedAt") == nil, "other project stays")
		h.expect(200, "GET", "/projects/"+p+"/members", nil, owner.cookie)
		h.expect(200, "GET", "/projects/"+p+"/deleted", nil, owner.cookie)
	})

	t.Run("reminders and /today leave archived projects out", func(t *testing.T) {
		reminders, err := h.store.DueReminders(ctx, "2026-05-01")
		check(t, err == nil && len(reminders) == 0, "reminders: %v %v", reminders, err)
		check(t, !strings.Contains(reply("/today"), "Walls"), "/today: %q", reply("/today"))
	})

	t.Run("an archived project's invitation stays open and can't be accepted", func(t *testing.T) {
		r := h.accept(token, "Late", "late")
		check(t, r.status == 409 && r.cookie == "", "the archived project's link: %d %v", r.status, r.body)
		r = h.accept(otherToken, "Late", "late")
		check(t, r.status == 200, "the other project's link: %v", r.body)
		ws := h.expect(200, "GET", "/workspace?archived=1", nil, r.cookie).body
		check(t, sameSet(idsOf(ws, "projects"), []string{other}), "joined only the other project: %v", idsOf(ws, "projects"))
		check(t, len(list(h.expect(200, "GET", "/invitations/mine", nil, r.cookie).body, "invitations")) == 0, "an archived project's invitation isn't offered")
		var id string
		h.db.R.QueryRow(`SELECT id FROM invitations WHERE email = 'late@example.test' AND project_id = ? AND accepted_at IS NULL AND revoked_at IS NULL`, p).Scan(&id)
		check(t, id != "", "the archived project's invitation stays open")
		h.expect(409, "POST", "/invitations/"+id+"/accept", nil, r.cookie)
		h.expect(409, "POST", "/invitations/"+id+"/decline", nil, r.cookie)
	})

	t.Run("only owners unarchive, and then writes work again", func(t *testing.T) {
		h.expect(403, "POST", "/projects/"+p+"/unarchive", nil, editor.cookie)
		h.expect(204, "POST", "/projects/"+p+"/unarchive", nil, owner.cookie)
		check(t, field(find(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "projects", "id", p), "archivedAt") == nil, "unarchived")
		h.expect(201, "POST", "/tasks/"+f.task+"/notes", J{"body": "Back"}, viewer.cookie)
		check(t, len(h.audits(`action IN ('project.archive', 'project.unarchive')`)) == 2, "audited: %v", h.audits(`action LIKE 'project.%'`))
	})
}
