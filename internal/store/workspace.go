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
	Role           Role    `json:"role"`
	Permissions    []Perm  `json:"permissions"`
	PrimaryOwnerID string  `json:"primaryOwnerId"`
	ArchivedAt     *string `json:"archivedAt"`
	LeadUserID     *string `json:"leadUserId"`
	LeadName       string  `json:"leadName"`
	LeadEmail      string  `json:"leadEmail"`

	LeadInvite *InviteResult `json:"-"` // set when this change invited the lead; the API mails its link
}

// as sets the caller's role on p and what it lets them do, so the UI never
// reasons about role names.
func (p *Project) as(role Role) { p.Role, p.Permissions = role, rolePerms[role] }

// viewerProject is all a viewer sees of a project.
type viewerProject struct {
	ID          string  `json:"id"`
	WorkspaceID string  `json:"workspaceId"`
	Name        string  `json:"name"`
	Role        Role    `json:"role"`
	Permissions []Perm  `json:"permissions"`
	ArchivedAt  *string `json:"archivedAt"`
}

type Milestone struct {
	ID         string  `json:"id"`
	ProjectID  string  `json:"projectId"`
	Name       string  `json:"name"`
	Due        string  `json:"due"`
	PlannedDue *string `json:"plannedDue"`
	Status     string  `json:"status"`
	Version    int     `json:"version"`
	CreatedAt  string  `json:"createdAt"`
	UpdatedAt  string  `json:"updatedAt"`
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
	Blocked            bool     `json:"blocked"` // a predecessor isn't Done, even one the user can't see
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
	Role      Role   `json:"role"`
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
	var m Milestone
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
// Everyone else sees the whole project. Viewers see every milestone, the
// project name, and only the tasks assigned to them or that contain a
// subtask they own. Of milestone files they see those on milestones holding
// such a task. Archived projects are left out unless withArchived.
func (s *Store) Workspace(ctx context.Context, userID string, withArchived bool) (*Workspace, error) {
	ws := &Workspace{}
	err := s.db.Read(ctx, func(tx db.Tx) error {
		roles := map[string]Role{}
		var err error
		ws.Memberships, err = list(ctx, tx, func(r scanner) (m Membership, err error) { return m, r.Scan(&m.ProjectID, &m.Role) }, `SELECT p.id, pm.role FROM projects p`+memberOf("p.id", withArchived)+` ORDER BY pm.created_at, p.id`, userID)
		if err != nil {
			return err
		}
		for _, m := range ws.Memberships {
			roles[m.ProjectID] = m.Role
		}
		isViewer := func(projectID string) bool { return !can(roles[projectID], PermTasks) }

		projects, err := list(ctx, tx, scanProject, `SELECT `+projectCols+` FROM projects p`+memberOf("p.id", withArchived)+` ORDER BY pm.created_at, p.id`, userID)
		if err != nil {
			return err
		}
		if ws.Workspaces, err = workspacesOf(ctx, tx, userID); err != nil {
			return err
		}
		ws.Projects = make([]any, 0, len(projects))
		for _, p := range projects {
			p.as(roles[p.ID])
			if isViewer(p.ID) {
				ws.Projects = append(ws.Projects, viewerProject{ID: p.ID, WorkspaceID: p.WorkspaceID, Name: p.Name, Role: p.Role, Permissions: p.Permissions, ArchivedAt: p.ArchivedAt})
			} else {
				ws.Projects = append(ws.Projects, p)
			}
		}

		// Viewer visibility inputs.
		direct, err := list(ctx, tx, scanString, `SELECT task_id FROM task_assignments WHERE user_id = ?`, userID)
		if err != nil {
			return err
		}
		owned, err := list(ctx, tx, scanString, `SELECT DISTINCT task_id FROM subtasks WHERE owner_assignee_id = ?`, userID)
		if err != nil {
			return err
		}
		directSet, ownedSet := set(direct), set(owned)

		allTasks, err := list(ctx, tx, scanTask, `SELECT `+taskCols+` FROM tasks t`+memberOf("t.project_id", withArchived)+` ORDER BY t.created_at, t.id`, userID)
		if err != nil {
			return err
		}
		tasks, status := map[string]*Task{}, map[string]string{}
		visibleMilestones := map[string]bool{}
		ws.Tasks = []*Task{}
		for _, t := range allTasks {
			status[t.ID] = t.Status
			if isViewer(t.ProjectID) && !directSet[t.ID] && !ownedSet[t.ID] {
				continue
			}
			if isViewer(t.ProjectID) && directSet[t.ID] {
				t.AssigneeUserIDs = []string{userID} // viewers never see who else is assigned
			}
			tasks[t.ID] = t
			visibleMilestones[t.MilestoneID] = true
			ws.Tasks = append(ws.Tasks, t)
		}

		assignments, err := list(ctx, tx, scanPair, `SELECT a.task_id, a.user_id FROM task_assignments a`+memberOf("a.project_id", withArchived)+` AND pm.role IN (`+rolesWith(PermTasks)+`) ORDER BY a.created_at, a.user_id`, userID)
		if err != nil {
			return err
		}
		pending, err := list(ctx, tx, scanPair, `SELECT a.task_id, a.email FROM pending_task_assignments a`+memberOf("a.project_id", withArchived)+` AND pm.role IN (`+rolesWith(PermTasks)+`) ORDER BY a.created_at, a.email`, userID)
		if err != nil {
			return err
		}
		for _, p := range pending {
			p[1] = pendingAssigneeID(p[1])
			assignments = append(assignments, p)
		}
		for _, a := range assignments {
			if t := tasks[a[0]]; t != nil {
				t.AssigneeUserIDs = append(t.AssigneeUserIDs, a[1])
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
			// Viewers only see edges to tasks they can also see.
			if !isViewer(t.ProjectID) || tasks[d[1]] != nil {
				t.PredecessorTaskIDs = append(t.PredecessorTaskIDs, d[1])
			}
		}

		milestones, err := list(ctx, tx, scanMilestone, `SELECT `+milestoneCols+` FROM milestones m`+memberOf("m.project_id", withArchived)+` ORDER BY m.due, m.id`, userID)
		if err != nil {
			return err
		}
		ws.Milestones = milestones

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
			if isViewer(st.ProjectID) && !directSet[st.TaskID] && or(st.OwnerAssigneeID, "") != userID {
				continue
			}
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
			if (f.ParentType == "task" && tasks[f.ParentID] != nil) || (f.ParentType == "milestone" && (!isViewer(f.ProjectID) || visibleMilestones[f.ParentID])) {
				ws.Files = append(ws.Files, f)
			}
		}
		return nil
	})
	return ws, err
}
