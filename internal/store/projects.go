package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"fieldline/internal/db"
)

// --- projects -------------------------------------------------------------------

type ProjectInput struct {
	Name      string `json:"name"`
	Location  string `json:"location"`
	LeadEmail string `json:"leadEmail"`
	Start     string `json:"start"`
	End       string `json:"end"`
	Stage     string `json:"stage"`
}

type ProjectPatch struct {
	Name      *string `json:"name"`
	Location  *string `json:"location"`
	LeadEmail *string `json:"leadEmail"` // "" removes the lead
	Start     *string `json:"start"`
	End       *string `json:"end"`
	Stage     *string `json:"stage"`
	Version   int     `json:"version"`
}

func checkProject(p *Project) error {
	var err error
	if p.Name, err = text("Project name", p.Name, 1, 160); err != nil {
		return err
	}
	if p.Location, err = text("Location", p.Location, 0, 160); err != nil {
		return err
	}
	if err := date("Start date", p.Start); err != nil {
		return err
	}
	if err := date("Target finish", p.End); err != nil {
		return err
	}
	if p.End < p.Start {
		return invalid("Target finish must be after start date")
	}
	return oneOf("Stage", p.Stage, projectStages...)
}

func leadEmail(s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		return "", nil
	}
	return normalizeEmail(s)
}

func (s *Store) CreateProject(ctx context.Context, u *User, in ProjectInput) (*Project, error) {
	if !u.CanCreateProjects() {
		return nil, fail(403, "Only admins can create projects")
	}
	lead, err := leadEmail(in.LeadEmail)
	if err != nil {
		return nil, err
	}
	now := db.Now()
	var notices []Notice
	p := &Project{ID: db.NewID(), Name: in.Name, Location: in.Location, Start: in.Start, End: in.End, Stage: cmp.Or(in.Stage, "Planning")}
	if err := checkProject(p); err != nil {
		return nil, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, location, start_date, end_date, stage, created_by_user_id, primary_owner_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, p.Name, p.Location, p.Start, p.End, p.Stage, u.ID, u.ID, now, now)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`, p.ID, u.ID, Owner, now)
		if err != nil {
			return err
		}
		if err := audit(ctx, tx, u.ID, p.ID, "project.create", "Created project %q", p.Name); err != nil {
			return err
		}
		var invite *InviteResult
		if lead != "" {
			if invite, notices, err = s.setLead(ctx, tx, u.ID, p, lead); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE projects SET lead = ?, lead_user_id = ? WHERE id = ?`, p.Lead, p.LeadUserID, p.ID); err != nil {
				return err
			}
		}
		if p, err = getProject(ctx, tx, p.ID); err != nil {
			return err
		}
		p.as(Owner)
		p.LeadInvite = invite
		return nil
	})
	if err == nil {
		s.emit(notices)
	}
	return p, err
}

// archivedAt is when the project was archived, or "" while it isn't.
func archivedAt(ctx context.Context, q querier, projectID string) (string, error) {
	var at string
	err := q.QueryRowContext(ctx, `SELECT coalesce(archived_at, '') FROM projects WHERE id = ?`, projectID).Scan(&at)
	return at, notFoundIf(err, "Project not found")
}

func getProject(ctx context.Context, q querier, id string) (*Project, error) {
	p, err := scanProject(q.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects p WHERE p.id = ?`, id))
	return p, notFoundIf(err, "Project not found")
}

// setLead makes email the project's lead in p, without saving p. A lead
// other than the actor becomes a co-owner: at once if they have an account,
// otherwise when they accept the owner invitation this returns. A lead with
// an account is told by notice and email.
func (s *Store) setLead(ctx context.Context, tx *sql.Tx, actorID string, p *Project, email string) (*InviteResult, []Notice, error) {
	p.Lead, p.LeadUserID = "", nil
	if email == "" {
		return nil, nil, audit(ctx, tx, actorID, p.ID, "project.lead", "Removed the lead of %s", projectName(ctx, tx, p.ID))
	}
	var userID string
	var invite *InviteResult
	var notices []Notice
	err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, email).Scan(&userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		p.Lead = email
		invite = &InviteResult{Email: email, Role: Owner, ProjectName: p.Name}
		if err := s.newInvitation(ctx, tx, actorID, p.ID, invite); err != nil {
			return nil, nil, err
		}
	case err != nil:
		return nil, nil, err
	default:
		p.LeadUserID = &userID
		if userID != actorID {
			if err := joinProject(ctx, tx, p.ID, email, userID, Owner); err != nil {
				return nil, nil, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE project_memberships SET role = ? WHERE project_id = ? AND user_id = ?`, Owner, p.ID, userID); err != nil {
				return nil, nil, err
			}
			notices = append(notices, Notice{UserIDs: []string{userID}, Email: true, Subject: "You're the lead of " + p.Name,
				Text: fmt.Sprintf("📋 %s made you lead and co-owner of %s\n%s/projects/", displayName(ctx, tx, actorID), p.Name, s.origin)})
		}
	}
	return invite, notices, audit(ctx, tx, actorID, p.ID, "project.lead", "Made <%s> lead and owner of %s", email, projectName(ctx, tx, p.ID))
}

