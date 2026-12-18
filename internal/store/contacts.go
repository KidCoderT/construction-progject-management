package store

import (
	"context"

	"fieldline/internal/db"
)

type Contact struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// Contacts lists the people in projects where userID can invite, for
// suggestions in the invite form. Suggestions stay inside one workspace: with
// a projectID, that project's; without, the workspaces userID owns, which is
// where a new project goes. People already in the project are left out, and
// only its owners and managers get a list, so the difference never reveals
// its members.
func (s *Store) Contacts(ctx context.Context, userID, projectID string) ([]Contact, error) {
	out := []Contact{}
	err := s.db.Read(ctx, func(tx db.Tx) error {
		scope, scopeArg := ownedBy, userID
		if projectID != "" {
			role, err := projectRole(ctx, tx, projectID, userID)
			if err != nil || !can(role, PermMembers) {
				return err
			}
			scope, scopeArg = `SELECT id FROM projects WHERE workspace_id = (SELECT workspace_id FROM projects WHERE id = ?)`, projectID
		}
		var err error
		out, err = list(ctx, tx, func(r scanner) (c Contact, err error) { return c, r.Scan(&c.Email, &c.Name) },
			`SELECT DISTINCT u.email, u.name FROM project_memberships mine
			JOIN project_memberships m ON m.project_id = mine.project_id
			JOIN users u ON u.id = m.user_id
			WHERE mine.user_id = ? AND mine.role IN (`+rolesWith(PermMembers)+`) AND m.user_id <> ?
				AND mine.project_id IN (`+scope+`)
				AND m.user_id NOT IN (SELECT user_id FROM project_memberships WHERE project_id = ?)
			ORDER BY u.name, u.email`, userID, userID, scopeArg, projectID)
		return err
	})
	return out, err
}
