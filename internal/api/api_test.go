package api_test

// Parity suite: ported from the Node server's integration test, which drove
// the real server over HTTP. It still does, against an in-process server and
// a throwaway database. Differences from the Node test follow the agreed
// sign-in design (docs/go-rewrite-plan.md §6): one sign-in endpoint, invites
// by email, the invitee picks a username, existing accounts accept in the app.

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fieldline/internal/api"
	"fieldline/internal/db"
	"fieldline/internal/mail"
	"fieldline/internal/store"
)

const password = "CorrectHorseBatteryStaple42!"

type J = map[string]any

type harness struct {
	t       *testing.T
	origin  string
	db      testDB
	store   *store.Store
	mail    chan mail.Message // emails the server sent
	notices chan store.Notice // notices the store emitted, as Telegram gets them
	domains chan string       // email domains the invite handler checked
}

// fakeMailer records messages instead of sending them.
type fakeMailer chan mail.Message

func (fakeMailer) Enabled() bool { return true }
func (f fakeMailer) Send(m mail.Message) error {
	select {
	case f <- m:
	default: // a test that doesn't read mail must not block the server
	}
	return nil
}

type resp struct {
	status int
	body   any
	cookie string
	header http.Header
}

// testDB lets tests query the database directly, with ? placeholders.
type testDB struct {
	*db.DB
	R, W testConn
}

type testConn struct{ *db.DB }

func (c testConn) Exec(query string, args ...any) (sql.Result, error) {
	return c.ExecContext(context.Background(), query, args...)
}

func (c testConn) Query(query string, args ...any) (*sql.Rows, error) {
	return c.QueryContext(context.Background(), query, args...)
}

func (c testConn) QueryRow(query string, args ...any) *sql.Row {
	return c.QueryRowContext(context.Background(), query, args...)
}

// testDatabase opens a fresh, migrated schema in TEST_DATABASE_URL and drops
// it when the test ends.
func testDatabase(t *testing.T) *db.DB {
	t.Helper()
	d := emptyDatabase(t)
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

// emptyDatabase is testDatabase without the migrations.
func emptyDatabase(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:5432/fieldline_test?sslmode=disable"
	}
	admin, err := db.Open(base)
	if err != nil {
		t.Fatalf("test database %s is unreachable (start PostgreSQL or set TEST_DATABASE_URL): %v", base, err)
	}
	b := make([]byte, 8)
	rand.Read(b)
	schema := "test_" + hex.EncodeToString(b)
	ctx := context.Background()
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	d, err := db.Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// newHarness starts a server on a fresh database. Options can change what
// api.New gets, e.g. to run without a mailer.
func newHarness(t *testing.T, options ...func(*api.Options)) *harness {
	t.Helper()
	dir := t.TempDir()
	d := testDatabase(t)
	files := filepath.Join(dir, "files")
	os.MkdirAll(files, 0o750)
	srv := httptest.NewUnstartedServer(nil)
	origin := "http://" + srv.Listener.Addr().String()
	st := store.New(d, files, origin)
	sent := make(chan mail.Message, 256)
	notices := make(chan store.Notice, 64)
	st.OnNotice(api.Notices(st, fakeMailer(sent), func(n store.Notice) {
		select {
		case notices <- n:
		default:
		}
	}))
	domains := make(chan string, 16)
	// gmail.con is the one domain that can't receive mail.
	checkDomain := func(_ context.Context, domain string) error {
		select {
		case domains <- domain:
		default:
		}
		if domain == "gmail.con" {
			return errors.New("no mail")
		}
		return nil
	}
	o := api.Options{Store: st, Origin: origin, FilesMaxBytes: 2048, Web: os.DirFS(dir), Mailer: fakeMailer(sent),
		TelegramBot: "fieldline_test_bot", CheckMailDomain: checkDomain}
	for _, option := range options {
		option(&o)
	}
	srv.Config.Handler = api.New(o)
	srv.Start()
	t.Cleanup(srv.Close)
	return &harness{t: t, origin: origin, db: testDB{d, testConn{d}, testConn{d}}, store: st, mail: sent, notices: notices, domains: domains}
}

func (h *harness) request(method, path string, body any, cookie string) resp {
	h.t.Helper()
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case *multipart.Writer:
		h.t.Fatal("use upload")
	default:
		data, _ := json.Marshal(b)
		reader, contentType = bytes.NewReader(data), "application/json"
	}
	req, _ := http.NewRequest(method, h.origin+"/projects/api"+path, reader)
	req.Header.Set("Origin", h.origin)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	return h.send(req)
}

func (h *harness) send(req *http.Request) resp {
	h.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	// A sign-up link goes only to the invited mailbox, never into a response.
	if bytes.Contains(raw, []byte("invite=")) {
		h.t.Errorf("%s %s: response carries an invitation link: %s", req.Method, req.URL.Path, raw)
	}
	var body any
	if json.Unmarshal(raw, &body) != nil {
		body = string(raw)
	}
	var cookies []string
	for _, c := range res.Cookies() {
		if c.MaxAge >= 0 {
			cookies = append(cookies, c.Name+"="+c.Value)
		}
	}
	return resp{status: res.StatusCode, body: body, cookie: strings.Join(cookies, "; "), header: res.Header}
}

func (h *harness) expect(status int, method, path string, body any, cookie string) resp {
	h.t.Helper()
	r := h.request(method, path, body, cookie)
	if r.status != status {
		h.t.Fatalf("%s %s: got %d, want %d: %v", method, path, r.status, status, r.body)
	}
	return r
}

