package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"fieldline/internal/db"
)

// --- projects -------------------------------------------------------------------

type ProjectInput struct {
	WorkspaceID string `json:"workspaceId"` // required only of someone who owns several
	Name        string `json:"name"`
	Location    string `json:"location"`
	LeadEmail   string `json:"leadEmail"`
	Start       string `json:"start"`
	End         string `json:"end"`
	Stage       string `json:"stage"`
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

// CreateProject takes a paid slot in a workspace the user owns, and makes
// them the project's primary owner.
func (s *Store) CreateProject(ctx context.Context, u *User, in ProjectInput) (*Project, error) {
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
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		workspaceID, err := useSlot(ctx, tx, u.ID, in.WorkspaceID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO projects (id, workspace_id, name, location, start_date, end_date, stage, created_by_user_id, primary_owner_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, workspaceID, p.Name, p.Location, p.Start, p.End, p.Stage, u.ID, u.ID, now, now)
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
		p.as(access{Grant: Grant{Role: Owner}, primary: true})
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

// setLead makes email the project's lead in p, without saving p. The actor
// is lead at once. Anyone else gets an owner invitation, whether or not they
// have an account, and is lead and co-owner once they accept it; until then
// p.Lead holds the email.
func (s *Store) setLead(ctx context.Context, tx db.Tx, actorID string, p *Project, email string) (*InviteResult, []Notice, error) {
	p.Lead, p.LeadUserID = "", nil
	// A lead change withdraws the earlier lead's open invitation, as revoking would.
	withdrawn, err := list(ctx, tx, func(r scanner) (e string, err error) { return e, r.Scan(&e) },
		`UPDATE invitations SET revoked_at = ? WHERE project_id = ? AND role = 'owner' AND email <> ?
		AND accepted_at IS NULL AND revoked_at IS NULL RETURNING email`, db.Now(), p.ID, email)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range withdrawn {
		if err := dropPending(ctx, tx, p.ID, e); err != nil {
			return nil, nil, err
		}
	}
	if email == "" {
		return nil, nil, audit(ctx, tx, actorID, p.ID, "project.lead", "Removed the lead of %s", projectName(ctx, tx, p.ID))
	}
	var actorEmail string
	if err := tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ?`, actorID).Scan(&actorEmail); err != nil {
		return nil, nil, err
	}
	var invite *InviteResult
	var notices []Notice
	if email == actorEmail {
		p.LeadUserID = &actorID
	} else {
		p.Lead = email
		invite = &InviteResult{Email: email, Role: Owner}
		var err error
		if notices, err = s.newInvitation(ctx, tx, actorID, p.ID, invite); err != nil {
			return nil, nil, err
		}
	}
	return invite, notices, audit(ctx, tx, actorID, p.ID, "project.lead", "Made <%s> lead and owner of %s", email, projectName(ctx, tx, p.ID))
}

// UpdateProject edits the project's details. Owners change the lead, and
// naming anyone but themselves makes a co-owner, so only the primary owner may.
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
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		a, err := requirePerm(ctx, tx, id, userID, PermProject)
		if err != nil {
			return err
		}
		if p, err = getProject(ctx, tx, id); err != nil {
			return err
		}
		before := *p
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
			if !a.can(PermOwners) {
				return fail(403, "Only owners can change the project lead")
			}
			var actorEmail string
			if err := tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ?`, userID).Scan(&actorEmail); err != nil {
				return err
			}
			if lead != "" && lead != actorEmail && !a.can(PermCoOwners) {
				return fail(403, "Only the primary owner can name someone else lead, since the lead becomes a co-owner")
			}
			// setLead withdraws a pending lead's owner invitation, which only
			// the primary owner may (requireInviter).
			var pending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM invitations WHERE project_id = ? AND role = 'owner' AND email <> ?
				AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?)`, id, lead, db.Now()).Scan(&pending); err != nil {
				return err
			}
			if pending && !a.can(PermCoOwners) {
				return fail(403, "Only the primary owner can make or change co-owners")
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
		if err := auditRename(ctx, tx, userID, &before, p); err != nil {
			return err
		}
		if p, err = getProject(ctx, tx, id); err != nil {
			return err
		}
		p.as(a)
		p.LeadInvite = invite
		return nil
	})
	if err == nil {
		s.emit(notices)
	}
	return p, err
}

// auditRename records a new name or location, so a paid project reused for
// another job shows in the audit log.
func auditRename(ctx context.Context, tx db.Tx, userID string, before, after *Project) error {
	var changes []string
	if after.Name != before.Name {
		changes = append(changes, fmt.Sprintf("renamed project %q to %q", before.Name, after.Name))
	}
	if after.Location != before.Location {
		changes = append(changes, fmt.Sprintf("moved %q from %q to %q", after.Name, before.Location, after.Location))
	}
	if len(changes) == 0 {
		return nil
	}
	summary := strings.Join(changes, " and ")
	return audit(ctx, tx, userID, after.ID, "project.update", "%s", strings.ToUpper(summary[:1])+summary[1:])
}

// DeleteProject deletes an archived project and everything in it. Only a
// superadmin may, member or not; owners archive instead.
func (s *Store) DeleteProject(ctx context.Context, actor *User, id string) error {
	if err := requireSuperadmin(actor); err != nil {
		return err
	}
	var files []string
	err := s.db.Tx(ctx, func(tx db.Tx) error {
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
	return s.db.Tx(ctx, func(tx db.Tx) error {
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
	return s.db.Tx(ctx, func(tx db.Tx) error {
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
	ProjectID       string   `json:"projectId"`
	Name            string   `json:"name"`
	Due             string   `json:"due"`
	Status          string   `json:"status"`
	AssigneeUserIDs []string `json:"assigneeUserIds"`
}

type MilestonePatch struct {
	ProjectID       *string   `json:"projectId"`
	Name            *string   `json:"name"`
	Due             *string   `json:"due"`
	Status          *string   `json:"status"`
	AssigneeUserIDs *[]string `json:"assigneeUserIds"`
	Version         int       `json:"version"`
}

func getMilestone(ctx context.Context, q querier, id string) (*Milestone, error) {
	m, err := scanMilestone(q.QueryRowContext(ctx, `SELECT `+milestoneCols+` FROM milestones m WHERE m.id = ?`, id))
	return m, notFoundIf(err, "Milestone not found")
}

// fullMilestone loads a milestone with its assignees.
func fullMilestone(ctx context.Context, q querier, id string) (*Milestone, error) {
	m, err := getMilestone(ctx, q, id)
	if err != nil {
		return nil, err
	}
	m.AssigneeUserIDs, err = assigneesOf(ctx, q, "milestone", id)
	return m, err
}

// assignMilestone sets a milestone's assignees and returns the notice for
// the newly assigned.
func (s *Store) assignMilestone(ctx context.Context, tx db.Tx, userID, projectID, id string, requested []string) (Notice, error) {
	a, err := resolveAssignees(ctx, tx, projectID, requested)
	if err != nil {
		return Notice{}, err
	}
	before, err := list(ctx, tx, scanString, `SELECT user_id FROM milestone_assignments WHERE milestone_id = ?`, id)
	if err != nil {
		return Notice{}, err
	}
	if err := setAssignees(ctx, tx, "milestone", projectID, id, a); err != nil {
		return Notice{}, err
	}
	return s.assignedNotice(ctx, tx, userID, "milestone", id, before, a.userIDs)
}

func (s *Store) CreateMilestone(ctx context.Context, userID string, in MilestoneInput) (*Milestone, error) {
	var err error
	if in.Name, err = text("Milestone name", in.Name, 1, 160); err != nil {
		return nil, err
	}
	if in.Status == "" {
		in.Status = "Upcoming"
	}
	if err := errors.Join(date("Target date", in.Due), oneOf("Status", in.Status, milestoneStatuses...), ids("Assignees", in.AssigneeUserIDs)); err != nil {
		return nil, err
	}
	var m *Milestone
	var notice Notice
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		if _, err := requirePerm(ctx, tx, in.ProjectID, userID, PermMilestones); err != nil {
			return err
		}
		id, now := db.NewID(), db.Now()
		_, err := tx.ExecContext(ctx, `INSERT INTO milestones (id, project_id, name, due, planned_due, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, in.ProjectID, in.Name, in.Due, in.Due, in.Status, now, now)
		if err != nil {
			return err
		}
		if notice, err = s.assignMilestone(ctx, tx, userID, in.ProjectID, id, in.AssigneeUserIDs); err != nil {
			return err
		}
		m, err = fullMilestone(ctx, tx, id)
		return err
	})
	if err == nil {
		s.emit([]Notice{notice})
	}
	return m, err
}

