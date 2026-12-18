// Package store owns the domain rules and all SQL. HTTP handlers stay thin:
// decode → store call → encode. Every mutation runs in one write transaction,
// so permission checks and writes see the same data.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"fieldline/internal/db"
)

type Store struct {
	db       *db.DB
	filesDir string
	origin   string // used to build invitation links
	onNotice func(Notice)
}

func New(d *db.DB, filesDir, origin string) *Store {
	return &Store{db: d, filesDir: filesDir, origin: origin}
}

// Ping checks that the database answers a query.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(new(int))
}

// Error carries the HTTP status the API should answer with.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, msg string) error { return &Error{Status: status, Msg: msg} }

func invalid(format string, args ...any) error { return fail(400, fmt.Sprintf(format, args...)) }

type Role string

const (
	Owner      Role = "owner"
	Manager    Role = "manager"
	MemberRole Role = "member" // store.Member is the platform role
)

// Grant is a project role and, for a member, their two switches.
type Grant struct {
	Role    Role `json:"role"`
	SeesAll bool `json:"seesAll"` // reads the whole project, not only their part
	Plans   bool `json:"plans"`   // plans their part, not only updates it
}

// check validates the role against allowed and clears the switches of
// anyone who isn't a member.
func (g *Grant) check(allowed ...Role) error {
	if err := oneOf("Role", string(g.Role), anyStrings(allowed)...); err != nil {
		return err
	}
	if g.Role != MemberRole {
		g.SeesAll, g.Plans = false, false
	}
	return nil
}

// String names the grant for audit entries and messages.
func (g Grant) String() string {
	if g.Role != MemberRole {
		return string(g.Role)
	}
	yes := map[bool]string{true: "yes", false: "no"}
	return fmt.Sprintf("member (sees all: %s, plans: %s)", yes[g.SeesAll], yes[g.Plans])
}

// effective reports the switches as they act: owners and managers see and
// plan everything.
func (g Grant) effective() Grant {
	if g.Role != MemberRole {
		g.SeesAll, g.Plans = true, true
	}
	return g
}

// Perm is something a project grant allows.
type Perm string

const (
	PermSeeAll     Perm = "seeAll"     // read every task and subtask, with their notes and files
	PermPlan       Perm = "plan"       // plan their own part: add tasks and subtasks to it, edit its tasks
	PermTasks      Perm = "tasks"      // create, edit and assign every task, subtask and milestone's people
	PermDelete     Perm = "delete"     // delete anyone's notes and files, and tasks and subtasks
	PermMilestones Perm = "milestones" // create, edit, assign and delete milestones
	PermProject    Perm = "project"    // edit project details
	PermMembers    Perm = "members"    // invite members; add, change and remove members
	PermOwners     Perm = "owners"     // invite and change managers; name themselves lead
	PermArchive    Perm = "archive"    // archive and unarchive the project
	PermCoOwners   Perm = "coOwners"   // make and remove co-owners; name someone else lead
)

// rolePerms, switchPerms and primaryPerms are the only place that says what
// each project grant may do. A member's switches add switchPerms; the
// primary owner (the workspace owner) adds primaryPerms.
var (
	rolePerms = map[Role][]Perm{
		Owner:      {PermSeeAll, PermPlan, PermTasks, PermDelete, PermMilestones, PermProject, PermMembers, PermOwners, PermArchive},
		Manager:    {PermSeeAll, PermPlan, PermTasks, PermDelete, PermMilestones, PermProject, PermMembers},
		MemberRole: {},
	}
	switchPerms  = map[string]Perm{"sees_all": PermSeeAll, "plans": PermPlan}
	primaryPerms = []Perm{PermCoOwners}
)

// access is what a user holds in a project.
type access struct {
	Grant
	primary  bool // the project's primary owner
	archived bool // the project is archived, so read-only
}

func (a access) perms() []Perm {
	perms := slices.Clone(rolePerms[a.Role])
	if a.Role == MemberRole && a.SeesAll {
		perms = append(perms, switchPerms["sees_all"])
	}
	if a.Role == MemberRole && a.Plans {
		perms = append(perms, switchPerms["plans"])
	}
	if a.primary {
		perms = append(perms, primaryPerms...)
	}
	return perms
}

func (a access) can(perm Perm) bool { return slices.Contains(a.perms(), perm) }

// Levels of access to one task or subtask, which the UI shows.
const (
	LevelEdit   = "edit"   // change anything the grant allows
	LevelUpdate = "update" // change the status; add notes and files
	LevelRead   = "read"
)

// level is what a lets the user do to a task or subtask; theirs says
// whether it is in their part (mineTask, mineSubtask), direct whether it is
// theirs at full strength: a task that is direct, or a subtask in their part.
// A task held only through a subtask they own is theirs to update, never to
// plan. Reads and writes both go through it.
func (a access) level(theirs, direct bool) string {
	switch {
	case a.archived:
		return LevelRead
	case a.can(PermTasks):
		return LevelEdit
	case !theirs:
		return LevelRead
	case direct && a.can(PermPlan):
		return LevelEdit
	}
	return LevelUpdate
}