func (h *harness) upload(path, name string, content []byte, cookie string) resp {
	h.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("file", name)
	part.Write(content)
	w.Close()
	req, _ := http.NewRequest("POST", h.origin+"/projects/api"+path, &buf)
	req.Header.Set("Origin", h.origin)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Cookie", cookie)
	return h.send(req)
}

func (h *harness) signIn(identifier string) string {
	h.t.Helper()
	r := h.expect(200, "POST", "/auth/sign-in", J{"identifier": identifier, "password": password}, "")
	if !strings.Contains(r.cookie, "fl_session=") {
		h.t.Fatalf("no session cookie: %v", r.header)
	}
	return r.cookie
}

// mailTo waits for the next email to `to` whose text contains `contains`,
// skipping any other mail.
func (h *harness) mailTo(to, contains string) mail.Message {
	h.t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case m := <-h.mail:
			if m.To == to && strings.Contains(m.Text, contains) {
				return m
			}
		case <-deadline:
			h.t.Fatalf("no email to %s containing %q", to, contains)
		}
	}
}

// inviteBody is the request that invites email with grant g.
func inviteBody(email string, g store.Grant) J {
	return J{"email": email, "role": g.Role, "seesAll": g.SeesAll, "plans": g.Plans}
}

// invite invites an email that has no account. It returns the sign-up token
// from the email the server sent and the invitation id from the people list.
func (h *harness) invite(projectID, email string, g store.Grant, cookie string) (token, id string) {
	h.t.Helper()
	h.expect(204, "POST", "/projects/"+projectID+"/invitations", inviteBody(email, g), cookie)
	return h.inviteToken(email), str(find(h.expect(200, "GET", "/projects/"+projectID+"/members", nil, cookie).body, "invitations", "email", email), "id")
}

// inviteToken reads the sign-up token from the email sent to email.
func (h *harness) inviteToken(email string) string {
	h.t.Helper()
	_, rest, _ := strings.Cut(h.mailTo(email, "?invite=").Text, "?invite=")
	token, err := url.QueryUnescape(strings.Fields(rest)[0])
	if err != nil {
		h.t.Fatal(err)
	}
	return token
}

// join invites an existing account and accepts the invitation as them. The
// invitation's email and notices are read, so tests start from a quiet state.
func (h *harness) join(projectID, email string, g store.Grant, inviterCookie, cookie string) {
	h.t.Helper()
	h.expect(204, "POST", "/projects/"+projectID+"/invitations", inviteBody(email, g), inviterCookie)
	h.mailTo(email, "invited you")
	h.acceptMine(cookie)
	for len(h.notices) > 0 {
		<-h.notices
	}
}

// acceptMine accepts every open invitation of the signed-in person.
func (h *harness) acceptMine(cookie string) {
	h.t.Helper()
	for _, inv := range list(h.expect(200, "GET", "/invitations/mine", nil, cookie).body, "invitations") {
		h.expect(204, "POST", "/invitations/"+str(inv, "id")+"/accept", nil, cookie)
	}
}

// The grants tests use most: a member who sees the whole project and plans
// their part, one who sees and updates only their part, and a manager.
var (
	seesAllPlans = store.Grant{Role: store.MemberRole, SeesAll: true, Plans: true}
	partOnly     = store.Grant{Role: store.MemberRole}
	asManager    = store.Grant{Role: store.Manager}
)

