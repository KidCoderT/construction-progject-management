package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/mail"
	"fieldline/internal/store"
)

// --- auth -----------------------------------------------------------------------

func (s *server) session(w http.ResponseWriter, r *http.Request) {
	u, err := s.currentUser(r)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"user": u})
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u *store.User) error {
	token, err := s.Store.CreateSession(r.Context(), u.ID, s.clientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/projects", MaxAge: int(store.SessionMaxAge.Seconds()),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
	})
	return writeJSON(w, 200, map[string]any{"user": u})
}

func (s *server) signIn(w http.ResponseWriter, r *http.Request) {
	err := func() error {
		in, err := decode[struct {
			Identifier string `json:"identifier"`
			Password   string `json:"password"`
		}](w, r)
		if err != nil {
			return err
		}
		if !s.signInByIP.Allow(s.clientIP(r)) || !s.signInByName.Allow(in.Identifier) {
			return &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()}
		}
		u, err := s.Store.Authenticate(r.Context(), in.Identifier, in.Password)
		if err != nil {
			return err
		}
		return s.startSession(w, r, u)
	}()
	if err != nil {
		writeError(w, err)
	}
}

func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := s.Store.DeleteSession(r.Context(), c.Value); err != nil {
			writeError(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/projects", MaxAge: -1, HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
	noContent(w)
}

// requestPasswordReset emails a one-time link. It answers 204 whether or not
// the account exists, so the form can't be used to find accounts.
func (s *server) requestPasswordReset(w http.ResponseWriter, r *http.Request) {
	err := func() error {
		in, err := decode[struct {
			Identifier string `json:"identifier"`
		}](w, r)
		if err != nil {
			return err
		}
		if s.Mailer == nil || !s.Mailer.Enabled() {
			return &store.Error{Status: 503, Msg: "Password reset email isn't set up here. Ask an admin to reset your password."}
		}
		id := strings.ToLower(strings.TrimSpace(in.Identifier))
		if !s.resetsByIP.Allow(s.clientIP(r)) || !s.resetsByName.Allow(id) {
			return &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()}
		}
		u, link, err := s.Store.RequestPasswordReset(r.Context(), id)
		if err != nil {
			return err
		}
		if u != nil {
			go s.sendPasswordReset(u, link)
		}
		return noContent(w)
	}()
	if err != nil {
		writeError(w, err)
	}
}

func (s *server) sendPasswordReset(u *store.User, link string) {
	text := fmt.Sprintf("Hi %s,\n\nSomeone asked to reset the password for your Fieldline account (@%s). Open this link within 1 hour to choose a new one:\n\n%s\n\nThe link works once. If you didn't ask for this, ignore this email; your password stays the same.\n",
		cmp.Or(u.Name, u.Username), u.Username, link)
	if err := s.Mailer.Send(mail.Message{To: u.Email, From: mail.NameSupport, Subject: "Reset your Fieldline password", Text: text}); err != nil {
		slog.Error("password reset email failed", "err", err, "user", u.ID)
	}
}

func (s *server) confirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	err := func() error {
		if !s.resetsByIP.Allow(s.clientIP(r)) {
			return &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()}
		}
		in, err := decode[struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		}](w, r)
		if err != nil {
			return err
		}
		u, err := s.Store.ResetPassword(r.Context(), in.Token, in.Password)
		if err != nil {
			return err
		}
		return s.startSession(w, r, u)
	}()
	if err != nil {
		writeError(w, err)
	}
}

func (s *server) invitation(w http.ResponseWriter, r *http.Request) {
	if !s.invites.Allow(s.clientIP(r)) {
		writeError(w, &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()})
		return
	}
	info, err := s.Store.Invitation(r.Context(), r.PathValue("token"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, info)
}

// myInvitations lists the signed-in person's open invitations.
func (s *server) myInvitations(w http.ResponseWriter, r *http.Request, u *store.User) error {
	mine, err := s.Store.MyInvitations(r.Context(), u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"invitations": mine})
}

func (s *server) acceptMyInvitation(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, func(ctx context.Context, _, id string) error { return s.Store.AcceptMyInvitation(ctx, u, id) })
}

func (s *server) declineInvitation(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, func(ctx context.Context, _, id string) error { return s.Store.DeclineInvitation(ctx, u, id) })
}

// acceptInvitation creates the account from a sign-up link and signs it in.
func (s *server) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	err := func() error {
		if !s.invites.Allow(s.clientIP(r)) {
			return &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()}
		}
		in, err := decode[store.AcceptInput](w, r)
		if err != nil {
			return err
		}
		u, err := s.Store.AcceptInvitation(r.Context(), in)
		if err != nil {
			return err
		}
		return s.startSession(w, r, u)
	}()
	if err != nil {
		writeError(w, err)
	}
}

// --- workspace and projects ---------------------------------------------------

