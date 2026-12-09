package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

const invitationLifetime = 7 * 24 * time.Hour

type InviteInput struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  Role   `json:"role"`
}

// InviteResult is either a new invitation (with its one-time link) or, when
// the email already has an account, Added = true and the person is a member now.
type InviteResult struct {
	Added       bool   `json:"added"`
	ID          string `json:"id,omitempty"`
	UserID      string `json:"userId,omitempty"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	Role        Role   `json:"role"`
	ProjectName string `json:"projectName,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	InviteURL   string `json:"inviteUrl,omitempty"`
	Emailed     bool   `json:"emailed,omitempty"` // set by the API when it mails the link
}

func (s *Store) Invite(ctx context.Context, inviter *User, projectID string, in InviteInput) (*InviteResult, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	name, err := text("Name", in.Name, 0, 80)
	if err != nil {
		return nil, err
	}
	if err := oneOf("Role", string(in.Role), string(Manager), string(Editor), string(Viewer)); err != nil {
		return nil, err
	}
	res := &InviteResult{Email: email, Name: name, Role: in.Role}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := requireInviter(ctx, tx, projectID, inviter.ID, in.Role); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, projectID).Scan(&res.ProjectName); err != nil {
			return err
		}
		var userID, existingName string
		err := tx.QueryRowContext(ctx, `SELECT id, name FROM users WHERE email = ?`, email).Scan(&userID, &existingName)
		if err == nil {
			if _, err := projectRole(ctx, tx, projectID, userID); err == nil {
				return fail(409, "This person already has project access")
			}
			res.Added, res.UserID, res.Name = true, userID, existingName
			if err := audit(ctx, tx, inviter.ID, "member.add", "Added %s to %s as %s", describe(ctx, tx, userID), projectName(ctx, tx, projectID), in.Role); err != nil {
				return err
			}
			return joinProject(ctx, tx, projectID, email, userID, in.Role)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		return s.newInvitation(ctx, tx, inviter.ID, projectID, res)
	})
	return res, err
}

// newInvitation creates a one-time link for res.Email, which has no account
// yet, filling in res.
func (s *Store) newInvitation(ctx context.Context, tx *sql.Tx, inviterID, projectID string, res *InviteResult) error {
	now := time.Now()
	// An expired invite keeps its row for audit but frees the slot, so it
	// can be reissued. Work pre-assigned to the email carries over.
	if _, err := tx.ExecContext(ctx, `UPDATE invitations SET revoked_at = ? WHERE project_id = ? AND email = ?
		AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at <= ?`, db.Time(now), projectID, res.Email, db.Time(now)); err != nil {
		return err
	}
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM invitations WHERE project_id = ? AND email = ? AND accepted_at IS NULL AND revoked_at IS NULL`,
		projectID, res.Email).Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return fail(409, "An invitation is already pending for this email")
	}
	token := auth.NewToken()
	res.ID, res.ExpiresAt = db.NewID(), db.Time(now.Add(invitationLifetime))
	res.InviteURL = s.origin + "/projects/?invite=" + url.QueryEscape(token)
	_, err := tx.ExecContext(ctx, `INSERT INTO invitations (id, project_id, email, name, role, token_hash, invited_by_user_id, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, res.ID, projectID, res.Email, res.Name, res.Role, auth.HashToken(token), inviterID, res.ExpiresAt, db.Time(now))
	if err != nil {
		return err
	}
	return audit(ctx, tx, inviterID, "invite.create", "Invited <%s> to %s as %s", res.Email, projectName(ctx, tx, projectID), res.Role)
}

// requireInviter checks that userID may invite people as role, or revoke
// such an invitation: managers invite editors and viewers, owners anyone.
func requireInviter(ctx context.Context, tx *sql.Tx, projectID, userID string, role Role) error {
	actor, err := requirePerm(ctx, tx, projectID, userID, PermMembers)
	if err == nil && can(role, PermMembers) && !can(actor, PermOwners) {
		return fail(403, "Only owners can make or change managers and owners")
	}
	return err
}

func (s *Store) RevokeInvitation(ctx context.Context, userID, projectID, invitationID string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := requirePerm(ctx, tx, projectID, userID, PermMembers); err != nil {
			return err
		}
		var email string
		var role Role
		err := tx.QueryRowContext(ctx, `SELECT email, role FROM invitations WHERE id = ? AND project_id = ? AND accepted_at IS NULL AND revoked_at IS NULL`,
			invitationID, projectID).Scan(&email, &role)
		if err != nil {
			return notFoundIf(err, "Pending invitation not found")
		}
		if err := requireInviter(ctx, tx, projectID, userID, role); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invitations SET revoked_at = ? WHERE id = ?`, db.Now(), invitationID); err != nil {
			return err
		}
		if err := audit(ctx, tx, userID, "invite.revoke", "Revoked the invitation for <%s> to %s", email, projectName(ctx, tx, projectID)); err != nil {
			return err
		}
		// Revocation, unlike expiry, drops the work held for this email.
		if _, err := tx.ExecContext(ctx, `DELETE FROM pending_task_assignments WHERE project_id = ? AND email = ?`, projectID, email); err != nil {
			return err
		}
		return clearSubtaskOwner(ctx, tx, projectID, pendingAssigneeID(email))
	})
}

type InvitationInfo struct {
	ProjectName string `json:"projectName"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	Role        Role   `json:"role"`
}

