package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

const invitationLifetime = 7 * 24 * time.Hour

// InviteInput is an invitation as the inviter makes it: an email and the
// grant the person gets on accepting.
type InviteInput struct {
	Email string `json:"email"`
	Grant
}

// InviteResult is a new invitation. Link is set only when the email has no
// account: the API mails it, and it never goes into a response. An existing
// account is told by a notice instead.
type InviteResult struct {
	ID    string
	Email string
	Grant
	ProjectName string
	ExpiresAt   string
	Link        string `json:"-"` // never serialised: the link goes only to the mailbox
}

// Invite creates an invitation, whether or not the email has an account, so
// the inviter can't tell the two apart. Nobody joins until they accept.
func (s *Store) Invite(ctx context.Context, inviter *User, projectID string, in InviteInput) (*InviteResult, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	if err := in.Grant.check(Manager, MemberRole); err != nil {
		return nil, err
	}
	res := &InviteResult{Email: email, Grant: in.Grant}
	var notices []Notice
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		if err := requireInviter(ctx, tx, projectID, inviter.ID, in.Role); err != nil {
			return err
		}
		// The inviter can see the members anyway, so this tells them nothing new.
		var member int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_memberships m JOIN users u ON u.id = m.user_id
			WHERE m.project_id = ? AND u.email = ?`, projectID, email).Scan(&member); err != nil {
			return err
		}
		if member > 0 {
			return fail(409, "This person already has project access")
		}
		notices, err = s.newInvitation(ctx, tx, inviter.ID, projectID, res)
		return err
	})
	if err == nil {
		s.emit(notices)
	}
	return res, err
}

// newInvitation creates an invitation for res.Email and fills in res. With no
// account for the email, res.Link is the one-time sign-up link; with one, the
// returned notice tells the person, who accepts in the app.
func (s *Store) newInvitation(ctx context.Context, tx db.Tx, inviterID, projectID string, res *InviteResult) ([]Notice, error) {
	now := time.Now()
	// An expired invite keeps its row for audit but frees the slot, so it
	// can be reissued. Work pre-assigned to it carries over: the new
	// invitation keeps its pending assignee id.
	carried, err := list(ctx, tx, scanString, `UPDATE invitations SET revoked_at = ? WHERE project_id = ? AND email = ?
		AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at <= ? RETURNING assignee_id`, db.Time(now), projectID, res.Email, db.Time(now))
	if err != nil {
		return nil, err
	}
	assigneeID := "pending:" + db.NewID() // random, so it says nothing about the email
	if len(carried) > 0 {
		assigneeID = carried[0]
	}
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM invitations WHERE project_id = ? AND email = ? AND accepted_at IS NULL AND revoked_at IS NULL`,
		projectID, res.Email).Scan(&open); err != nil {
		return nil, err
	}
	if open > 0 {
		return nil, fail(409, "An invitation is already pending for this email")
	}
	if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, projectID).Scan(&res.ProjectName); err != nil {
		return nil, err
	}
	token := auth.NewToken()
	res.ID, res.ExpiresAt = db.NewID(), db.Time(now.Add(invitationLifetime))
	_, err = tx.ExecContext(ctx, `INSERT INTO invitations (id, project_id, email, name, role, sees_all, plans, assignee_id, token_hash, invited_by_user_id, expires_at, created_at)
		VALUES (?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?)`, res.ID, projectID, res.Email, res.Role, res.SeesAll, res.Plans, assigneeID, auth.HashToken(token), inviterID, res.ExpiresAt, db.Time(now))
	if err != nil {
		return nil, err
	}
	if err := audit(ctx, tx, inviterID, projectID, "invite.create", "Invited <%s> to %s as %s", res.Email, projectName(ctx, tx, projectID), res.Grant); err != nil {
		return nil, err
	}
	var userID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, res.Email).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		res.Link = s.origin + "/projects/?invite=" + url.QueryEscape(token)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	inviter := displayName(ctx, tx, inviterID)
	what := "as " + string(res.Role)
	if res.Role == Owner {
		what = "as lead and co-owner"
	}
	return []Notice{{UserIDs: []string{userID}, Email: true, Subject: fmt.Sprintf("%s invited you to %s", inviter, res.ProjectName),
		Text: fmt.Sprintf("📋 %s invited you to join %s %s. Sign in to accept or decline before %s:\n%s/projects/",
			inviter, res.ProjectName, what, res.ExpiresAt[:10], s.origin)}}, nil
}