// UpdateProject edits the project's details. Changing the lead makes a
// co-owner, so only owners may.
func (s *Store) UpdateProject(ctx context.Context, userID, id string, in ProjectPatch) (*Project, error) {
	if err := version(in.Version); err != nil {
		return nil, err
	}
	var lead string
	if in.LeadEmail != nil {
		var err error
		if lead, err = leadEmail(*in.LeadEmail); err != nil {
			return nil, err
		}
	}
	var p *Project
	var notices []Notice
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		role, err := requirePerm(ctx, tx, id, userID, PermProject)
		if err != nil {
			return err
		}
		if p, err = getProject(ctx, tx, id); err != nil {
			return err
		}
		p.Name, p.Location = or(in.Name, p.Name), or(in.Location, p.Location)
		p.Start, p.End, p.Stage = or(in.Start, p.Start), or(in.End, p.End), or(in.Stage, p.Stage)
		if err := checkProject(p); err != nil {
			return err
		}
		current := p.Lead
		if p.LeadUserID != nil {
			tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ?`, *p.LeadUserID).Scan(&current)
		}
		var invite *InviteResult
		if in.LeadEmail != nil && lead != current {
			if !can(role, PermOwners) {
				return fail(403, "Only owners can change the project lead")
			}
			if invite, notices, err = s.setLead(ctx, tx, userID, p, lead); err != nil {
				return err
			}
		}
		ok, err := changed(tx.ExecContext(ctx, `UPDATE projects SET name = ?, location = ?, lead = ?, lead_user_id = ?, start_date = ?, end_date = ?, stage = ?,
			version = version + 1, updated_at = ? WHERE id = ? AND version = ?`, p.Name, p.Location, p.Lead, p.LeadUserID, p.Start, p.End, p.Stage, db.Now(), id, in.Version))
		if err == nil && !ok {
			return fail(409, "Project changed elsewhere. Refresh and try again")
		}
		if err != nil {
			return err
		}
		if p, err = getProject(ctx, tx, id); err != nil {
			return err
		}
		p.as(role)
		p.LeadInvite = invite
		return nil
	})
	if err == nil {
		s.emit(notices)
	}
	return p, err
}

// DeleteProject deletes an archived project and everything in it. Only a
// superadmin may, member or not; owners archive instead.
func (s *Store) DeleteProject(ctx context.Context, actor *User, id string) error {
	if err := requireSuperadmin(actor); err != nil {
		return err
	}
	var files []string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		at, err := archivedAt(ctx, tx, id)
		if err != nil {
			return err
		}
		if at == "" {
			return fail(409, "Archive the project before deleting it")
		}
		if files, err = list(ctx, tx, scanString, `SELECT id FROM attachments WHERE project_id = ?`, id); err != nil {
			return err
		}
		if err := audit(ctx, tx, actor.ID, id, "project.delete", "Deleted project %s", projectName(ctx, tx, id)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id) // cascades to everything in the project
		return err
	})
	if err == nil {
		s.removeFiles(files)
	}
	return err
}

// ArchiveProject makes a project read-only, for owners.
func (s *Store) ArchiveProject(ctx context.Context, userID, id string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := requirePerm(ctx, tx, id, userID, PermArchive); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET archived_at = ? WHERE id = ?`, db.Now(), id); err != nil {
			return err
		}
		return audit(ctx, tx, userID, id, "project.archive", "Archived project %s", projectName(ctx, tx, id))
	})
}

