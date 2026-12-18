package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"fieldline/internal/db"
)

// --- notes ----------------------------------------------------------------------

// AddNote appends a note to a task or subtask.
func (s *Store) AddNote(ctx context.Context, u *User, parentType, parentID, body string) (*Note, error) {
	body, err := text("Note", body, 1, 5000)
	if err != nil {
		return nil, err
	}
	n := &Note{ID: db.NewID(), ParentType: parentType, ParentID: parentID, Body: body,
		AuthorUserID: &u.ID, AuthorUsername: &u.Username, CreatedAt: db.Now()}
	var notice Notice
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		var err error
		if n.ProjectID, _, err = requireWork(ctx, tx, u.ID, parentType, parentID); err != nil {
			return err
		}
		if err := insertNote(ctx, tx, n); err != nil {
			return err
		}
		notice, err = s.sharedNotice(ctx, tx, u.ID, n.ProjectID, parentType, parentID, "a note", body)
		return err
	})
	if err == nil {
		s.emit([]Notice{notice})
	}
	return n, err
}

func insertNote(ctx context.Context, tx db.Tx, n *Note) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.ProjectID, n.ParentType, n.ParentID, n.Body, n.AuthorUserID, n.CreatedAt)
	return err
}

// RestoreWindow is how long a deleted note or file can be restored before
// PurgeDeleted removes it for good.
const RestoreWindow = 72 * time.Hour

// trash describes the items that are deleted softly: notes and files.
var trash = map[string]struct{ table, author, label, missing string }{
	"note": {"notes", "author_user_id", "body", "Note not found"},
	"file": {"attachments", "uploaded_user_id", "original_name", "File not found"},
}

// DeleteNote lets authors delete their own notes, and managers and owners anyone's.
func (s *Store) DeleteNote(ctx context.Context, userID, id string) error {
	return s.setDeleted(ctx, userID, "note", id, true)
}

// RestoreNote brings back a deleted note, for managers and owners.
func (s *Store) RestoreNote(ctx context.Context, userID, id string) error {
	return s.setDeleted(ctx, userID, "note", id, false)
}

// setDeleted moves a note or file to the trash, or restores it. The row and
// its file stay until PurgeDeleted. Only PermDelete restores.
func (s *Store) setDeleted(ctx context.Context, userID, kind, id string, del bool) error {
	k := trash[kind]
	state, action, verb := "deleted_at IS NULL", ".delete", "Deleted"
	var at, by any
	if del {
		at, by = db.Now(), userID
	} else {
		state, action, verb = "deleted_at IS NOT NULL", ".restore", "Restored"
	}
	return s.db.Tx(ctx, func(tx db.Tx) error {
		var projectID, author, parentType, parentID, label string
		err := tx.QueryRowContext(ctx, `SELECT project_id, coalesce(`+k.author+`, ''), parent_type, parent_id, `+k.label+` FROM `+k.table+` WHERE id = ? AND `+state, id).
			Scan(&projectID, &author, &parentType, &parentID, &label)
		if err != nil {
			return notFoundIf(err, k.missing)
		}
		if del {
			err = requireAuthorOr(ctx, tx, projectID, userID, author)
		} else {
			_, err = requirePerm(ctx, tx, projectID, userID, PermDelete)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+k.table+` SET deleted_at = ?, deleted_by_user_id = ? WHERE id = ?`, at, by, id); err != nil {
			return err
		}
		return audit(ctx, tx, userID, projectID, kind+action, "%s %s %q on %s in %s", verb, kind, excerpt(label), parentName(ctx, tx, parentType, parentID), projectName(ctx, tx, projectID))
	})
}

// Deleted is a note or file that can still be restored.
type Deleted struct {
	Kind       string `json:"kind"` // "note" or "file"
	ID         string `json:"id"`
	ParentType string `json:"parentType"`
	ParentID   string `json:"parentId"`
	Name       string `json:"name"` // the note's text or the file's name
	DeletedAt  string `json:"deletedAt"`
	DeletedBy  string `json:"deletedBy"` // the name of who deleted it
}

