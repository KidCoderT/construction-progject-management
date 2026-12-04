package api

import (
	"net/http"

	"fieldline/internal/store"
)

// The admin panel. Every rule lives in store; members get 404 for these routes.

func (s *server) adminUsers(w http.ResponseWriter, r *http.Request, u *store.User) error {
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
	entries, err := s.Store.AuditLog(r.Context(), u, 300)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"entries": entries})
}
