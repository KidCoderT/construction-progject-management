package store

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

// Admin panel rules. The panel is the workspace owner's view: an owner sees
// the projects in the workspaces they own, the people in them, their audit
// entries and payments (see AdminWorkspaces); a superadmin sees everything,
// and everyone else gets 404. One person can be in several clients'
// projects, so account actions (create, disable, set a password, change the
// platform role) are for superadmins only. Owners manage people per project.
// Nobody changes their own account here, so the acting superadmin always
// remains and the last one can't be removed.

// ownedBy selects the ids of the projects in the workspaces a user owns;
// bind the user id.
const ownedBy = `SELECT op.id FROM projects op JOIN workspaces ow ON ow.id = op.workspace_id WHERE ow.owner_user_id = ?`

func requireSuperadmin(u *User) error {
	if u.PlatformRole != Superadmin {
		return fail(404, "API route not found")
	}
	return nil
}

// audit records an action in the same transaction as the change. actorID ""
// means the command line; projectID "" means an account-level action. The
// entry takes the project's workspace.
func audit(ctx context.Context, tx db.Tx, actorID, projectID, action, format string, args ...any) error {
	return auditIn(ctx, tx, actorID, projectID, "", action, format, args...)
}

// auditWorkspace records an action on a workspace as a whole.
func auditWorkspace(ctx context.Context, tx db.Tx, actorID, workspaceID, action, format string, args ...any) error {
	return auditIn(ctx, tx, actorID, "", workspaceID, action, format, args...)
}