// ListDeleted lists the project's notes and files deleted within
// RestoreWindow, newest first, for managers and owners.
func (s *Store) ListDeleted(ctx context.Context, userID, projectID string) ([]Deleted, error) {
	var out []Deleted
	err := s.db.Read(ctx, func(tx db.Tx) error {
		if _, err := requireRole(ctx, tx, projectID, userID, PermDelete); err != nil {
			return err
		}
		since := db.Time(time.Now().Add(-RestoreWindow))
		var err error
		out, err = list(ctx, tx, func(r scanner) (d Deleted, err error) {
			return d, r.Scan(&d.Kind, &d.ID, &d.ParentType, &d.ParentID, &d.Name, &d.DeletedAt, &d.DeletedBy)
		}, `SELECT 'note', n.id, n.parent_type, n.parent_id, n.body, n.deleted_at, coalesce(nullif(u.name, ''), u.username, '')
			FROM notes n LEFT JOIN users u ON u.id = n.deleted_by_user_id WHERE n.project_id = ? AND n.deleted_at > ?
			UNION ALL
			SELECT 'file', a.id, a.parent_type, a.parent_id, a.original_name, a.deleted_at, coalesce(nullif(u.name, ''), u.username, '')
			FROM attachments a LEFT JOIN users u ON u.id = a.deleted_by_user_id WHERE a.project_id = ? AND a.deleted_at > ?
			ORDER BY 6 DESC, 2`, projectID, since, projectID, since)
		return err
	})
	return out, err
}

// PurgeDeleted removes for good the notes and files deleted before before,
// with the files on disk.
func (s *Store) PurgeDeleted(ctx context.Context, before time.Time) error {
	cutoff := db.Time(before)
	var files []string
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		var err error
		if files, err = list(ctx, tx, scanString, `SELECT id FROM attachments WHERE deleted_at < ?`, cutoff); err != nil {
			return err
		}
		for _, table := range []string{"notes", "attachments"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE deleted_at < ?`, cutoff); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.removeFiles(files)
	}
	return err
}

// Lost counts the files and notes that a delete takes with it.
type Lost struct {
	Files int `json:"files"`
	Notes int `json:"notes"`
}

// DeletePreview counts what deleting a task, subtask or milestone takes
// with it, for the confirm. It needs the permission the delete needs.
func (s *Store) DeletePreview(ctx context.Context, userID, parentType, id string) (*Lost, error) {
	var lost *Lost
	err := s.db.Read(ctx, func(tx db.Tx) error {
		p := parents[parentType]
		var projectID string
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM `+p.table+` WHERE id = ?`, id).Scan(&projectID); err != nil {
			return notFoundIf(err, p.missing)
		}
		perm := PermDelete
		if parentType == "milestone" {
			perm = PermMilestones
		}
		if _, err := requireRole(ctx, tx, projectID, userID, perm); err != nil {
			return err
		}
		items, err := lostWith(ctx, tx, parentType, id)
		lost = &Lost{}
		for _, it := range items {
			switch {
			case it.trashed:
			case it.kind == "file":
				lost.Files++
			default:
				lost.Notes++
			}
		}
		return err
	})
	return lost, err
}

// lostItem is a file or note that goes with a deleted task, subtask or
// milestone.
type lostItem struct {
	kind, name string
	trashed    bool // already deleted, and restorable until now
}

// lostWith lists the files and notes that go with a task (with its
// subtasks' notes), a subtask or a milestone, files first.
func lostWith(ctx context.Context, q querier, parentType, id string) ([]lostItem, error) {
	scan := func(kind string) func(scanner) (lostItem, error) {
		return func(r scanner) (it lostItem, err error) {
			it.kind = kind
			return it, r.Scan(&it.name, &it.trashed)
		}
	}
	files, err := list(ctx, q, scan("file"), `SELECT original_name, deleted_at IS NOT NULL FROM attachments WHERE parent_type = ? AND parent_id = ? ORDER BY created_at, id`, parentType, id)
	if err != nil {
		return nil, err
	}
	notes, err := list(ctx, q, scan("note"), `SELECT body, deleted_at IS NOT NULL FROM notes WHERE (parent_type = ? AND parent_id = ?)
		OR (? = 'task' AND parent_type = 'subtask' AND parent_id IN (SELECT id FROM subtasks WHERE task_id = ?)) ORDER BY created_at, id`,
		parentType, id, parentType, id)
	return append(files, notes...), err
}

// auditDelete records the delete of a task, subtask or milestone, naming
// every file and note lost with it. Call it before the rows go.
func auditDelete(ctx context.Context, tx db.Tx, userID, parentType, id, projectID string) error {
	items, err := lostWith(ctx, tx, parentType, id)
	if err != nil {
		return err
	}
	var lost []string
	for _, it := range items {
		name := fmt.Sprintf("%s %q", it.kind, excerpt(it.name))
		if it.trashed {
			name += " (already deleted)"
		}
		lost = append(lost, name)
	}
	summary := fmt.Sprintf("Deleted %s in %s", parentName(ctx, tx, parentType, id), projectName(ctx, tx, projectID))
	if len(lost) > 0 {
		summary += " with " + strings.Join(lost, ", ")
	}
	return audit(ctx, tx, userID, projectID, parentType+".delete", "%s", summary)
}