// requireInviter checks that userID may invite people as role, or revoke
// such an invitation: managers invite members, owners managers too, and only
// the primary owner deals with owner (lead) invitations.
func requireInviter(ctx context.Context, tx db.Tx, projectID, userID string, role Role) error {
	actor, err := requirePerm(ctx, tx, projectID, userID, PermMembers)
	switch {
	case err != nil:
		return err
	case role == Owner && !actor.can(PermCoOwners):
		return fail(403, "Only the primary owner can make or change co-owners")
	case role != MemberRole && !actor.can(PermOwners):
		return fail(403, "Only owners can make or change managers and owners")
	}
	return nil
}

func (s *Store) RevokeInvitation(ctx context.Context, userID, projectID, invitationID string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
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
		return revokeInvitation(ctx, tx, userID, projectID, invitationID, email)
	})
}

// revokeInvitation revokes an open invitation for actorID, audited, and
// drops the work held for its email.
func revokeInvitation(ctx context.Context, tx db.Tx, actorID, projectID, invitationID, email string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE invitations SET revoked_at = ? WHERE id = ?`, db.Now(), invitationID); err != nil {
		return err
	}
	if err := audit(ctx, tx, actorID, projectID, "invite.revoke", "Revoked the invitation for <%s> to %s", email, projectName(ctx, tx, projectID)); err != nil {
		return err
	}
	return dropPending(ctx, tx, projectID, email)
}

// revokeInvitesBy revokes, as actorID, every open invitation inviterID sent
// in the project. It runs when the inviter's role is lowered or they leave,
// so no invitation outlives its inviter's right to send it. An expired one
// keeps its pending work, as expiry does.
func revokeInvitesBy(ctx context.Context, tx db.Tx, actorID, projectID, inviterID string) error {
	open, err := list(ctx, tx, scanPair, `SELECT id, email FROM invitations WHERE project_id = ? AND invited_by_user_id = ?
		AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, projectID, inviterID, db.Now())
	if err != nil {
		return err
	}
	for _, inv := range open {
		if err := revokeInvitation(ctx, tx, actorID, projectID, inv[0], inv[1]); err != nil {
			return err
		}
	}
	return nil
}

