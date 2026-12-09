package api_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"fieldline/internal/db"
	"fieldline/internal/store"
)

// fixture is a project with an editor and a viewer, and a task
// assigned to the viewer.
type fixture struct {
	h                        *harness
	owner, editor, viewer    person
	project, milestone, task string
}

func newFixture(t *testing.T) *fixture {
	h := newHarness(t)
	f := &fixture{h: h, owner: h.newPerson(store.Admin), editor: h.newPerson(store.Member), viewer: h.newPerson(store.Member)}
	f.project = str(h.expect(201, "POST", "/projects", J{"name": "Trash", "start": "2026-01-01", "end": "2026-12-31"}, f.owner.cookie).body, "id")
	for _, w := range []struct {
		person
		role store.Role
	}{{f.editor, store.Editor}, {f.viewer, store.Viewer}} {
		if _, err := h.store.Invite(context.Background(), f.owner.User, f.project, store.InviteInput{Email: w.Email, Role: w.role}); err != nil {
			t.Fatal(err)
		}
	}
	f.milestone = str(h.expect(201, "POST", "/milestones", J{"projectId": f.project, "name": "Frame", "due": "2026-06-01"}, f.owner.cookie).body, "id")
	f.task = f.newTask()
	return f
}

func (f *fixture) newTask() string {
	return str(f.h.expect(201, "POST", "/tasks", J{"projectId": f.project, "milestoneId": f.milestone, "name": "Walls", "due": "2026-05-01",
		"assigneeUserIds": []string{f.viewer.ID}}, f.owner.cookie).body, "id")
}

var png = []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}

// upload adds a photo to a task or milestone ("/tasks/…") and returns its id.
func (f *fixture) upload(parent string, w person) string {
	f.h.t.Helper()
	r := f.h.upload(parent+"/files", "site.png", png, w.cookie)
	if r.status != 201 {
		f.h.t.Fatalf("upload: %d %v", r.status, r.body)
	}
	return str(r.body, "id")
}

func onDisk(h *harness, fileID string) bool {
	_, err := os.Stat(h.store.FilePath(fileID))
	return err == nil
}

