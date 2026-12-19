package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"fieldline/internal/db"
)

// Workspaces, payments, project slots and storage. A superadmin creates a
// client's workspace, changes its owner and records each payment by hand.
// Payments are append-only: a mistake is fixed with a correcting row. A
// workspace's slots and storage allowance are the sums of its payments; its
// owner is the primary owner of every project in it.

// Usage is what a workspace bought and uses. Only its owner and superadmins
// see it.
type Usage struct {
	SlotsBought  int64 `json:"slotsBought"`
	SlotsUsed    int64 `json:"slotsUsed"`
	StorageBytes int64 `json:"storageBytes"` // the allowance
	StorageUsed  int64 `json:"storageUsed"`  // soft-deleted files count until purged
}

// usageCols selects a Usage for the workspace aliased w.
const usageCols = `(SELECT coalesce(sum(slots), 0) FROM payments WHERE workspace_id = w.id), w.slots_used,
	(SELECT coalesce(sum(storage_bytes), 0) FROM payments WHERE workspace_id = w.id)::bigint,
	(SELECT coalesce(sum(a.size_bytes), 0) FROM attachments a JOIN projects ap ON ap.id = a.project_id WHERE ap.workspace_id = w.id)::bigint`

func (u *Usage) dest() []any {
	return []any{&u.SlotsBought, &u.SlotsUsed, &u.StorageBytes, &u.StorageUsed}
}

// WorkspaceInfo is a workspace as GET /workspace lists it. Usage is nil, and
// left out of the JSON, unless the caller owns the workspace.
type WorkspaceInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owned     bool   `json:"owned"`
	OwnerName string `json:"ownerName"` // whose workspace it is; never their email
	*Usage
}

// workspacesOf lists the workspaces userID owns or has a project in.
func workspacesOf(ctx context.Context, q querier, userID string) ([]WorkspaceInfo, error) {
	return list(ctx, q, func(r scanner) (w WorkspaceInfo, err error) {
		u := &Usage{}
		err = r.Scan(append([]any{&w.ID, &w.Name, &w.Owned, &w.OwnerName}, u.dest()...)...)
		if w.Owned {
			w.Usage = u
		}
		return w, err
	}, `SELECT w.id, w.name, w.owner_user_id = ?, u.name, `+usageCols+` FROM workspaces w JOIN users u ON u.id = w.owner_user_id
		WHERE w.owner_user_id = ? OR w.id IN (SELECT p.workspace_id FROM projects p JOIN project_memberships pm ON pm.project_id = p.id WHERE pm.user_id = ?)
		ORDER BY w.name, w.id`, userID, userID, userID)
}

// WorkspaceDetail is a workspace on the System page and in its owner's
// admin panel.
type WorkspaceDetail struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	OwnerID    string `json:"ownerId"`
	OwnerName  string `json:"ownerName"`
	OwnerEmail string `json:"ownerEmail"`
	Projects   int    `json:"projects"`
	CreatedAt  string `json:"createdAt"`
	Usage
	Payments []Payment `json:"payments,omitempty"` // admin panel only
}

const workspaceSelect = `SELECT w.id, w.name, w.owner_user_id, u.name, u.email, (SELECT count(*) FROM projects p WHERE p.workspace_id = w.id), w.created_at, ` +
	usageCols + ` FROM workspaces w JOIN users u ON u.id = w.owner_user_id`

func scanWorkspace(r scanner) (*WorkspaceDetail, error) {
	var w WorkspaceDetail
	return &w, r.Scan(append([]any{&w.ID, &w.Name, &w.OwnerID, &w.OwnerName, &w.OwnerEmail, &w.Projects, &w.CreatedAt}, w.Usage.dest()...)...)
}

func getWorkspace(ctx context.Context, q querier, id string) (*WorkspaceDetail, error) {
	w, err := scanWorkspace(q.QueryRowContext(ctx, workspaceSelect+` WHERE w.id = ?`, id))
	return w, notFoundIf(err, "Workspace not found")
}

// SystemWorkspaces lists every workspace, for superadmins.
func (s *Store) SystemWorkspaces(ctx context.Context, actor *User) ([]*WorkspaceDetail, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, err
	}
	return list(ctx, s.db, scanWorkspace, workspaceSelect+` ORDER BY w.name, w.id`)
}