// dropPending removes what a project held for an invited email: its tasks,
// milestones and subtasks, and the lead's seat if the email was named lead.
// Revoking and declining do this; expiry doesn't.
func dropPending(ctx context.Context, tx db.Tx, projectID, email string) error {
	for _, q := range []string{
		`DELETE FROM pending_task_assignments WHERE project_id = ? AND email = ?`,
		`DELETE FROM pending_milestone_assignments WHERE project_id = ? AND email = ?`,
		`UPDATE projects SET lead = '' WHERE id = ? AND lead = ? AND lead_user_id IS NULL`,
	} {
		if _, err := tx.ExecContext(ctx, q, projectID, email); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE subtasks SET owner_assignee_id = NULL, version = version + 1, updated_at = ?
		WHERE project_id = ? AND owner_assignee_id IN (`+pendingIDsOf+`)`, db.Now(), projectID, projectID, email)
	return err
}

// pendingIDsOf selects every pending assignee id a project gave an email.
// Bind the project and the email.
const pendingIDsOf = `SELECT assignee_id FROM invitations WHERE project_id = ? AND email = ?`

type InvitationInfo struct {
	ProjectName string `json:"projectName"`
	Email       string `json:"email"`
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
	err := q.QueryRowContext(ctx, `SELECT i.id, i.project_id, i.email, i.role, p.name FROM invitations i JOIN projects p ON p.id = i.project_id
		WHERE i.token_hash = ? AND i.accepted_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > ?`, auth.HashToken(token), db.Now()).
		Scan(&inv.id, &inv.projectID, &inv.Email, &inv.Role, &inv.ProjectName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errInviteGone
	}
	return &inv, err
}

var errHasAccount = fail(409, "An account already exists for this email. Sign in and accept the invitation there.")

// Invitation describes a sign-up link. A link for an email that has an
// account is 409: the person signs in and accepts in the app instead.
func (s *Store) Invitation(ctx context.Context, token string) (*InvitationInfo, error) {
	inv, err := openInvitation(ctx, s.db, token)
	if err != nil {
		return nil, err
	}
	if err := noAccount(ctx, s.db, inv.Email); err != nil {
		return nil, err
	}
	return &inv.InvitationInfo, nil
}

func noAccount(ctx context.Context, q querier, email string) error {
	err := q.QueryRowContext(ctx, `SELECT 1 FROM users WHERE email = ?`, email).Scan(new(int))
	switch {
	case err == nil:
		return errHasAccount
	case errors.Is(err, sql.ErrNoRows):
		return nil
	}
	return err
}

type AcceptInput struct {
	Token    string `json:"token"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// AcceptInvitation creates the invitee's account from a sign-up link, which
// only the invited mailbox received, and joins the link's project only.
// Other invitations for the email wait in the app for the person to accept.
func (s *Store) AcceptInvitation(ctx context.Context, in AcceptInput) (*User, error) {
	inv, err := openInvitation(ctx, s.db, in.Token)
	if err != nil {
		return nil, err
	}
	nu := NewUser{Email: inv.Email, Username: in.Username, Name: in.Name, Password: in.Password, Role: Member}
	hash, err := nu.normalize() // hashing happens outside the write lock
	if err != nil {
		return nil, err
	}
	var u *User
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		if _, err := openInvitation(ctx, tx, in.Token); err != nil {
			return err
		}
		if err := noAccount(ctx, tx, inv.Email); err != nil {
			return err
		}
		if err := requireActive(ctx, tx, inv.projectID); err != nil {
			return err
		}
		if u, err = createUser(ctx, tx, nu, hash); err != nil {
			return err
		}
		if err := audit(ctx, tx, u.ID, "", "user.create", "Created an account from an invitation as @%s", u.Username); err != nil {
			return err
		}
		return acceptInvitation(ctx, tx, u, inv.id)
	})
	return u, err
}

// MyInvitation is an open invitation for the signed-in person.
type MyInvitation struct {
	ID          string `json:"id"`
	ProjectName string `json:"projectName"`
	InviterName string `json:"inviterName"`
	Role        Role   `json:"role"`
	ExpiresAt   string `json:"expiresAt"`
}

// MyInvitations lists u's open, unexpired invitations. Archived projects'
// invitations stay open but are left out, since they can't be accepted.
func (s *Store) MyInvitations(ctx context.Context, u *User) ([]MyInvitation, error) {
	return list(ctx, s.db, func(r scanner) (m MyInvitation, err error) {
		return m, r.Scan(&m.ID, &m.ProjectName, &m.InviterName, &m.Role, &m.ExpiresAt)
	}, `SELECT i.id, p.name, coalesce(nullif(iu.name, ''), iu.username, ''), i.role, i.expires_at
		FROM invitations i JOIN projects p ON p.id = i.project_id AND p.archived_at IS NULL LEFT JOIN users iu ON iu.id = i.invited_by_user_id
		WHERE i.email = ? AND i.accepted_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > ? ORDER BY i.created_at`, u.Email, db.Now())
}

