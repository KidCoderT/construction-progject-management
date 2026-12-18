package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	"fieldline/internal/db"
)

type TaskInput struct {
	ProjectID          string   `json:"projectId"`
	MilestoneID        string   `json:"milestoneId"`
	Name               string   `json:"name"`
	Owner              string   `json:"owner"`
	Due                string   `json:"due"`
	Status             string   `json:"status"`
	Priority           string   `json:"priority"`
	AssigneeUserIDs    []string `json:"assigneeUserIds"`
	PredecessorTaskIDs []string `json:"predecessorTaskIds"`
}

type TaskPatch struct {
	ProjectID          *string   `json:"projectId"`
	MilestoneID        *string   `json:"milestoneId"`
	Name               *string   `json:"name"`
	Owner              *string   `json:"owner"`
	Due                *string   `json:"due"`
	Status             *string   `json:"status"`
	Priority           *string   `json:"priority"`
	AssigneeUserIDs    *[]string `json:"assigneeUserIds"`
	PredecessorTaskIDs *[]string `json:"predecessorTaskIds"`
	Version            int       `json:"version"`
	Via                string    `json:"-"` // where the change comes from, for task_events: "" (the app) or "telegram"
}

// change says who changed a task and through what, for task_events.
type change struct{ userID, via string }

// taskEvent records a change of a task's status or due date. Call it in
// the transaction that makes the change, only when the value changed.
func taskEvent(ctx context.Context, tx db.Tx, by change, projectID, taskID, kind, old, new string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO task_events (project_id, task_id, user_id, kind, old, new, at, via) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		projectID, taskID, by.userID, kind, old, new, db.Now(), cmp.Or(by.via, "app"))
	return err
}

func getTask(ctx context.Context, q querier, id string) (*Task, error) {
	t, err := scanTask(q.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks t WHERE t.id = ?`, id))
	return t, notFoundIf(err, "Task not found")
}

// fullTask loads a task with its assignees (pending ones as pending ids),
// predecessors and blocked flag, for userID holding a. Like /workspace, it
// lists only predecessors the user can see.
func fullTask(ctx context.Context, q querier, id, userID string, a access) (*Task, error) {
	t, err := getTask(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if t.AssigneeUserIDs, err = assigneesOf(ctx, q, "task", id); err != nil {
		return nil, err
	}
	seen := "TRUE"
	if !a.can(PermSeeAll) {
		seen = mineTask("x", "me.id")
	}
	if t.PredecessorTaskIDs, err = list(ctx, q, scanString, `SELECT d.predecessor_task_id FROM task_dependencies d JOIN tasks x ON x.id = d.predecessor_task_id, `+meFrom+`
		WHERE d.task_id = ? AND `+seen+` ORDER BY d.created_at, d.predecessor_task_id`, userID, id); err != nil {
		return nil, err
	}
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_dependencies d JOIN tasks p ON p.id = d.predecessor_task_id
		WHERE d.task_id = ? AND p.status <> 'Done')`, id).Scan(&t.Blocked)
	return t, err
}