// UnarchiveProject is the one change an archived project accepts, from owners.
func (s *Store) UnarchiveProject(ctx context.Context, userID, id string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := requireRole(ctx, tx, id, userID, PermArchive); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET archived_at = NULL WHERE id = ?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, userID, id, "project.unarchive", "Unarchived project %s", projectName(ctx, tx, id))
	})
}

// --- milestones -----------------------------------------------------------------

type MilestoneInput struct {
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	Due       string `json:"due"`
	Status    string `json:"status"`
}

type MilestonePatch struct {
	ProjectID *string `json:"projectId"`
	Name      *string `json:"name"`
	Due       *string `json:"due"`
	Status    *string `json:"status"`
	Version   int     `json:"version"`
}

func getMilestone(ctx context.Context, q querier, id string) (*Milestone, error) {
	m, err := scanMilestone(q.QueryRowContext(ctx, `SELECT `+milestoneCols+` FROM milestones m WHERE m.id = ?`, id))
	return m, notFoundIf(err, "Milestone not found")
}

func (s *Store) CreateMilestone(ctx context.Context, userID string, in MilestoneInput) (*Milestone, error) {
	var err error
	if in.Name, err = text("Milestone name", in.Name, 1, 160); err != nil {
		return nil, err
	}
	if in.Status == "" {
		in.Status = "Upcoming"
	}
	if err := errors.Join(date("Target date", in.Due), oneOf("Status", in.Status, milestoneStatuses...)); err != nil {
		return nil, err
	}
	now := db.Now()
	m := &Milestone{ID: db.NewID(), ProjectID: in.ProjectID, Name: in.Name, Due: in.Due, PlannedDue: &in.Due,
		Status: in.Status, Version: 1, CreatedAt: now, UpdatedAt: now}
	return m, s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := requirePerm(ctx, tx, in.ProjectID, userID, PermMilestones); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO milestones (id, project_id, name, due, planned_due, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, m.ProjectID, m.Name, m.Due, m.Due, m.Status, now, now)
		return err
	})
}

func (s *Store) UpdateMilestone(ctx context.Context, userID, id string, in MilestonePatch) (*Milestone, error) {
	name, err := optText("Milestone name", in.Name, 1, 160)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(version(in.Version), optDate("Target date", in.Due), optOneOf("Status", in.Status, milestoneStatuses...)); err != nil {
		return nil, err
	}
	var m *Milestone
	var notices []Notice
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if m, err = getMilestone(ctx, tx, id); err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, m.ProjectID, userID, PermMilestones); err != nil {
			return err
		}
		if in.ProjectID != nil && *in.ProjectID != m.ProjectID {
			return invalid("A milestone cannot move projects")
		}
		planned := or(in.Due, or(m.PlannedDue, m.Due))
		due, err := latestDue(ctx, tx, `SELECT max(due) FROM tasks WHERE milestone_id = ?`, id, planned)
		if err != nil {
			return err
		}
		ok, err := changed(tx.ExecContext(ctx, `UPDATE milestones SET name = ?, status = ?, due = ?, planned_due = ?, version = version + 1, updated_at = ?
			WHERE id = ? AND version = ?`, or(name, m.Name), or(in.Status, m.Status), due, planned, db.Now(), id, in.Version))
		if err == nil && !ok {
			return fail(409, "Milestone changed elsewhere. Refresh and try again")
		}
		if err != nil {
			return err
		}
		wasComplete := m.Status == "Complete"
		if m, err = getMilestone(ctx, tx, id); err != nil {
			return err
		}
		if m.Status == "Complete" && !wasComplete {
			n, err := s.milestoneDoneNotice(ctx, tx, userID, m)
			if err != nil {
				return err
			}
			notices = append(notices, n)
		}
		return nil
	})
	if err == nil {
		s.emit(notices)
	}
	return m, err
}

