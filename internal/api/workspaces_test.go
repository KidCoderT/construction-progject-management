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
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	h.storeJoin(a.User, pA1, worker.User, store.Editor)
	h.storeJoin(b.User, pB2, worker.User, store.Viewer)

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
	h.storeJoin(owner.User, p, crew.User, store.Manager)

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
	h.storeJoin(a.User, pA1, insider.User, store.Editor)
	h.storeJoin(b.User, pB, a.User, store.Manager)
	h.storeJoin(b.User, pB, outsider.User, store.Editor)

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
	h.storeJoin(a.User, pA, crew.User, store.Editor)
	h.storeJoin(b.User, pB, crew.User, store.Manager)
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

// TestUploadPrecheck: before bytes are read, an upload is refused only when
// the workspace is already full, so nobody can measure the free storage; the
// exact check runs when the file is recorded and leaves no file behind.
func TestUploadPrecheck(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner, viewer := h.newPerson(store.Member), h.newPerson(store.Member)
	h.workspace(owner.Email, "Probe", 1, 100)
	p := h.project(owner, "Depot", nil)
	h.storeJoin(owner.User, p, viewer.User, store.Viewer)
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
		h.storeJoin(other.User, pO, a.User, store.Manager)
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

	t.Run("handing it to a viewer leaves the former owner out", func(t *testing.T) {
		h.storeJoin(a.User, pA, crew.User, store.Viewer)
		h.expect(204, "POST", "/system/workspaces/"+wsA+"/owner", J{"user": crew.Email}, root)
		h.expect(204, "POST", "/system/workspaces/"+wsA+"/owner", J{"user": crew.Email}, root) // again is a no-op
		check(t, roleOf(h, pA, crew.ID, crew.cookie) == "owner", "viewer promoted")
		for _, path := range []string{"/admin/workspaces", "/admin/audit", "/admin/users"} {
			h.expect(404, "GET", path, nil, a.cookie)
		}
		h.expect(409, "PATCH", "/projects/"+pA+"/members/"+crew.ID, J{"role": "viewer"}, a.cookie)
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