// storeJoin adds w to a project through the store: an invitation from
// inviter, accepted by w.
func (h *harness) storeJoin(inviter *store.User, projectID string, w *store.User, g store.Grant) {
	h.t.Helper()
	ctx := context.Background()
	res, err := h.store.Invite(ctx, inviter, projectID, store.InviteInput{Email: w.Email, Grant: g})
	if err == nil {
		err = h.store.AcceptMyInvitation(ctx, w, res.ID)
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) accept(token, name, username string) resp {
	return h.request("POST", "/invitations/accept", J{"token": token, "name": name, "username": username, "password": password}, "")
}

func (h *harness) sql(query string, args ...any) {
	h.t.Helper()
	if _, err := h.db.W.Exec(query, args...); err != nil {
		h.t.Fatal(err)
	}
}

// --- JSON helpers ------------------------------------------------------------------

func field(v any, key string) any {
	m, _ := v.(J)
	return m[key]
}

func str(v any, key string) string { s, _ := field(v, key).(string); return s }

func num(v any, key string) float64 { n, _ := field(v, key).(float64); return n }

func list(v any, key string) []any { l, _ := field(v, key).([]any); return l }

func idsOf(v any, key string) []string {
	out := []string{}
	for _, item := range list(v, key) {
		out = append(out, str(item, "id"))
	}
	return out
}

func strs(v any, key string) []string {
	out := []string{}
	for _, item := range list(v, key) {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}

func find(v any, key, matchField, value string) any {
	for _, item := range list(v, key) {
		if str(item, matchField) == value {
			return item
		}
	}
	return nil
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// --- the suite --------------------------------------------------------------------

func TestAPI(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner, err := h.store.CreateUser(ctx, store.NewUser{Email: "owner@example.test", Username: "siteowner", Name: "Site Owner", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	h.clients(owner.Email)
	outsider, err := h.store.CreateUser(ctx, store.NewUser{Email: "outside@example.test", Username: "outsider", Name: "Outsider", Password: password})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("authentication blocks anonymous reads, public sign-up and cross-site writes", func(t *testing.T) {
		h.expect(401, "GET", "/workspace", nil, "")
		r := h.request("POST", "/auth/sign-up/email", J{"name": "Public", "email": "public@example.test", "password": password}, "")
		check(t, r.status != 200, "public sign-up must not exist")
		req, _ := http.NewRequest("POST", h.origin+"/projects/api/auth/sign-in", strings.NewReader(`{"identifier":"siteowner","password":"`+password+`"}`))
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Content-Type", "application/json")
		check(t, h.send(req).status == 403, "cross-origin POST must be rejected")
	})

	ownerCookie := h.signIn(owner.Username)
	t.Run("sign in accepts either the username or the email", func(t *testing.T) {
		h.signIn("OWNER@example.test")
		r := h.request("POST", "/auth/sign-in", J{"identifier": "nobody@example.test", "password": password}, "")
		check(t, r.status == 401, "unknown email: %d", r.status)
		r = h.request("POST", "/auth/sign-in", J{"identifier": owner.Username, "password": "wrong-password-123"}, "")
		check(t, r.status == 401, "wrong password: %d", r.status)
	})
	outsiderCookie := h.signIn(outsider.Username)
	session := h.expect(200, "GET", "/session", nil, ownerCookie)
	check(t, str(field(session.body, "user"), "username") == owner.Username, "session user: %v", session.body)
	check(t, str(field(session.body, "user"), "platformRole") == "member", "platform role: %v", session.body)

	projectInput := func(name string) J {
		return J{"name": name, "location": "Site", "leadEmail": "", "start": "2026-01-01", "end": "2026-12-31", "stage": "Planning"}
	}
	t.Run("only workspace owners create projects", func(t *testing.T) {
		h.expect(403, "POST", "/projects", projectInput("Nope"), outsiderCookie)
		h.expect(400, "POST", "/projects", J{"name": "Bad", "start": "2026-02-01", "end": "2026-01-01"}, ownerCookie)
		h.expect(400, "POST", "/projects", J{"name": "Bad", "start": "2026-01-01", "end": "2026-02-01", "extra": 1}, ownerCookie)
	})
	projectA := h.expect(201, "POST", "/projects", projectInput("Alpha"), ownerCookie).body
	projectB := h.expect(201, "POST", "/projects", projectInput("Beta"), ownerCookie).body
	pA, pB := str(projectA, "id"), str(projectB, "id")
	milestoneInput := func(projectID, name string) J {
		return J{"projectId": projectID, "name": name, "due": "2026-06-01", "status": "Upcoming"}
	}
	milestoneA := str(h.expect(201, "POST", "/milestones", milestoneInput(pA, "Foundation"), ownerCookie).body, "id")
	milestoneHidden := str(h.expect(201, "POST", "/milestones", milestoneInput(pA, "Finishing"), ownerCookie).body, "id")
	milestoneB := str(h.expect(201, "POST", "/milestones", milestoneInput(pB, "Other site"), ownerCookie).body, "id")

	t.Run("emailed invitations create accounts and cannot be reused", func(t *testing.T) {
		h.expect(400, "POST", "/projects/"+pA+"/invitations", J{"email": "editor@example.test", "name": "Ed Itor", "role": "manager"}, ownerCookie)
		token, _ := h.invite(pA, "editor@example.test", asManager, ownerCookie)
		info := h.expect(200, "GET", "/invitations/"+token, nil, "").body
		check(t, str(info, "projectName") == "Alpha" && str(info, "email") == "editor@example.test", "info: %v", info)
		accepted := h.accept(token, "Ed Itor", "manager1")
		check(t, accepted.status == 200 && strings.Contains(accepted.cookie, "fl_session="), "accept signs in: %v", accepted)
		check(t, h.accept(token, "Ed Itor", "manager1b").status == 404, "token reuse must fail")

		token, _ = h.invite(pA, "viewer@example.test", partOnly, ownerCookie)
		check(t, h.accept(token, "Vi Ewer", "outsider").status == 409, "taken username must fail")
		check(t, h.accept(token, "Vi Ewer", "x").status == 400, "short username must fail")
		check(t, h.request("POST", "/invitations/accept", J{"token": token, "name": "V", "username": "viewer1", "password": "short"}, "").status == 400, "short password")
		h.expect(200, "POST", "/invitations/accept", J{"token": token, "name": "Vi Ewer", "username": "viewer1", "password": password}, "")
	})

	managerCookie := h.signIn("manager1")
	viewerCookie := h.signIn("viewer1")
	members := h.expect(200, "GET", "/projects/"+pA+"/members", nil, ownerCookie).body
	manager, viewer := find(members, "members", "username", "manager1"), find(members, "members", "username", "viewer1")
	check(t, manager != nil && viewer != nil, "members: %v", members)
	managerID, viewerID := str(manager, "userId"), str(viewer, "userId")

	taskInput := func(projectID, milestoneID, name string, assignees ...string) J {
		if assignees == nil {
			assignees = []string{}
		}
		return J{"projectId": projectID, "milestoneId": milestoneID, "name": name, "owner": "Crew A", "due": "2026-05-01",
			"status": "Not started", "priority": "Normal", "assigneeUserIds": assignees}
	}
	assigned := h.expect(201, "POST", "/tasks", taskInput(pA, milestoneA, "Assigned task", viewerID), ownerCookie).body
	hidden := h.expect(201, "POST", "/tasks", taskInput(pA, milestoneHidden, "Hidden task", managerID), ownerCookie).body
	h.expect(201, "POST", "/tasks", taskInput(pB, milestoneB, "Other project task"), ownerCookie)
	assignedID, hiddenID := str(assigned, "id"), str(hidden, "id")

	t.Run("viewer sees only assigned tasks, and every milestone", func(t *testing.T) {
		ws := h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, slices.Equal(idsOf(ws, "tasks"), []string{assignedID}), "tasks: %v", idsOf(ws, "tasks"))
		check(t, sameSet(idsOf(ws, "milestones"), []string{milestoneA, milestoneHidden}), "milestones: %v", idsOf(ws, "milestones"))
		check(t, slices.Equal(idsOf(ws, "projects"), []string{pA}), "projects")
		project := list(ws, "projects")[0]
		check(t, str(project, "name") == "Alpha" && field(project, "location") == nil, "viewer project shape: %v", project)
		check(t, slices.Equal(strs(list(ws, "tasks")[0], "assigneeUserIds"), []string{viewerID}), "assignees")
		h.expect(403, "POST", "/tasks", taskInput(pA, milestoneA, "Disallowed", viewerID), viewerCookie)
		h.expect(403, "PATCH", "/tasks/"+assignedID, J{"version": num(assigned, "version"), "name": "Disallowed"}, viewerCookie)
		h.expect(403, "GET", "/projects/"+pA+"/members", nil, viewerCookie)
	})

	// A member who sees all and plans: what an editor was, less other people's work.
	crew := h.newPerson(store.Member)
	h.storeJoin(owner, pA, crew.User, seesAllPlans)
	t.Run("a member who sees all reads every task but cannot change others' work, ownership or other projects", func(t *testing.T) {
		ws := h.expect(200, "GET", "/workspace", nil, crew.cookie).body
		check(t, sameSet(idsOf(ws, "tasks"), []string{assignedID, hiddenID}), "tasks")
		check(t, sameSet(idsOf(ws, "milestones"), []string{milestoneA, milestoneHidden}), "milestones")
		check(t, slices.Equal(idsOf(ws, "projects"), []string{pA}), "projects")
		h.expect(400, "POST", "/tasks", taskInput(pA, milestoneB, "Wrong milestone"), crew.cookie)
		h.expect(403, "POST", "/tasks", taskInput(pA, milestoneA, "Not their milestone"), crew.cookie)
		h.expect(404, "POST", "/tasks", taskInput(pB, milestoneB, "Other site"), crew.cookie)
		h.expect(403, "PATCH", "/tasks/"+assignedID, J{"version": num(assigned, "version"), "name": "Not theirs"}, crew.cookie)
		h.expect(403, "DELETE", "/tasks/"+hiddenID, nil, crew.cookie)
		h.expect(403, "PATCH", "/projects/"+pA+"/members/"+viewerID, J{"role": "member", "seesAll": true, "plans": true}, crew.cookie)
		h.expect(403, "POST", "/milestones", milestoneInput(pA, "Disallowed"), crew.cookie)
		h.expect(403, "POST", "/projects/"+pA+"/invitations", J{"email": "x@example.test", "role": "member"}, crew.cookie)
	})

	t.Run("a manager edits every task but cannot manage owners or other projects", func(t *testing.T) {
		h.expect(400, "POST", "/tasks", taskInput(pA, milestoneB, "Wrong milestone"), managerCookie)
		h.expect(400, "POST", "/tasks", taskInput(pA, milestoneA, "Wrong assignee", outsider.ID), managerCookie)
		h.expect(404, "POST", "/tasks", taskInput(pB, milestoneB, "Other site"), managerCookie)
		h.expect(403, "PATCH", "/projects/"+pA+"/members/"+crew.ID, J{"role": "manager"}, managerCookie)
		h.expect(403, "POST", "/projects/"+pA+"/invitations", J{"email": "x@example.test", "role": "manager"}, managerCookie)
	})

	t.Run("task updates use version checks and milestone remains in project", func(t *testing.T) {
		v := num(assigned, "version")
		updated := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": v, "name": "Updated task", "milestoneId": milestoneHidden}, managerCookie).body
		check(t, str(updated, "milestoneId") == milestoneHidden && num(updated, "version") == v+1, "updated: %v", updated)
		h.expect(409, "PATCH", "/tasks/"+assignedID, J{"version": v, "name": "Stale update"}, ownerCookie)
		h.expect(400, "PATCH", "/tasks/"+assignedID, J{"version": num(updated, "version"), "milestoneId": milestoneB}, ownerCookie)
	})

	t.Run("subtasks inherit task visibility, roll up deadlines and enforce roles", func(t *testing.T) {
		visible := h.expect(201, "POST", "/subtasks", J{"taskId": assignedID, "name": "Pour concrete", "due": "2026-07-10",
			"ownerAssigneeId": viewerID, "crewLabel": "Concrete crew", "status": "Not started"}, managerCookie).body
		check(t, str(visible, "crewLabel") == "Concrete crew", "crew label")
		privateChild := h.expect(201, "POST", "/subtasks", J{"taskId": hiddenID, "name": "Inspect another area", "due": "2026-06-10", "ownerAssigneeId": managerID}, ownerCookie).body
		ws := h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		check(t, str(find(ws, "tasks", "id", assignedID), "due") == "2026-07-10", "task due follows subtask")
		check(t, str(find(ws, "milestones", "id", milestoneHidden), "due") == "2026-07-10", "milestone due follows task")

		vws := h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, slices.Equal(idsOf(vws, "subtasks"), []string{str(visible, "id")}), "viewer subtasks: %v", idsOf(vws, "subtasks"))
		child := list(vws, "subtasks")[0]
		check(t, str(child, "taskId") == assignedID && str(child, "ownerAssigneeId") == viewerID && str(child, "crewLabel") == "Concrete crew", "child: %v", child)

		parent := h.expect(201, "POST", "/tasks", taskInput(pA, milestoneA, "Subtask-owned parent"), ownerCookie).body
		ownedOnly := h.expect(201, "POST", "/subtasks", J{"taskId": str(parent, "id"), "name": "Viewer step", "due": "2026-08-01", "ownerAssigneeId": viewerID}, ownerCookie).body
		sibling := h.expect(201, "POST", "/subtasks", J{"taskId": str(parent, "id"), "name": "Editor step", "due": "2026-09-01", "ownerAssigneeId": managerID}, ownerCookie).body
		vws = h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, find(vws, "tasks", "id", str(parent, "id")) != nil, "subtask owner sees the parent task")
		check(t, len(strs(find(vws, "tasks", "id", str(parent, "id")), "assigneeUserIds")) == 0, "not listed as assignee of the parent")
		check(t, find(vws, "subtasks", "id", str(ownedOnly, "id")) != nil, "owned subtask visible")
		check(t, find(vws, "subtasks", "id", str(sibling, "id")) == nil, "sibling hidden")
		h.expect(204, "DELETE", "/tasks/"+str(parent, "id"), nil, ownerCookie)

		ews := h.expect(200, "GET", "/workspace", nil, managerCookie).body
		check(t, sameSet(idsOf(ews, "subtasks"), []string{str(visible, "id"), str(privateChild, "id")}), "editor subtasks")
		h.expect(403, "POST", "/subtasks", J{"taskId": assignedID, "name": "Not allowed", "due": "2026-07-01", "ownerAssigneeId": viewerID}, viewerCookie)
		h.expect(404, "POST", "/subtasks", J{"taskId": assignedID, "name": "Other project", "due": "2026-07-01", "ownerAssigneeId": outsider.ID}, outsiderCookie)
		h.expect(400, "POST", "/subtasks", J{"taskId": assignedID, "name": "Wrong owner", "due": "2026-07-01", "ownerAssigneeId": outsider.ID}, managerCookie)
		h.expect(403, "PATCH", "/subtasks/"+str(visible, "id"), J{"version": num(visible, "version"), "name": "Renamed by a viewer", "status": "Done"}, viewerCookie)
		updated := h.expect(200, "PATCH", "/subtasks/"+str(visible, "id"), J{"version": num(visible, "version"), "name": "Pour foundation concrete", "due": "2026-04-01", "status": "Done"}, managerCookie).body
		check(t, num(updated, "version") == num(visible, "version")+1, "subtask version")
		ws = h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		check(t, str(find(ws, "tasks", "id", assignedID), "due") == "2026-04-01", "task due moved earlier")
		check(t, str(find(ws, "milestones", "id", milestoneHidden), "due") == "2026-06-10", "milestone due from latest task")
		h.expect(409, "PATCH", "/subtasks/"+str(visible, "id"), J{"version": num(visible, "version"), "status": "Blocked"}, ownerCookie)
		h.expect(403, "DELETE", "/subtasks/"+str(visible, "id"), nil, crew.cookie)
		h.expect(204, "DELETE", "/subtasks/"+str(visible, "id"), nil, ownerCookie)
		vws = h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, len(list(vws, "subtasks")) == 0, "viewer subtasks gone")
		ws = h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		check(t, str(find(ws, "tasks", "id", assignedID), "due") == "2026-05-01", "planned due restored")
		check(t, str(find(ws, "milestones", "id", milestoneHidden), "due") == "2026-06-10", "milestone due")
		h.expect(204, "DELETE", "/subtasks/"+str(privateChild, "id"), nil, ownerCookie)
		ws = h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		check(t, str(find(ws, "milestones", "id", milestoneHidden), "due") == "2026-05-01", "milestone due restored")
	})

	t.Run("marking a task done records a completion date and reopening clears it", func(t *testing.T) {
		current := find(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "tasks", "id", assignedID)
		check(t, field(current, "completedAt") == nil, "not completed yet")
		done := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": num(current, "version"), "status": "Done"}, managerCookie).body
		check(t, str(done, "completedAt") != "", "completedAt set")
		again := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": num(done, "version"), "status": "Done"}, managerCookie).body
		check(t, str(again, "completedAt") == str(done, "completedAt"), "re-saving keeps the stamp")
		reopened := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": num(again, "version"), "status": "Not started"}, ownerCookie).body
		check(t, field(reopened, "completedAt") == nil, "reopening clears it")
	})

	t.Run("task predecessors are stored, validated, and scoped per viewer", func(t *testing.T) {
		ws := h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		set := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": num(find(ws, "tasks", "id", assignedID), "version"), "predecessorTaskIds": []string{hiddenID}}, managerCookie).body
		check(t, slices.Equal(strs(set, "predecessorTaskIds"), []string{hiddenID}), "set")
		ws = h.expect(200, "GET", "/workspace", nil, ownerCookie).body
		check(t, slices.Equal(strs(find(ws, "tasks", "id", assignedID), "predecessorTaskIds"), []string{hiddenID}), "owner sees edge")
		vws := h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, len(strs(find(vws, "tasks", "id", assignedID), "predecessorTaskIds")) == 0, "viewer can't see edge to a hidden task")
		hv := num(find(ws, "tasks", "id", hiddenID), "version")
		h.expect(400, "PATCH", "/tasks/"+hiddenID, J{"version": hv, "predecessorTaskIds": []string{hiddenID}}, ownerCookie)
		h.expect(400, "PATCH", "/tasks/"+hiddenID, J{"version": hv, "predecessorTaskIds": []string{assignedID}}, ownerCookie)
		var otherProjectTask string
		for _, task := range list(ws, "tasks") {
			if str(task, "projectId") == pB {
				otherProjectTask = str(task, "id")
			}
		}
		h.expect(400, "PATCH", "/tasks/"+assignedID, J{"version": num(set, "version"), "predecessorTaskIds": []string{otherProjectTask}}, managerCookie)
		cleared := h.expect(200, "PATCH", "/tasks/"+assignedID, J{"version": num(set, "version"), "predecessorTaskIds": []string{}}, managerCookie).body
		check(t, len(strs(cleared, "predecessorTaskIds")) == 0, "cleared")
	})

	t.Run("notes and files respect roles and round-trip data", func(t *testing.T) {
		note := h.expect(201, "POST", "/tasks/"+assignedID+"/notes", J{"body": "Ordered extra rebar"}, managerCookie).body
		check(t, str(note, "parentType") == "task" && str(note, "parentId") == assignedID && str(note, "body") == "Ordered extra rebar" && str(note, "authorUsername") == "manager1", "note: %v", note)
		h.expect(201, "POST", "/tasks/"+assignedID+"/notes", J{"body": "Checked on site"}, viewerCookie)
		h.expect(403, "POST", "/tasks/"+hiddenID+"/notes", J{"body": "not their task"}, viewerCookie)
		h.expect(404, "POST", "/tasks/"+assignedID+"/notes", J{"body": "other project"}, outsiderCookie)
		h.expect(400, "POST", "/tasks/"+assignedID+"/notes", J{"body": "   "}, managerCookie)
		check(t, find(h.expect(200, "GET", "/workspace", nil, viewerCookie).body, "notes", "id", str(note, "id")) != nil, "viewer sees note")
		check(t, find(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "notes", "id", str(note, "id")) != nil, "owner sees note")

		child := h.expect(201, "POST", "/subtasks", J{"taskId": assignedID, "name": "Note child", "due": "2026-07-20", "ownerAssigneeId": managerID}, managerCookie).body
		childNote := h.expect(201, "POST", "/subtasks/"+str(child, "id")+"/notes", J{"body": "Subtask detail"}, managerCookie).body
		check(t, str(childNote, "parentType") == "subtask" && str(childNote, "parentId") == str(child, "id"), "child note")
		h.expect(204, "DELETE", "/notes/"+str(note, "id"), nil, ownerCookie)
		check(t, find(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "notes", "id", str(note, "id")) == nil, "note deleted")

		png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
		up := h.upload("/tasks/"+assignedID+"/files", "site-plan.png", png, managerCookie)
		check(t, up.status == 201, "upload: %d %v", up.status, up.body)
		fileID := str(up.body, "id")
		check(t, str(up.body, "originalName") == "site-plan.png" && str(up.body, "mimeType") == "image/png" && num(up.body, "sizeBytes") == float64(len(png)), "file: %v", up.body)
		check(t, find(h.expect(200, "GET", "/workspace", nil, viewerCookie).body, "files", "id", fileID) != nil, "viewer sees file")

		dl := h.request("GET", "/files/"+fileID, nil, viewerCookie)
		check(t, dl.status == 200 && dl.header.Get("Content-Type") == "image/png" && dl.body == string(png), "download: %d %v", dl.status, dl.header)
		check(t, strings.HasPrefix(dl.header.Get("Content-Disposition"), "inline"), "png is inline")
		check(t, h.upload("/tasks/"+hiddenID+"/files", "site-plan.png", png, viewerCookie).status == 403, "viewer upload to someone else's task")
		check(t, h.upload("/tasks/"+assignedID+"/files", "archive.zip", []byte{'P', 'K', 3, 4, 1, 2, 3}, managerCookie).status == 400, "zip rejected")
		check(t, h.upload("/tasks/"+assignedID+"/files", "fake.png", []byte("<html><script>alert(1)</script>"), managerCookie).status == 400, "content decides, not the name")
		check(t, h.upload("/tasks/"+assignedID+"/files", "big.png", append(slices.Clone(png), make([]byte, 4096)...), managerCookie).status == 413, "too big")

		pdf := h.upload("/milestones/"+milestoneA+"/files", "drawing.pdf", []byte("%PDF-1.7\n%%EOF"), ownerCookie)
		check(t, pdf.status == 201, "pdf upload: %v", pdf.body)
		pdfDL := h.request("GET", "/files/"+str(pdf.body, "id"), nil, ownerCookie)
		check(t, pdfDL.status == 200 && pdfDL.header.Get("Content-Type") == "application/pdf", "pdf download")

		svg := h.upload("/tasks/"+assignedID+"/files", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), managerCookie)
		check(t, svg.status == 201 && str(svg.body, "mimeType") == "image/svg+xml", "svg upload: %v", svg.body)
		svgDL := h.request("GET", "/files/"+str(svg.body, "id"), nil, managerCookie)
		check(t, strings.HasPrefix(svgDL.header.Get("Content-Disposition"), "attachment") && strings.Contains(svgDL.header.Get("Content-Security-Policy"), "sandbox"), "svg sandboxed: %v", svgDL.header)

		h.expect(403, "DELETE", "/files/"+fileID, nil, viewerCookie)
		h.expect(204, "DELETE", "/files/"+fileID, nil, managerCookie)
		h.expect(404, "GET", "/files/"+fileID, nil, managerCookie)
	})

	t.Run("owner changes and removes project membership", func(t *testing.T) {
		h.expect(200, "PATCH", "/projects/"+pA+"/members/"+viewerID, J{"role": "member", "seesAll": true, "plans": true}, ownerCookie)
		check(t, len(list(h.expect(200, "GET", "/workspace", nil, viewerCookie).body, "tasks")) == 2, "a member who sees all sees all")
		h.expect(200, "PATCH", "/projects/"+pA+"/members/"+viewerID, J{"role": "member"}, ownerCookie)
		check(t, len(list(h.expect(200, "GET", "/workspace", nil, viewerCookie).body, "tasks")) == 1, "a member who sees their part sees assigned")
		h.expect(409, "PATCH", "/projects/"+pA+"/members/"+owner.ID, J{"role": "member"}, ownerCookie)
		h.expect(400, "PATCH", "/projects/"+pA+"/members/"+viewerID, J{"role": "boss"}, ownerCookie)
		h.expect(204, "DELETE", "/projects/"+pA+"/members/"+viewerID, nil, ownerCookie)
		ws := h.expect(200, "GET", "/workspace", nil, viewerCookie).body
		check(t, len(list(ws, "projects")) == 0 && len(list(ws, "tasks")) == 0, "removed member sees nothing")
		task := find(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "tasks", "id", assignedID)
		check(t, len(strs(task, "assigneeUserIds")) == 0, "assignment removed")
	})

	t.Run("unrelated signed-in user sees no projects or tasks", func(t *testing.T) {
		ws := h.expect(200, "GET", "/workspace", nil, outsiderCookie).body
		check(t, len(list(ws, "projects")) == 0 && len(list(ws, "tasks")) == 0, "outsider workspace")
		h.expect(404, "GET", "/projects/"+pA+"/members", nil, outsiderCookie)
	})

	t.Run("inviting an existing account waits for them to accept", func(t *testing.T) {
		h.expect(204, "POST", "/projects/"+pB+"/invitations", J{"email": outsider.Email, "role": "member"}, ownerCookie)
		check(t, len(idsOf(h.expect(200, "GET", "/workspace", nil, outsiderCookie).body, "projects")) == 0, "joined without accepting")
		h.expect(409, "POST", "/projects/"+pB+"/invitations", J{"email": outsider.Email, "role": "member"}, ownerCookie)
		h.acceptMine(outsiderCookie)
		h.expect(409, "POST", "/projects/"+pB+"/invitations", J{"email": outsider.Email, "role": "member"}, ownerCookie)
		ws := h.expect(200, "GET", "/workspace", nil, outsiderCookie).body
		check(t, slices.Equal(idsOf(ws, "projects"), []string{pB}) && len(list(ws, "tasks")) == 0 && slices.Equal(idsOf(ws, "milestones"), []string{milestoneB}), "outsider joined B: %v", ws)
	})

	t.Run("an invitee can receive tasks before signup and see them immediately after", func(t *testing.T) {
		_, inviteID := h.invite(pA, "future@example.test", partOnly, ownerCookie)
		pending := find(h.expect(200, "GET", "/projects/"+pA+"/members", nil, managerCookie).body, "invitations", "id", inviteID)
		pendingID := str(pending, "assigneeId")
		check(t, strings.HasPrefix(pendingID, "pending:") && str(pending, "email") == "future@example.test", "managers see a pending id and the email: %v", pending)
		planned := h.expect(201, "POST", "/tasks", taskInput(pA, milestoneA, "Ready on first login", pendingID), managerCookie).body
		child := h.expect(201, "POST", "/subtasks", J{"taskId": str(planned, "id"), "name": "Prepare formwork", "due": "2026-07-01", "ownerAssigneeId": pendingID}, managerCookie).body
		check(t, slices.Equal(strs(planned, "assigneeUserIds"), []string{pendingID}), "pending assignee")

		// Expiry and reissue to the same email keep the pre-assigned work.
		h.sql(`UPDATE invitations SET expires_at = ? WHERE id = ?`, db.Time(time.Now().Add(-time.Second)), inviteID)
		token, replacementID := h.invite(pA, "future@example.test", partOnly, ownerCookie)
		replacement := find(h.expect(200, "GET", "/projects/"+pA+"/members", nil, ownerCookie).body, "invitations", "id", replacementID)
		check(t, str(replacement, "assigneeId") == pendingID && str(replacement, "email") == "future@example.test", "owner sees email: %v", replacement)
		check(t, h.accept(token, "Future One", "future1").status == 200, "accept")

		ws := h.expect(200, "GET", "/workspace", nil, h.signIn("future1")).body
		check(t, slices.Equal(idsOf(ws, "tasks"), []string{str(planned, "id")}) && sameSet(idsOf(ws, "milestones"), []string{milestoneA, milestoneHidden}), "future workspace: %v", ws)
		promoted := strs(list(ws, "tasks")[0], "assigneeUserIds")
		check(t, len(promoted) == 1 && promoted[0] != pendingID, "assignment promoted: %v", promoted)
		sub := find(ws, "subtasks", "id", str(child, "id"))
		check(t, str(sub, "ownerAssigneeId") == promoted[0] && num(sub, "version") == num(child, "version")+1, "subtask owner promoted: %v", sub)
		var left int
		h.db.R.QueryRow(`SELECT count(*) FROM pending_task_assignments WHERE task_id = ?`, str(planned, "id")).Scan(&left)
		check(t, left == 0, "pending rows cleared")
	})

	t.Run("a sign-up link joins only its own project", func(t *testing.T) {
		tokenA, _ := h.invite(pA, "multi@example.test", partOnly, ownerCookie)
		tokenB, _ := h.invite(pB, "multi@example.test", seesAllPlans, ownerCookie)
		check(t, h.accept(tokenA, "Multi", "multi").status == 200, "accept")
		cookie := h.signIn("multi")
		ws := h.expect(200, "GET", "/workspace", nil, cookie).body
		check(t, slices.Equal(idsOf(ws, "projects"), []string{pA}), "joined only A: %v", idsOf(ws, "projects"))
		mine := list(h.expect(200, "GET", "/invitations/mine", nil, cookie).body, "invitations")
		check(t, len(mine) == 1 && str(mine[0], "projectName") == "Beta" && str(mine[0], "role") == "member", "B waits in the list: %v", mine)
		r := h.accept(tokenB, "Multi", "multi2")
		check(t, r.status == 409 && r.cookie == "", "the other link no longer creates anything: %v", r)
		h.acceptMine(cookie)
		ws = h.expect(200, "GET", "/workspace", nil, cookie).body
		check(t, sameSet(idsOf(ws, "projects"), []string{pA, pB}), "joined both: %v", idsOf(ws, "projects"))
	})

	t.Run("expired and owner-revoked links cannot be accepted", func(t *testing.T) {
		token, id := h.invite(pB, "late@example.test", partOnly, ownerCookie)
		h.sql(`UPDATE invitations SET expires_at = ? WHERE id = ?`, db.Time(time.Now().Add(-time.Second)), id)
		h.expect(404, "GET", "/invitations/"+token, nil, "")
		check(t, h.accept(token, "Late", "lateuser").status == 404, "expired accept")
		token, id = h.invite(pB, "late@example.test", partOnly, ownerCookie)
		h.expect(200, "GET", "/invitations/"+token, nil, "")
		pending := find(h.expect(200, "GET", "/projects/"+pB+"/members", nil, ownerCookie).body, "invitations", "id", id)
		var taskB string
		for _, task := range list(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "tasks") {
			if str(task, "projectId") == pB {
				taskB = str(task, "id")
			}
		}
		child := h.expect(201, "POST", "/subtasks", J{"taskId": taskB, "name": "Pending owner", "due": "2026-07-01", "ownerAssigneeId": str(pending, "assigneeId")}, ownerCookie).body
		h.expect(204, "DELETE", "/projects/"+pB+"/invitations/"+id, nil, ownerCookie)
		sub := find(h.expect(200, "GET", "/workspace", nil, ownerCookie).body, "subtasks", "id", str(child, "id"))
		check(t, field(sub, "ownerAssigneeId") == nil && num(sub, "version") == num(child, "version")+1, "revocation clears owner: %v", sub)
		h.expect(404, "GET", "/invitations/"+token, nil, "")
		check(t, h.accept(token, "Late", "lateuser").status == 404, "revoked accept")
	})

	t.Run("sign-out ends the session", func(t *testing.T) {
		cookie := h.signIn("manager1")
		h.expect(204, "POST", "/auth/sign-out", nil, cookie)
		h.expect(401, "GET", "/workspace", nil, cookie)
	})
}