func auditIn(ctx context.Context, tx db.Tx, actorID, projectID, workspaceID, action, format string, args ...any) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (at, actor_user_id, project_id, workspace_id, action, summary)
		VALUES (?, NULLIF(?, ''), NULLIF(?, ''), coalesce(NULLIF(?, ''), (SELECT workspace_id FROM projects WHERE id = ?)), ?, ?)`,
		db.Now(), actorID, projectID, workspaceID, projectID, action, fmt.Sprintf(format, args...))
	return err
}

// describe names an account in audit summaries.
func describe(ctx context.Context, q querier, userID string) string {
	var name, email string
	if q.QueryRowContext(ctx, `SELECT name, email FROM users WHERE id = ?`, userID).Scan(&name, &email) != nil {
		return "an unknown account"
	}
	return fmt.Sprintf("%s <%s>", name, email)
}

func projectName(ctx context.Context, q querier, projectID string) string {
	var name string
	q.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, projectID).Scan(&name)
	return fmt.Sprintf("%q", name)
}

type AdminProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role Role   `json:"role"`
}

type AdminUser struct {
	User
	Disabled   bool           `json:"disabled"`
	CreatedAt  string         `json:"createdAt,omitempty"`  // System portal only
	LastSeenAt *string        `json:"lastSeenAt,omitempty"` // System portal only
	Projects   []AdminProject `json:"projects"`
	CanManage  bool           `json:"canManage"`
}

func (s *Store) AdminUsers(ctx context.Context, actor *User) ([]*AdminUser, error) {
	if err := s.requireOwnerView(ctx, actor); err != nil {
		return nil, err
	}
	userScope, projectScope, args := "", "", []any{}
	if actor.PlatformRole != Superadmin {
		userScope = ` WHERE u.platform_role <> 'superadmin' AND u.id IN (SELECT user_id FROM project_memberships WHERE project_id IN (` + ownedBy + `))`
		projectScope = ` WHERE p.id IN (` + ownedBy + `)`
		args = append(args, actor.ID)
	}
	users, err := list(ctx, s.db, func(r scanner) (*AdminUser, error) {
		a := &AdminUser{Projects: []AdminProject{}}
		var disabled *string
		err := r.Scan(&a.ID, &a.Email, &a.Username, &a.Name, &a.PlatformRole, &disabled, &a.CreatedAt, &a.LastSeenAt)
		a.Disabled = disabled != nil
		a.CanManage = a.ID != actor.ID && actor.PlatformRole == Superadmin
		return a, err
	}, `SELECT `+userCols+`, u.disabled_at, u.created_at, u.last_seen_at
		FROM users u`+userScope+` ORDER BY u.disabled_at IS NOT NULL, u.name`, args...)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*AdminUser, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	rows, err := list(ctx, s.db, func(r scanner) (m [4]string, err error) { return m, r.Scan(&m[0], &m[1], &m[2], &m[3]) },
		`SELECT pm.user_id, p.id, p.name, pm.role FROM project_memberships pm JOIN projects p ON p.id = pm.project_id`+projectScope+` ORDER BY p.name`, args...)
	if err != nil {
		return nil, err
	}
	for _, m := range rows {
		if u := byID[m[0]]; u != nil {
			u.Projects = append(u.Projects, AdminProject{ID: m[1], Name: m[2], Role: Role(m[3])})
		}
	}
	return users, nil
}

// AdminCreateUser creates an account with a password the superadmin shares.
// Open project invitations for the email wait for the person to accept them.
func (s *Store) AdminCreateUser(ctx context.Context, actor *User, in NewUser) (*User, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, err
	}
	hash, err := in.normalize()
	if err != nil {
		return nil, err
	}
	var u *User
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		if u, err = createUser(ctx, tx, in, hash); err != nil {
			return err
		}
		return audit(ctx, tx, actor.ID, "", "user.create", "Created %s as %s", describe(ctx, tx, u.ID), u.PlatformRole)
	})
	return u, err
}

type AdminUserPatch struct {
	PlatformRole *PlatformRole `json:"platformRole"`
	Disabled     *bool         `json:"disabled"`
}

// adminTarget loads an account the actor may change, inside the transaction.
func adminTarget(ctx context.Context, tx db.Tx, actor *User, userID string) (*User, bool, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, false, err
	}
	var disabled *string
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+`, u.disabled_at FROM users u WHERE u.id = ?`, userID).Scan, &disabled)
	if err != nil {
		return nil, false, notFoundIf(err, "Account not found")
	}
	if u.ID == actor.ID {
		return nil, false, fail(409, "You can't change your own account here")
	}
	return u, disabled != nil, nil
}

func (s *Store) AdminUpdateUser(ctx context.Context, actor *User, userID string, in AdminUserPatch) error {
	if in.PlatformRole != nil {
		if err := oneOf("Role", string(*in.PlatformRole), string(Superadmin), string(Member)); err != nil {
			return err
		}
	}
	return s.db.Tx(ctx, func(tx db.Tx) error {
		u, disabled, err := adminTarget(ctx, tx, actor, userID)
		if err != nil {
			return err
		}
		who := describe(ctx, tx, u.ID)
		if r := in.PlatformRole; r != nil && *r != u.PlatformRole {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET platform_role = ?, updated_at = ? WHERE id = ?`, *r, db.Now(), u.ID); err != nil {
				return err
			}
			if err := audit(ctx, tx, actor.ID, "", "user.role", "Changed %s from %s to %s", who, u.PlatformRole, *r); err != nil {
				return err
			}
		}
		if in.Disabled != nil && *in.Disabled != disabled {
			at, action, verb := any(nil), "user.enable", "Re-enabled"
			if *in.Disabled {
				at, action, verb = db.Now(), "user.disable", "Disabled"
				if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, u.ID); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET disabled_at = ?, updated_at = ? WHERE id = ?`, at, db.Now(), u.ID); err != nil {
				return err
			}
			return audit(ctx, tx, actor.ID, "", action, "%s %s", verb, who)
		}
		return nil
	})
}

func (s *Store) AdminSetPassword(ctx context.Context, actor *User, userID, password string) error {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return invalid("%s", err.Error())
	}
	return s.db.Tx(ctx, func(tx db.Tx) error {
		u, _, err := adminTarget(ctx, tx, actor, userID)
		if err != nil {
			return err
		}
		if err := setPassword(ctx, tx, u.ID, hash); err != nil {
			return err
		}
		return audit(ctx, tx, actor.ID, "", "user.password", "Reset the password of %s", describe(ctx, tx, u.ID))
	})
}

type AuditEntry struct {
	ID        int64   `json:"id"`
	At        string  `json:"at"`
	Actor     *string `json:"actor"`     // nil: the command line, or a superadmin hidden from the viewer
	ProjectID *string `json:"projectId"` // nil: an account-level action
	Action    string  `json:"action"`
	Summary   string  `json:"summary"`
}

// AuditQuery filters and pages the audit log. Empty fields match anything.
type AuditQuery struct {
	ProjectID string
	ActorID   string
	Before    int64 // only entries with a smaller id; 0 starts at the newest
	Limit     int64
}

// AuditLog returns entries newest first. A workspace owner sees only the
// entries of the workspaces they own, those of deleted projects too;
// account-level entries are for superadmins.
func (s *Store) AuditLog(ctx context.Context, actor *User, q AuditQuery) ([]AuditEntry, error) {
	if err := s.requireOwnerView(ctx, actor); err != nil {
		return nil, err
	}
	if q.Limit < 1 || q.Limit > 500 {
		return nil, invalid("limit must be between 1 and 500")
	}
	if q.Before < 0 {
		return nil, invalid("before must be an entry id")
	}
	where, args := []string{"1 = 1"}, []any{}
	if actor.PlatformRole != Superadmin {
		where, args = append(where, "a.workspace_id IN (SELECT id FROM workspaces WHERE owner_user_id = ?)"), append(args, actor.ID)
	}
	if q.ProjectID != "" {
		where, args = append(where, "a.project_id = ?"), append(args, q.ProjectID)
	}
	// Only superadmins see, or filter by, which superadmin acted, as
	// /admin/users hides superadmins from owners.
	super := actor.PlatformRole == Superadmin
	if q.ActorID != "" {
		where, args = append(where, "a.actor_user_id = ? AND (? OR u.platform_role <> 'superadmin')"), append(args, q.ActorID, super)
	}
	if q.Before > 0 {
		where, args = append(where, "a.id < ?"), append(args, q.Before)
	}
	return list(ctx, s.db, func(r scanner) (e AuditEntry, err error) {
		return e, r.Scan(&e.ID, &e.At, &e.Actor, &e.ProjectID, &e.Action, &e.Summary)
	}, `SELECT a.id, a.at, CASE WHEN ? OR u.platform_role <> 'superadmin' THEN u.name END, a.project_id, a.action, a.summary
		FROM audit_log a LEFT JOIN users u ON u.id = a.actor_user_id
		WHERE `+strings.Join(where, " AND ")+` ORDER BY a.id DESC LIMIT ?`, append(append([]any{super}, args...), q.Limit)...)
}

// Status is the System portal's view of the deployment.
type Status struct {
	DatabaseBytes int64 `json:"databaseBytes"`
	FilesBytes    int64 `json:"filesBytes"` // everything in FILES_DIR
	Accounts      int   `json:"accounts"`
	Projects      int   `json:"projects"`
	Files         int   `json:"files"`
}

func (s *Store) Status(ctx context.Context, actor *User) (*Status, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, err
	}
	st := &Status{}
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM projects), (SELECT count(*) FROM attachments)`).
		Scan(&st.Accounts, &st.Projects, &st.Files)
	if err != nil {
		return nil, err
	}
	if st.DatabaseBytes, err = s.db.Size(ctx); err != nil {
		return nil, err
	}
	err = filepath.WalkDir(s.filesDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			st.FilesBytes += info.Size()
		}
		return err
	})
	return st, err
}

