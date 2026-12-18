package store

import (
	"context"

	"fieldline/internal/db"
)

type Project struct {
	ID             string  `json:"id"`
	WorkspaceID    string  `json:"workspaceId"`
	Name           string  `json:"name"`
	Location       string  `json:"location"`
	Lead           string  `json:"lead"` // an older free-text label, or the email of a lead yet to sign up
	Start          string  `json:"start"`
	End            string  `json:"end"`
	Stage          string  `json:"stage"`
	Version        int     `json:"version"`
	CreatedAt      string  `json:"createdAt"`
	UpdatedAt      string  `json:"updatedAt"`
	Grant                  // the caller's role and switches
	Permissions    []Perm  `json:"permissions"`
	PrimaryOwnerID string  `json:"primaryOwnerId"`
	ArchivedAt     *string `json:"archivedAt"`
	LeadUserID     *string `json:"leadUserId"`
	LeadName       string  `json:"leadName"`
	LeadEmail      string  `json:"leadEmail"`

	LeadInvite *InviteResult `json:"-"` // set when this change invited the lead; the API mails its link
}

// as sets the caller's grant on p and what it lets them do, so the UI never
// reasons about role names.
func (p *Project) as(a access) { p.Grant, p.Permissions = a.Grant.effective(), a.perms() }

// partProject is all a member who sees only their part sees of a project.
type partProject struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Name        string `json:"name"`
	Grant
	Permissions []Perm  `json:"permissions"`
	ArchivedAt  *string `json:"archivedAt"`
}

type Milestone struct {
	ID              string   `json:"id"`
	ProjectID       string   `json:"projectId"`
	Name            string   `json:"name"`
	Due             string   `json:"due"`
	PlannedDue      *string  `json:"plannedDue"`
	Status          string   `json:"status"`
	Version         int      `json:"version"`
	CreatedAt       string   `json:"createdAt"`
	UpdatedAt       string   `json:"updatedAt"`
	AssigneeUserIDs []string `json:"assigneeUserIds"`
	CanAddTasks     bool     `json:"canAddTasks"` // the caller may add tasks under it, and move theirs to it
}

type Task struct {
	ID                 string   `json:"id"`
	ProjectID          string   `json:"projectId"`
	MilestoneID        string   `json:"milestoneId"`
	Name               string   `json:"name"`
	Owner              string   `json:"owner"`
	Due                string   `json:"due"`
	PlannedDue         *string  `json:"plannedDue"`
	Status             string   `json:"status"`
	CompletedAt        *string  `json:"completedAt"`
	Priority           string   `json:"priority"`
	Version            int      `json:"version"`
	CreatedAt          string   `json:"createdAt"`
	UpdatedAt          string   `json:"updatedAt"`
	AssigneeUserIDs    []string `json:"assigneeUserIds"`
	PredecessorTaskIDs []string `json:"predecessorTaskIds"`
	Blocked            bool     `json:"blocked"`          // a predecessor isn't Done, even one the user can't see
	Access             string   `json:"access,omitempty"` // edit, update or read: what the caller may do (Workspace only)
}

type Subtask struct {
	ID              string  `json:"id"`
	ProjectID       string  `json:"projectId"`
	TaskID          string  `json:"taskId"`
	Name            string  `json:"name"`
	Due             *string `json:"due"`
	OwnerAssigneeID *string `json:"ownerAssigneeId"`
	CrewLabel       string  `json:"crewLabel"`
	Status          string  `json:"status"`
	Version         int     `json:"version"`
	CreatedAt       string  `json:"createdAt"`
	UpdatedAt       string  `json:"updatedAt"`
	Access          string  `json:"access,omitempty"` // as Task.Access
}

type Note struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"projectId"`
	ParentType     string  `json:"parentType"`
	ParentID       string  `json:"parentId"`
	Body           string  `json:"body"`
	AuthorUserID   *string `json:"authorUserId"`
	AuthorUsername *string `json:"authorUsername"`
	CreatedAt      string  `json:"createdAt"`
}

type Attachment struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"projectId"`
	ParentType     string  `json:"parentType"`
	ParentID       string  `json:"parentId"`
	OriginalName   string  `json:"originalName"`
	MimeType       string  `json:"mimeType"`
	SizeBytes      int64   `json:"sizeBytes"`
	UploadedUserID *string `json:"uploadedUserId"`
	CreatedAt      string  `json:"createdAt"`
}