type openInvite struct {
	InvitationInfo
	id, projectID string
}

var errInviteGone = fail(404, "Invitation not found or expired")

func openInvitation(ctx context.Context, q querier, token string) (*openInvite, error) {
	if !auth.ValidToken(token) {
		return nil, errInviteGone
	}
	var inv openInvite
	err := q.QueryRowContext(ctx, `SELECT i.id, i.project_id, i.email, i.name, i.role, p.name FROM invitations i JOIN projects p ON p.id = i.project_id
		WHERE i.token_hash = ? AND i.accepted_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > ?`, auth.HashToken(token), db.Now()).
		Scan(&inv.id, &inv.projectID, &inv.Email, &inv.Name, &inv.Role, &inv.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errInviteGone
	}
	return &inv, err
}

func (s *Store) Invitation(ctx context.Context, token string) (*InvitationInfo, error) {
	inv, err := openInvitation(ctx, s.db.R, token)
	if err != nil {
		return nil, err
	}
	return &inv.InvitationInfo, nil
}

type AcceptInput struct {
	Token    string `json:"token"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// AcceptInvitation creates the invitee's account. The new account joins this
// project and every other project with an open invitation for the same email,
// all in one transaction.
func (s *Store) AcceptInvitation(ctx context.Context, in AcceptInput) (*User, error) {
	inv, err := openInvitation(ctx, s.db.R, in.Token)
	if err != nil {
		return nil, err
	}
	nu := NewUser{Email: inv.Email, Username: in.Username, Name: in.Name, Password: in.Password, Role: Member}
	hash, err := nu.normalize() // hashing happens outside the write lock
	if err != nil {
		return nil, err
	}
	var u *User
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := openInvitation(ctx, tx, in.Token); err != nil {
			return err
		}
		if u, err = createUser(ctx, tx, nu, hash); err != nil {
			return err
		}
		if _, err = acceptOpenInvitations(ctx, tx, u); err != nil {
			return err
		}
		return audit(ctx, tx, u.ID, "invite.accept", "Created an account from an invitation as @%s", u.Username)
	})
	return u, err
}

// acceptOpenInvitations turns every open invitation for u's email into a membership.
func acceptOpenInvitations(ctx context.Context, tx *sql.Tx, u *User) (int, error) {
	now := db.Now()
	open, err := list(ctx, tx, func(r scanner) (inv [3]string, err error) { return inv, r.Scan(&inv[0], &inv[1], &inv[2]) },
		`SELECT id, project_id, role FROM invitations WHERE email = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, u.Email, now)
	if err != nil {
		return 0, err
	}
	for _, inv := range open {
		if _, err := tx.ExecContext(ctx, `UPDATE invitations SET accepted_at = ?, accepted_by_user_id = ? WHERE id = ?`, now, u.ID, inv[0]); err != nil {
			return 0, err
		}
		if err := joinProject(ctx, tx, inv[1], u.Email, u.ID, Role(inv[2])); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}

// joinProject adds the membership and hands over work that was assigned to
// the email while the invitation was pending.
func joinProject(ctx context.Context, tx *sql.Tx, projectID, email, userID string, role Role) error {
	now := db.Now()
	steps := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			[]any{projectID, userID, role, now}},
		{`INSERT INTO task_assignments (project_id, task_id, user_id, created_at)
			SELECT project_id, task_id, ?, ? FROM pending_task_assignments WHERE project_id = ? AND email = ? ON CONFLICT DO NOTHING`,
			[]any{userID, now, projectID, email}},
		{`DELETE FROM pending_task_assignments WHERE project_id = ? AND email = ?`, []any{projectID, email}},
		{`UPDATE subtasks SET owner_assignee_id = ?, version = version + 1, updated_at = ? WHERE project_id = ? AND owner_assignee_id = ?`,
			[]any{userID, now, projectID, pendingAssigneeID(email)}},
		// A lead who was invited by email becomes the lead.
		{`UPDATE projects SET lead_user_id = ?, lead = '' WHERE id = ? AND lead = ? AND lead_user_id IS NULL`,
			[]any{userID, projectID, email}},
		// An owner adding an existing account settles any open invite for it.
		{`UPDATE invitations SET accepted_at = ?, accepted_by_user_id = ? WHERE project_id = ? AND email = ? AND accepted_at IS NULL AND revoked_at IS NULL`,
			[]any{now, userID, projectID, email}},
	}
	for _, st := range steps {
		if _, err := tx.ExecContext(ctx, st.query, st.args...); err != nil {
			return err
		}
	}
	return nil
}