// SystemProject is one row of the System portal's project list.
type SystemProject struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Workspace    string  `json:"workspace"`
	Stage        string  `json:"stage"`
	ArchivedAt   *string `json:"archivedAt"`
	PrimaryOwner string  `json:"primaryOwner"`
	Members      int     `json:"members"`
	Files        int     `json:"files"`
}

// SystemProjects lists every project, archived ones included, for superadmins.
func (s *Store) SystemProjects(ctx context.Context, actor *User) ([]SystemProject, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, err
	}
	return list(ctx, s.db, func(r scanner) (p SystemProject, err error) {
		return p, r.Scan(&p.ID, &p.Name, &p.Workspace, &p.Stage, &p.ArchivedAt, &p.PrimaryOwner, &p.Members, &p.Files)
	}, `SELECT p.id, p.name, (SELECT w.name FROM workspaces w WHERE w.id = p.workspace_id), p.stage, p.archived_at,
		coalesce((SELECT coalesce(nullif(u.name, ''), u.username) FROM users u WHERE u.id = p.primary_owner_id), ''),
		(SELECT count(*) FROM project_memberships m WHERE m.project_id = p.id),
		(SELECT count(*) FROM attachments a WHERE a.project_id = p.id AND a.deleted_at IS NULL)
		FROM projects p ORDER BY p.archived_at IS NULL, p.name`)
}