func (s *Store) UpdateMilestone(ctx context.Context, userID, id string, in MilestonePatch) (*Milestone, error) {
	name, err := optText("Milestone name", in.Name, 1, 160)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(version(in.Version), optDate("Target date", in.Due), optOneOf("Status", in.Status, milestoneStatuses...),
		ids("Assignees", or(in.AssigneeUserIDs, nil))); err != nil {
		return nil, err
	}
	var m *Milestone
	var notices []Notice
	err = s.db.Tx(ctx, func(tx db.Tx) error {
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
		if in.AssigneeUserIDs != nil {
			n, err := s.assignMilestone(ctx, tx, userID, m.ProjectID, id, *in.AssigneeUserIDs)
			if err != nil {
				return err
			}
			notices = append(notices, n)
		}
		wasComplete := m.Status == "Complete"
		if m, err = fullMilestone(ctx, tx, id); err != nil {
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
	err := s.db.Tx(ctx, func(tx db.Tx) error {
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
	Grant
}

type PendingInvite struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Grant
	ExpiresAt  string `json:"expiresAt"`
	AssigneeID string `json:"assigneeId"` // lets owners and managers assign work before signup
}

type Members struct {
	Members     []*ProjectMember `json:"members"`
	Invitations []*PendingInvite `json:"invitations"`
}

// ListMembers lists the people in a project, for those who see all of it.
// Emails go only to those who manage people, and open invitations only to
// those who assign work.
func (s *Store) ListMembers(ctx context.Context, userID, projectID string) (*Members, error) {
	out := &Members{Invitations: []*PendingInvite{}}
	err := s.db.Read(ctx, func(tx db.Tx) error {
		a, err := requireRole(ctx, tx, projectID, userID, PermSeeAll)
		if err != nil {
			return err
		}
		out.Members, err = list(ctx, tx, func(r scanner) (*ProjectMember, error) {
			var m ProjectMember
			var email string
			err := r.Scan(&m.UserID, &m.Username, &m.Name, &email, &m.Role, &m.SeesAll, &m.Plans)
			if a.can(PermMembers) {
				m.Email = &email
			}
			m.Grant = m.Grant.effective()
			return &m, err
		}, `SELECT u.id, u.username, u.name, u.email, m.role, m.sees_all, m.plans FROM project_memberships m JOIN users u ON u.id = m.user_id
			WHERE m.project_id = ? ORDER BY m.role = ? DESC, m.created_at, u.username`, projectID, Owner)
		if err != nil || !a.can(PermTasks) {
			return err
		}
		out.Invitations, err = list(ctx, tx, func(r scanner) (*PendingInvite, error) {
			var p PendingInvite
			return &p, r.Scan(&p.ID, &p.Email, &p.Role, &p.SeesAll, &p.Plans, &p.ExpiresAt, &p.AssigneeID)
		}, `SELECT id, email, role, sees_all, plans, expires_at, assignee_id FROM invitations
			WHERE project_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ? ORDER BY created_at`, projectID, db.Now())
		return err
	})
	return out, err
}

// memberChange checks that userID may move memberID to role ("" removes
// them):
//   - nobody changes the primary owner;
//   - a co-owner may step down or leave;
//   - only the primary owner (PermCoOwners) makes, changes or removes co-owners;
//   - only owners make or change managers;
//   - managers and owners change members and their switches.
//
// When memberID's role goes down or they leave, the invitations they sent
// there are revoked (revokeInvitesBy).
func memberChange(ctx context.Context, tx db.Tx, userID, projectID, memberID string, role Role) error {
	actor, err := requirePerm(ctx, tx, projectID, userID, PermMembers)
	if err != nil {
		return err
	}
	current, err := projectAccess(ctx, tx, projectID, memberID)
	if isNotFound(err) {
		return fail(404, "ProjectMember not found")
	}
	if err != nil {
		return err
	}
	runs := func(r Role) bool { return r == Owner || r == Manager }
	switch {
	case current.primary:
		return fail(409, "Nobody can change or remove the primary owner")
	case memberID == userID && current.Role == Owner:
	case (current.Role == Owner || role == Owner) && !actor.can(PermCoOwners):
		return fail(403, "Only the primary owner can make or change co-owners")
	case (runs(current.Role) || runs(role)) && !actor.can(PermOwners):
		return fail(403, "Only owners can make or change managers and owners")
	}
	rank := map[Role]int{"": 0, MemberRole: 1, Manager: 2, Owner: 3}
	if rank[role] < rank[current.Role] {
		return revokeInvitesBy(ctx, tx, userID, projectID, memberID)
	}
	return nil
}

// SetMemberRole changes a member's role and, for a member, their switches.
func (s *Store) SetMemberRole(ctx context.Context, userID, projectID, memberID string, g Grant) (*Membership, error) {
	if err := g.check(Owner, Manager, MemberRole); err != nil {
		return nil, err
	}
	return &Membership{ProjectID: projectID, Grant: g.effective()}, s.db.Tx(ctx, func(tx db.Tx) error {
		if err := memberChange(ctx, tx, userID, projectID, memberID, g.Role); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_memberships SET role = ?, sees_all = ?, plans = ? WHERE project_id = ? AND user_id = ?`,
			g.Role, g.SeesAll, g.Plans, projectID, memberID); err != nil {
			return err
		}
		return audit(ctx, tx, userID, projectID, "member.role", "Made %s %s on %s", describe(ctx, tx, memberID), g, projectName(ctx, tx, projectID))
	})
}

// RemoveMember also drops the member's task and milestone assignments and
// subtask ownership.
func (s *Store) RemoveMember(ctx context.Context, userID, projectID, memberID string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		if err := memberChange(ctx, tx, userID, projectID, memberID, ""); err != nil {
			return err
		}
		if err := audit(ctx, tx, userID, projectID, "member.remove", "Removed %s from %s", describe(ctx, tx, memberID), projectName(ctx, tx, projectID)); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM project_memberships WHERE project_id = ? AND user_id = ?`,
			`DELETE FROM task_assignments WHERE project_id = ? AND user_id = ?`,
			`DELETE FROM milestone_assignments WHERE project_id = ? AND user_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, projectID, memberID); err != nil {
				return err
			}
		}
		return clearSubtaskOwner(ctx, tx, projectID, memberID)
	})
}

func clearSubtaskOwner(ctx context.Context, tx db.Tx, projectID, ownerID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE subtasks SET owner_assignee_id = NULL, version = version + 1, updated_at = ?
		WHERE project_id = ? AND owner_assignee_id = ?`, db.Now(), projectID, ownerID)
	return err
}
