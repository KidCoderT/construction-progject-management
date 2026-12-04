package store

import (
	"context"
	"database/sql"

	"fieldline/internal/db"
)

// --- notes ----------------------------------------------------------------------

// AddNote appends a note to a task or subtask. Owners and editors only.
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
		if _, err := requireRole(ctx, tx, n.ProjectID, u.ID, canEdit...); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			n.ID, n.ProjectID, n.ParentType, n.ParentID, n.Body, u.ID, n.CreatedAt)
		return err
	})
}

func (s *Store) DeleteNote(ctx context.Context, userID, id string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var projectID string
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM notes WHERE id = ?`, id).Scan(&projectID); err != nil {
			return notFoundIf(err, "Note not found")
		}
		if _, err := requireRole(ctx, tx, projectID, userID, canEdit...); err != nil {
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
		_, err = requireRole(ctx, tx, projectID, userID, canEdit...)
		return err
	})
	return projectID, err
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
		if _, err := requireRole(ctx, tx, a.ProjectID, userID, canEdit...); err != nil {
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
		if err != nil || role != Viewer {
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

func (s *Store) DeleteAttachment(ctx context.Context, userID, id string) error {
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var projectID string
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM attachments WHERE id = ?`, id).Scan(&projectID); err != nil {
			return notFoundIf(err, "File not found")
		}
		if _, err := requireRole(ctx, tx, projectID, userID, canEdit...); err != nil {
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