// myInvitation loads an open invitation addressed to u's email; any other is 404.
func myInvitation(ctx context.Context, tx db.Tx, u *User, id string) (projectID string, role Role, err error) {
	err = tx.QueryRowContext(ctx, `SELECT project_id, role FROM invitations WHERE id = ? AND email = ?
		AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, id, u.Email, db.Now()).Scan(&projectID, &role)
	if err != nil {
		return "", "", notFoundIf(err, "Invitation not found or expired")
	}
	return projectID, role, requireActive(ctx, tx, projectID)
}

// AcceptMyInvitation joins u to the project of their invitation id.
func (s *Store) AcceptMyInvitation(ctx context.Context, u *User, id string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		if _, _, err := myInvitation(ctx, tx, u, id); err != nil {
			return err
		}
		return acceptInvitation(ctx, tx, u, id)
	})
}

// DeclineInvitation closes u's invitation id and drops the work held for it,
// as revoking does.
func (s *Store) DeclineInvitation(ctx context.Context, u *User, id string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		projectID, role, err := myInvitation(ctx, tx, u, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invitations SET revoked_at = ? WHERE id = ?`, db.Now(), id); err != nil {
			return err
		}
		// The inviter sees this entry, so it has no actor: only the email they already know.
		if err := audit(ctx, tx, "", projectID, "invite.decline", "<%s> declined the invitation to %s as %s", u.Email, projectName(ctx, tx, projectID), role); err != nil {
			return err
		}
		return dropPending(ctx, tx, projectID, u.Email)
	})
}

// acceptInvitation turns open invitation id, already checked to be u's, into
// a membership with the invitation's role and switches. An owner invitation
// (the lead's) makes them an owner even if they were already a member.
func acceptInvitation(ctx context.Context, tx db.Tx, u *User, id string) error {
	var projectID string
	var g Grant
	if err := tx.QueryRowContext(ctx, `SELECT project_id, role, sees_all, plans FROM invitations WHERE id = ?`, id).Scan(&projectID, &g.Role, &g.SeesAll, &g.Plans); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE invitations SET accepted_at = ?, accepted_by_user_id = ? WHERE id = ?`, db.Now(), u.ID, id); err != nil {
		return err
	}
	if err := joinProject(ctx, tx, projectID, u.Email, u.ID, g); err != nil {
		return err
	}
	if g.Role == Owner {
		if _, err := tx.ExecContext(ctx, `UPDATE project_memberships SET role = ? WHERE project_id = ? AND user_id = ?`, Owner, projectID, u.ID); err != nil {
			return err
		}
	}
	return audit(ctx, tx, u.ID, projectID, "invite.accept", "%s accepted the invitation to %s as %s", describe(ctx, tx, u.ID), projectName(ctx, tx, projectID), g)
}

// joinProject adds the membership and hands over work that was assigned to
// the email's invitations while they were pending.
func joinProject(ctx context.Context, tx db.Tx, projectID, email, userID string, g Grant) error {
	now := db.Now()
	steps := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO project_memberships (project_id, user_id, role, sees_all, plans, created_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			[]any{projectID, userID, g.Role, g.SeesAll, g.Plans, now}},
		{`INSERT INTO task_assignments (project_id, task_id, user_id, created_at)
			SELECT project_id, task_id, ?, ? FROM pending_task_assignments WHERE project_id = ? AND email = ? ON CONFLICT DO NOTHING`,
			[]any{userID, now, projectID, email}},
		{`DELETE FROM pending_task_assignments WHERE project_id = ? AND email = ?`, []any{projectID, email}},
		{`INSERT INTO milestone_assignments (project_id, milestone_id, user_id, created_at)
			SELECT project_id, milestone_id, ?, ? FROM pending_milestone_assignments WHERE project_id = ? AND email = ? ON CONFLICT DO NOTHING`,
			[]any{userID, now, projectID, email}},
		{`DELETE FROM pending_milestone_assignments WHERE project_id = ? AND email = ?`, []any{projectID, email}},
		{`UPDATE subtasks SET owner_assignee_id = ?, version = version + 1, updated_at = ? WHERE project_id = ? AND owner_assignee_id IN (` + pendingIDsOf + `)`,
			[]any{userID, now, projectID, projectID, email}},
		// Accepting the lead's invitation, the only owner kind, makes them the lead.
		{`UPDATE projects SET lead_user_id = ?, lead = '' WHERE id = ? AND lead = ? AND lead_user_id IS NULL AND ? = 'owner'`,
			[]any{userID, projectID, email, g.Role}},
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