// AdminWorkspaces is the admin panel's view of the workspaces the actor
// owns, with their payments; a superadmin sees all of them. The internal
// note and who recorded a payment are for superadmins only.
func (s *Store) AdminWorkspaces(ctx context.Context, actor *User) ([]*WorkspaceDetail, error) {
	if err := s.requireOwnerView(ctx, actor); err != nil {
		return nil, err
	}
	where, args := "", []any{}
	if actor.PlatformRole != Superadmin {
		where, args = ` WHERE w.owner_user_id = ?`, []any{actor.ID}
	}
	out := []*WorkspaceDetail{}
	err := s.db.Read(ctx, func(tx db.Tx) error {
		var err error
		if out, err = list(ctx, tx, scanWorkspace, workspaceSelect+where+` ORDER BY w.name, w.id`, args...); err != nil {
			return err
		}
		for _, w := range out {
			if w.Payments, err = payments(ctx, tx, w.ID); err != nil {
				return err
			}
			for i := range w.Payments {
				if actor.PlatformRole != Superadmin {
					w.Payments[i].Note, w.Payments[i].RecordedBy = "", ""
				}
			}
		}
		return nil
	})
	return out, err
}

// requireOwnerView lets superadmins and workspace owners into the admin
// panel; everyone else gets 404.
func (s *Store) requireOwnerView(ctx context.Context, actor *User) error {
	if actor.PlatformRole == Superadmin {
		return nil
	}
	var owns bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE owner_user_id = ?)`, actor.ID).Scan(&owns); err != nil {
		return err
	}
	if !owns {
		return fail(404, "API route not found")
	}
	return nil
}

// actorOf checks a workspace action's actor: a superadmin, or nil for the
// command line. It returns the audit actor id and a suffix for summaries.
func actorOf(actor *User) (id, via string, err error) {
	if actor == nil {
		return "", " from the command line", nil
	}
	return actor.ID, "", requireSuperadmin(actor)
}

// findAccount looks a workspace owner up by username or email. A disabled
// account can't own a workspace.
func findAccount(ctx context.Context, q querier, identifier string) (*User, error) {
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	var disabled bool
	u, err := scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+`, u.disabled_at IS NOT NULL FROM users u WHERE u.username = ? OR u.email = ?`, identifier, identifier).Scan, &disabled)
	if err == nil && disabled {
		return nil, invalid("That account is disabled")
	}
	return u, notFoundIf(err, "No account with that username or email")
}

// findWorkspace looks a workspace up by id or exact name.
func findWorkspace(ctx context.Context, q querier, workspace string) (string, error) {
	ids, err := list(ctx, q, scanString, `SELECT id FROM workspaces WHERE id = ? OR name = ?`, workspace, workspace)
	switch {
	case err != nil:
		return "", err
	case len(ids) == 0:
		return "", fail(404, "Workspace not found")
	case len(ids) > 1:
		return "", invalid("Several workspaces are named %q; use the workspace id", workspace)
	}
	return ids[0], nil
}

// CreateWorkspace gives an existing account a new, empty workspace. It holds
// no slots or storage until a payment is recorded.
func (s *Store) CreateWorkspace(ctx context.Context, actor *User, name, owner string) (*WorkspaceDetail, error) {
	actorID, via, err := actorOf(actor)
	if err != nil {
		return nil, err
	}
	if name, err = text("Workspace name", name, 1, 80); err != nil {
		return nil, err
	}
	var w *WorkspaceDetail
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		u, err := findAccount(ctx, tx, owner)
		if err != nil {
			return err
		}
		id := db.NewID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO workspaces (id, name, owner_user_id, created_at) VALUES (?, ?, ?, ?)`, id, name, u.ID, db.Now()); err != nil {
			return err
		}
		if err := auditWorkspace(ctx, tx, actorID, id, "workspace.create", "Created workspace %q for %s%s", name, describe(ctx, tx, u.ID), via); err != nil {
			return err
		}
		w, err = getWorkspace(ctx, tx, id)
		return err
	})
	return w, err
}

// SetWorkspaceOwner hands a workspace, named by id or exact name, to another
// account. They become an owner member and the primary owner of every
// project in it, archived ones included. The previous owner stays on as a
// co-owner, whom the new owner may remove.
func (s *Store) SetWorkspaceOwner(ctx context.Context, actor *User, workspace, owner string) (*WorkspaceDetail, *User, error) {
	actorID, via, err := actorOf(actor)
	if err != nil {
		return nil, nil, err
	}
	var w *WorkspaceDetail
	var u *User
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		id, err := findWorkspace(ctx, tx, workspace)
		if err != nil {
			return err
		}
		if u, err = findAccount(ctx, tx, owner); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET owner_user_id = ? WHERE id = ?`, u.ID, id); err != nil {
			return err
		}
		projects, err := list(ctx, tx, scanString, `SELECT id FROM projects WHERE workspace_id = ?`, id)
		if err != nil {
			return err
		}
		for _, p := range projects {
			if err := joinProject(ctx, tx, p, u.Email, u.ID, Grant{Role: Owner}); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`UPDATE project_memberships SET role = 'owner' WHERE user_id = ? AND project_id IN (SELECT id FROM projects WHERE workspace_id = ?)`,
			`UPDATE projects SET primary_owner_id = ? WHERE workspace_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, u.ID, id); err != nil {
				return err
			}
		}
		if w, err = getWorkspace(ctx, tx, id); err != nil {
			return err
		}
		return auditWorkspace(ctx, tx, actorID, id, "workspace.owner", "Made %s owner of workspace %q and primary owner of its %d projects%s",
			describe(ctx, tx, u.ID), w.Name, len(projects), via)
	})
	return w, u, err
}

