package api_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"fieldline/internal/store"
)

// trashFixture is a project with an editor and a viewer, and a task
// assigned to the viewer.
type trashFixture struct {
	h                        *harness
	owner, editor, viewer    person
	project, milestone, task string
}

func newTrashFixture(t *testing.T) *trashFixture {
	h := newHarness(t)
	f := &trashFixture{h: h, owner: h.newPerson(store.Admin), editor: h.newPerson(store.Member), viewer: h.newPerson(store.Member)}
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

func (f *trashFixture) newTask() string {
	return str(f.h.expect(201, "POST", "/tasks", J{"projectId": f.project, "milestoneId": f.milestone, "name": "Walls", "due": "2026-05-01",
		"assigneeUserIds": []string{f.viewer.ID}}, f.owner.cookie).body, "id")
}

var png = []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}

// upload adds a photo to a task or milestone ("/tasks/…") and returns its id.
func (f *trashFixture) upload(parent string, w person) string {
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
	f := newTrashFixture(t)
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
		h.expect(204, "DELETE", "/projects/"+f.project, nil, owner.cookie)
		check(t, !onDisk(h, onProject), "project delete removes its deleted file")
	})
}