func (s *Store) DeleteMilestone(ctx context.Context, userID, id string) error {
	var files []string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		m, err := getMilestone(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, m.ProjectID, userID, PermMilestones); err != nil {
			return err
		}
		var linked int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE milestone_id = ?`, id).Scan(&linked); err != nil {
			return err
		}
		if linked > 0 {
			return fail(409, "Reassign tasks before deleting this milestone")
		}
		if err := auditDelete(ctx, tx, userID, "milestone", id, m.ProjectID); err != nil {
			return err
		}
		if files, err = deleteAttachmentsOf(ctx, tx, "milestone", id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM milestones WHERE id = ?`, id)
		return err
	})
	if err == nil {
		s.removeFiles(files)
	}
	return err
}

// --- members --------------------------------------------------------------------

type ProjectMember struct {
	UserID   string  `json:"userId"`
	Username string  `json:"username"`
	Name     string  `json:"name"`
	Email    *string `json:"email,omitempty"` // only to those who manage members
	Role     Role    `json:"role"`
}

type PendingInvite struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	Role       Role   `json:"role"`
	ExpiresAt  string `json:"expiresAt"`
	AssigneeID string `json:"assigneeId"` // lets editors assign work before signup
}

type Members struct {
	Members     []*ProjectMember `json:"members"`
	Invitations []*PendingInvite `json:"invitations"`
}

func (s *Store) ListMembers(ctx context.Context, userID, projectID string) (*Members, error) {
	out := &Members{}
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		role, err := requireRole(ctx, tx, projectID, userID, PermTasks)
		if err != nil {
			return err
		}
		out.Members, err = list(ctx, tx, func(r scanner) (*ProjectMember, error) {
			var m ProjectMember
			var email string
			err := r.Scan(&m.UserID, &m.Username, &m.Name, &email, &m.Role)
			if can(role, PermMembers) {
				m.Email = &email
			}
			return &m, err
		}, `SELECT u.id, u.username, u.name, u.email, m.role FROM project_memberships m JOIN users u ON u.id = m.user_id
			WHERE m.project_id = ? ORDER BY m.role = ? DESC, m.created_at, u.username`, projectID, Owner)
		if err != nil {
			return err
		}
		out.Invitations, err = list(ctx, tx, func(r scanner) (*PendingInvite, error) {
			var p PendingInvite
			err := r.Scan(&p.ID, &p.Email, &p.Role, &p.ExpiresAt)
			p.AssigneeID = pendingAssigneeID(p.Email)
			return &p, err
		}, `SELECT id, email, role, expires_at FROM invitations
			WHERE project_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ? ORDER BY created_at`, projectID, db.Now())
		return err
	})
	return out, err
}

// memberChange checks that userID may move memberID to role ("" removes
// them), following "Owners" in docs/next-features-plan.md:
//   - nobody changes the primary owner;
//   - a co-owner may step down or leave;
//   - only the primary owner changes other co-owners;
//   - only owners make or change managers and owners;
//   - managers and owners change editors and viewers.
func memberChange(ctx context.Context, tx *sql.Tx, userID, projectID, memberID string, role Role) error {
	actor, err := requirePerm(ctx, tx, projectID, userID, PermMembers)
	if err != nil {
		return err
	}
	current, err := projectRole(ctx, tx, projectID, memberID)
	if isNotFound(err) {
		return fail(404, "ProjectMember not found")
	}
	if err != nil {
		return err
	}
	primary, err := primaryOwner(ctx, tx, projectID)
	if err != nil {
		return err
	}
	switch {
	case memberID == primary:
		return fail(409, "Nobody can change or remove the primary owner")
	case memberID == userID && current == Owner:
		return nil
	case current == Owner && userID != primary:
		return fail(403, "Only the primary owner can change co-owners")
	case (can(current, PermMembers) || can(role, PermMembers)) && !can(actor, PermOwners):
		return fail(403, "Only owners can make or change managers and owners")
	}
	return nil
}

func primaryOwner(ctx context.Context, q querier, projectID string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT coalesce(primary_owner_id, '') FROM projects WHERE id = ?`, projectID).Scan(&id)
	return id, notFoundIf(err, "Project not found")
}

func (s *Store) SetMemberRole(ctx context.Context, userID, projectID, memberID string, role Role) (*Membership, error) {
	if err := oneOf("Role", string(role), string(Owner), string(Manager), string(Editor), string(Viewer)); err != nil {
		return nil, err
	}
	return &Membership{ProjectID: projectID, Role: role}, s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := memberChange(ctx, tx, userID, projectID, memberID, role); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_memberships SET role = ? WHERE project_id = ? AND user_id = ?`, role, projectID, memberID); err != nil {
			return err
		}
		return audit(ctx, tx, userID, projectID, "member.role", "Made %s %s on %s", describe(ctx, tx, memberID), role, projectName(ctx, tx, projectID))
	})
}

