// Package api is the HTTP layer: routing, auth cookies, JSON in and out.
// Handlers only decode, call the store and encode; the rules live in store.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/mail"
	"fieldline/internal/store"
)

const (
	apiPrefix     = "/projects/api"
	sessionCookie = "fl_session"
	maxJSONBytes  = 100 << 10
)

type Options struct {
	Store         *store.Store
	Origin        string // the browser origin, e.g. https://example.com
	FilesMaxBytes int64
	Web           fs.FS // built frontend (index.html at the root)
	Mailer        Mailer
	TelegramBot   string // client bot @username without the @; empty disables Telegram
	// IPHeader names a header the hosting proxy sets to the client IP, e.g.
	// X-Real-IP on Railway. Set it only behind a proxy that overwrites it.
	IPHeader string
	// CheckMailDomain fails when an invited email's domain can't receive
	// mail. Nil skips the check.
	CheckMailDomain func(ctx context.Context, domain string) error
}

// Mailer sends an email. Implemented by *mail.Mailer; nil disables sending.
type Mailer interface {
	Enabled() bool
	Send(mail.Message) error
}

type server struct {
	Options
	secure       bool
	signInByIP   *auth.Limiter
	signInByName *auth.Limiter
	invites      *auth.Limiter
	resetsByIP   *auth.Limiter
	resetsByName *auth.Limiter
	tgCodes      *auth.Limiter
}

func New(o Options) http.Handler {
	s := &server{
		Options:      o,
		secure:       strings.HasPrefix(o.Origin, "https://"),
		signInByIP:   auth.NewLimiter(30, 10*time.Minute),
		signInByName: auth.NewLimiter(10, 10*time.Minute),
		invites:      auth.NewLimiter(30, 10*time.Minute),
		resetsByIP:   auth.NewLimiter(10, 10*time.Minute),
		resetsByName: auth.NewLimiter(3, time.Hour),
		tgCodes:      auth.NewLimiter(10, 10*time.Minute),
	}
	mux := http.NewServeMux()
	route := func(pattern string, h http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+apiPrefix+path, h)
	}

	route("GET /session", s.session)
	route("POST /auth/sign-in", s.signIn)
	route("POST /auth/sign-out", s.signOut)
	route("POST /auth/password-reset", s.requestPasswordReset)
	route("POST /auth/password-reset/confirm", s.confirmPasswordReset)
	route("GET /invitations/{token}", s.invitation)
	route("POST /invitations/accept", s.acceptInvitation)
	route("GET /invitations/mine", s.authed(s.myInvitations))
	route("POST /invitations/{id}/accept", s.authed(s.acceptMyInvitation))
	route("POST /invitations/{id}/decline", s.authed(s.declineInvitation))

	route("GET /workspace", s.authed(s.workspace))
	route("GET /contacts", s.authed(s.contacts))
	route("POST /projects", s.authed(s.createProject))
	route("PATCH /projects/{id}", s.authed(s.updateProject))
	route("POST /projects/{id}/archive", s.authed(s.archiveProject))
	route("POST /projects/{id}/unarchive", s.authed(s.unarchiveProject))
	route("GET /projects/{id}/members", s.authed(s.listMembers))
	route("PATCH /projects/{id}/members/{userId}", s.authed(s.setMemberRole))
	route("DELETE /projects/{id}/members/{userId}", s.authed(s.removeMember))
	route("POST /projects/{id}/invitations", s.authed(s.invite))
	route("GET /projects/{id}/deleted", s.authed(s.listDeleted))
	route("DELETE /projects/{id}/invitations/{invitationId}", s.authed(s.revokeInvitation))
	route("POST /milestones", s.authed(s.createMilestone))
	route("PATCH /milestones/{id}", s.authed(s.updateMilestone))
	route("DELETE /milestones/{id}", s.authed(s.deleteMilestone))
	route("GET /milestones/{id}/delete-preview", s.authed(s.deletePreview("milestone")))
	route("POST /milestones/{id}/files", s.drained(s.authed(s.uploadFile("milestone"))))
	route("POST /tasks", s.authed(s.createTask))
	route("PATCH /tasks/{id}", s.authed(s.updateTask))
	route("DELETE /tasks/{id}", s.authed(s.deleteTask))
	route("GET /tasks/{id}/delete-preview", s.authed(s.deletePreview("task")))
	route("POST /tasks/{id}/notes", s.authed(s.addNote("task")))
	route("POST /tasks/{id}/files", s.drained(s.authed(s.uploadFile("task"))))
	route("POST /subtasks", s.authed(s.createSubtask))
	route("PATCH /subtasks/{id}", s.authed(s.updateSubtask))
	route("DELETE /subtasks/{id}", s.authed(s.deleteSubtask))
	route("GET /subtasks/{id}/delete-preview", s.authed(s.deletePreview("subtask")))
	route("POST /subtasks/{id}/notes", s.authed(s.addNote("subtask")))
	route("DELETE /notes/{id}", s.authed(s.deleteNote))
	route("POST /notes/{id}/restore", s.authed(s.restoreNote))
	route("GET /telegram", s.authed(s.telegramStatus))
	route("POST /telegram/link", s.authed(s.telegramLink))
	route("DELETE /telegram", s.authed(s.telegramUnlink))
	route("GET /admin/users", s.authed(s.adminUsers))
	route("GET /admin/audit", s.authed(s.adminAudit))
	route("GET /admin/workspaces", s.authed(s.adminWorkspaces))
	route("GET /system/status", s.authed(system(s.systemStatus)))
	route("GET /system/audit", s.authed(system(s.adminAudit)))
	route("GET /system/projects", s.authed(system(s.systemProjects)))
	route("GET /system/workspaces", s.authed(system(s.systemWorkspaces)))
	route("POST /system/workspaces", s.authed(system(s.systemCreateWorkspace)))
	route("POST /system/workspaces/{id}/owner", s.authed(system(s.systemSetWorkspaceOwner)))
	route("GET /system/workspaces/{id}/payments", s.authed(system(s.systemPayments)))
	route("POST /system/workspaces/{id}/payments", s.authed(system(s.systemRecordPayment)))
	route("DELETE /system/projects/{id}", s.authed(system(s.systemDeleteProject)))
	route("GET /system/users", s.authed(system(s.systemUsers)))
	route("POST /system/users", s.authed(system(s.adminCreateUser)))
	route("PATCH /system/users/{id}", s.authed(system(s.adminUpdateUser)))
	route("POST /system/users/{id}/password", s.authed(system(s.adminSetPassword)))
	route("GET /files/{id}", s.authed(s.downloadFile))
	route("DELETE /files/{id}", s.authed(s.deleteFile))
	route("POST /files/{id}/restore", s.authed(s.restoreFile))
	mux.HandleFunc(apiPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, &store.Error{Status: 404, Msg: "API route not found"})
	})

	mux.Handle("/projects/", s.spa())
	mux.Handle("GET /{$}", http.RedirectHandler("/projects/", http.StatusFound))
	// For uptime checks and the host's deploy health check: 200 while the
	// database answers.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Store.Ping(r.Context()); err != nil {
			slog.Error("health check failed", "err", err)
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})

	// Rejects cross-site state-changing requests (Sec-Fetch-Site / Origin).
	csrf := http.NewCrossOriginProtection()
	if err := csrf.AddTrustedOrigin(o.Origin); err != nil {
		slog.Warn("APP_ORIGIN is not a valid origin", "origin", o.Origin, "err", err)
	}
	return securityHeaders(s.secure, recoverPanics(csrf.Handler(mux)))
}