func (s *server) workspace(w http.ResponseWriter, r *http.Request, u *store.User) error {
	ws, err := s.Store.Workspace(r.Context(), u.ID, r.URL.Query().Get("archived") == "1")
	if err != nil {
		return err
	}
	return writeJSON(w, 200, ws)
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request, u *store.User) error {
	in, err := decode[store.ProjectInput](w, r)
	if err != nil {
		return err
	}
	if err := s.checkLead(r.Context(), u, in.LeadEmail); err != nil {
		return err
	}
	p, err := s.Store.CreateProject(r.Context(), u, in)
	if err != nil {
		return err
	}
	s.mailInvite(u, p.LeadInvite)
	return writeJSON(w, 201, p)
}

func (s *server) updateProject(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return patch(w, r, u, func(ctx context.Context, userID, id string, in store.ProjectPatch) (*store.Project, error) {
		if in.LeadEmail != nil {
			if err := s.checkLead(ctx, u, *in.LeadEmail); err != nil {
				return nil, err
			}
		}
		p, err := s.Store.UpdateProject(ctx, userID, id, in)
		if err == nil {
			s.mailInvite(u, p.LeadInvite)
		}
		return p, err
	})
}

func (s *server) archiveProject(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.ArchiveProject)
}

func (s *server) unarchiveProject(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.UnarchiveProject)
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	m, err := s.Store.ListMembers(r.Context(), u.ID, id)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, m)
}

func (s *server) setMemberRole(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	memberID, err := pathID(r, "userId")
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Role store.Role `json:"role"`
	}](w, r)
	if err != nil {
		return err
	}
	m, err := s.Store.SetMemberRole(r.Context(), u.ID, projectID, memberID, in.Role)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, m)
}

func (s *server) removeMember(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	memberID, err := pathID(r, "userId")
	if err != nil {
		return err
	}
	if err := s.Store.RemoveMember(r.Context(), u.ID, projectID, memberID); err != nil {
		return err
	}
	return noContent(w)
}