// SetPrimaryOwner hands the primary owner's title to a co-owner. The old
// primary owner stays on as a co-owner.
func (s *Store) SetPrimaryOwner(ctx context.Context, userID, projectID, memberID string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := projectRole(ctx, tx, projectID, userID); err != nil {
			return err
		}
		if err := requireActive(ctx, tx, projectID); err != nil {
			return err
		}
		primary, err := primaryOwner(ctx, tx, projectID)
		if err != nil {
			return err
		}
		if primary != userID {
			return fail(403, "Only the primary owner can hand over the title")
		}
		if role, err := projectRole(ctx, tx, projectID, memberID); memberID == userID || role != Owner {
			if err != nil && !isNotFound(err) {
				return err
			}
			return invalid("Make them a co-owner first")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET primary_owner_id = ? WHERE id = ?`, memberID, projectID); err != nil {
			return err
		}
		return audit(ctx, tx, userID, projectID, "project.owner", "Made %s primary owner of %s", describe(ctx, tx, memberID), projectName(ctx, tx, projectID))
	})
}

// RecoverOwner makes an account the primary owner of a project, named by
// id or by its exact name, adding them as an owner if needed. It is the way
// out when the primary owner has left: a superadmin's, or the command
// line's when actor is nil.
func (s *Store) RecoverOwner(ctx context.Context, actor *User, project, identifier string) (*Project, *User, error) {
	actorID, via := "", " from the command line"
	if actor != nil {
		if err := requireSuperadmin(actor); err != nil {
			return nil, nil, err
		}
		actorID, via = actor.ID, ""
	}
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	var p *Project
	var u *User
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		ids, err := list(ctx, tx, scanString, `SELECT id FROM projects WHERE id = ? OR name = ?`, project, project)
		switch {
		case err != nil:
			return err
		case len(ids) == 0:
			return fail(404, "No project with that id or name")
		case len(ids) > 1:
			return invalid("Several projects are named %q; use the project id", project)
		}
		if p, err = getProject(ctx, tx, ids[0]); err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u WHERE u.username = ? OR u.email = ?`, identifier, identifier)
		if u, err = scanUser(row.Scan); err != nil {
			return notFoundIf(err, "No account with that username or email")
		}
		if err := joinProject(ctx, tx, p.ID, u.Email, u.ID, Owner); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_memberships SET role = ? WHERE project_id = ? AND user_id = ?`, Owner, p.ID, u.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET primary_owner_id = ? WHERE id = ?`, u.ID, p.ID); err != nil {
			return err
		}
		p.PrimaryOwnerID = u.ID
		return audit(ctx, tx, actorID, p.ID, "project.owner", "Made %s primary owner of %q%s", describe(ctx, tx, u.ID), p.Name, via)
	})
	return p, u, err
}

// RemoveMember also drops the member's task assignments and subtask ownership.
func (s *Store) RemoveMember(ctx context.Context, userID, projectID, memberID string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := memberChange(ctx, tx, userID, projectID, memberID, ""); err != nil {
			return err
		}
		if err := audit(ctx, tx, userID, projectID, "member.remove", "Removed %s from %s", describe(ctx, tx, memberID), projectName(ctx, tx, projectID)); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM project_memberships WHERE project_id = ? AND user_id = ?`,
			`DELETE FROM task_assignments WHERE project_id = ? AND user_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, projectID, memberID); err != nil {
				return err
			}
		}
		return clearSubtaskOwner(ctx, tx, projectID, memberID)
	})
}

func clearSubtaskOwner(ctx context.Context, tx *sql.Tx, projectID, ownerID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE subtasks SET owner_assignee_id = NULL, version = version + 1, updated_at = ?
		WHERE project_id = ? AND owner_assignee_id = ?`, db.Now(), projectID, ownerID)
	return err
}