type Membership struct {
	ProjectID string `json:"projectId"`
	Grant
}

type Workspace struct {
	Workspaces  []WorkspaceInfo `json:"workspaces"`
	Projects    []any           `json:"projects"`
	Milestones  []*Milestone    `json:"milestones"`
	Tasks       []*Task         `json:"tasks"`
	Subtasks    []*Subtask      `json:"subtasks"`
	Notes       []*Note         `json:"notes"`
	Files       []*Attachment   `json:"files"`
	Memberships []Membership    `json:"memberships"`
}

const (
	projectCols = `p.id, p.workspace_id, p.name, p.location, p.lead, p.start_date, p.end_date, p.stage, p.version, p.created_at, p.updated_at, coalesce(p.primary_owner_id, ''), p.archived_at,
		p.lead_user_id, coalesce((SELECT lu.name FROM users lu WHERE lu.id = p.lead_user_id), ''),
		coalesce((SELECT lu.email FROM users lu WHERE lu.id = p.lead_user_id), CASE WHEN p.lead LIKE '%@%' THEN p.lead ELSE '' END)`
	milestoneCols  = `m.id, m.project_id, m.name, m.due, m.planned_due, m.status, m.version, m.created_at, m.updated_at`
	taskCols       = `t.id, t.project_id, t.milestone_id, t.name, t.owner_label, t.due, t.planned_due, t.status, t.completed_at, t.priority, t.version, t.created_at, t.updated_at`
	subtaskCols    = `s.id, s.project_id, s.task_id, s.name, s.due, s.owner_assignee_id, s.crew_label, s.status, s.version, s.created_at, s.updated_at`
	noteCols       = `n.id, n.project_id, n.parent_type, n.parent_id, n.body, n.author_user_id, u.username, n.created_at`
	attachmentCols = `a.id, a.project_id, a.parent_type, a.parent_id, a.original_name, a.mime_type, a.size_bytes, a.uploaded_user_id, a.created_at`
)

func scanProject(r scanner) (*Project, error) {
	var p Project
	return &p, r.Scan(&p.ID, &p.WorkspaceID, &p.Name, &p.Location, &p.Lead, &p.Start, &p.End, &p.Stage, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.PrimaryOwnerID, &p.ArchivedAt, &p.LeadUserID, &p.LeadName, &p.LeadEmail)
}

func scanMilestone(r scanner) (*Milestone, error) {
	m := Milestone{AssigneeUserIDs: []string{}}
	return &m, r.Scan(&m.ID, &m.ProjectID, &m.Name, &m.Due, &m.PlannedDue, &m.Status, &m.Version, &m.CreatedAt, &m.UpdatedAt)
}

func scanTask(r scanner) (*Task, error) {
	t := Task{AssigneeUserIDs: []string{}, PredecessorTaskIDs: []string{}}
	return &t, r.Scan(&t.ID, &t.ProjectID, &t.MilestoneID, &t.Name, &t.Owner, &t.Due, &t.PlannedDue, &t.Status, &t.CompletedAt, &t.Priority, &t.Version, &t.CreatedAt, &t.UpdatedAt)
}

func scanSubtask(r scanner) (*Subtask, error) {
	var s Subtask
	return &s, r.Scan(&s.ID, &s.ProjectID, &s.TaskID, &s.Name, &s.Due, &s.OwnerAssigneeID, &s.CrewLabel, &s.Status, &s.Version, &s.CreatedAt, &s.UpdatedAt)
}

func scanNote(r scanner) (*Note, error) {
	var n Note
	return &n, r.Scan(&n.ID, &n.ProjectID, &n.ParentType, &n.ParentID, &n.Body, &n.AuthorUserID, &n.AuthorUsername, &n.CreatedAt)
}

func scanAttachment(r scanner) (*Attachment, error) {
	var a Attachment
	return &a, r.Scan(&a.ID, &a.ProjectID, &a.ParentType, &a.ParentID, &a.OriginalName, &a.MimeType, &a.SizeBytes, &a.UploadedUserID, &a.CreatedAt)
}

func set(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, s := range list {
		m[s] = true
	}
	return m
}

