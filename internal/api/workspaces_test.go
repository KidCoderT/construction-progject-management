package api_test

// Step 3 of docs/build-plan.md: each client owns a workspace, creates a
// project only against a slot a payment granted, and uploads only within the
// storage a payment granted.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fieldline/internal/db"
	"fieldline/internal/store"
	"fieldline/internal/telegram"
)

const gb = 1 << 30

// root signs in as the first superadmin, creating one if there is none.
func (h *harness) root() string {
	h.t.Helper()
	var id string
	err := h.db.R.QueryRow(`SELECT id FROM users WHERE platform_role = 'superadmin' ORDER BY created_at LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return h.newPerson(store.Superadmin).cookie
	}
	token, err := h.store.CreateSession(context.Background(), id, "", "")
	if err != nil {
		h.t.Fatal(err)
	}
	return "fl_session=" + token
}

// workspace gives owner a workspace, and a payment for slots and storage
// unless both are 0, the way a superadmin does on the System page.
func (h *harness) workspace(ownerEmail, name string, slots int, storage int64) string {
	h.t.Helper()
	id := str(h.expect(201, "POST", "/system/workspaces", J{"name": name, "owner": ownerEmail}, h.root()).body, "id")
	if slots != 0 || storage != 0 {
		h.pay(id, slots, storage)
	}
	return id
}

func (h *harness) pay(workspaceID string, slots int, storage int64) {
	h.t.Helper()
	h.expect(201, "POST", "/system/workspaces/"+workspaceID+"/payments", J{"amountMinor": 2500000, "currency": "INR", "method": "bank",
		"reference": "UTR 1234", "slots": slots, "storageBytes": storage, "receivedOn": "2026-12-01"}, h.root())
}

// newClient is a person who owns a workspace with room for 100 projects and 1 GB.
// Tests give one to whoever creates projects.
func (h *harness) newClient() person {
	h.t.Helper()
	p := h.newPerson(store.Member)
	h.workspace(p.Email, p.Username+" builders", 100, gb)
	return p
}

// clients gives each email's account a workspace like newClient's.
func (h *harness) clients(emails ...string) {
	h.t.Helper()
	for _, email := range emails {
		h.workspace(email, email, 100, gb)
	}
}

// filesOnDisk counts the files in the harness's files directory.
func (h *harness) filesOnDisk() int {
	h.t.Helper()
	entries, err := os.ReadDir(h.store.FilePath(""))
	if err != nil {
		h.t.Fatal(err)
	}
	return len(entries)
}

func message(r resp) string { return str(r.body, "message") }

func TestSlots(t *testing.T) {
	h := newHarness(t)
	owner, stranger := h.newPerson(store.Member), h.newPerson(store.Member)
	create := func(w person, extra J) resp {
		body := J{"name": "Depot", "start": "2026-01-01", "end": "2026-12-31"}
		for k, v := range extra {
			body[k] = v
		}
		return h.request("POST", "/projects", body, w.cookie)
	}

	t.Run("someone without a workspace is told to contact us", func(t *testing.T) {
		r := create(stranger, nil)
		check(t, r.status == 403 && message(r) == "Contact us to get your own workspace", "no workspace: %d %v", r.status, r.body)
	})

	ws := h.workspace(owner.Email, "Acme", 0, 0)
	t.Run("no slot gives 402", func(t *testing.T) {
		r := create(owner, nil)
		check(t, r.status == 402 && strings.Contains(message(r), "paid project"), "no slot: %d %v", r.status, r.body)
	})

	var first string
	t.Run("a payment grants a slot, used once", func(t *testing.T) {
		h.pay(ws, 1, 0)
		p := h.expect(201, "POST", "/projects", J{"name": "Depot", "start": "2026-01-01", "end": "2026-12-31"}, owner.cookie).body
		check(t, str(p, "workspaceId") == ws && str(p, "primaryOwnerId") == owner.ID, "project: %v", p)
		first = str(p, "id")
		check(t, create(owner, nil).status == 402, "the slot is used")
	})

	t.Run("archive and delete never return the slot", func(t *testing.T) {
		h.expect(204, "POST", "/projects/"+first+"/archive", nil, owner.cookie)
		check(t, create(owner, nil).status == 402, "archived still holds the slot")
		h.expect(204, "DELETE", "/system/projects/"+first, nil, h.root())
		check(t, create(owner, nil).status == 402, "deleted still holds the slot")
	})

	t.Run("a correcting payment with negative slots stops further creates", func(t *testing.T) {
		h.pay(ws, 2, 0)
		h.expect(201, "POST", "/projects", J{"name": "Second", "start": "2026-01-01", "end": "2026-12-31"}, owner.cookie)
		h.pay(ws, -1, 0) // one of the two was recorded by mistake
		check(t, create(owner, nil).status == 402, "the correction leaves no slot")
		r := h.request("POST", "/system/workspaces/"+ws+"/payments", J{"method": "comp", "slots": -5, "receivedOn": "2026-12-02"}, h.root())
		check(t, r.status == 400, "a correction can't take the total below zero: %d %v", r.status, r.body)
	})

	t.Run("an owner of two workspaces names one", func(t *testing.T) {
		other := h.workspace(owner.Email, "Acme South", 1, 0)
		check(t, create(owner, nil).status == 400, "two workspaces need workspaceId")
		p := create(owner, J{"workspaceId": other})
		check(t, p.status == 201 && str(p.body, "workspaceId") == other, "created in the named one: %v", p.body)
		someoneElses := h.workspace(stranger.Email, "Stranger", 1, 0)
		check(t, create(owner, J{"workspaceId": someoneElses}).status == 404, "someone else's workspace")
		check(t, create(stranger, J{"workspaceId": ws}).status == 404, "and the other way round")
	})
}

func TestSlotRace(t *testing.T) {
	h := newHarness(t)
	owner := h.newPerson(store.Member)
	ws := h.workspace(owner.Email, "Race", 3, 0)
	statuses := make([]int, 40)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = h.request("POST", "/projects", J{"name": "Race", "start": "2026-01-01", "end": "2026-12-31"}, owner.cookie).status
		}()
	}
	wg.Wait()
	created := 0
	for _, s := range statuses {
		check(t, s == 201 || s == 402, "status %d", s)
		if s == 201 {
			created++
		}
	}
	var projects, used int
	h.db.R.QueryRow(`SELECT count(*) FROM projects WHERE workspace_id = ?`, ws).Scan(&projects)
	h.db.R.QueryRow(`SELECT slots_used FROM workspaces WHERE id = ?`, ws).Scan(&used)
	check(t, created == 3 && projects == 3 && used == 3, "40 creates against 3 slots: %d created, %d rows, %d used", created, projects, used)
}

// TestWorkspaceView: a person in two workspaces sees both, each with only
// their own projects, and none of the numbers of a workspace they don't own.
func TestWorkspaceView(t *testing.T) {
	h := newHarness(t)
	a, b, worker := h.newPerson(store.Member), h.newPerson(store.Member), h.newPerson(store.Member)
	wsA, wsB := h.workspace(a.Email, "Alpha Co", 2, gb), h.workspace(b.Email, "Beta Co", 2, gb)
	pA1, pA2 := h.project(a, "A1", nil), h.project(a, "A2", nil)
	pB1, pB2 := h.project(b, "B1", nil), h.project(b, "B2", nil)
	h.storeJoin(a.User, pA1, worker.User, seesAllPlans)
	h.storeJoin(b.User, pB2, worker.User, partOnly)

	ws := h.expect(200, "GET", "/workspace", nil, worker.cookie).body
	check(t, sameSet(idsOf(ws, "workspaces"), []string{wsA, wsB}), "worker's workspaces: %v", ws)
	check(t, sameSet(idsOf(ws, "projects"), []string{pA1, pB2}), "worker's projects: %v", idsOf(ws, "projects"))
	check(t, str(find(ws, "projects", "id", pA1), "workspaceId") == wsA && str(find(ws, "projects", "id", pB2), "workspaceId") == wsB, "projects carry their workspace: %v", ws)
	for _, w := range list(ws, "workspaces") {
		check(t, field(w, "owned") == false && str(w, "name") != "", "listed, not owned: %v", w)
		for _, key := range []string{"slotsBought", "slotsUsed", "storageBytes", "storageUsed"} {
			_, ok := w.(J)[key]
			check(t, !ok, "a non-owner learns %s: %v", key, w)
		}
	}
	_ = pB1
	// Whose workspace it is: the owner's name, never their email.
	check(t, str(find(ws, "workspaces", "id", wsA), "ownerName") == a.Name && str(find(ws, "workspaces", "id", wsB), "ownerName") == b.Name, "workspaces name their owners: %v", ws)
	check(t, !strings.Contains(fmt.Sprint(list(ws, "workspaces")), "@example.test"), "a workspace shows its owner's email: %v", ws)

	mine := h.expect(200, "GET", "/workspace", nil, a.cookie).body
	check(t, slices.Equal(idsOf(mine, "workspaces"), []string{wsA}), "a's workspaces: %v", mine)
	w := list(mine, "workspaces")[0]
	check(t, field(w, "owned") == true && num(w, "slotsBought") == 2 && num(w, "slotsUsed") == 2 && num(w, "storageBytes") == gb, "owner's numbers: %v", w)
	_, ok := w.(J)["storageUsed"]
	check(t, ok && num(w, "storageUsed") == 0, "storage used is there, even at 0: %v", w)
	check(t, sameSet(idsOf(mine, "projects"), []string{pA1, pA2}), "a's projects: %v", idsOf(mine, "projects"))
}

// pngOf is a PNG of exactly n bytes.
func pngOf(n int) []byte { return append(slices.Clone(png), make([]byte, n-len(png))...) }

func TestStorage(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := h.newPerson(store.Member)
	ws := h.workspace(owner.Email, "Storage Co", 1, 100)
	p := h.project(owner, "Depot", nil)
	m := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "Frame", "due": "2026-06-01"}, owner.cookie).body, "id")
	task := str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01"}, owner.cookie).body, "id")
	up := func(n int) resp { return h.upload("/tasks/"+task+"/files", "photo.png", pngOf(n), owner.cookie) }

	first := up(60)
	check(t, first.status == 201, "within the allowance: %v", first.body)
	t.Run("an upload past the allowance gives 402 and leaves no file", func(t *testing.T) {
		before := h.filesOnDisk()
		r := up(60)
		check(t, r.status == 402 && message(r) == "Storage is full", "past the allowance: %d %v", r.status, r.body)
		check(t, h.filesOnDisk() == before, "no file left on disk")
		h.pay(ws, 0, 100)
		check(t, up(60).status == 201, "the same upload passes after a storage payment")
	})

	t.Run("everything else keeps working when storage is full", func(t *testing.T) {
		h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "Still writing"}, owner.cookie) // 120 of 200 used
		check(t, up(80).status == 201, "fills it exactly")
		check(t, up(12).status == 402, "full")
		h.expect(201, "POST", "/tasks/"+task+"/notes", J{"body": "Notes still work"}, owner.cookie)
		h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Roof", "due": "2026-05-01"}, owner.cookie)
		h.expect(200, "GET", "/files/"+str(first.body, "id"), nil, owner.cookie)
	})

	t.Run("soft-deleted files count until purged", func(t *testing.T) {
		h.expect(204, "DELETE", "/files/"+str(first.body, "id"), nil, owner.cookie)
		check(t, up(60).status == 402, "a deleted file still takes space")
		if err := h.store.PurgeDeleted(ctx, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		check(t, up(60).status == 201, "purging frees it")
	})

	t.Run("two uploads that together exceed the allowance don't both succeed", func(t *testing.T) {
		h.pay(ws, 0, 100) // 100 free
		before := h.filesOnDisk()
		statuses := make([]int, 2)
		var wg sync.WaitGroup
		for i := range statuses {
			wg.Add(1)
			go func() { defer wg.Done(); statuses[i] = up(60).status }()
		}
		wg.Wait()
		slices.Sort(statuses)
		check(t, slices.Equal(statuses, []int{201, 402}), "one in, one refused: %v", statuses)
		check(t, h.filesOnDisk() == before+1, "only the accepted file is on disk")
	})

	t.Run("the Telegram photo path is refused the same way", func(t *testing.T) {
		code, err := h.store.NewTelegramCode(ctx, owner.ID)
		if err == nil {
			_, err = h.store.LinkTelegram(ctx, code, 77)
		}
		if err != nil {
			t.Fatal(err)
		}
		bot := &telegram.Client{Store: h.store, MaxBytes: 2048, Download: func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(pngOf(60))), nil
		}}
		var photo telegram.Message
		json.Unmarshal([]byte(`{"caption": "Walls, east side", "chat": {"id": 77, "type": "private"}, "photo": [{"file_id": "big", "file_size": 60}]}`), &photo)
		before := h.filesOnDisk()
		check(t, bot.Reply(ctx, photo) == "Storage is full", "telegram reply")
		check(t, h.filesOnDisk() == before, "no file left on disk")
		h.pay(ws, 0, 100)
		check(t, bot.Reply(ctx, photo) == "📷 Added to Walls", "after a payment")
	})
}

// TestSystemWorkspaces: only superadmins reach the workspace and payment
// routes, and nothing changes or deletes a payment.
func TestSystemWorkspaces(t *testing.T) {
	h := newHarness(t)
	root := h.root()
	owner, crew := h.newPerson(store.Member), h.newPerson(store.Member)
	ws := h.workspace(owner.Email, "Owned", 2, gb)
	p := h.project(owner, "Depot", nil)
	h.storeJoin(owner.User, p, crew.User, asManager)

	t.Run("404 for everyone but superadmins", func(t *testing.T) {
		for _, w := range []person{owner, crew} {
			h.expect(404, "GET", "/system/workspaces", nil, w.cookie)
			h.expect(404, "POST", "/system/workspaces", J{"name": "Mine", "owner": w.Email}, w.cookie)
			h.expect(404, "POST", "/system/workspaces/"+ws+"/owner", J{"user": w.Email}, w.cookie)
			h.expect(404, "GET", "/system/workspaces/"+ws+"/payments", nil, w.cookie)
			h.expect(404, "POST", "/system/workspaces/"+ws+"/payments", J{"method": "comp", "slots": 50, "receivedOn": "2026-12-01"}, w.cookie)
		}
	})

	t.Run("a superadmin lists, creates and records", func(t *testing.T) {
		listed := find(h.expect(200, "GET", "/system/workspaces", nil, root).body, "workspaces", "id", ws)
		check(t, str(listed, "ownerEmail") == owner.Email && num(listed, "slotsBought") == 2 && num(listed, "slotsUsed") == 1 &&
			num(listed, "storageBytes") == gb && num(listed, "storageUsed") == 0 && num(listed, "projects") == 1, "listed: %v", listed)
		h.expect(404, "POST", "/system/workspaces", J{"name": "Ghost", "owner": "nobody@example.test"}, root)
		h.expect(400, "POST", "/system/workspaces", J{"name": " ", "owner": crew.Email}, root)
		for _, bad := range []J{
			{"method": "gateway", "slots": 1, "receivedOn": "2026-12-01"},
			{"method": "barter", "slots": 1, "receivedOn": "2026-12-01"},
			{"method": "bank", "currency": "RUPEES", "slots": 1, "receivedOn": "2026-12-01"},
			{"method": "bank", "slots": 1, "receivedOn": "yesterday"},
			{"method": "bank", "receivedOn": "2026-12-01"},
			{"method": "bank", "slots": 1, "receivedOn": "2026-12-01", "provider": "razorpay"},
		} {
			r := h.request("POST", "/system/workspaces/"+ws+"/payments", bad, root)
			check(t, r.status == 400, "%v: %d %v", bad, r.status, r.body)
		}
	})

	t.Run("payments can't be changed or deleted through any route", func(t *testing.T) {
		before := h.expect(200, "GET", "/system/workspaces/"+ws+"/payments", nil, root).body
		payment := str(list(before, "payments")[0], "id")
		for _, method := range []string{"PUT", "PATCH", "DELETE"} {
			for _, path := range []string{"/system/workspaces/" + ws + "/payments/" + payment, "/system/workspaces/" + ws + "/payments", "/system/payments/" + payment, "/admin/payments/" + payment} {
				r := h.request(method, path, J{"slots": 99}, root)
				check(t, r.status == 404 || r.status == 405, "%s %s: %d", method, path, r.status)
			}
		}
		after := h.expect(200, "GET", "/system/workspaces/"+ws+"/payments", nil, root).body
		a, _ := json.Marshal(before)
		b, _ := json.Marshal(after)
		check(t, string(a) == string(b), "payments changed: %s -> %s", a, b)
	})

	t.Run("changing a workspace's owner moves primary ownership of all its projects", func(t *testing.T) {
		archived := h.project(owner, "Old job", nil)
		h.expect(204, "POST", "/projects/"+archived+"/archive", nil, owner.cookie)
		h.expect(404, "POST", "/system/workspaces/"+ws+"/owner", J{"user": "nobody"}, root)
		h.expect(204, "POST", "/system/workspaces/"+ws+"/owner", J{"user": crew.Email}, root)
		view := h.expect(200, "GET", "/workspace?archived=1", nil, crew.cookie).body
		for _, id := range []string{p, archived} {
			project := find(view, "projects", "id", id)
			check(t, str(project, "role") == "owner" && str(project, "primaryOwnerId") == crew.ID, "crew is primary owner: %v", project)
		}
		check(t, field(find(view, "workspaces", "id", ws), "owned") == true, "crew owns the workspace: %v", view)
		mine := h.expect(200, "GET", "/workspace", nil, owner.cookie).body
		check(t, field(find(mine, "workspaces", "id", ws), "owned") == false, "the old owner no longer owns it")
		check(t, roleOf(h, p, owner.ID, crew.cookie) == "owner", "the old owner stays on as a co-owner")
		r := h.request("POST", "/projects", J{"name": "New", "start": "2026-01-01", "end": "2026-12-31"}, owner.cookie)
		check(t, r.status == 403, "the old owner can't use its slots: %d", r.status)
		h.pay(ws, 1, 0)
		h.expect(201, "POST", "/projects", J{"name": "New", "start": "2026-01-01", "end": "2026-12-31"}, crew.cookie)
		h.expect(404, "POST", "/projects/"+p+"/primary-owner", J{"userId": owner.ID}, crew.cookie)
		e := list(h.expect(200, "GET", "/system/audit?limit=1", nil, root).body, "entries")[0]
		check(t, str(e, "action") == "project.create", "latest: %v", e)
		var owners int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'workspace.owner' AND workspace_id = ?`, ws).Scan(&owners)
		check(t, owners == 1, "owner change audited with its workspace: %d", owners)
	})
}

