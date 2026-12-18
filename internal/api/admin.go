package api

import (
	"context"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"fieldline/internal/store"
)

// The admin panel (/admin) and the System portal (/system). Every rule lives
// in store; members get 404 for /admin, and everyone but superadmins for
// /system.

var started = time.Now()

// adminUsers is the admin panel's people list. It leaves out when each
// account was created and last seen: that is activity across the whole app,
// not in the admin's projects. The System portal keeps them.
func (s *server) adminUsers(w http.ResponseWriter, r *http.Request, u *store.User) error {
	users, err := s.Store.AdminUsers(r.Context(), u)
	if err != nil {
		return err
	}
	for _, a := range users {
		a.CreatedAt, a.LastSeenAt = "", nil
	}
	return writeJSON(w, 200, map[string]any{"users": users})
}

func (s *server) systemUsers(w http.ResponseWriter, r *http.Request, u *store.User) error {
	users, err := s.Store.AdminUsers(r.Context(), u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"users": users})
}

func (s *server) adminCreateUser(w http.ResponseWriter, r *http.Request, u *store.User) error {
	in, err := decode[struct {
		Email        string             `json:"email"`
		Username     string             `json:"username"`
		Name         string             `json:"name"`
		Password     string             `json:"password"`
		PlatformRole store.PlatformRole `json:"platformRole"`
	}](w, r)
	if err != nil {
		return err
	}
	created, err := s.Store.AdminCreateUser(r.Context(), u, store.NewUser{Email: in.Email, Username: in.Username, Name: in.Name, Password: in.Password, Role: in.PlatformRole})
	if err != nil {
		return err
	}
	return writeJSON(w, 201, created)
}

func (s *server) adminUpdateUser(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[store.AdminUserPatch](w, r)
	if err != nil {
		return err
	}
	if err := s.Store.AdminUpdateUser(r.Context(), u, id, in); err != nil {
		return err
	}
	return noContent(w)
}

func (s *server) adminSetPassword(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Password string `json:"password"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := s.Store.AdminSetPassword(r.Context(), u, id, in.Password); err != nil {
		return err
	}
	return noContent(w)
}

func (s *server) adminAudit(w http.ResponseWriter, r *http.Request, u *store.User) error {
	q := r.URL.Query()
	in := store.AuditQuery{ProjectID: q.Get("project"), ActorID: q.Get("user"), Limit: 100}
	for name, dst := range map[string]*int64{"before": &in.Before, "limit": &in.Limit} {
		if v := q.Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return &store.Error{Status: 400, Msg: name + " must be a number"}
			}
			*dst = n
		}
	}
	entries, err := s.Store.AuditLog(r.Context(), u, in)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"entries": entries})
}

func (s *server) systemProjects(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projects, err := s.Store.SystemProjects(r.Context(), u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"projects": projects})
}

func (s *server) systemStatus(w http.ResponseWriter, r *http.Request, u *store.User) error {
	st, err := s.Store.Status(r.Context(), u)
	if err != nil {
		return err
	}
	version := "unknown"
	if bi, ok := debug.ReadBuildInfo(); ok {
		version = bi.Main.Version
		for _, kv := range bi.Settings {
			if kv.Key == "vcs.revision" {
				version += " " + kv.Value
			}
		}
	}
	return writeJSON(w, 200, struct {
		Version       string `json:"version"`
		UptimeSeconds int64  `json:"uptimeSeconds"`
		*store.Status
	}{version, int64(time.Since(started).Seconds()), st})
}

func (s *server) systemDeleteProject(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, func(ctx context.Context, _, id string) error { return s.Store.DeleteProject(ctx, u, id) })
}

// --- workspaces and payments ------------------------------------------------------

func (s *server) adminWorkspaces(w http.ResponseWriter, r *http.Request, u *store.User) error {
	list, err := s.Store.AdminWorkspaces(r.Context(), u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"workspaces": list})
}

func (s *server) systemWorkspaces(w http.ResponseWriter, r *http.Request, u *store.User) error {
	list, err := s.Store.SystemWorkspaces(r.Context(), u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"workspaces": list})
}

func (s *server) systemCreateWorkspace(w http.ResponseWriter, r *http.Request, u *store.User) error {
	in, err := decode[struct {
		Name  string `json:"name"`
		Owner string `json:"owner"` // username or email of an existing account
	}](w, r)
	if err != nil {
		return err
	}
	ws, err := s.Store.CreateWorkspace(r.Context(), u, in.Name, in.Owner)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, ws)
}

func (s *server) systemSetWorkspaceOwner(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[struct {
		User string `json:"user"` // username or email
	}](w, r)
	if err != nil {
		return err
	}
	if _, _, err := s.Store.SetWorkspaceOwner(r.Context(), u, id, in.User); err != nil {
		return err
	}
	return noContent(w)
}

func (s *server) systemPayments(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	payments, err := s.Store.Payments(r.Context(), u, id)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"payments": payments})
}

func (s *server) systemRecordPayment(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[store.PaymentInput](w, r)
	if err != nil {
		return err
	}
	p, err := s.Store.RecordPayment(r.Context(), u, id, in)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, p)
}