// excerpt shortens a note or file name for an audit summary.
func excerpt(s string) string {
	if r := []rune(s); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// parentName names a task, subtask or milestone for an audit summary.
func parentName(ctx context.Context, q querier, parentType, parentID string) string {
	var name string
	q.QueryRowContext(ctx, `SELECT name FROM `+parents[parentType].table+` WHERE id = ?`, parentID).Scan(&name)
	return fmt.Sprintf("%s %q", parentType, name)
}

var parents = map[string]struct{ table, task, missing string }{
	"task":      {"tasks", "id", "Task not found"},
	"subtask":   {"subtasks", "task_id", "Subtask not found"},
	"milestone": {"milestones", "''", "Milestone not found"},
}

// requireWork checks that the user may change the status of a task or
// subtask, and add notes and files to it or to a milestone. It returns the
// project and the user's role. Besides everyone with PermTasks, a viewer
// may work on a task assigned to them or holding a subtask they own, and on
// a subtask they own or whose task is assigned to them: what they can see.
func requireWork(ctx context.Context, q querier, userID, parentType, parentID string) (string, Role, error) {
	p, ok := parents[parentType]
	if !ok {
		return "", "", invalid("Unknown parent type")
	}
	var projectID, taskID string
	err := q.QueryRowContext(ctx, `SELECT project_id, `+p.task+` FROM `+p.table+` WHERE id = ?`, parentID).Scan(&projectID, &taskID)
	if err != nil {
		return "", "", notFoundIf(err, p.missing)
	}
	role, err := projectRole(ctx, q, projectID, userID)
	if err == nil {
		err = requireActive(ctx, q, projectID)
	}
	if err != nil || can(role, PermTasks) {
		return projectID, role, err
	}
	subtaskID := ""
	if parentType == "subtask" {
		subtaskID = parentID
	}
	var mine bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_assignments WHERE task_id = ? AND user_id = ?)
		OR EXISTS (SELECT 1 FROM subtasks WHERE task_id = ? AND owner_assignee_id = ? AND (? = '' OR id = ?))`,
		taskID, userID, taskID, userID, subtaskID, subtaskID).Scan(&mine)
	if err == nil && !mine {
		err = errForbidden
	}
	return projectID, role, err
}

// --- attachments ------------------------------------------------------------------

// UploadTarget checks, before any bytes are read, that the user may attach a
// file to the task or milestone and that its workspace isn't already full.
// It returns the project. AddAttachment checks the real size. A declared
// size is never used here: comparing it with the room left would tell anyone
// who can upload exactly how much is free.
func (s *Store) UploadTarget(ctx context.Context, userID, parentType, parentID string) (projectID string, err error) {
	err = s.db.Read(ctx, func(tx db.Tx) error {
		if projectID, _, err = requireWork(ctx, tx, userID, parentType, parentID); err != nil {
			return err
		}
		return roomFor(ctx, tx, projectID, 1, false) // refuses only when stored >= allowance
	})
	return projectID, err
}

// SaveFile streams r to a new file in the files directory and returns its
// attachment, not yet recorded (see AddAttachment). The type comes from the
// content, not the name. On error no file is left behind.
func (s *Store) SaveFile(r io.Reader, name string, maxBytes int64) (*Attachment, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(r, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, ReadError(err)
	}
	head = head[:n]
	mimeType, ok := detectType(head)
	if !ok {
		return nil, fail(400, "Only images and PDF files can be uploaded")
	}
	a := &Attachment{ID: db.NewID(), OriginalName: cleanName(name), MimeType: mimeType}
	f, err := os.Create(s.FilePath(a.ID))
	if err != nil {
		return nil, err
	}
	a.SizeBytes, err = io.Copy(f, io.LimitReader(io.MultiReader(bytes.NewReader(head), r), maxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		os.Remove(s.FilePath(a.ID))
		return nil, ReadError(err)
	case a.SizeBytes > maxBytes:
		os.Remove(s.FilePath(a.ID))
		return nil, fail(413, fmt.Sprintf("File is too large (max %s)", humanBytes(maxBytes)))
	}
	return a, nil
}

// ReadError turns a failed upload read into a store error: over the request
// body limit is 413, anything else 400.
func ReadError(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return fail(413, "File is too large")
	}
	return fail(400, "The upload was interrupted or malformed")
}

// detectType sniffs the first bytes. SVG has no binary signature, so it is
// recognised by its root element.
func detectType(head []byte) (string, bool) {
	switch t := http.DetectContentType(head); t {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf":
		return t, true
	default:
		if (strings.HasPrefix(t, "text/xml") || strings.HasPrefix(t, "text/plain")) && bytes.Contains(bytes.ToLower(head), []byte("<svg")) {
			return "image/svg+xml", true
		}
		return "", false
	}
}

func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	if runes := []rune(strings.TrimSpace(name)); len(runes) > 200 {
		name = string(runes[:200])
	}
	if name = strings.TrimSpace(name); name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

func humanBytes(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", max(1, n>>10))
}

// AddAttachment records a file already written to FilePath(a.ID), plus note
// as a note on the same parent unless it is empty. The caller removes the
// file if this fails.
func (s *Store) AddAttachment(ctx context.Context, userID string, a *Attachment, note string) error {
	if note != "" {
		var err error
		if note, err = text("Note", note, 1, 5000); err != nil {
			return err
		}
	}
	a.UploadedUserID, a.CreatedAt = &userID, db.Now()
	var notice Notice
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		// Re-check inside the write: the parent or the grant may have gone
		// while the upload streamed.
		if _, _, err := requireWork(ctx, tx, userID, a.ParentType, a.ParentID); err != nil {
			return err
		}
		if err := roomFor(ctx, tx, a.ProjectID, a.SizeBytes, true); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, a.ProjectID, a.ParentType, a.ParentID, a.OriginalName, a.MimeType, a.SizeBytes, userID, a.CreatedAt)
		if err != nil {
			return err
		}
		if note != "" {
			n := &Note{ID: db.NewID(), ProjectID: a.ProjectID, ParentType: a.ParentType, ParentID: a.ParentID, Body: note, AuthorUserID: &userID, CreatedAt: a.CreatedAt}
			if err := insertNote(ctx, tx, n); err != nil {
				return err
			}
		}
		notice, err = s.sharedNotice(ctx, tx, userID, a.ProjectID, a.ParentType, a.ParentID, a.OriginalName, note)
		return err
	})
	if err == nil {
		s.emit([]Notice{notice})
	}
	return err
}

// Attachment returns a file the user may read. Viewers only reach files on
// tasks they can see, or on milestones that hold such a task. Everything
// else is "not found".
func (s *Store) Attachment(ctx context.Context, userID, id string) (*Attachment, error) {
	var a *Attachment
	err := s.db.Read(ctx, func(tx db.Tx) error {
		var err error
		a, err = scanAttachment(tx.QueryRowContext(ctx, `SELECT `+attachmentCols+` FROM attachments a WHERE a.id = ? AND a.deleted_at IS NULL`, id))
		if err != nil {
			return notFoundIf(err, "File not found")
		}
		role, err := projectRole(ctx, tx, a.ProjectID, userID)
		if err != nil || can(role, PermTasks) {
			return err
		}
		taskFilter := `t.id = ?`
		if a.ParentType == "milestone" {
			taskFilter = `t.milestone_id = ?`
		}
		var visible int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks t WHERE t.project_id = ? AND `+taskFilter+` AND (
			EXISTS (SELECT 1 FROM task_assignments ta WHERE ta.task_id = t.id AND ta.user_id = ?)
			OR EXISTS (SELECT 1 FROM subtasks s WHERE s.task_id = t.id AND s.owner_assignee_id = ?))`,
			a.ProjectID, a.ParentID, userID, userID).Scan(&visible)
		if err == nil && visible == 0 {
			return fail(404, "File not found")
		}
		return err
	})
	return a, err
}

// DeleteAttachment lets uploaders delete their own files, and managers and owners anyone's.
func (s *Store) DeleteAttachment(ctx context.Context, userID, id string) error {
	return s.setDeleted(ctx, userID, "file", id, true)
}

// RestoreAttachment brings back a deleted file, for managers and owners.
func (s *Store) RestoreAttachment(ctx context.Context, userID, id string) error {
	return s.setDeleted(ctx, userID, "file", id, false)
}

func requireAuthorOr(ctx context.Context, q querier, projectID, userID, authorID string) error {
	role, err := projectRole(ctx, q, projectID, userID)
	if err == nil && authorID != userID && !can(role, PermDelete) {
		return errForbidden
	}
	if err != nil {
		return err
	}
	return requireActive(ctx, q, projectID)
}

// deleteAttachmentsOf deletes a parent's attachment rows and returns their
// ids so the caller can remove the files after commit.
func deleteAttachmentsOf(ctx context.Context, tx db.Tx, parentType, parentID string) ([]string, error) {
	files, err := list(ctx, tx, scanString, `SELECT id FROM attachments WHERE parent_type = ? AND parent_id = ?`, parentType, parentID)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM attachments WHERE parent_type = ? AND parent_id = ?`, parentType, parentID)
	return files, err
}