// TestWorkspaceContacts: invite suggestions stay inside the project's workspace.
func TestWorkspaceContacts(t *testing.T) {
	h := newHarness(t)
	a, b := h.newPerson(store.Member), h.newPerson(store.Member)
	insider, outsider := h.newPerson(store.Member), h.newPerson(store.Member)
	h.workspace(a.Email, "A", 2, 0)
	h.workspace(b.Email, "B", 1, 0)
	pA1, pA2, pB := h.project(a, "A1", nil), h.project(a, "A2", nil), h.project(b, "B1", nil)
	h.storeJoin(a.User, pA1, insider.User, seesAllPlans)
	h.storeJoin(b.User, pB, a.User, asManager)
	h.storeJoin(b.User, pB, outsider.User, seesAllPlans)

	var got []string
	for _, c := range list(h.expect(200, "GET", "/contacts?project="+pA2, nil, a.cookie).body, "contacts") {
		got = append(got, str(c, "email"))
	}
	check(t, slices.Equal(got, []string{insider.Email}), "contacts for A2 come only from workspace A: %v", got)
}

// TestAdminPanel: the admin panel is the workspace owner's view of the
// workspaces they own.
func TestAdminPanel(t *testing.T) {
	h := newHarness(t)
	a, b, crew := h.newPerson(store.Member), h.newPerson(store.Member), h.newPerson(store.Member)
	wsA := h.workspace(a.Email, "A", 2, gb)
	h.workspace(b.Email, "B", 1, gb)
	pA, pB := h.project(a, "A1", nil), h.project(b, "B1", nil)
	h.storeJoin(a.User, pA, crew.User, seesAllPlans)
	h.storeJoin(b.User, pB, crew.User, asManager)
	h.expect(200, "PATCH", "/projects/"+pB+"/members/"+crew.ID, J{"role": "owner"}, b.cookie)

	t.Run("404 for anyone who owns no workspace, co-owners too", func(t *testing.T) {
		for _, path := range []string{"/admin/users", "/admin/audit", "/admin/workspaces"} {
			h.expect(404, "GET", path, nil, crew.cookie)
		}
	})

	t.Run("an owner sees only their workspace", func(t *testing.T) {
		var people []string
		for _, u := range list(h.expect(200, "GET", "/admin/users", nil, a.cookie).body, "users") {
			people = append(people, str(u, "username"))
			for _, p := range list(u, "projects") {
				check(t, str(p, "id") == pA, "a project outside the workspace: %v", u)
			}
		}
		check(t, sameSet(people, []string{a.Username, crew.Username}), "people: %v", people)
		for _, e := range list(h.expect(200, "GET", "/admin/audit", nil, a.cookie).body, "entries") {
			check(t, str(e, "projectId") == pA || field(e, "projectId") == nil, "an entry outside the workspace: %v", e)
		}
		actions := []string{}
		for _, e := range list(h.expect(200, "GET", "/admin/audit", nil, a.cookie).body, "entries") {
			actions = append(actions, str(e, "action"))
		}
		check(t, slices.Contains(actions, "payment.record") && slices.Contains(actions, "workspace.create"), "workspace entries: %v", actions)
		wss := list(h.expect(200, "GET", "/admin/workspaces", nil, a.cookie).body, "workspaces")
		check(t, len(wss) == 1 && str(wss[0], "id") == wsA && num(wss[0], "slotsBought") == 2 && num(wss[0], "slotsUsed") == 1, "workspaces: %v", wss)
		payments := list(wss[0], "payments")
		check(t, len(payments) == 1 && num(payments[0], "slots") == 2 && str(payments[0], "method") == "bank", "payment history: %v", payments)
	})

	t.Run("a superadmin sees everything", func(t *testing.T) {
		check(t, len(list(h.expect(200, "GET", "/admin/workspaces", nil, h.root()).body, "workspaces")) == 2, "both workspaces")
	})

	t.Run("a rename or a new location is audited", func(t *testing.T) {
		v := num(find(h.expect(200, "GET", "/workspace", nil, a.cookie).body, "projects", "id", pA), "version")
		h.expect(200, "PATCH", "/projects/"+pA, J{"version": v, "name": "Another job", "location": "Elsewhere"}, a.cookie)
		e := list(h.expect(200, "GET", "/admin/audit?project="+pA+"&limit=1", nil, a.cookie).body, "entries")[0]
		check(t, str(e, "action") == "project.update" && strings.Contains(str(e, "summary"), `"A1"`) && strings.Contains(str(e, "summary"), `"Another job"`) &&
			strings.Contains(str(e, "summary"), "Elsewhere"), "audited: %v", e)
		h.expect(200, "PATCH", "/projects/"+pA, J{"version": v + 1, "stage": "In progress"}, a.cookie)
		e = list(h.expect(200, "GET", "/admin/audit?project="+pA+"&limit=1", nil, a.cookie).body, "entries")[0]
		check(t, str(e, "action") == "project.update", "a stage change adds no entry: %v", e)
		var n int
		h.db.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'project.update'`).Scan(&n)
		check(t, n == 1, "one entry: %d", n)
	})
}

// usage reads a workspace's paid slots, slots used, storage allowance and
// bytes stored straight from the database.
func usage(h *harness, ws string) (bought, used, storage, stored int64) {
	h.t.Helper()
	h.db.R.QueryRow(`SELECT coalesce(sum(slots), 0), coalesce(sum(storage_bytes), 0)::bigint FROM payments WHERE workspace_id = ?`, ws).Scan(&bought, &storage)
	h.db.R.QueryRow(`SELECT slots_used FROM workspaces WHERE id = ?`, ws).Scan(&used)
	h.db.R.QueryRow(`SELECT coalesce(sum(a.size_bytes), 0)::bigint FROM attachments a JOIN projects p ON p.id = a.project_id WHERE p.workspace_id = ?`, ws).Scan(&stored)
	return
}

// taskIn adds a milestone and a task to project p and returns the task.
func taskIn(h *harness, owner person, p string, assignees ...string) string {
	h.t.Helper()
	m := str(h.expect(201, "POST", "/milestones", J{"projectId": p, "name": "M", "due": "2026-06-01"}, owner.cookie).body, "id")
	if assignees == nil {
		assignees = []string{}
	}
	return str(h.expect(201, "POST", "/tasks", J{"projectId": p, "milestoneId": m, "name": "Walls", "due": "2026-05-01", "assigneeUserIds": assignees}, owner.cookie).body, "id")
}

// compPay records a comp payment as the superadmin.
func compPay(h *harness, ws string, body J) resp {
	h.t.Helper()
	body["method"], body["receivedOn"] = "comp", "2026-12-02"
	return h.request("POST", "/system/workspaces/"+ws+"/payments", body, h.root())
}

func lastPaymentAudit(h *harness, ws string) (summary string) {
	h.db.R.QueryRow(`SELECT summary FROM audit_log WHERE action = 'payment.record' AND workspace_id = ? ORDER BY id DESC LIMIT 1`, ws).Scan(&summary)
	return
}

// TestPaymentCorrections: a correction never leaves fewer slots or less
// storage than the workspace already uses, even when several race.
func TestPaymentCorrections(t *testing.T) {
	h := newHarness(t)
	owner := h.newPerson(store.Member)

	t.Run("not below what is used", func(t *testing.T) {
		ws := h.workspace(owner.Email, "Below", 2, 100)
		p := h.project(owner, "One", nil)
		h.project(owner, "Two", nil)
		check(t, h.upload("/tasks/"+taskIn(h, owner, p)+"/files", "a.png", pngOf(60), owner.cookie).status == 201, "upload")
		r := compPay(h, ws, J{"slots": -1})
		check(t, r.status == 400 && strings.Contains(message(r), "2 projects use"), "slots below use: %d %v", r.status, r.body)
		r = compPay(h, ws, J{"storageBytes": -41})
		check(t, r.status == 400 && strings.Contains(message(r), "already stores"), "storage below use: %d %v", r.status, r.body)
		bought, used, storage, stored := usage(h, ws)
		check(t, bought == 2 && used == 2 && storage == 100 && stored == 60, "unchanged: %d %d %d %d", bought, used, storage, stored)
		h.expect(201, "POST", "/system/workspaces/"+ws+"/payments", J{"method": "comp", "storageBytes": -40, "receivedOn": "2026-12-02"}, h.root())
	})

	t.Run("concurrent corrections", func(t *testing.T) {
		root := h.root()
		for round := range 3 {
			ws := h.workspace(owner.Email, "Race "+string(rune('A'+round)), 1, 0)
			var wg sync.WaitGroup
			for range 20 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					h.request("POST", "/system/workspaces/"+ws+"/payments", J{"method": "comp", "slots": -1, "receivedOn": "2026-12-02"}, root)
				}()
			}
			wg.Wait()
			bought, _, _, _ := usage(h, ws)
			check(t, bought == 0, "round %d: sum(slots) = %d", round, bought)
		}
	})
}

// TestPaymentBounds: amounts, slots and storage have bounds; a negative
// amount within them is a refund, audited with its sign.
func TestPaymentBounds(t *testing.T) {
	h := newHarness(t)
	owner := h.newPerson(store.Member)
	ws := h.workspace(owner.Email, "Amounts", 0, 0)
	for _, bad := range []J{
		{"amountMinor": int64(-9223372036854775808), "slots": 5},
		{"amountMinor": int64(store.MaxAmountMinor + 1), "slots": 1},
		{"amountMinor": int64(-store.MaxAmountMinor - 1), "slots": 1},
		{"slots": store.MaxSlots + 1},
		{"slots": -store.MaxSlots - 1},
		{"storageBytes": int64(store.MaxStorageBytes + 1)},
		{"amountMinor": 1.5, "slots": 1},
	} {
		r := compPay(h, ws, bad)
		check(t, r.status == 400, "%v: %d %v", bad, r.status, r.body)
	}
	check(t, lastPaymentAudit(h, ws) == "", "nothing recorded")

	for amount, want := range map[int64]string{-5: "Recorded -0.05 INR", -2500000: "Recorded -25000.00 INR", store.MaxAmountMinor: "Recorded 100000000000.00 INR"} {
		r := compPay(h, ws, J{"amountMinor": amount, "slots": 1})
		summary := lastPaymentAudit(h, ws)
		check(t, r.status == 201 && strings.HasPrefix(summary, want), "%d: %d %q", amount, r.status, summary)
	}
}

// TestSeedDemoWorkspace: the seed only uses a workspace its account owns,
// and always leaves it with a paid slot for each project.
func TestSeedDemoWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("another account's workspace of the same name is left alone", func(t *testing.T) {
		h := newHarness(t)
		h.root()
		client := h.newPerson(store.Member)
		ws := h.workspace(client.Email, "Demo workspace", 1, gb)
		mine := h.project(client, "Riverside Medical Centre", nil)
		if _, err := h.store.SeedDemo(ctx); err != nil {
			t.Fatal(err)
		}
		var projects, survived int64
		h.db.R.QueryRow(`SELECT count(*) FROM projects WHERE workspace_id = ?`, ws).Scan(&projects)
		h.db.R.QueryRow(`SELECT count(*) FROM projects WHERE id = ?`, mine).Scan(&survived)
		bought, used, _, _ := usage(h, ws)
		check(t, projects == 1 && survived == 1 && bought == 1 && used == 1, "client's workspace: %d projects, survived %d, %d paid, %d used", projects, survived, bought, used)
	})

	t.Run("a renamed demo project keeps a paid slot on re-run", func(t *testing.T) {
		h := newHarness(t)
		root := h.root()
		if _, err := h.store.SeedDemo(ctx); err != nil {
			t.Fatal(err)
		}
		var ws string
		h.db.R.QueryRow(`SELECT id FROM workspaces WHERE name = 'Demo workspace'`).Scan(&ws)
		var target J
		for _, p := range list(h.expect(200, "GET", "/workspace", nil, root).body, "projects") {
			if str(p, "workspaceId") == ws && str(p, "name") == "Riverside Medical Centre" {
				target = p.(J)
			}
		}
		h.expect(200, "PATCH", "/projects/"+str(target, "id"), J{"version": num(target, "version"), "name": "Real client job"}, root)
		if _, err := h.store.SeedDemo(ctx); err != nil {
			t.Fatal(err)
		}
		var projects int64
		h.db.R.QueryRow(`SELECT count(*) FROM projects WHERE workspace_id = ?`, ws).Scan(&projects)
		bought, used, _, _ := usage(h, ws)
		check(t, projects == 5 && used == 5 && bought == 5, "after rename + re-seed: %d projects, %d paid, %d used", projects, bought, used)
		if _, err := h.store.SeedDemo(ctx); err != nil {
			t.Fatal(err)
		}
		bought, used, _, _ = usage(h, ws)
		check(t, bought == 5 && used == 5, "a third run pays nothing more: %d paid, %d used", bought, used)
	})
}

// TestSeedCast: `fieldline seed --demo-password` adds a cast of clients, a
// site manager and tradespeople, with their workspaces, payments and work,
// in states the app itself could have produced.
func TestSeedCast(t *testing.T) {
	ctx := context.Background()
	cast := []string{"anita", "vikram", "ravi", "imran", "joseph", "sunita", "deepak", "farah"}
	castList := "'" + strings.Join(cast, "','") + "'"
	seed := func(h *harness) {
		h.t.Helper()
		if _, err := h.store.SeedDemo(ctx); err != nil {
			h.t.Fatal(err)
		}
		if _, err := h.store.SeedCast(ctx, password); err != nil {
			h.t.Fatal(err)
		}
	}
	count := func(h *harness, query string, args ...any) (n int64) {
		h.t.Helper()
		if err := h.db.R.QueryRow(query, args...).Scan(&n); err != nil {
			h.t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	column := func(h *harness, query string, args ...any) []string {
		h.t.Helper()
		rows, err := h.db.R.Query(query, args...)
		if err != nil {
			h.t.Fatal(err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var s string
			rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}

	t.Run("without the flag nothing of the cast is created", func(t *testing.T) {
		h := newHarness(t)
		h.root()
		if _, err := h.store.SeedDemo(ctx); err != nil {
			t.Fatal(err)
		}
		users := count(h, `SELECT count(*) FROM users WHERE email LIKE '%@demo.fieldline.test' OR username IN (`+castList+`)`)
		workspaces := count(h, `SELECT count(*) FROM workspaces WHERE name IN ('Rao Constructions', 'Shah Builders')`)
		check(t, users == 0 && workspaces == 0, "cast without the flag: %d accounts, %d workspaces", users, workspaces)
	})

	t.Run("an unrelated account's workspace of the same name is left alone", func(t *testing.T) {
		h := newHarness(t)
		h.root()
		client := h.newPerson(store.Member)
		ws := h.workspace(client.Email, "Rao Constructions", 1, gb)
		mine := h.project(client, "Rao Residence, Whitefield", nil)
		seed(h)
		seed(h)
		projects := count(h, `SELECT count(*) FROM projects WHERE workspace_id = ?`, ws)
		survived := count(h, `SELECT count(*) FROM projects WHERE id = ? AND primary_owner_id = ?`, mine, client.ID)
		payments := count(h, `SELECT count(*) FROM payments WHERE workspace_id = ?`, ws)
		named := count(h, `SELECT count(*) FROM workspaces WHERE name = 'Rao Constructions'`)
		bought, used, _, _ := usage(h, ws)
		check(t, projects == 1 && survived == 1 && payments == 1 && bought == 1 && used == 1 && named == 2,
			"client's workspace: %d projects, survived %d, %d payments, %d paid, %d used, %d named alike", projects, survived, payments, bought, used, named)
	})

	h := newHarness(t)
	h.root()
	seed(h)
	tables := []string{"users", "workspaces", "payments", "projects", "project_memberships", "milestones", "tasks", "subtasks",
		"task_assignments", "milestone_assignments", "pending_task_assignments", "pending_milestone_assignments", "invitations",
		"notes", "attachments", "task_dependencies", "task_events", "audit_log"}
	counts := func() map[string]int64 {
		out := map[string]int64{}
		for _, table := range tables {
			out[table] = count(h, `SELECT count(*) FROM `+table)
		}
		return out
	}
	first, files := counts(), h.filesOnDisk()
	seed(h)
	t.Run("a second run changes no row counts", func(t *testing.T) {
		second := counts()
		for _, table := range tables {
			check(t, first[table] == second[table], "%s: %d rows, then %d", table, first[table], second[table])
		}
		check(t, h.filesOnDisk() == files && files > 0, "files on disk: %d, then %d", files, h.filesOnDisk())
		check(t, first["users"] == 1+int64(len(cast)), "accounts: %d", first["users"])
	})
	quiet := func(t *testing.T) {
		t.Helper()
		check(t, len(h.notices) == 0 && len(h.mail) == 0, "the seed emitted %d notices and %d emails", len(h.notices), len(h.mail))
	}
	t.Run("no notice or email", quiet)

	cookies := map[string]string{}
	for _, username := range cast {
		cookies[username] = h.signIn(username)
	}
	userID := func(username string) string { return column(h, `SELECT id FROM users WHERE username = ?`, username)[0] }
	projectID := func(name string) string { return column(h, `SELECT id FROM projects WHERE name = ?`, name)[0] }

	t.Run("deepak works for both clients and sees only his projects", func(t *testing.T) {
		ws := h.expect(200, "GET", "/workspace", nil, cookies["deepak"]).body
		var names []string
		for _, w := range list(ws, "workspaces") {
			names = append(names, str(w, "name"))
		}
		check(t, sameSet(names, []string{"Rao Constructions", "Shah Builders"}), "deepak's workspaces: %v", names)
		his := column(h, `SELECT project_id FROM project_memberships WHERE user_id = ?`, userID("deepak"))
		check(t, len(his) == 2 && sameSet(idsOf(ws, "projects"), his), "deepak's projects: %v, member of %v", idsOf(ws, "projects"), his)
	})

	t.Run("a member who sees only their part gets only their tasks", func(t *testing.T) {
		p, deepak := projectID("Rao Residence, Whitefield"), userID("deepak")
		want := column(h, `SELECT t.id FROM tasks t WHERE t.project_id = ? AND (
			EXISTS (SELECT 1 FROM task_assignments a WHERE a.task_id = t.id AND a.user_id = ?)
			OR EXISTS (SELECT 1 FROM milestone_assignments a WHERE a.milestone_id = t.milestone_id AND a.user_id = ?)
			OR EXISTS (SELECT 1 FROM subtasks s WHERE s.task_id = t.id AND s.owner_assignee_id = ?))`, p, deepak, deepak, deepak)
		ws := h.expect(200, "GET", "/workspace", nil, cookies["deepak"]).body
		var got []string
		var blockwork any
		for _, task := range list(ws, "tasks") {
			if str(task, "projectId") == p {
				got = append(got, str(task, "id"))
			}
			if str(task, "name") == "Blockwork, ground floor" {
				blockwork = task
			}
		}
		total := count(h, `SELECT count(*) FROM tasks WHERE project_id = ?`, p)
		check(t, len(want) > 0 && int64(len(want)) < total && sameSet(got, want), "deepak's tasks: got %d, want %d of %d", len(got), len(want), total)
		// Held through his subtask only: he updates it and sees only that subtask.
		var subs int
		for _, s := range list(ws, "subtasks") {
			if str(s, "taskId") == str(blockwork, "id") {
				subs++
			}
		}
		check(t, str(blockwork, "access") == "update" && subs == 1, "blockwork: access %q, %d subtasks", str(blockwork, "access"), subs)
	})

	t.Run("sunita has an open invitation waiting", func(t *testing.T) {
		invs := list(h.expect(200, "GET", "/invitations/mine", nil, cookies["sunita"]).body, "invitations")
		check(t, len(invs) == 1 && str(invs[0], "projectName") == "Andheri Apartment Renovation", "sunita's invitations: %v", invs)
		pending := count(h, `SELECT count(*) FROM invitations i WHERE i.accepted_at IS NULL AND i.revoked_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM users u WHERE u.email = i.email)
			AND EXISTS (SELECT 1 FROM subtasks s WHERE s.owner_assignee_id = i.assignee_id)
			AND EXISTS (SELECT 1 FROM pending_task_assignments a WHERE a.project_id = i.project_id AND a.email = i.email)`)
		check(t, pending == 1, "invitations to an address with no account, holding work: %d", pending)
	})

	t.Run("slots and storage add up", func(t *testing.T) {
		for _, w := range []struct {
			name, owner            string
			slots, used, storageGB int64
			payments               string
		}{{"Rao Constructions", "anita", 2, 2, 5, "bank,bank"}, {"Shah Builders", "vikram", 3, 1, 3, "comp,upi"}} {
			ws := column(h, `SELECT id FROM workspaces WHERE name = ? AND owner_user_id = ?`, w.name, userID(w.owner))
			check(t, len(ws) == 1, "%s: %d workspaces", w.name, len(ws))
			bought, used, storage, stored := usage(h, ws[0])
			projects := count(h, `SELECT count(*) FROM projects WHERE workspace_id = ?`, ws[0])
			methods := strings.Join(column(h, `SELECT method FROM payments WHERE workspace_id = ? ORDER BY method`, ws[0]), ",")
			days := count(h, `SELECT count(DISTINCT received_on) FROM payments WHERE workspace_id = ?`, ws[0])
			check(t, bought == w.slots && used == w.used && projects == used && storage == w.storageGB*gb && stored > 0 && stored < storage && methods == w.payments && days == 2,
				"%s: %d paid, %d used, %d projects, %d of %d bytes, payments %s on %d days", w.name, bought, used, projects, stored, storage, methods, days)
		}
	})

	t.Run("the data obeys the app's rules", func(t *testing.T) {
		const member = `EXISTS (SELECT 1 FROM project_memberships m WHERE m.project_id = %[1]s.project_id AND m.user_id = %[1]s.%[2]s)`
		const openInvite = `EXISTS (SELECT 1 FROM invitations i WHERE i.project_id = %[1]s.project_id AND i.%[2]s = %[1]s.%[3]s AND i.accepted_at IS NULL AND i.revoked_at IS NULL)`
		const latest = `(SELECT e.new FROM task_events e WHERE e.task_id = t.id AND e.kind = '%s' ORDER BY e.at DESC, e.id DESC LIMIT 1)`
		for what, query := range map[string]string{
			"completed_at set exactly for Done tasks": `SELECT count(*) FROM tasks WHERE (status = 'Done') <> (completed_at IS NOT NULL)`,
			"primary owner is the workspace owner, an owner member": `SELECT count(*) FROM projects p JOIN workspaces w ON w.id = p.workspace_id
				WHERE p.primary_owner_id IS DISTINCT FROM w.owner_user_id
				OR NOT EXISTS (SELECT 1 FROM project_memberships m WHERE m.project_id = p.id AND m.user_id = p.primary_owner_id AND m.role = 'owner')`,
			"lead is an owner": `SELECT count(*) FROM projects p WHERE p.lead_user_id IS NOT NULL
				AND NOT EXISTS (SELECT 1 FROM project_memberships m WHERE m.project_id = p.id AND m.user_id = p.lead_user_id AND m.role = 'owner')`,
			"task due rolls up from subtasks":   `SELECT count(*) FROM tasks t WHERE t.due <> coalesce((SELECT max(s.due) FROM subtasks s WHERE s.task_id = t.id), t.due)`,
			"milestone due rolls up from tasks": `SELECT count(*) FROM milestones m WHERE m.due <> coalesce((SELECT max(t.due) FROM tasks t WHERE t.milestone_id = m.id), m.due)`,
			// SeedDemo's City Library has a Complete milestone with a Blocked task.
			"a Complete milestone holds only Done tasks": `SELECT count(*) FROM milestones m JOIN projects p ON p.id = m.project_id
				JOIN workspaces w ON w.id = p.workspace_id WHERE w.name <> 'Demo workspace' AND m.status = 'Complete'
				AND EXISTS (SELECT 1 FROM tasks t WHERE t.milestone_id = m.id AND t.status <> 'Done')`,
			"task assignees are members":      fmt.Sprintf(`SELECT count(*) FROM task_assignments a WHERE NOT `+member, "a", "user_id"),
			"milestone assignees are members": fmt.Sprintf(`SELECT count(*) FROM milestone_assignments a WHERE NOT `+member, "a", "user_id"),
			"subtask owners are members or invited": fmt.Sprintf(`SELECT count(*) FROM subtasks s WHERE s.owner_assignee_id IS NOT NULL
				AND NOT `+fmt.Sprintf(member, "s", "owner_assignee_id")+` AND NOT `+openInvite, "s", "assignee_id", "owner_assignee_id"),
			"pending task work has an open invitation":      fmt.Sprintf(`SELECT count(*) FROM pending_task_assignments a WHERE NOT `+openInvite, "a", "email", "email"),
			"pending milestone work has an open invitation": fmt.Sprintf(`SELECT count(*) FROM pending_milestone_assignments a WHERE NOT `+openInvite, "a", "email", "email"),
			"notes are by people who work on the task": `SELECT count(*) FROM notes n JOIN tasks t ON t.id = n.parent_id WHERE NOT EXISTS (
				SELECT 1 FROM project_memberships m WHERE m.project_id = n.project_id AND m.user_id = n.author_user_id AND (m.role IN ('owner', 'manager')
				OR EXISTS (SELECT 1 FROM task_assignments a WHERE a.task_id = t.id AND a.user_id = m.user_id)
				OR EXISTS (SELECT 1 FROM milestone_assignments a WHERE a.milestone_id = t.milestone_id AND a.user_id = m.user_id)
				OR EXISTS (SELECT 1 FROM subtasks s WHERE s.task_id = t.id AND s.owner_assignee_id = m.user_id)))`,
			"history ends at each task's status":   `SELECT count(*) FROM tasks t WHERE ` + fmt.Sprintf(latest, "status") + ` <> t.status`,
			"history ends at each task's due date": `SELECT count(*) FROM tasks t WHERE ` + fmt.Sprintf(latest, "due") + ` <> t.due`,
			"a Done event is stamped completed_at": `SELECT count(*) FROM task_events e JOIN tasks t ON t.id = e.task_id WHERE e.kind = 'status' AND e.new = 'Done' AND e.at <> t.completed_at`,
			"history is by members of the project": fmt.Sprintf(`SELECT count(*) FROM task_events e WHERE NOT `+member, "e", "user_id"),
		} {
			check(t, count(h, query) == 0, "%s: %d rows break it", what, count(h, query))
		}
		now, weeks := db.Time(time.Now()), db.Time(time.Now().AddDate(0, 0, -22))
		today := time.Now().Format("2006-01-02")
		yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
		check(t, count(h, `SELECT count(*) FROM task_events WHERE at > ? OR at < ?`, now, weeks) == 0, "history outside the last three weeks")
		for _, c := range []struct {
			what  string
			least int64
			n     int64
		}{
			{"status changes", 20, count(h, `SELECT count(*) FROM task_events WHERE kind = 'status'`)},
			{"due date changes", 3, count(h, `SELECT count(*) FROM task_events WHERE kind = 'due'`)},
			{"changes from Telegram", 3, count(h, `SELECT count(*) FROM task_events WHERE via = 'telegram'`)},
			{"tasks done yesterday", 1, count(h, `SELECT count(*) FROM tasks WHERE status = 'Done' AND due = ?`, yesterday)},
			{"tasks due today", 1, count(h, `SELECT count(*) FROM tasks WHERE status <> 'Done' AND due = ?`, today)},
			{"overdue tasks", 3, count(h, `SELECT count(*) FROM tasks WHERE status <> 'Done' AND due < ?`, today)},
			{"tasks waiting on a predecessor", 5, count(h, `SELECT count(*) FROM task_dependencies d JOIN tasks p ON p.id = d.predecessor_task_id WHERE p.status <> 'Done'`)},
			{"assigned milestones", 3, count(h, `SELECT count(*) FROM milestone_assignments`)},
			{"switch pairs among members", 4, count(h, `SELECT count(*) FROM (SELECT DISTINCT sees_all, plans FROM project_memberships WHERE role = 'member') x`)},
		} {
			check(t, c.n >= c.least, "%s: %d, want at least %d", c.what, c.n, c.least)
		}
	})

	t.Run("every persona's screens open", func(t *testing.T) {
		for _, username := range cast {
			for _, path := range []string{"/workspace", "/workspace?archived=1"} {
				projects := list(h.expect(200, "GET", path, nil, cookies[username]).body, "projects")
				check(t, len(projects) > 0, "%s %s: no projects", username, path)
			}
		}
		for _, client := range []string{"anita", "vikram"} {
			h.expect(200, "GET", "/admin/workspaces", nil, cookies[client])
			h.expect(200, "GET", "/admin/audit", nil, cookies[client])
		}
		// A co-owner owns no workspace, so the admin panel isn't his.
		h.expect(404, "GET", "/admin/workspaces", nil, cookies["ravi"])
		h.expect(404, "GET", "/admin/audit", nil, cookies["ravi"])
		for _, p := range column(h, `SELECT project_id FROM project_memberships WHERE user_id = ?`, userID("ravi")) {
			h.expect(200, "GET", "/projects/"+p+"/members", nil, cookies["ravi"])
		}
		var names []string
		for _, w := range list(h.expect(200, "GET", "/system/workspaces", nil, h.root()).body, "workspaces") {
			names = append(names, str(w, "name"))
		}
		check(t, slices.Contains(names, "Rao Constructions") && slices.Contains(names, "Shah Builders"), "System workspaces: %v", names)
	})

	t.Run("still no notice or email", quiet)
}

// TestUploadPrecheck: before bytes are read, an upload is refused only when
// the workspace is already full, so nobody can measure the free storage; the
// exact check runs when the file is recorded and leaves no file behind.
func TestUploadPrecheck(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner, viewer := h.newPerson(store.Member), h.newPerson(store.Member)
	h.workspace(owner.Email, "Probe", 1, 100)
	p := h.project(owner, "Depot", nil)
	h.storeJoin(owner.User, p, viewer.User, partOnly)
	task := taskIn(h, owner, p, viewer.ID)

	t.Run("a declared size reveals nothing", func(t *testing.T) {
		probe := func(size int) resp {
			// A text file is never stored, whatever the answer.
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			part, _ := w.CreateFormFile("file", "x.txt")
			part.Write(bytes.Repeat([]byte("a"), size))
			w.Close()
			req, _ := http.NewRequest("POST", h.origin+"/projects/api/tasks/"+task+"/files", &buf)
			req.Header.Set("Origin", h.origin)
			req.Header.Set("Content-Type", w.FormDataContentType())
			req.Header.Set("Cookie", viewer.cookie)
			return h.send(req)
		}
		for _, size := range []int{10, 99, 100, 101, 5000} {
			r := probe(size)
			check(t, r.status == 400 && message(r) == "Only images and PDF files can be uploaded", "%d bytes: %d %v", size, r.status, r.body)
		}
	})

	t.Run("a chunked upload past the allowance", func(t *testing.T) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		part, _ := w.CreateFormFile("file", "a.png")
		part.Write(pngOf(200))
		w.Close()
		before := h.filesOnDisk()
		req, _ := http.NewRequest("POST", h.origin+"/projects/api/tasks/"+task+"/files", io.MultiReader(&buf))
		req.ContentLength = -1
		req.Header.Set("Origin", h.origin)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Cookie", owner.cookie)
		r := h.send(req)
		check(t, r.status == 402 && h.filesOnDisk() == before, "chunked: %d %v", r.status, r.body)
	})

	t.Run("a Telegram photo with a misdeclared file_size", func(t *testing.T) {
		check(t, h.upload("/tasks/"+task+"/files", "a.png", pngOf(60), owner.cookie).status == 201, "first upload")
		code, err := h.store.NewTelegramCode(ctx, owner.ID)
		if err == nil {
			_, err = h.store.LinkTelegram(ctx, code, 91)
		}
		if err != nil {
			t.Fatal(err)
		}
		bot := &telegram.Client{Store: h.store, MaxBytes: 2048, Download: func(context.Context, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(pngOf(60))), nil
		}}
		var photo telegram.Message
		json.Unmarshal([]byte(`{"caption": "Walls", "chat": {"id": 91, "type": "private"}, "photo": [{"file_id": "x", "file_size": 1}]}`), &photo)
		before := h.filesOnDisk()
		check(t, bot.Reply(ctx, photo) == "Storage is full" && h.filesOnDisk() == before, "telegram")
	})

	t.Run("a full workspace is refused before any bytes are read", func(t *testing.T) {
		check(t, h.upload("/tasks/"+task+"/files", "b.png", pngOf(40), owner.cookie).status == 201, "fill it exactly")
		r := h.upload("/tasks/"+task+"/files", "x.txt", []byte("not an image"), viewer.cookie)
		check(t, r.status == 402 && message(r) == "Storage is full", "full: %d %v", r.status, r.body)
	})

	t.Run("restoring a file when storage is full", func(t *testing.T) {
		id := str(list(h.expect(200, "GET", "/workspace", nil, owner.cookie).body, "files")[0], "id")
		h.expect(204, "DELETE", "/files/"+id, nil, owner.cookie)
		h.expect(204, "POST", "/files/"+id+"/restore", nil, owner.cookie)
	})
}

// TestWorkspaceOwnership: workspace owners are active accounts, and a former
// owner keeps nothing of the workspace but a co-ownership the new owner can
// end.
func TestWorkspaceOwnership(t *testing.T) {
	h := newHarness(t)
	root := h.root()
	a, crew, disabled, other := h.newPerson(store.Member), h.newPerson(store.Member), h.newPerson(store.Member), h.newPerson(store.Member)
	wsA := h.workspace(a.Email, "A", 3, 1000)
	h.workspace(other.Email, "Other", 2, 1000)
	pA, pO := h.project(a, "A1", nil), h.project(other, "O1", nil)

	t.Run("a dead or bad lead domain keeps the slot", func(t *testing.T) {
		_, before, _, _ := usage(h, wsA)
		for _, lead := range []string{"x@gmail.con", "not an email"} {
			r := h.request("POST", "/projects", J{"name": "Lead", "start": "2026-01-01", "end": "2026-12-31", "leadEmail": lead}, a.cookie)
			_, after, _, _ := usage(h, wsA)
			check(t, r.status == 400 && before == after, "%s: %d; slots_used %d -> %d", lead, r.status, before, after)
		}
	})

	t.Run("a task can't move into another workspace's project", func(t *testing.T) {
		h.storeJoin(other.User, pO, a.User, asManager)
		r := h.request("PATCH", "/tasks/"+taskIn(h, a, pA), J{"projectId": pO, "version": 1}, a.cookie)
		check(t, r.status == 400 || r.status == 409, "moved: %d", r.status)
	})

	t.Run("an owner of another workspace sees nothing of it", func(t *testing.T) {
		for _, path := range []string{"/admin/audit?project=" + pA, "/admin/workspaces"} {
			body := h.expect(200, "GET", path, nil, other.cookie).body
			for _, key := range []string{"entries", "workspaces"} {
				for _, e := range list(body, key) {
					check(t, str(e, "projectId") != pA && str(e, "id") != wsA, "%s leaks A: %v", path, e)
				}
			}
		}
		for _, u := range list(h.expect(200, "GET", "/admin/users", nil, other.cookie).body, "users") {
			for _, p := range list(u, "projects") {
				check(t, str(p, "id") != pA, "admin/users leaks A's project: %v", u)
			}
		}
		h.expect(404, "GET", "/system/workspaces/"+wsA+"/payments", nil, other.cookie)
	})

	t.Run("a disabled account can't own a workspace", func(t *testing.T) {
		h.expect(204, "PATCH", "/system/users/"+disabled.ID, J{"disabled": true}, root)
		r := h.request("POST", "/system/workspaces/"+wsA+"/owner", J{"user": disabled.Email}, root)
		check(t, r.status == 400 && message(r) == "That account is disabled", "set owner: %d %v", r.status, r.body)
		r = h.request("POST", "/system/workspaces", J{"name": "Ghost", "owner": disabled.Username}, root)
		check(t, r.status == 400, "create: %d %v", r.status, r.body)
		var primary string
		h.db.R.QueryRow(`SELECT primary_owner_id FROM projects WHERE id = ?`, pA).Scan(&primary)
		check(t, primary == a.ID, "primary owner unchanged: %s", primary)
	})

	t.Run("handing it to a member leaves the former owner out", func(t *testing.T) {
		h.storeJoin(a.User, pA, crew.User, partOnly)
		h.expect(204, "POST", "/system/workspaces/"+wsA+"/owner", J{"user": crew.Email}, root)
		h.expect(204, "POST", "/system/workspaces/"+wsA+"/owner", J{"user": crew.Email}, root) // again is a no-op
		check(t, roleOf(h, pA, crew.ID, crew.cookie) == "owner", "member promoted")
		for _, path := range []string{"/admin/workspaces", "/admin/audit", "/admin/users"} {
			h.expect(404, "GET", path, nil, a.cookie)
		}
		h.expect(409, "PATCH", "/projects/"+pA+"/members/"+crew.ID, J{"role": "member"}, a.cookie)
		h.expect(409, "DELETE", "/projects/"+pA+"/members/"+crew.ID, nil, a.cookie)
		h.expect(403, "POST", "/projects", J{"name": "X", "start": "2026-01-01", "end": "2026-12-31", "workspaceId": wsA}, a.cookie)
		check(t, len(list(h.expect(200, "GET", "/contacts", nil, a.cookie).body, "contacts")) == 0, "former owner contacts")
	})
}

// TestAuditHidesSuperadmins: a workspace owner never learns which superadmin
// acted, as /admin/users hides superadmins from them; superadmins do.
func TestAuditHidesSuperadmins(t *testing.T) {
	h := newHarness(t)
	root := h.root()
	owner, m := h.newPerson(store.Member), h.newPerson(store.Member)
	ws := h.workspace(owner.Email, "Left", 1, 100)
	p := h.project(owner, "Depot", nil)
	var rootID string
	h.db.R.QueryRow(`SELECT recorded_by_user_id FROM payments WHERE workspace_id = ?`, ws).Scan(&rootID)

	payments := list(list(h.expect(200, "GET", "/admin/workspaces", nil, owner.cookie).body, "workspaces")[0], "payments")
	check(t, str(payments[0], "recordedBy") == "", "the owner learns who recorded a payment: %v", payments[0])
	actors := func(path, cookie string) map[string]any {
		out := map[string]any{}
		for _, e := range list(h.expect(200, "GET", path, nil, cookie).body, "entries") {
			out[str(e, "action")] = field(e, "actor")
		}
		return out
	}
	mine := actors("/admin/audit", owner.cookie)
	check(t, mine["payment.record"] == nil && mine["project.create"] != nil, "owner's view: %v", mine)
	check(t, len(actors("/admin/audit?user="+rootID, owner.cookie)) == 0, "the owner can filter by a superadmin")
	all := actors("/admin/audit?project=&user="+rootID, root)
	check(t, all["payment.record"] != nil, "a superadmin sees the actor: %v", all)

	// The admin role and the old owner routes are gone.
	r1 := h.request("POST", "/system/users", J{"email": "adm@example.test", "username": "adm", "name": "Adm", "password": password, "platformRole": "admin"}, root)
	r2 := h.request("PATCH", "/system/users/"+m.ID, J{"platformRole": "admin"}, root)
	r3 := h.request("POST", "/system/projects/"+p+"/owner", J{"user": m.Email}, root)
	r4 := h.request("POST", "/projects/"+p+"/primary-owner", J{"userId": m.ID}, owner.cookie)
	check(t, r1.status == 400 && r2.status == 400 && (r3.status == 404 || r3.status == 405) && (r4.status == 404 || r4.status == 405),
		"admin role: %d %d %d %d", r1.status, r2.status, r3.status, r4.status)
}