func TestContacts(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, u := range []store.NewUser{
		{Email: "boss@example.test", Username: "boss", Name: "Boss", Password: password},
		{Email: "other@example.test", Username: "other", Name: "Other", Password: password},
		{Email: "alice@example.test", Username: "alice", Name: "Alice", Password: password},
		{Email: "bob@example.test", Username: "bob", Name: "Bob", Password: password},
		{Email: "carol@example.test", Username: "carol", Name: "Carol", Password: password},
		{Email: "dave@example.test", Username: "dave", Name: "Dave", Password: password},
	} {
		if _, err := h.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	h.clients("boss@example.test", "other@example.test")
	boss, other, alice := h.signIn("boss"), h.signIn("other"), h.signIn("alice")
	project := func(owner, name string, members map[string]store.Grant) string {
		id := str(h.expect(201, "POST", "/projects", J{"name": name, "start": "2026-01-01", "end": "2026-06-01"}, owner).body, "id")
		for email, g := range members {
			h.join(id, email, g, owner, h.signIn(email))
		}
		return id
	}
	project(boss, "Tower A", map[string]store.Grant{"alice@example.test": seesAllPlans, "bob@example.test": partOnly})
	towerB := project(boss, "Tower B", map[string]store.Grant{"carol@example.test": seesAllPlans})
	// Boss is only a member here, if one who sees all, so Other and Dave must not leak.
	towerC := project(other, "Tower C", map[string]store.Grant{"boss@example.test": seesAllPlans, "dave@example.test": partOnly})

	emails := func(path, cookie string) []string {
		var out []string
		for _, c := range list(h.expect(200, "GET", path, nil, cookie).body, "contacts") {
			out = append(out, str(c, "email"))
		}
		return out
	}
	got := emails("/contacts", boss)
	check(t, slices.Equal(got, []string{"alice@example.test", "bob@example.test", "carol@example.test"}), "boss contacts: %v", got)
	check(t, str(list(h.expect(200, "GET", "/contacts", nil, boss).body, "contacts")[0], "name") == "Alice", "contact name missing")
	got = emails("/contacts?project="+towerB, boss)
	check(t, slices.Equal(got, []string{"alice@example.test", "bob@example.test"}), "boss contacts for Tower B: %v", got)
	// Boss can't invite to Tower C, so no list that would reveal its members.
	r := h.expect(200, "GET", "/contacts?project="+towerC, nil, boss).body
	check(t, len(list(r, "contacts")) == 0 && field(r, "contacts") != nil, "boss contacts for Tower C: %v", r)

	// Alice owns nothing, and can't probe a project she isn't in.
	r = h.expect(200, "GET", "/contacts", nil, alice).body
	check(t, len(list(r, "contacts")) == 0 && field(r, "contacts") != nil, "alice contacts: %v", r)
	h.expect(404, "GET", "/contacts?project="+towerB, nil, alice)
	h.expect(401, "GET", "/contacts", nil, "")
}