// --- plumbing ------------------------------------------------------------------

type userHandler func(w http.ResponseWriter, r *http.Request, u *store.User) error

// authed resolves the session and maps returned errors to JSON responses.
func (s *server) authed(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.currentUser(r)
		if err == nil && u == nil {
			err = &store.Error{Status: 401, Msg: "Sign in to continue"}
		}
		if err == nil {
			err = h(w, r, u)
		}
		if err != nil {
			writeError(w, err)
		}
	}
}

// system hides a route from everyone but superadmins.
func system(h userHandler) userHandler {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) error {
		if u.PlatformRole != store.Superadmin {
			return &store.Error{Status: 404, Msg: "API route not found"}
		}
		return h(w, r, u)
	}
}

func (s *server) currentUser(r *http.Request) (*store.User, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, nil
	}
	return s.Store.SessionUser(r.Context(), c.Value)
}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

func noContent(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func writeError(w http.ResponseWriter, err error) {
	var se *store.Error
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &se):
	case errors.As(err, &tooBig):
		se = &store.Error{Status: 413, Msg: "Request is too large"}
	default:
		slog.Error("request failed", "err", err)
		se = &store.Error{Status: 500, Msg: "Server error"}
	}
	writeJSON(w, se.Status, map[string]string{"message": se.Msg})
}

// decode reads one JSON object, rejecting unknown fields and trailing data.
func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(&v)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("trailing data")
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return v, err
	case err != nil && strings.HasPrefix(err.Error(), "json: unknown field"):
		return v, &store.Error{Status: 400, Msg: "Unexpected field " + strings.TrimPrefix(err.Error(), "json: unknown field ")}
	case err != nil:
		return v, &store.Error{Status: 400, Msg: "Invalid JSON"}
	}
	return v, nil
}

// pathID reads a route parameter; ids are at most 100 characters.
func pathID(r *http.Request, name string) (string, error) {
	id := r.PathValue(name)
	if id == "" || len(id) > 100 {
		return "", &store.Error{Status: 400, Msg: "Invalid ID"}
	}
	return id, nil
}

// clientIP trusts IPHeader when set, else X-Forwarded-For only from a local
// reverse proxy.
func (s *server) clientIP(r *http.Request) string {
	if s.IPHeader != "" {
		if ip := strings.TrimSpace(r.Header.Get(s.IPHeader)); ip != "" {
			return ip
		}
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			parts := strings.Split(fwd, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	return host
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				slog.Error("panic", "err", v, "path", r.URL.Path)
				writeError(w, errors.New("panic"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(secure bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		if secure {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