// Payment is one recorded payment, or a correction to an earlier one.
type Payment struct {
	ID           string `json:"id"`
	WorkspaceID  string `json:"workspaceId"`
	AmountMinor  int64  `json:"amountMinor"` // in the currency's minor unit, e.g. paise
	Currency     string `json:"currency"`
	Method       string `json:"method"`
	Reference    string `json:"reference"`
	Note         string `json:"note,omitempty"`
	Slots        int64  `json:"slots"`
	StorageBytes int64  `json:"storageBytes"`
	ReceivedOn   string `json:"receivedOn"`
	RecordedBy   string `json:"recordedBy,omitempty"` // a name; empty for the command line
	CreatedAt    string `json:"createdAt"`
}

type PaymentInput struct {
	AmountMinor  int64  `json:"amountMinor"`
	Currency     string `json:"currency"` // default INR
	Method       string `json:"method"`
	Reference    string `json:"reference"`
	Note         string `json:"note"`
	Slots        int64  `json:"slots"`
	StorageBytes int64  `json:"storageBytes"`
	ReceivedOn   string `json:"receivedOn"` // default today
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// The most one payment may record, either way. A negative amount is a refund.
const (
	MaxAmountMinor  = 10_000_000_000_000
	MaxSlots        = 10_000
	MaxStorageBytes = 1 << 50
)

// PaymentMethods are the ways a superadmin records a payment by hand.
// 'gateway' is reserved for the payment gateway.
var PaymentMethods = []string{"bank", "upi", "cheque", "cash", "comp"}

func (in *PaymentInput) check() (err error) {
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	if in.Currency == "" {
		in.Currency = "INR"
	}
	if in.ReceivedOn == "" {
		in.ReceivedOn = time.Now().Format(time.DateOnly)
	}
	if in.Reference, err = text("Reference", in.Reference, 0, 200); err != nil {
		return err
	}
	if in.Note, err = text("Note", in.Note, 0, 1000); err != nil {
		return err
	}
	switch {
	case !currencyCode.MatchString(in.Currency):
		return invalid("Currency must be a three-letter code such as INR")
	case in.Slots == 0 && in.StorageBytes == 0:
		return invalid("A payment must grant project slots or storage")
	case !within(in.AmountMinor, MaxAmountMinor) || !within(in.Slots, MaxSlots) || !within(in.StorageBytes, MaxStorageBytes):
		return invalid("That is more than one payment can record")
	}
	return errors.Join(oneOf("Method", in.Method, PaymentMethods...), date("Date received", in.ReceivedOn))
}

// RecordPayment adds a payment to a workspace, named by id or exact name. A
// correction may be negative, but never takes the workspace's slots or
// storage below zero.
func (s *Store) RecordPayment(ctx context.Context, actor *User, workspace string, in PaymentInput) (*Payment, error) {
	actorID, via, err := actorOf(actor)
	if err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	var p *Payment
	err = s.db.Tx(ctx, func(tx db.Tx) error {
		id, err := findWorkspace(ctx, tx, workspace)
		if err != nil {
			return err
		}
		var u Usage
		if err := tx.QueryRowContext(ctx, `SELECT `+usageCols+` FROM workspaces w WHERE w.id = ?`, id).Scan(u.dest()...); err != nil {
			return err
		}
		if in.Slots < 0 && u.SlotsBought+in.Slots < u.SlotsUsed {
			return invalid("A correction can't leave fewer project slots than the workspace's %d projects use", u.SlotsUsed)
		}
		if in.StorageBytes < 0 && u.StorageBytes+in.StorageBytes < u.StorageUsed {
			return invalid("A correction can't leave less storage than the workspace already stores (%s)", humanBytes(u.StorageUsed))
		}
		p = &Payment{ID: db.NewID(), WorkspaceID: id, AmountMinor: in.AmountMinor, Currency: in.Currency, Method: in.Method, Reference: in.Reference,
			Note: in.Note, Slots: in.Slots, StorageBytes: in.StorageBytes, ReceivedOn: in.ReceivedOn, CreatedAt: db.Now()}
		if actor != nil {
			p.RecordedBy = actor.Name
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO payments (id, workspace_id, amount_minor, currency, method, reference, note, slots, storage_bytes, received_on, recorded_by_user_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)`, p.ID, id, p.AmountMinor, p.Currency, p.Method, p.Reference, p.Note, p.Slots, p.StorageBytes, p.ReceivedOn, actorID, p.CreatedAt)
		if err != nil {
			return err
		}
		sign := ""
		if in.AmountMinor < 0 {
			sign = "-"
		}
		return auditWorkspace(ctx, tx, actorID, id, "payment.record", "Recorded %s%d.%02d %s by %s for workspace %s: %+d slots, %+.2f GB storage%s",
			sign, abs(in.AmountMinor)/100, abs(in.AmountMinor)%100, in.Currency, in.Method, workspaceName(ctx, tx, id), in.Slots, float64(in.StorageBytes)/(1<<30), via)
	})
	return p, err
}

func abs(n int64) int64 { return max(n, -n) }

func within(n, limit int64) bool { return -limit <= n && n <= limit }

// Payments lists a workspace's payments, oldest first, for superadmins.
func (s *Store) Payments(ctx context.Context, actor *User, workspaceID string) ([]Payment, error) {
	if err := requireSuperadmin(actor); err != nil {
		return nil, err
	}
	var out []Payment
	err := s.db.Read(ctx, func(tx db.Tx) error {
		if _, err := getWorkspace(ctx, tx, workspaceID); err != nil {
			return err
		}
		var err error
		out, err = payments(ctx, tx, workspaceID)
		return err
	})
	return out, err
}

func payments(ctx context.Context, q querier, workspaceID string) ([]Payment, error) {
	return list(ctx, q, func(r scanner) (p Payment, err error) {
		return p, r.Scan(&p.ID, &p.WorkspaceID, &p.AmountMinor, &p.Currency, &p.Method, &p.Reference, &p.Note, &p.Slots, &p.StorageBytes, &p.ReceivedOn, &p.RecordedBy, &p.CreatedAt)
	}, `SELECT p.id, p.workspace_id, p.amount_minor, p.currency, p.method, p.reference, p.note, p.slots, p.storage_bytes, p.received_on,
		coalesce(u.name, ''), p.created_at FROM payments p LEFT JOIN users u ON u.id = p.recorded_by_user_id
		WHERE p.workspace_id = ? ORDER BY p.created_at, p.id`, workspaceID)
}

func workspaceName(ctx context.Context, q querier, id string) string {
	var name string
	q.QueryRowContext(ctx, `SELECT name FROM workspaces WHERE id = ?`, id).Scan(&name)
	return fmt.Sprintf("%q", name)
}

// useSlot takes one paid project slot in a workspace the user owns: the one
// named, or their only one. One statement, so concurrent creates can't
// share a slot.
func useSlot(ctx context.Context, tx db.Tx, userID, workspaceID string) (string, error) {
	owned, err := list(ctx, tx, scanString, `SELECT id FROM workspaces WHERE owner_user_id = ? ORDER BY created_at, id`, userID)
	switch {
	case err != nil:
		return "", err
	case len(owned) == 0:
		return "", fail(403, "Contact us to get your own workspace")
	case workspaceID == "" && len(owned) > 1:
		return "", invalid("Choose the workspace for this project")
	case workspaceID == "":
		workspaceID = owned[0]
	case !slices.Contains(owned, workspaceID):
		return "", fail(404, "Workspace not found")
	}
	ok, err := changed(tx.ExecContext(ctx, `UPDATE workspaces SET slots_used = slots_used + 1
		WHERE id = ? AND owner_user_id = ? AND slots_used < (SELECT coalesce(sum(slots), 0) FROM payments WHERE workspace_id = ?)`, workspaceID, userID, workspaceID))
	if err == nil && !ok {
		err = fail(402, "No paid project is left in this workspace. Another project needs a payment.")
	}
	return workspaceID, err
}

// roomFor refuses with 402 when the project's workspace has less than size
// bytes of storage left. lock holds the workspace row until the transaction
// ends, so two uploads can't both take the last of it.
func roomFor(ctx context.Context, q querier, projectID string, size int64, lock bool) error {
	if lock {
		if _, err := q.ExecContext(ctx, `SELECT 1 FROM workspaces WHERE id = (SELECT workspace_id FROM projects WHERE id = ?) FOR UPDATE`, projectID); err != nil {
			return err
		}
	}
	var u Usage
	err := q.QueryRowContext(ctx, `SELECT `+usageCols+` FROM workspaces w WHERE w.id = (SELECT workspace_id FROM projects WHERE id = ?)`, projectID).Scan(u.dest()...)
	if err != nil {
		return notFoundIf(err, "Project not found")
	}
	if u.StorageUsed+size > u.StorageBytes {
		return fail(402, "Storage is full")
	}
	return nil
}