// audits lists "action: summary" for the audit entries that match where.
func (h *harness) audits(where string) []string {
	h.t.Helper()
	rows, err := h.db.R.Query(`SELECT action || ': ' || summary FROM audit_log WHERE ` + where + ` ORDER BY id`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestTrash(t *testing.T) {
	f := newFixture(t)
	h, owner, editor, viewer := f.h, f.owner, f.editor, f.viewer

	t.Run("deleted notes and files are hidden from every read until restored", func(t *testing.T) {
		note := str(h.expect(201, "POST", "/tasks/"+f.task+"/notes", J{"body": "Studs checked"}, viewer.cookie).body, "id")
		file := f.upload("/tasks/"+f.task, viewer)
		h.expect(204, "DELETE", "/notes/"+note, nil, viewer.cookie)
		h.expect(204, "DELETE", "/files/"+file, nil, viewer.cookie)

		for _, w := range []person{owner, viewer} {
			ws := h.expect(200, "GET", "/workspace", nil, w.cookie).body
			check(t, find(ws, "notes", "id", note) == nil && find(ws, "files", "id", file) == nil, "%s sees deleted items", w.Username)
			h.expect(404, "GET", "/files/"+file, nil, w.cookie)
		}
		h.expect(404, "DELETE", "/notes/"+note, nil, owner.cookie)
		h.expect(404, "DELETE", "/files/"+file, nil, owner.cookie)
		check(t, onDisk(h, file), "the file stays on disk until the purge")

		items := h.expect(200, "GET", "/projects/"+f.project+"/deleted", nil, owner.cookie).body.([]any)
		check(t, len(items) == 2, "recently deleted: %v", items)
		for _, it := range items {
			check(t, str(it, "deletedBy") == viewer.Name && str(it, "parentType") == "task" && str(it, "parentId") == f.task && str(it, "deletedAt") != "", "item: %v", it)
		}
		check(t, str(items[0], "kind") != str(items[1], "kind"), "one note and one file: %v", items)
		h.expect(403, "GET", "/projects/"+f.project+"/deleted", nil, editor.cookie)

		for _, w := range []person{editor, viewer} {
			h.expect(403, "POST", "/files/"+file+"/restore", nil, w.cookie)
			h.expect(403, "POST", "/notes/"+note+"/restore", nil, w.cookie)
		}
		h.expect(204, "POST", "/files/"+file+"/restore", nil, owner.cookie)
		h.expect(204, "POST", "/notes/"+note+"/restore", nil, owner.cookie)
		h.expect(404, "POST", "/files/"+file+"/restore", nil, owner.cookie)
		h.expect(200, "GET", "/files/"+file, nil, viewer.cookie)
		ws := h.expect(200, "GET", "/workspace", nil, viewer.cookie).body
		check(t, find(ws, "notes", "id", note) != nil && find(ws, "files", "id", file) != nil, "restored items are back")
		check(t, len(h.expect(200, "GET", "/projects/"+f.project+"/deleted", nil, owner.cookie).body.([]any)) == 0, "nothing left to restore")

		summaries := h.audits(`action LIKE 'note.%' OR action LIKE 'file.%'`)
		want := []string{
			`note.delete: Deleted note "Studs checked" on task "Walls" in "Trash"`,
			`file.delete: Deleted file "site.png" on task "Walls" in "Trash"`,
			`file.restore: Restored file "site.png" on task "Walls" in "Trash"`,
			`note.restore: Restored note "Studs checked" on task "Walls" in "Trash"`,
		}
		check(t, strings.Join(summaries, "\n") == strings.Join(want, "\n"), "audit:\n%s", strings.Join(summaries, "\n"))
	})

	t.Run("the purge removes deletions older than its cutoff, with their files", func(t *testing.T) {
		old, recent := f.upload("/tasks/"+f.task, owner), f.upload("/tasks/"+f.task, owner)
		oldNote := str(h.expect(201, "POST", "/tasks/"+f.task+"/notes", J{"body": "Old"}, owner.cookie).body, "id")
		for _, path := range []string{"/files/" + old, "/files/" + recent, "/notes/" + oldNote} {
			h.expect(204, "DELETE", path, nil, owner.cookie)
		}
		now := time.Now()
		h.sql(`UPDATE attachments SET deleted_at = ? WHERE id = ?`, db.Time(now.Add(-73*time.Hour)), old)
		h.sql(`UPDATE notes SET deleted_at = ? WHERE id = ?`, db.Time(now.Add(-73*time.Hour)), oldNote)
		if err := h.store.PurgeDeleted(context.Background(), now.Add(-store.RestoreWindow)); err != nil {
			t.Fatal(err)
		}
		check(t, !onDisk(h, old) && onDisk(h, recent), "only the old file leaves the disk")
		var rows int
		h.db.R.QueryRow(`SELECT (SELECT count(*) FROM attachments WHERE id IN (?, ?)) + (SELECT count(*) FROM notes WHERE id = ?)`, old, recent, oldNote).Scan(&rows)
		check(t, rows == 1, "only the recent deletion is left: %d rows", rows)
		h.expect(204, "POST", "/files/"+recent+"/restore", nil, owner.cookie)
	})

	t.Run("deleting a task, subtask or milestone says and audits what goes with it", func(t *testing.T) {
		preview := func(path string, w person) any {
			return h.expect(200, "GET", path+"/delete-preview", nil, w.cookie).body
		}
		m := str(h.expect(201, "POST", "/milestones", J{"projectId": f.project, "name": "Roof", "due": "2026-07-01"}, owner.cookie).body, "id")
		task := str(h.expect(201, "POST", "/tasks", J{"projectId": f.project, "milestoneId": m, "name": "Trusses", "due": "2026-05-01"}, owner.cookie).body, "id")
		sub := str(h.expect(201, "POST", "/subtasks", J{"taskId": task, "name": "Bracing", "due": "2026-05-01", "ownerAssigneeId": viewer.ID}, owner.cookie).body, "id")
		f.upload("/tasks/"+task, owner)
		f.upload("/tasks/"+task, owner)
		f.upload("/milestones/"+m, owner)
		h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "On the task"}, owner.cookie)
		h.expect(201, "POST", "/subtasks/"+sub+"/notes", J{"body": "On the subtask"}, owner.cookie)
		gone := str(h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "Already deleted"}, owner.cookie).body, "id")
		h.expect(204, "DELETE", "/notes/"+gone, nil, owner.cookie)

		h.expect(403, "GET", "/tasks/"+task+"/delete-preview", nil, editor.cookie)
		h.expect(403, "GET", "/milestones/"+m+"/delete-preview", nil, editor.cookie)
		h.expect(404, "GET", "/tasks/"+task+"/delete-preview", nil, h.newPerson(store.Member).cookie)
		lost := preview("/tasks/"+task, owner)
		check(t, num(lost, "files") == 2 && num(lost, "notes") == 2, "task: %v", lost)
		lost = preview("/subtasks/"+sub, owner)
		check(t, num(lost, "files") == 0 && num(lost, "notes") == 1, "subtask: %v", lost)
		lost = preview("/milestones/"+m, owner)
		check(t, num(lost, "files") == 1 && num(lost, "notes") == 0, "milestone: %v", lost)

		h.expect(204, "DELETE", "/subtasks/"+sub, nil, owner.cookie)
		h.expect(409, "DELETE", "/milestones/"+m, nil, owner.cookie)
		h.expect(204, "DELETE", "/tasks/"+task, nil, owner.cookie)
		h.expect(204, "DELETE", "/milestones/"+m, nil, owner.cookie)
		got := h.audits(`action IN ('task.delete', 'subtask.delete', 'milestone.delete')`)
		check(t, len(got) == 3, "audit: %v", got)
		check(t, got[0] == `subtask.delete: Deleted subtask "Bracing" in "Trash" with note "On the subtask"`, "subtask: %s", got[0])
		// Notes made in the same second have no fixed order.
		check(t, strings.HasPrefix(got[1], `task.delete: Deleted task "Trusses" in "Trash" with file "site.png", file "site.png", note `) &&
			strings.Contains(got[1], `note "On the task"`) && strings.Contains(got[1], `note "Already deleted" (already deleted)`), "task: %s", got[1])
		check(t, got[2] == `milestone.delete: Deleted milestone "Roof" in "Trash" with file "site.png"`, "milestone: %s", got[2])
	})

	t.Run("deleting a task, milestone or project removes deleted files from disk", func(t *testing.T) {
		task := f.newTask()
		onTask := f.upload("/tasks/"+task, owner)
		h.expect(204, "DELETE", "/files/"+onTask, nil, owner.cookie)
		h.expect(204, "DELETE", "/tasks/"+task, nil, owner.cookie)
		check(t, !onDisk(h, onTask), "task delete removes its deleted file")

		m := str(h.expect(201, "POST", "/milestones", J{"projectId": f.project, "name": "Roof", "due": "2026-07-01"}, owner.cookie).body, "id")
		onMilestone := f.upload("/milestones/"+m, owner)
		h.expect(204, "DELETE", "/files/"+onMilestone, nil, owner.cookie)
		h.expect(204, "DELETE", "/milestones/"+m, nil, owner.cookie)
		check(t, !onDisk(h, onMilestone), "milestone delete removes its deleted file")

		onProject := f.upload("/milestones/"+f.milestone, owner)
		h.expect(204, "DELETE", "/files/"+onProject, nil, owner.cookie)
		h.expect(204, "POST", "/projects/"+f.project+"/archive", nil, owner.cookie)
		h.expect(204, "DELETE", "/system/projects/"+f.project, nil, h.newPerson(store.Superadmin).cookie)
		check(t, !onDisk(h, onProject), "project delete removes its deleted file")
	})
}