// Workspace loads everything the user can see in a fixed number of queries.
//
// Owners, managers and members who see all see the whole project. Other
// members see the project name, every milestone, and only their part
// (mineTask, mineSubtask). Of milestone files they see those on milestones
// that are theirs (mineMilestone). Each task and subtask carries the
// caller's level on it. Archived projects are left out unless withArchived.
func (s *Store) Workspace(ctx context.Context, userID string, withArchived bool) (*Workspace, error) {
	ws := &Workspace{}
	err := s.db.Read(ctx, func(tx db.Tx) error {
		grants := map[string]access{}
		var err error
		ws.Memberships, err = list(ctx, tx, func(r scanner) (m Membership, err error) {
			a, err := scanAccess(r, &m.ProjectID)
			grants[m.ProjectID], m.Grant = a, a.Grant.effective()
			return m, err
		}, `SELECT p.id, `+accessCols+` FROM projects p`+memberOf("p.id", withArchived)+` ORDER BY pm.created_at, p.id`, userID)
		if err != nil {
			return err
		}
		seesAll := func(projectID string) bool { return grants[projectID].can(PermSeeAll) }

		projects, err := list(ctx, tx, scanProject, `SELECT `+projectCols+` FROM projects p`+memberOf("p.id", withArchived)+` ORDER BY pm.created_at, p.id`, userID)
		if err != nil {
			return err
		}
		if ws.Workspaces, err = workspacesOf(ctx, tx, userID); err != nil {
			return err
		}
		ws.Projects = make([]any, 0, len(projects))
		for _, p := range projects {
			p.as(grants[p.ID])
			if seesAll(p.ID) {
				ws.Projects = append(ws.Projects, p)
			} else {
				ws.Projects = append(ws.Projects, partProject{ID: p.ID, WorkspaceID: p.WorkspaceID, Name: p.Name, Grant: p.Grant, Permissions: p.Permissions, ArchivedAt: p.ArchivedAt})
			}
		}

		// The user's part, in every project: task id → whether it is direct.
		type partRow struct {
			id     string
			direct bool
		}
		part, err := list(ctx, tx, func(r scanner) (p partRow, err error) { return p, r.Scan(&p.id, &p.direct) },
			`SELECT t.id, `+direct("t", "pm.user_id")+` FROM tasks t`+memberOf("t.project_id", withArchived)+` WHERE `+mineTask("t", "pm.user_id"), userID)
		if err != nil {
			return err
		}
		mine := map[string]bool{} // task id → whether it is direct
		for _, p := range part {
			mine[p.id] = p.direct
		}
		myMilestones, err := list(ctx, tx, scanString, `SELECT m.id FROM milestones m`+memberOf("m.project_id", withArchived)+` WHERE `+mineMilestone("m", "pm.user_id"), userID)
		if err != nil {
			return err
		}
		myMilestoneSet := set(myMilestones)

		allTasks, err := list(ctx, tx, scanTask, `SELECT `+taskCols+` FROM tasks t`+memberOf("t.project_id", withArchived)+` ORDER BY t.created_at, t.id`, userID)
		if err != nil {
			return err
		}
		tasks, status := map[string]*Task{}, map[string]string{}
		ws.Tasks = []*Task{}
		for _, t := range allTasks {
			status[t.ID] = t.Status
			_, theirs := mine[t.ID]
			if !theirs && !seesAll(t.ProjectID) {
				continue
			}
			t.Access = grants[t.ProjectID].level(theirs, mine[t.ID])
			tasks[t.ID] = t
			ws.Tasks = append(ws.Tasks, t)
		}

		// Assignees. A member who doesn't see all sees only themselves.
		shown := func(projectID, id string) bool { return seesAll(projectID) || id == userID }
		taskAssignees, err := assigneesIn(ctx, tx, "task", userID, withArchived)
		if err != nil {
			return err
		}
		for _, a := range taskAssignees {
			if t := tasks[a[1]]; t != nil && shown(a[0], a[2]) {
				t.AssigneeUserIDs = append(t.AssigneeUserIDs, a[2])
			}
		}

		deps, err := list(ctx, tx, scanPair, `SELECT d.task_id, d.predecessor_task_id FROM task_dependencies d`+memberOf("d.project_id", withArchived)+` ORDER BY d.created_at, d.predecessor_task_id`, userID)
		if err != nil {
			return err
		}
		for _, d := range deps {
			t := tasks[d[0]]
			if t == nil {
				continue
			}
			t.Blocked = t.Blocked || status[d[1]] != "Done"
			// Members who don't see all only see edges to tasks they can also see.
			if seesAll(t.ProjectID) || tasks[d[1]] != nil {
				t.PredecessorTaskIDs = append(t.PredecessorTaskIDs, d[1])
			}
		}

		milestones, err := list(ctx, tx, scanMilestone, `SELECT `+milestoneCols+` FROM milestones m`+memberOf("m.project_id", withArchived)+` ORDER BY m.due, m.id`, userID)
		if err != nil {
			return err
		}
		byID := map[string]*Milestone{}
		for _, m := range milestones {
			a := grants[m.ProjectID]
			m.CanAddTasks = !a.archived && (a.can(PermTasks) || (a.can(PermPlan) && myMilestoneSet[m.ID]))
			byID[m.ID] = m
		}
		ws.Milestones = milestones
		milestoneAssignees, err := assigneesIn(ctx, tx, "milestone", userID, withArchived)
		if err != nil {
			return err
		}
		for _, a := range milestoneAssignees {
			if m := byID[a[1]]; m != nil && shown(a[0], a[2]) {
				m.AssigneeUserIDs = append(m.AssigneeUserIDs, a[2])
			}
		}

		subtasks, err := list(ctx, tx, scanSubtask, `SELECT `+subtaskCols+` FROM subtasks s`+memberOf("s.project_id", withArchived)+` ORDER BY s.created_at, s.id`, userID)
		if err != nil {
			return err
		}
		ws.Subtasks = []*Subtask{}
		visibleSubtasks := map[string]bool{}
		for _, st := range subtasks {
			if tasks[st.TaskID] == nil {
				continue
			}
			theirs := mine[st.TaskID] || or(st.OwnerAssigneeID, "") == userID // mineSubtask, from the sets
			if !theirs && !seesAll(st.ProjectID) {
				continue
			}
			st.Access = grants[st.ProjectID].level(theirs, theirs)
			visibleSubtasks[st.ID] = true
			ws.Subtasks = append(ws.Subtasks, st)
		}

		notes, err := list(ctx, tx, scanNote, `SELECT `+noteCols+` FROM notes n LEFT JOIN users u ON u.id = n.author_user_id`+memberOf("n.project_id", withArchived)+` WHERE n.deleted_at IS NULL ORDER BY n.created_at, n.id`, userID)
		if err != nil {
			return err
		}
		ws.Notes = []*Note{}
		for _, n := range notes {
			if (n.ParentType == "task" && tasks[n.ParentID] != nil) || (n.ParentType == "subtask" && visibleSubtasks[n.ParentID]) {
				ws.Notes = append(ws.Notes, n)
			}
		}

		files, err := list(ctx, tx, scanAttachment, `SELECT `+attachmentCols+` FROM attachments a`+memberOf("a.project_id", withArchived)+` WHERE a.deleted_at IS NULL ORDER BY a.created_at, a.id`, userID)
		if err != nil {
			return err
		}
		ws.Files = []*Attachment{}
		for _, f := range files {
			if (f.ParentType == "task" && tasks[f.ParentID] != nil) || (f.ParentType == "milestone" && (seesAll(f.ProjectID) || myMilestoneSet[f.ParentID])) {
				ws.Files = append(ws.Files, f)
			}
		}
		return nil
	})
	return ws, err
}

// assigneesIn lists (project, task or milestone, assignee) for every
// assignment of kind in the user's projects, pending ones by pending id.
func assigneesIn(ctx context.Context, q querier, kind, userID string, withArchived bool) ([][3]string, error) {
	scan := func(r scanner) (a [3]string, err error) { return a, r.Scan(&a[0], &a[1], &a[2]) }
	rows, err := list(ctx, q, scan, `SELECT a.project_id, a.`+kind+`_id, a.user_id FROM `+kind+`_assignments a`+memberOf("a.project_id", withArchived)+` ORDER BY a.created_at, a.user_id`, userID)
	if err != nil {
		return nil, err
	}
	pending, err := list(ctx, q, scan, `SELECT a.project_id, a.`+kind+`_id, pi.assignee_id FROM pending_`+kind+`_assignments a`+pendingIDJoin+memberOf("a.project_id", withArchived)+` ORDER BY a.created_at, a.email`, userID)
	return append(rows, pending...), err
}