// holds is the SQL condition that the membership row pm grants perm, from
// rolePerms and switchPerms. PermCoOwners isn't expressible; nothing needs it.
func holds(pm string, perm Perm) string {
	var conds []string
	for _, role := range []Role{Owner, Manager, MemberRole} {
		if slices.Contains(rolePerms[role], perm) {
			conds = append(conds, pm+".role = '"+string(role)+"'")
		}
	}
	for column, p := range switchPerms {
		if p == perm {
			conds = append(conds, "("+pm+".role = 'member' AND "+pm+"."+column+")")
		}
	}
	if len(conds) == 0 {
		return "FALSE"
	}
	slices.Sort(conds)
	return "(" + strings.Join(conds, " OR ") + ")"
}

// --- their part ---------------------------------------------------------------
//
// A member's part is the one definition below, used by every read and write
// check, in the app and in Telegram. user is a SQL expression for the user's
// id, e.g. "pm.user_id" or "me.id" from meFrom.

// meFrom binds the user id once as me.id. Add it to a FROM list.
const meFrom = `(SELECT CAST(? AS TEXT) AS id) me`

// direct: task t is assigned to user, or sits under a milestone assigned to them.
func direct(t, user string) string {
	return `(EXISTS (SELECT 1 FROM task_assignments da WHERE da.task_id = ` + t + `.id AND da.user_id = ` + user + `)
		OR EXISTS (SELECT 1 FROM milestone_assignments dm WHERE dm.milestone_id = ` + t + `.milestone_id AND dm.user_id = ` + user + `))`
}

// mineTask: task t is in user's part. It is direct, or holds a subtask they
// own; then they see and update it, but only a direct task is theirs to plan.
func mineTask(t, user string) string {
	return `(` + direct(t, user) + ` OR EXISTS (SELECT 1 FROM subtasks ds WHERE ds.task_id = ` + t + `.id AND ds.owner_assignee_id = ` + user + `))`
}

// mineSubtask: subtask s is in user's part. They own it, or its task is
// direct. Owning one subtask doesn't open its siblings.
func mineSubtask(s, user string) string {
	return `(` + s + `.owner_assignee_id = ` + user + ` OR EXISTS (SELECT 1 FROM tasks dt WHERE dt.id = ` + s + `.task_id AND ` + direct("dt", user) + `))`
}

// mineMilestone: milestone m is assigned to user, or holds a task in their
// part. A planning member adds tasks only there.
func mineMilestone(m, user string) string {
	return `(EXISTS (SELECT 1 FROM milestone_assignments mm WHERE mm.milestone_id = ` + m + `.id AND mm.user_id = ` + user + `)
		OR EXISTS (SELECT 1 FROM tasks mt WHERE mt.milestone_id = ` + m + `.id AND ` + mineTask("mt", user) + `))`
}

// inPart reports whether the task, subtask or milestone id is in userID's part.
func inPart(ctx context.Context, q querier, userID, kind, id string) (bool, error) {
	cond := map[string]string{"task": mineTask("x", "me.id"), "subtask": mineSubtask("x", "me.id"), "milestone": mineMilestone("x", "me.id")}[kind]
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+parents[kind].table+` x, `+meFrom+` WHERE x.id = ? AND `+cond+`)`, userID, id).Scan(&ok)
	return ok, err
}

// isDirect reports whether task id is directly userID's (direct).
func isDirect(ctx context.Context, q querier, userID, id string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks x, `+meFrom+` WHERE x.id = ? AND `+direct("x", "me.id")+`)`, userID, id).Scan(&ok)
	return ok, err
}

func anyStrings[T ~string](list []T) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = string(s)
	}
	return out
}

// querier is satisfied by *db.DB and db.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// accessCols reads an access from project_memberships pm joined to projects p.
const accessCols = `pm.role, pm.sees_all, pm.plans, coalesce(p.primary_owner_id = pm.user_id, false), p.archived_at IS NOT NULL`

func scanAccess(r scanner, extra ...any) (a access, err error) {
	err = r.Scan(append(extra, &a.Role, &a.SeesAll, &a.Plans, &a.primary, &a.archived)...)
	return a, err
}

// projectAccess returns what the caller holds in the project. Non-members
// get 404, not 403, so project ids can't be probed.
func projectAccess(ctx context.Context, q querier, projectID, userID string) (access, error) {
	a, err := scanAccess(q.QueryRowContext(ctx, `SELECT `+accessCols+` FROM project_memberships pm JOIN projects p ON p.id = pm.project_id
		WHERE pm.project_id = ? AND pm.user_id = ?`, projectID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return a, fail(404, "Project not found")
	}
	return a, err
}

// requireRole checks that the user holds one of perms, for reads.
func requireRole(ctx context.Context, q querier, projectID, userID string, perms ...Perm) (access, error) {
	a, err := projectAccess(ctx, q, projectID, userID)
	if err != nil {
		return a, err
	}
	if !slices.ContainsFunc(perms, a.can) {
		return a, errForbidden
	}
	return a, nil
}

// requirePerm is requireRole for changes, which an archived project refuses.
func requirePerm(ctx context.Context, q querier, projectID, userID string, perms ...Perm) (access, error) {
	a, err := requireRole(ctx, q, projectID, userID, perms...)
	if err != nil {
		return a, err
	}
	return a, requireActive(ctx, q, projectID)
}

// requireActive refuses changes to an archived project. Every write that
// doesn't go through requirePerm calls it itself.
func requireActive(ctx context.Context, q querier, projectID string) error {
	var archived bool
	err := q.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM projects WHERE id = ?`, projectID).Scan(&archived)
	if err == nil && archived {
		return fail(409, "Project is archived")
	}
	return notFoundIf(err, "Project not found")
}

