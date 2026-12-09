// Package store owns the domain rules and all SQL. HTTP handlers stay thin:
// decode → store call → encode. Every mutation runs in one write transaction,
// so permission checks and writes see the same data.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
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
	return s.db.R.QueryRowContext(ctx, `SELECT 1`).Scan(new(int))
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
	Owner   Role = "owner"
	Manager Role = "manager"
	Editor  Role = "editor"
	Viewer  Role = "viewer"
)

// Perm is something a project role allows.
type Perm string

const (
	PermTasks      Perm = "tasks"      // see and edit every task and subtask, with their notes and files
	PermDelete     Perm = "delete"     // delete anyone's notes and files, and tasks and subtasks
	PermMilestones Perm = "milestones" // create, edit and delete milestones
	PermProject    Perm = "project"    // edit project details
	PermMembers    Perm = "members"    // invite; change and remove editors and viewers
	PermOwners     Perm = "owners"     // make managers and owners; change managers; delete the project
	PermArchive    Perm = "archive"    // archive and unarchive the project
)

// rolePerms is the only place that says what each project role may do.
// Changing a co-owner or the primary owner isn't a role permission; see
// memberChange.
var rolePerms = map[Role][]Perm{
	Owner:   {PermTasks, PermDelete, PermMilestones, PermProject, PermMembers, PermOwners, PermArchive},
	Manager: {PermTasks, PermDelete, PermMilestones, PermProject, PermMembers},
	Editor:  {PermTasks},
	Viewer:  {},
}

func can(role Role, perm Perm) bool { return slices.Contains(rolePerms[role], perm) }

// rolesWith lists the roles that have perm as SQL literals, for role IN (…).
func rolesWith(perm Perm) string {
	var out []string
	for _, role := range []Role{Owner, Manager, Editor, Viewer} {
		if can(role, perm) {
			out = append(out, "'"+string(role)+"'")
		}
	}
	return strings.Join(out, ", ")
}

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// projectRole returns the caller's role. Non-members get 404, not 403, so
// project ids can't be probed.
func projectRole(ctx context.Context, q querier, projectID, userID string) (Role, error) {
	var role Role
	err := q.QueryRowContext(ctx, `SELECT role FROM project_memberships WHERE project_id = ? AND user_id = ?`, projectID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fail(404, "Project not found")
	}
	return role, err
}

// requireRole checks that the user's role has perm, for reads.
func requireRole(ctx context.Context, q querier, projectID, userID string, perm Perm) (Role, error) {
	role, err := projectRole(ctx, q, projectID, userID)
	if err != nil {
		return "", err
	}
	if !can(role, perm) {
		return "", errForbidden
	}
	return role, nil
}

// requirePerm is requireRole for changes, which an archived project refuses.
func requirePerm(ctx context.Context, q querier, projectID, userID string, perm Perm) (Role, error) {
	role, err := requireRole(ctx, q, projectID, userID, perm)
	if err != nil {
		return "", err
	}
	return role, requireActive(ctx, q, projectID)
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

// pendingAssigneeID is the stable id the browser uses for an invited email
// before the account exists. It never reveals the email.
func pendingAssigneeID(email string) string {
	sum := sha256.Sum256([]byte(email))
	return "pending:" + base64.RawURLEncoding.EncodeToString(sum[:])
}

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