func (s *server) setPrimaryOwner(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[struct {
		UserID string `json:"userId"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := s.Store.SetPrimaryOwner(r.Context(), u.ID, projectID, in.UserID); err != nil {
		return err
	}
	return noContent(w)
}

func (s *server) contacts(w http.ResponseWriter, r *http.Request, u *store.User) error {
	contacts, err := s.Store.Contacts(r.Context(), u.ID, r.URL.Query().Get("project"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"contacts": contacts})
}

// checkEmail refuses an address whose domain can't receive mail, whether or
// not it has an account, so the answer doesn't tell the two apart. It runs
// before the store transaction, so a slow DNS answer never holds the writer.
// An empty address is left to the store.
func (s *server) checkEmail(ctx context.Context, address string) error {
	email := strings.ToLower(strings.TrimSpace(address))
	if s.CheckMailDomain == nil || email == "" {
		return nil
	}
	domain := email[strings.LastIndex(email, "@")+1:]
	if s.CheckMailDomain(ctx, domain) != nil {
		return &store.Error{Status: 400, Msg: domain + " can't receive email. Check the spelling."}
	}
	return nil
}

var errNoMail = &store.Error{Status: 503, Msg: "Invitations go out by email, which isn't set up here. Ask an admin to set up email."}

func (s *server) mailOn() bool { return s.Mailer != nil && s.Mailer.Enabled() }

// checkLead checks a lead email like an invitation's: naming anyone but
// yourself invites them, so it needs mail.
func (s *server) checkLead(ctx context.Context, u *store.User, address string) error {
	email := strings.ToLower(strings.TrimSpace(address))
	if email != "" && email != u.Email && !s.mailOn() {
		return errNoMail
	}
	return s.checkEmail(ctx, address)
}

// invite answers 204 with no body whether or not the email has an account,
// so it can't be used to find accounts. The sign-up link goes only to the
// mailbox.
func (s *server) invite(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[store.InviteInput](w, r)
	if err != nil {
		return err
	}
	if !s.mailOn() {
		return errNoMail
	}
	if err := s.checkEmail(r.Context(), in.Email); err != nil {
		return err
	}
	res, err := s.Store.Invite(r.Context(), u, projectID, in)
	if err != nil {
		return err
	}
	s.mailInvite(u, res)
	return noContent(w)
}

// mailInvite sends a sign-up link by mail, in the background so a slow SMTP
// server never delays the response. Delivery is best effort. An existing
// account has no link; the store's notice tells them instead.
func (s *server) mailInvite(inviter *store.User, res *store.InviteResult) {
	if res != nil && res.Link != "" && s.mailOn() {
		go s.sendInvite(inviter, *res)
	}
}

// sendInvite mails the one-time link under "<inviter> via Fieldline".
func (s *server) sendInvite(inviter *store.User, res store.InviteResult) {
	name := cmp.Or(inviter.Name, inviter.Username)
	role := string(res.Role)
	if res.Role == store.Owner {
		role = "lead and co-owner"
	}
	subject := fmt.Sprintf("%s invited you to %s on Fieldline", name, res.ProjectName)
	text := fmt.Sprintf("%s invited you to join %q as %s.\n\nOpen this link to set your name, username and password:\n\n%s\n\nThis link expires on %s. If you were not expecting this, ignore this email.\n",
		name, res.ProjectName, role, res.Link, expiryDate(res.ExpiresAt))
	if err := s.Mailer.Send(mail.Message{
		To:      res.Email,
		From:    mail.ViaName(name),
		Subject: subject,
		Text:    text,
	}); err != nil {
		slog.Error("invitation email failed", "err", err, "to", res.Email)
	}
}

func expiryDate(stamp string) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return stamp
	}
	return t.Format("2 January 2006")
}

func (s *server) revokeInvitation(w http.ResponseWriter, r *http.Request, u *store.User) error {
	projectID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	id, err := pathID(r, "invitationId")
	if err != nil {
		return err
	}
	if err := s.Store.RevokeInvitation(r.Context(), u.ID, projectID, id); err != nil {
		return err
	}
	return noContent(w)
}

// --- milestones, tasks, subtasks, notes -----------------------------------------

func (s *server) createMilestone(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return create(w, r, u, s.Store.CreateMilestone)
}

func (s *server) updateMilestone(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return patch(w, r, u, s.Store.UpdateMilestone)
}

func (s *server) deleteMilestone(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.DeleteMilestone)
}

func (s *server) createTask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return create(w, r, u, s.Store.CreateTask)
}

func (s *server) updateTask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return patch(w, r, u, s.Store.UpdateTask)
}

func (s *server) deleteTask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.DeleteTask)
}

func (s *server) createSubtask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return create(w, r, u, s.Store.CreateSubtask)
}

func (s *server) updateSubtask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return patch(w, r, u, s.Store.UpdateSubtask)
}

func (s *server) deleteSubtask(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.DeleteSubtask)
}

// deletePreview tells the confirm how many files and notes go with a delete.
func (s *server) deletePreview(parentType string) userHandler {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		lost, err := s.Store.DeletePreview(r.Context(), u.ID, parentType, id)
		if err != nil {
			return err
		}
		return writeJSON(w, 200, lost)
	}
}

func (s *server) addNote(parentType string) userHandler {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		in, err := decode[struct {
			Body string `json:"body"`
		}](w, r)
		if err != nil {
			return err
		}
		n, err := s.Store.AddNote(r.Context(), u, parentType, id, in.Body)
		if err != nil {
			return err
		}
		return writeJSON(w, 201, n)
	}
}

func (s *server) deleteNote(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.DeleteNote)
}

func (s *server) restoreNote(w http.ResponseWriter, r *http.Request, u *store.User) error {
	return remove(w, r, u, s.Store.RestoreNote)
}

func (s *server) listDeleted(w http.ResponseWriter, r *http.Request, u *store.User) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	items, err := s.Store.ListDeleted(r.Context(), u.ID, id)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, items)
}

// --- shared shapes --------------------------------------------------------------

func create[In, Out any](w http.ResponseWriter, r *http.Request, u *store.User, fn func(context.Context, string, In) (Out, error)) error {
	in, err := decode[In](w, r)
	if err != nil {
		return err
	}
	out, err := fn(r.Context(), u.ID, in)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, out)
}

func patch[In, Out any](w http.ResponseWriter, r *http.Request, u *store.User, fn func(context.Context, string, string, In) (Out, error)) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decode[In](w, r)
	if err != nil {
		return err
	}
	out, err := fn(r.Context(), u.ID, id, in)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, out)
}

func remove(w http.ResponseWriter, r *http.Request, u *store.User, fn func(context.Context, string, string) error) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := fn(r.Context(), u.ID, id); err != nil {
		return err
	}
	return noContent(w)
}

// --- telegram -------------------------------------------------------------------

func (s *server) telegramStatus(w http.ResponseWriter, r *http.Request, u *store.User) error {
	linked, err := s.Store.TelegramLinked(r.Context(), u.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"enabled": s.TelegramBot != "", "connected": linked, "bot": s.TelegramBot})
}

// telegramLink returns a one-time code and the t.me link that carries it.
// Tapping Start in Telegram sends the code to the bot, which links the chat.
func (s *server) telegramLink(w http.ResponseWriter, r *http.Request, u *store.User) error {
	if s.TelegramBot == "" {
		return &store.Error{Status: 503, Msg: "Telegram isn't set up on this server"}
	}
	if !s.tgCodes.Allow(u.ID) {
		return &store.Error{Status: 429, Msg: auth.ErrRateLimited.Error()}
	}
	code, err := s.Store.NewTelegramCode(r.Context(), u.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]string{"code": code, "bot": s.TelegramBot, "url": "https://t.me/" + s.TelegramBot + "?start=" + code})
}

func (s *server) telegramUnlink(w http.ResponseWriter, r *http.Request, u *store.User) error {
	if err := s.Store.UnlinkTelegram(r.Context(), u.ID); err != nil {
		return err
	}
	return noContent(w)
}