func requireMilestone(ctx context.Context, q querier, projectID, milestoneID string) error {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM milestones WHERE project_id = ? AND id = ?`, projectID, milestoneID).Scan(&n)
	if err == nil && n == 0 {
		return invalid("Select a milestone from this project")
	}
	return err
}

// assigneesOf lists a task's or milestone's assignees (kind "task" or
// "milestone"), pending ones by their pending id.
func assigneesOf(ctx context.Context, q querier, kind, id string) ([]string, error) {
	users, err := list(ctx, q, scanString, `SELECT user_id FROM `+kind+`_assignments WHERE `+kind+`_id = ? ORDER BY created_at, user_id`, id)
	if err != nil {
		return nil, err
	}
	pending, err := list(ctx, q, scanString, `SELECT pi.assignee_id FROM pending_`+kind+`_assignments a`+pendingIDJoin+` WHERE a.`+kind+`_id = ? ORDER BY a.created_at, a.email`, id)
	return append(users, pending...), err
}

type assignees struct {
	userIDs       []string
	pendingEmails []string
}

// resolveAssignees accepts project members and open, unexpired invitations
// (by their pending id).
func resolveAssignees(ctx context.Context, q querier, projectID string, requested []string) (*assignees, error) {
	members, err := list(ctx, q, scanString, `SELECT user_id FROM project_memberships WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	invited, err := list(ctx, q, scanPair, `SELECT assignee_id, email FROM invitations
		WHERE project_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, projectID, db.Now())
	if err != nil {
		return nil, err
	}
	pendingByID := map[string]string{}
	for _, inv := range invited {
		pendingByID[inv[0]] = inv[1]
	}
	out := &assignees{userIDs: []string{}, pendingEmails: []string{}}
	seen := map[string]bool{}
	for _, id := range requested {
		if seen[id] {
			continue
		}
		seen[id] = true
		switch {
		case slices.Contains(members, id):
			out.userIDs = append(out.userIDs, id)
		case pendingByID[id] != "":
			out.pendingEmails = append(out.pendingEmails, pendingByID[id])
		default:
			return nil, invalid("Every assignee must be a project member or active invitee")
		}
	}
	return out, nil
}

// setAssignees replaces a task's or milestone's assignees (kind "task" or
// "milestone").
func setAssignees(ctx context.Context, tx db.Tx, kind, projectID, id string, a *assignees) error {
	now := db.Now()
	for _, table := range []string{kind + "_assignments", "pending_" + kind + "_assignments"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+kind+`_id = ?`, id); err != nil {
			return err
		}
	}
	for _, user := range a.userIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+kind+`_assignments (project_id, `+kind+`_id, user_id, created_at) VALUES (?, ?, ?, ?)`, projectID, id, user, now); err != nil {
			return err
		}
	}
	for _, email := range a.pendingEmails {
		if _, err := tx.ExecContext(ctx, `INSERT INTO pending_`+kind+`_assignments (project_id, `+kind+`_id, email, created_at) VALUES (?, ?, ?, ?)`, projectID, id, email, now); err != nil {
			return err
		}
	}
	return nil
}

// resolvePredecessors rejects self-edges, other projects' tasks and cycles.
func resolvePredecessors(ctx context.Context, q querier, projectID, taskID string, requested []string) ([]string, error) {
	var preds []string
	for _, id := range requested {
		if !slices.Contains(preds, id) {
			preds = append(preds, id)
		}
	}
	if slices.Contains(preds, taskID) {
		return nil, invalid("A task cannot be its own predecessor")
	}
	inProject, err := list(ctx, q, scanString, `SELECT id FROM tasks WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	for _, id := range preds {
		if !slices.Contains(inProject, id) {
			return nil, invalid("Every predecessor must be a task in this project")
		}
	}
	edges, err := list(ctx, q, scanPair, `SELECT task_id, predecessor_task_id FROM task_dependencies WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	predsOf := map[string][]string{}
	for _, e := range edges {
		predsOf[e[0]] = append(predsOf[e[0]], e[1])
	}
	// Walking back from the new predecessors must never reach this task.
	stack, seen := slices.Clone(preds), map[string]bool{}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if current == taskID {
			return nil, invalid("These predecessors would create a dependency loop")
		}
		if !seen[current] {
			seen[current] = true
			stack = append(stack, predsOf[current]...)
		}
	}
	return preds, nil
}

// requireSeen refuses predecessors a member who sees only their part can't
// see. To them those tasks don't exist, so the answer is the one for an
// unknown id.
func requireSeen(ctx context.Context, q querier, userID string, requested []string) error {
	for _, id := range requested {
		ok, err := inPart(ctx, q, userID, "task", id)
		if err != nil {
			return err
		}
		if !ok {
			return invalid("Every predecessor must be a task in this project")
		}
	}
	return nil
}

func setPredecessors(ctx context.Context, tx db.Tx, projectID, taskID string, preds []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_dependencies WHERE task_id = ?`, taskID); err != nil {
		return err
	}
	now := db.Now()
	for _, id := range preds {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_dependencies (project_id, task_id, predecessor_task_id, created_at) VALUES (?, ?, ?, ?)`, projectID, taskID, id, now); err != nil {
			return err
		}
	}
	return nil
}

func (in *TaskInput) normalize() (err error) {
	if in.Name, err = text("Task name", in.Name, 1, 200); err != nil {
		return err
	}
	if in.Owner, err = text("Crew or trade", in.Owner, 0, 160); err != nil {
		return err
	}
	in.Status, in.Priority = cmp.Or(in.Status, "Not started"), cmp.Or(in.Priority, "Normal")
	return errors.Join(date("Due date", in.Due), oneOf("Status", in.Status, taskStatuses...), oneOf("Priority", in.Priority, priorities...),
		ids("Assignees", in.AssigneeUserIDs), ids("Predecessors", in.PredecessorTaskIDs))
}

func (s *Store) CreateTask(ctx context.Context, userID string, in TaskInput) (*Task, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	var t *Task
	var notices []Notice
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		grant, err := requirePerm(ctx, tx, in.ProjectID, userID, PermTasks, PermPlan)
		if err != nil {
			return err
		}
		if err := requireMilestone(ctx, tx, in.ProjectID, in.MilestoneID); err != nil {
			return err
		}
		// A planning member adds tasks only under a milestone of theirs, for themselves.
		if !grant.can(PermTasks) {
			if err := requirePlannable(ctx, tx, userID, in.MilestoneID); err != nil {
				return err
			}
			if slices.ContainsFunc(in.AssigneeUserIDs, func(id string) bool { return id != userID }) {
				return errAssignees
			}
			in.AssigneeUserIDs = []string{userID}
		}
		if !grant.can(PermSeeAll) {
			if err := requireSeen(ctx, tx, userID, in.PredecessorTaskIDs); err != nil {
				return err
			}
		}
		a, err := resolveAssignees(ctx, tx, in.ProjectID, in.AssigneeUserIDs)
		if err != nil {
			return err
		}
		id := db.NewID()
		preds, err := resolvePredecessors(ctx, tx, in.ProjectID, id, in.PredecessorTaskIDs)
		if err != nil {
			return err
		}
		now := db.Now()
		var completedAt *string
		if in.Status == "Done" {
			completedAt = &now
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, milestone_id, name, owner_label, due, planned_due, status, completed_at, priority, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, in.ProjectID, in.MilestoneID, in.Name, in.Owner, in.Due, in.Due, in.Status, completedAt, in.Priority, now, now)
		if err != nil {
			return err
		}
		if err := errors.Join(setAssignees(ctx, tx, "task", in.ProjectID, id, a), setPredecessors(ctx, tx, in.ProjectID, id, preds),
			syncMilestoneDeadline(ctx, tx, in.MilestoneID)); err != nil {
			return err
		}
		n, err := s.assignedNotice(ctx, tx, userID, "task", id, nil, a.userIDs)
		if err != nil {
			return err
		}
		notices = append(notices, n)
		t, err = fullTask(ctx, tx, id, userID, grant)
		return err
	})
	if err == nil {
		s.emit(notices)
	}
	return t, err
}

var (
	// errStatusOnly answers a member without the plans switch who changes
	// more than the status of their own work.
	errStatusOnly = fail(403, "You can only change the status of your own tasks")
	errAssignees  = fail(403, "Only owners and managers choose who does the work")
)

// requirePlannable checks that a planning member may add a task to the
// milestone: it is theirs (mineMilestone).
func requirePlannable(ctx context.Context, q querier, userID, milestoneID string) error {
	ok, err := inPart(ctx, q, userID, "milestone", milestoneID)
	if err == nil && !ok {
		err = fail(403, "You can only plan under a milestone of yours")
	}
	return err
}

func (s *Store) UpdateTask(ctx context.Context, userID, id string, in TaskPatch) (*Task, error) {
	name, err := optText("Task name", in.Name, 1, 200)
	if err != nil {
		return nil, err
	}
	owner, err := optText("Crew or trade", in.Owner, 0, 160)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(version(in.Version), optDate("Due date", in.Due), optOneOf("Status", in.Status, taskStatuses...),
		optOneOf("Priority", in.Priority, priorities...), ids("Assignees", or(in.AssigneeUserIDs, nil)),
		ids("Predecessors", or(in.PredecessorTaskIDs, nil))); err != nil {
		return nil, err
	}
	var t *Task
	var notices []Notice
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		cur, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		// A member works only on their part; with plans on they edit a task
		// that is directly theirs, except who is assigned and its milestone.
		_, grant, err := requireWork(ctx, tx, userID, "task", id)
		if err != nil {
			return err
		}
		member := !grant.can(PermTasks)
		if member {
			direct, err := isDirect(ctx, tx, userID, id)
			if err != nil {
				return err
			}
			if grant.level(true, direct) != LevelEdit && (in.ProjectID != nil || in.MilestoneID != nil || in.Name != nil || in.Owner != nil || in.Due != nil ||
				in.Priority != nil || in.AssigneeUserIDs != nil || in.PredecessorTaskIDs != nil) {
				return errStatusOnly
			}
		}
		if member && in.AssigneeUserIDs != nil {
			return errAssignees
		}
		if in.ProjectID != nil && *in.ProjectID != cur.ProjectID {
			return invalid("A task cannot move projects")
		}
		milestoneID := or(in.MilestoneID, cur.MilestoneID)
		if member && milestoneID != cur.MilestoneID {
			return fail(403, "Only owners and managers move a task to another milestone")
		}
		if in.MilestoneID != nil {
			if err := requireMilestone(ctx, tx, cur.ProjectID, milestoneID); err != nil {
				return err
			}
		}
		var a *assignees
		if in.AssigneeUserIDs != nil {
			if a, err = resolveAssignees(ctx, tx, cur.ProjectID, *in.AssigneeUserIDs); err != nil {
				return err
			}
		}
		var preds []string
		if in.PredecessorTaskIDs != nil {
			requested := *in.PredecessorTaskIDs
			// A member who sees only their part links only to tasks they
			// see, and never sees links outside it, so their edit keeps those.
			if !grant.can(PermSeeAll) {
				if err := requireSeen(ctx, tx, userID, requested); err != nil {
					return err
				}
				hidden, err := list(ctx, tx, scanString, `SELECT d.predecessor_task_id FROM task_dependencies d JOIN tasks x ON x.id = d.predecessor_task_id, `+meFrom+`
					WHERE d.task_id = ? AND NOT `+mineTask("x", "me.id"), userID, id)
				if err != nil {
					return err
				}
				requested = append(slices.Clone(requested), hidden...)
			}
			if preds, err = resolvePredecessors(ctx, tx, cur.ProjectID, id, requested); err != nil {
				return err
			}
		}
		planned := or(in.Due, or(cur.PlannedDue, cur.Due))
		due, err := latestDue(ctx, tx, `SELECT max(due) FROM subtasks WHERE task_id = ?`, id, planned)
		if err != nil {
			return err
		}
		// completed_at is stamped only on the transition into Done and
		// cleared on the way out; re-saving a Done task keeps the stamp.
		now := db.Now()
		status, completedAt := or(in.Status, cur.Status), cur.CompletedAt
		switch {
		case status == "Done" && cur.Status != "Done":
			completedAt = &now
		case status != "Done":
			completedAt = nil
		}
		ok, err := changed(tx.ExecContext(ctx, `UPDATE tasks SET milestone_id = ?, name = ?, owner_label = ?, due = ?, planned_due = ?, status = ?, completed_at = ?, priority = ?,
			version = version + 1, updated_at = ? WHERE id = ? AND version = ?`,
			milestoneID, or(name, cur.Name), or(owner, cur.Owner), due, planned, status, completedAt, or(in.Priority, cur.Priority), now, id, in.Version))
		if err == nil && !ok {
			return fail(409, "Task changed elsewhere. Refresh and try again")
		}
		if err != nil {
			return err
		}
		by := change{userID, in.Via}
		if status != cur.Status {
			if err := taskEvent(ctx, tx, by, cur.ProjectID, id, "status", cur.Status, status); err != nil {
				return err
			}
		}
		if due != cur.Due {
			if err := taskEvent(ctx, tx, by, cur.ProjectID, id, "due", cur.Due, due); err != nil {
				return err
			}
		}
		if a != nil {
			before, err := list(ctx, tx, scanString, `SELECT user_id FROM task_assignments WHERE task_id = ?`, id)
			if err != nil {
				return err
			}
			if err := setAssignees(ctx, tx, "task", cur.ProjectID, id, a); err != nil {
				return err
			}
			n, err := s.assignedNotice(ctx, tx, userID, "task", id, before, a.userIDs)
			if err != nil {
				return err
			}
			notices = append(notices, n)
		}
		if status == "Done" && cur.Status != "Done" {
			n, err := s.taskDoneNotice(ctx, tx, userID, cur.ProjectID, id)
			if err != nil {
				return err
			}
			unblocked, err := s.unblockedNotices(ctx, tx, userID, id)
			if err != nil {
				return err
			}
			notices = append(append(notices, n), unblocked...)
		}
		if in.PredecessorTaskIDs != nil {
			if err := setPredecessors(ctx, tx, cur.ProjectID, id, preds); err != nil {
				return err
			}
		}
		if err := syncMilestoneDeadline(ctx, tx, cur.MilestoneID); err != nil {
			return err
		}
		if milestoneID != cur.MilestoneID {
			if err := syncMilestoneDeadline(ctx, tx, milestoneID); err != nil {
				return err
			}
		}
		t, err = fullTask(ctx, tx, id, userID, grant)
		return err
	})
	if err == nil {
		s.emit(notices)
	}
	return t, err
}

func (s *Store) DeleteTask(ctx context.Context, userID, id string) error {
	var files []string
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		t, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, t.ProjectID, userID, PermDelete); err != nil {
			return err
		}
		if err := auditDelete(ctx, tx, userID, "task", id, t.ProjectID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notes WHERE (parent_type = 'task' AND parent_id = ?)
			OR (parent_type = 'subtask' AND parent_id IN (SELECT id FROM subtasks WHERE task_id = ?))`, id, id); err != nil {
			return err
		}
		if files, err = deleteAttachmentsOf(ctx, tx, "task", id); err != nil {
			return err
		}
		// Subtasks, assignments and dependency edges cascade.
		if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err != nil {
			return err
		}
		return syncMilestoneDeadline(ctx, tx, t.MilestoneID)
	})
	if err == nil {
		s.removeFiles(files)
	}
	return err
}

