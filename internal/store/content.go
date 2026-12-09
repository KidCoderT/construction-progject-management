package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	return n, s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if n.ProjectID, err = parentProject(ctx, tx, parentType, parentID); err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, n.ProjectID, u.ID, PermTasks); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			n.ID, n.ProjectID, n.ParentType, n.ParentID, n.Body, u.ID, n.CreatedAt)
		return err
	})
}

// DeleteNote lets authors delete their own notes, and managers and owners anyone's.
func (s *Store) DeleteNote(ctx context.Context, userID, id string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var projectID, author string
		if err := tx.QueryRowContext(ctx, `SELECT project_id, coalesce(author_user_id, '') FROM notes WHERE id = ?`, id).Scan(&projectID, &author); err != nil {
			return notFoundIf(err, "Note not found")
		}
		if err := requireAuthorOr(ctx, tx, projectID, userID, author); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id)
		return err
	})
}

var parents = map[string]struct{ table, missing string }{
	"task":      {"tasks", "Task not found"},
	"subtask":   {"subtasks", "Subtask not found"},
	"milestone": {"milestones", "Milestone not found"},
}

// parentProject resolves the project of a task, subtask or milestone.
func parentProject(ctx context.Context, q querier, parentType, parentID string) (string, error) {
	p, ok := parents[parentType]
	if !ok {
		return "", invalid("Unknown parent type")
	}
	var projectID string
	err := q.QueryRowContext(ctx, `SELECT project_id FROM `+p.table+` WHERE id = ?`, parentID).Scan(&projectID)
	return projectID, notFoundIf(err, p.missing)
}

// --- attachments ------------------------------------------------------------------

// UploadTarget checks, before any bytes are read, that the user may attach a
// file to the task or milestone, and returns its project.
func (s *Store) UploadTarget(ctx context.Context, userID, parentType, parentID string) (projectID string, err error) {
	err = s.db.Read(ctx, func(tx *sql.Tx) error {
		if projectID, err = parentProject(ctx, tx, parentType, parentID); err != nil {
			return err
		}
		_, err = requirePerm(ctx, tx, projectID, userID, PermTasks)
		return err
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

// AddAttachment records a file already written to FilePath(a.ID). The caller
// removes the file if this fails.
func (s *Store) AddAttachment(ctx context.Context, userID string, a *Attachment) error {
	a.UploadedUserID, a.CreatedAt = &userID, db.Now()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		// Re-check inside the write: the parent or the grant may have gone
		// while the upload streamed.
		if _, err := parentProject(ctx, tx, a.ParentType, a.ParentID); err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, a.ProjectID, userID, PermTasks); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, a.ProjectID, a.ParentType, a.ParentID, a.OriginalName, a.MimeType, a.SizeBytes, userID, a.CreatedAt)
		return err
	})
}

// Attachment returns a file the user may read. Viewers only reach files on
// tasks they can see, or on milestones that hold such a task. Everything
// else is "not found".
func (s *Store) Attachment(ctx context.Context, userID, id string) (*Attachment, error) {
	var a *Attachment
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		a, err = scanAttachment(tx.QueryRowContext(ctx, `SELECT `+attachmentCols+` FROM attachments a WHERE a.id = ?`, id))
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
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var projectID, uploader string
		if err := tx.QueryRowContext(ctx, `SELECT project_id, coalesce(uploaded_user_id, '') FROM attachments WHERE id = ?`, id).Scan(&projectID, &uploader); err != nil {
			return notFoundIf(err, "File not found")
		}
		if err := requireAuthorOr(ctx, tx, projectID, userID, uploader); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE id = ?`, id)
		return err
	})
	if err == nil {
		s.removeFiles([]string{id})
	}
	return err
}

func requireAuthorOr(ctx context.Context, q querier, projectID, userID, authorID string) error {
	role, err := projectRole(ctx, q, projectID, userID)
	if err == nil && authorID != userID && !can(role, PermDelete) {
		return errForbidden
	}
	return err
}

// deleteAttachmentsOf deletes a parent's attachment rows and returns their
// ids so the caller can remove the files after commit.
func deleteAttachmentsOf(ctx context.Context, tx *sql.Tx, parentType, parentID string) ([]string, error) {
	files, err := list(ctx, tx, scanString, `SELECT id FROM attachments WHERE parent_type = ? AND parent_id = ?`, parentType, parentID)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM attachments WHERE parent_type = ? AND parent_id = ?`, parentType, parentID)
	return files, err
}