var errForbidden = fail(403, "You do not have permission for this action")

// pendingIDJoin gives a pending assignment row a (with project_id and email)
// its pending assignee id, pi.assignee_id: the id of the email's open
// invitation, of which there is one at most.
const pendingIDJoin = ` JOIN invitations pi ON pi.project_id = a.project_id AND pi.email = a.email AND pi.accepted_at IS NULL AND pi.revoked_at IS NULL`

func isNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == 404
}

func notFoundIf(err error, msg string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fail(404, msg)
	}
	return err
}

type scanner interface{ Scan(...any) error }

// list runs query and scans every row with scan.
func list[T any](ctx context.Context, q querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanString(r scanner) (s string, err error) { return s, r.Scan(&s) }

func scanPair(r scanner) (p [2]string, err error) { return p, r.Scan(&p[0], &p[1]) }

// memberOf restricts a query to projects the user belongs to, by the
// project id column, leaving out archived projects unless withArchived.
// Bind the user id.
func memberOf(projectID string, withArchived bool) string {
	join := " JOIN project_memberships pm ON pm.project_id = " + projectID + " AND pm.user_id = ?"
	if !withArchived {
		join += " JOIN projects ap ON ap.id = pm.project_id AND ap.archived_at IS NULL"
	}
	return join
}

// changed reports whether an UPDATE/DELETE touched a row.
func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// --- input validation -------------------------------------------------------

// text trims s and checks its length in characters.
func text(field, s string, min, max int) (string, error) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if n < min {
		if min == 1 {
			return "", invalid("%s is required", field)
		}
		return "", invalid("%s must be at least %d characters", field, min)
	}
	if n > max {
		return "", invalid("%s must be at most %d characters", field, max)
	}
	return s, nil
}

func optText(field string, s *string, min, max int) (*string, error) {
	if s == nil {
		return nil, nil
	}
	v, err := text(field, *s, min, max)
	return &v, err
}

func date(field, s string) error {
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return invalid("%s must be a date (YYYY-MM-DD)", field)
	}
	return nil
}

func optDate(field string, s *string) error {
	if s == nil {
		return nil
	}
	return date(field, *s)
}

func oneOf(field, value string, allowed ...string) error {
	if !slices.Contains(allowed, value) {
		return invalid("%s must be one of: %s", field, strings.Join(allowed, ", "))
	}
	return nil
}

func optOneOf(field string, value *string, allowed ...string) error {
	if value == nil {
		return nil
	}
	return oneOf(field, *value, allowed...)
}

func ids(field string, list []string) error {
	if len(list) > 100 {
		return invalid("%s may list at most 100 items", field)
	}
	for _, id := range list {
		if id == "" || len(id) > 100 {
			return invalid("%s contains an invalid id", field)
		}
	}
	return nil
}

func version(v int) error {
	if v < 1 {
		return invalid("version is required")
	}
	return nil
}

func or[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}

var (
	projectStages     = []string{"Planning", "In progress", "On hold", "Completed"}
	milestoneStatuses = []string{"Upcoming", "At risk", "Complete"}
	taskStatuses      = []string{"Not started", "In progress", "Blocked", "Done"}
	priorities        = []string{"Normal", "High", "Critical"}
)

// --- files on disk ------------------------------------------------------------

// FilePath is where an attachment's bytes live. ids are UUIDs we generated,
// so they are always a single safe path element.
func (s *Store) FilePath(id string) string { return filepath.Join(s.filesDir, id) }

// removeFiles deletes attachment files after their rows are gone.
// A missing file is fine; anything else is logged by the caller's error path.
func (s *Store) removeFiles(ids []string) {
	for _, id := range ids {
		os.Remove(s.FilePath(id))
	}
}