// --- subtasks -------------------------------------------------------------------

type SubtaskInput struct {
	TaskID          string `json:"taskId"`
	Name            string `json:"name"`
	Due             string `json:"due"`
	OwnerAssigneeID string `json:"ownerAssigneeId"`
	CrewLabel       string `json:"crewLabel"`
	Status          string `json:"status"`
}

type SubtaskPatch struct {
	Name            *string `json:"name"`
	Due             *string `json:"due"`
	OwnerAssigneeID *string `json:"ownerAssigneeId"` // "" clears the owner
	CrewLabel       *string `json:"crewLabel"`
	Status          *string `json:"status"`
	Version         int     `json:"version"`
}

func getSubtask(ctx context.Context, q querier, id string) (*Subtask, error) {
	st, err := scanSubtask(q.QueryRowContext(ctx, `SELECT `+subtaskCols+` FROM subtasks s WHERE s.id = ?`, id))
	return st, notFoundIf(err, "Subtask not found")
}

func (s *Store) CreateSubtask(ctx context.Context, userID string, in SubtaskInput) (*Subtask, error) {
	var err error
	if in.Name, err = text("Subtask name", in.Name, 1, 200); err != nil {
		return nil, err
	}
	if in.CrewLabel, err = text("Crew or trade", in.CrewLabel, 0, 160); err != nil {
		return nil, err
	}
	if in.OwnerAssigneeID, err = text("Owner", in.OwnerAssigneeID, 0, 100); err != nil {
		return nil, err
	}
	in.Status = cmp.Or(in.Status, "Not started")
	if err := errors.Join(date("Deadline", in.Due), oneOf("Status", in.Status, taskStatuses...)); err != nil {
		return nil, err
	}
	var st *Subtask
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		t, err := getTask(ctx, tx, in.TaskID)
		if err != nil {
			return err
		}
		grant, err := requirePerm(ctx, tx, t.ProjectID, userID, PermTasks, PermPlan)
		if err != nil {
			return err
		}
		// A planning member adds subtasks to tasks directly theirs, and owns them.
		if !grant.can(PermTasks) {
			if theirs, err := isDirect(ctx, tx, userID, t.ID); err != nil || !theirs {
				return cmp.Or(err, errForbidden)
			}
			if in.OwnerAssigneeID != "" && in.OwnerAssigneeID != userID {
				return errAssignees
			}
			in.OwnerAssigneeID = userID
		}
		if in.OwnerAssigneeID == "" {
			return invalid("Owner is required")
		}
		if _, err := resolveAssignees(ctx, tx, t.ProjectID, []string{in.OwnerAssigneeID}); err != nil {
			return err
		}
		id, now := db.NewID(), db.Now()
		_, err = tx.ExecContext(ctx, `INSERT INTO subtasks (id, project_id, task_id, name, due, owner_assignee_id, crew_label, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, t.ProjectID, t.ID, in.Name, in.Due, in.OwnerAssigneeID, in.CrewLabel, in.Status, now, now)
		if err != nil {
			return err
		}
		if err := syncTaskDeadline(ctx, tx, t.ID, &change{userID: userID}); err != nil {
			return err
		}
		st, err = getSubtask(ctx, tx, id)
		return err
	})
	return st, err
}

func (s *Store) UpdateSubtask(ctx context.Context, userID, id string, in SubtaskPatch) (*Subtask, error) {
	name, err := optText("Subtask name", in.Name, 1, 200)
	if err != nil {
		return nil, err
	}
	crew, err := optText("Crew or trade", in.CrewLabel, 0, 160)
	if err != nil {
		return nil, err
	}
	owner, err := optText("Owner", in.OwnerAssigneeID, 0, 100)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(version(in.Version), optDate("Deadline", in.Due), optOneOf("Status", in.Status, taskStatuses...)); err != nil {
		return nil, err
	}
	var st *Subtask
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		cur, err := getSubtask(ctx, tx, id)
		if err != nil {
			return err
		}
		_, grant, err := requireWork(ctx, tx, userID, "subtask", id)
		if err != nil {
			return err
		}
		member := !grant.can(PermTasks)
		if member && grant.level(true, true) != LevelEdit && (in.Name != nil || in.Due != nil || in.OwnerAssigneeID != nil || in.CrewLabel != nil) {
			return errStatusOnly
		}
		if member && owner != nil && *owner != or(cur.OwnerAssigneeID, "") {
			return errAssignees
		}
		ownerID := cur.OwnerAssigneeID
		if owner != nil {
			ownerID = nil
			if *owner != "" {
				if _, err := resolveAssignees(ctx, tx, cur.ProjectID, []string{*owner}); err != nil {
					return err
				}
				ownerID = owner
			}
		}
		due := cur.Due
		if in.Due != nil {
			due = in.Due
		}
		ok, err := changed(tx.ExecContext(ctx, `UPDATE subtasks SET name = ?, due = ?, owner_assignee_id = ?, crew_label = ?, status = ?, version = version + 1, updated_at = ?
			WHERE id = ? AND version = ?`, or(name, cur.Name), due, ownerID, or(crew, cur.CrewLabel), or(in.Status, cur.Status), db.Now(), id, in.Version))
		if err == nil && !ok {
			return fail(409, "Subtask changed elsewhere. Refresh and try again")
		}
		if err != nil {
			return err
		}
		if in.Due != nil {
			if err := syncTaskDeadline(ctx, tx, cur.TaskID, &change{userID: userID}); err != nil {
				return err
			}
		}
		st, err = getSubtask(ctx, tx, id)
		return err
	})
	return st, err
}

func (s *Store) DeleteSubtask(ctx context.Context, userID, id string) error {
	return s.db.Tx(ctx, func(tx db.Tx) error {
		st, err := getSubtask(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := requirePerm(ctx, tx, st.ProjectID, userID, PermDelete); err != nil {
			return err
		}
		if err := auditDelete(ctx, tx, userID, "subtask", id, st.ProjectID); err != nil {
			return err
		}
		for _, q := range []string{`DELETE FROM notes WHERE parent_type = 'subtask' AND parent_id = ?`, `DELETE FROM subtasks WHERE id = ?`} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		return syncTaskDeadline(ctx, tx, st.TaskID, &change{userID: userID})
	})
}

// --- deadline rollup ---------------------------------------------------------------
//
// subtask.due → task.due → milestone.due: each parent's due is its latest
// child's due. With no children left, planned_due (the manual date) returns.

// latestDue runs a max(due) query and falls back to planned when there are no children.
func latestDue(ctx context.Context, q querier, query, id, planned string) (string, error) {
	var latest sql.NullString
	if err := q.QueryRowContext(ctx, query, id).Scan(&latest); err != nil {
		return "", err
	}
	if latest.Valid {
		return latest.String, nil
	}
	return planned, nil
}

// syncTaskDeadline rolls a task's due date up from its subtasks. A change
// is recorded as by's, unless by is nil (the seed).
func syncTaskDeadline(ctx context.Context, tx db.Tx, taskID string, by *change) error {
	t, err := getTask(ctx, tx, taskID)
	if isNotFound(err) {
		return nil // deleted in this transaction
	}
	if err != nil {
		return err
	}
	due, err := latestDue(ctx, tx, `SELECT max(due) FROM subtasks WHERE task_id = ?`, taskID, or(t.PlannedDue, t.Due))
	if err != nil {
		return err
	}
	if due != t.Due {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET due = ?, version = version + 1, updated_at = ? WHERE id = ?`, due, db.Now(), taskID); err != nil {
			return err
		}
		if by != nil {
			if err := taskEvent(ctx, tx, *by, t.ProjectID, taskID, "due", t.Due, due); err != nil {
				return err
			}
		}
	}
	return syncMilestoneDeadline(ctx, tx, t.MilestoneID)
}

func syncMilestoneDeadline(ctx context.Context, tx db.Tx, milestoneID string) error {
	m, err := getMilestone(ctx, tx, milestoneID)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	due, err := latestDue(ctx, tx, `SELECT max(due) FROM tasks WHERE milestone_id = ?`, milestoneID, or(m.PlannedDue, m.Due))
	if err != nil || due == m.Due {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE milestones SET due = ?, version = version + 1, updated_at = ? WHERE id = ?`, due, db.Now(), milestoneID)
	return err
}
