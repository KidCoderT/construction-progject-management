package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"fieldline/internal/db"
)

var demoProjects = []string{"Riverside Medical Centre", "Harbour Bridge Retrofit", "Northgate Apartments", "City Library Renovation"}

// demoWorkspace holds the demo projects. The seed is the one trusted path
// that writes projects without CreateProject: on its first run it records a
// comp payment that covers them, and a re-run replaces them in their slots.
const demoWorkspace = "Demo workspace"

var png1px, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")

// demoPDF builds a minimal one-page PDF showing text.
func demoPDF(text string) []byte {
	objects := []string{
		"<</Type /Catalog /Pages 2 0 R>>",
		"<</Type /Pages /Kids [3 0 R] /Count 1>>",
		"<</Type /Page /Parent 2 0 R /MediaBox [0 0 420 200] /Contents 4 0 R /Resources <</Font <</F1 5 0 R>>>>>>",
		"", // content stream, filled below
		"<</Type /Font /Subtype /Type1 /BaseFont /Helvetica>>",
	}
	stream := fmt.Sprintf("BT /F1 18 Tf 24 110 Td (%s) Tj ET", text)
	objects[3] = fmt.Sprintf("<</Length %d>>\nstream\n%s\nendstream", len(stream), stream)
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, body := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<</Size %d /Root 1 0 R>>\nstartxref\n%d\n%%%%EOF", len(objects)+1, xref)
	return []byte(b.String())
}

type seedTask struct {
	ms, name, crew string
	due            int
	status, prio   string
	assign         []string // "owner", "planner", "crew"
	preds          []string // names of earlier tasks
	doneAgo        int
}

// SeedDemo replaces the demo projects in the demo workspace with fresh demo
// data. The workspace is the one named demoWorkspace that the first active
// superadmin owns, created on the first run; they own the projects. Other
// projects and workspaces are left alone.
func (s *Store) SeedDemo(ctx context.Context) (string, error) {
	day := func(offset int) string { return time.Now().AddDate(0, 0, offset).Format("2006-01-02") }
	stamp := func(offset int) string { return db.Time(time.Now().AddDate(0, 0, offset)) }
	var owner string
	var stale []string // the last run's files, removed once their rows are gone
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		// The demo cast (SeedCast) has its own projects; it never fills these.
		users, err := list(ctx, tx, scanPair, `SELECT id, username FROM users WHERE disabled_at IS NULL AND email NOT LIKE ?
			ORDER BY platform_role = 'superadmin' DESC, created_at, id`, "%@"+castDomain)
		if err != nil {
			return err
		}
		if len(users) == 0 {
			return fmt.Errorf("no accounts yet; run: fieldline user create <username> <email>")
		}
		// Only a workspace the seeding account owns: a client may name theirs
		// "Demo workspace" too.
		var workspaceID string
		err = tx.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE name = ? AND owner_user_id = ? ORDER BY created_at, id LIMIT 1`, demoWorkspace, users[0][0]).Scan(&workspaceID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = nil
		owner = users[0][1]
		// The planner is a member who sees the whole project and plans their
		// part; the crew member sees and updates only their part.
		people := map[string]string{"owner": users[0][0]}
		if len(users) > 1 {
			people["planner"] = users[1][0]
		}
		if len(users) > 2 {
			people["crew"] = users[2][0]
		}
		planner, crew := Grant{Role: MemberRole, SeesAll: true, Plans: true}, Grant{Role: MemberRole}
		if workspaceID == "" {
			workspaceID = db.NewID()
			if _, err := tx.ExecContext(ctx, `INSERT INTO workspaces (id, name, owner_user_id, created_at) VALUES (?, ?, ?, ?)`, workspaceID, demoWorkspace, people["owner"], db.Now()); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO payments (id, workspace_id, currency, method, note, slots, storage_bytes, received_on, created_at)
				VALUES (?, ?, 'INR', 'comp', 'Demo data', ?, ?, ?, ?)`, db.NewID(), workspaceID, len(demoProjects), 1<<30, day(0), db.Now()); err != nil {
				return err
			}
			if err := auditWorkspace(ctx, tx, "", workspaceID, "workspace.create", "Created workspace %q for the demo data", demoWorkspace); err != nil {
				return err
			}
		}

		for _, name := range demoProjects {
			files, err := list(ctx, tx, scanString, `SELECT a.id FROM attachments a JOIN projects p ON p.id = a.project_id WHERE p.name = ? AND p.workspace_id = ?`, name, workspaceID)
			if err != nil {
				return err
			}
			stale = append(stale, files...)
			if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE name = ? AND workspace_id = ?`, name, workspaceID); err != nil {
				return err
			}
		}
		exec := func(query string, args ...any) {
			if err == nil {
				_, err = tx.ExecContext(ctx, query, args...)
			}
		}
		now := db.Now()
		file := func(projectID, parentType, parentID, name, mimeType string, data []byte) {
			id := db.NewID()
			if err == nil {
				err = os.WriteFile(s.FilePath(id), data, 0o640)
			}
			exec(`INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, projectID, parentType, parentID, name, mimeType, len(data), people["owner"], now)
		}
		note := func(projectID, parentType, parentID, body string) {
			exec(`INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				db.NewID(), projectID, parentType, parentID, body, people["owner"], now)
		}
		project := func(name, location, lead string, start, end int, stage string, members map[string]Grant) string {
			id := db.NewID()
			exec(`INSERT INTO projects (id, workspace_id, name, location, lead, start_date, end_date, stage, created_by_user_id, primary_owner_id, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, workspaceID, name, location, lead, day(start), day(end), stage, people["owner"], people["owner"], now, now)
			exec(`INSERT INTO project_memberships (project_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`, id, people["owner"], now)
			for who, g := range members {
				if people[who] != "" {
					exec(`INSERT INTO project_memberships (project_id, user_id, role, sees_all, plans, created_at) VALUES (?, ?, ?, ?, ?, ?)`, id, people[who], g.Role, g.SeesAll, g.Plans, now)
				}
			}
			return id
		}
		milestones := func(projectID string, list ...[3]any) map[string]string {
			ids := map[string]string{}
			for _, m := range list {
				id, due := db.NewID(), day(m[1].(int))
				ids[m[0].(string)] = id
				exec(`INSERT INTO milestones (id, project_id, name, due, planned_due, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					id, projectID, m[0], due, due, m[2], now, now)
			}
			return ids
		}
		tasks := func(projectID string, ms map[string]string, list ...seedTask) map[string]string {
			ids := map[string]string{}
			for _, t := range list {
				id, due := db.NewID(), day(t.due)
				ids[t.name] = id
				var completed any
				if t.status == "Done" {
					completed = stamp(t.doneAgo)
				}
				exec(`INSERT INTO tasks (id, project_id, milestone_id, name, owner_label, due, planned_due, status, completed_at, priority, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, projectID, ms[t.ms], t.name, t.crew, due, due, t.status, completed, t.prio, now, now)
				for _, who := range t.assign {
					if people[who] != "" {
						exec(`INSERT INTO task_assignments (project_id, task_id, user_id, created_at) VALUES (?, ?, ?, ?)`, projectID, id, people[who], now)
					}
				}
				for _, pred := range t.preds {
					exec(`INSERT INTO task_dependencies (project_id, task_id, predecessor_task_id, created_at) VALUES (?, ?, ?, ?)`, projectID, id, ids[pred], now)
				}
			}
			return ids
		}
		subtask := func(projectID, taskID, name string, due int, who, crew, status string) string {
			id := db.NewID()
			owner := people[who]
			if owner == "" {
				owner = people["owner"]
			}
			exec(`INSERT INTO subtasks (id, project_id, task_id, name, due, owner_assignee_id, crew_label, status, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, projectID, taskID, name, day(due), owner, crew, status, now, now)
			return id
		}

		// Riverside Medical Centre
		p1 := project("Riverside Medical Centre", "Lagos", "Eng. Ada", -60, 120, "In progress", map[string]Grant{"planner": planner})
		m1 := milestones(p1, [3]any{"Site preparation", -35, "Complete"}, [3]any{"Foundation", 5, "At risk"}, [3]any{"Structure", 45, "Upcoming"}, [3]any{"Handover", 105, "Upcoming"})
		t1 := tasks(p1, m1,
			seedTask{ms: "Site preparation", name: "Clear and level site", crew: "Earthworks", due: -36, status: "Done", prio: "Critical", assign: []string{"owner"}, doneAgo: -33},
			seedTask{ms: "Site preparation", name: "Set up site office", crew: "Logistics", due: -32, status: "Done", prio: "Normal", doneAgo: -30},
			seedTask{ms: "Site preparation", name: "Site safety induction", crew: "HSE", due: -30, status: "Done", prio: "High", doneAgo: -28},
			seedTask{ms: "Foundation", name: "Excavate footings", crew: "Earthworks", due: 8, status: "In progress", prio: "Critical", assign: []string{"owner", "planner"}},
			seedTask{ms: "Foundation", name: "Pour foundation concrete", crew: "Concrete", due: 12, status: "Blocked", prio: "High", preds: []string{"Excavate footings"}},
			seedTask{ms: "Foundation", name: "Apply tanking / waterproofing", crew: "Waterproofing", due: 16, status: "Not started", prio: "Normal", preds: []string{"Pour foundation concrete"}},
			seedTask{ms: "Structure", name: "Erect structural columns", crew: "Steel", due: 45, status: "Not started", prio: "High"},
			seedTask{ms: "Structure", name: "Beam formwork", crew: "Formwork", due: 50, status: "Not started", prio: "Normal"},
			seedTask{ms: "Structure", name: "Roof slab pour", crew: "Concrete", due: 58, status: "Not started", prio: "Critical", preds: []string{"Erect structural columns", "Beam formwork"}},
			seedTask{ms: "Handover", name: "Compile snag list", crew: "Handover", due: 100, status: "Not started", prio: "Normal"},
			seedTask{ms: "Handover", name: "Final inspection", crew: "Handover", due: 105, status: "Not started", prio: "High", preds: []string{"Compile snag list"}},
		)
		excavate := t1["Excavate footings"]
		subtask(p1, excavate, "Mark out grid lines", -4, "owner", "Survey", "Done")
		machine := subtask(p1, excavate, "Machine excavation", 4, "planner", "Earthworks", "In progress")
		subtask(p1, excavate, "Hand-dig service trenches", 8, "owner", "Groundworks", "Not started")
		note(p1, "task", excavate, "Ground water encountered at 2.1m — pump installed and running.")
		note(p1, "task", excavate, "Engineer sign-off required before pouring concrete.")
		note(p1, "task", t1["Pour foundation concrete"], "Concrete supplier confirmed for 07:00; book pump truck.")
		note(p1, "subtask", machine, "Pump running overnight; supervisor on site.")
		note(p1, "task", t1["Roof slab pour"], "Confirm crane availability for the roof slab pour.")
		file(p1, "task", excavate, "riverside-site-plan.png", "image/png", png1px)
		file(p1, "milestone", m1["Foundation"], "foundation-details.pdf", "application/pdf", demoPDF("Foundation details"))
		file(p1, "task", t1["Roof slab pour"], "roof-slab-notes.txt", "text/plain", []byte("Roof slab pour notes\n- 120m3 C35/45\n- Cure 7 days\n"))

		// Harbour Bridge Retrofit
		p2 := project("Harbour Bridge Retrofit", "Port", "M. Okoro", -90, 80, "In progress", map[string]Grant{"crew": crew})
		m2 := milestones(p2, [3]any{"Survey & design", -70, "Complete"}, [3]any{"Deck repairs", 20, "At risk"}, [3]any{"Cable replacement", 65, "Upcoming"})
		jointsAssignee := "crew"
		if people["crew"] == "" {
			jointsAssignee = "owner"
		}
		// The crew member has the cable replacement: every task under it is theirs.
		if people["crew"] != "" {
			exec(`INSERT INTO milestone_assignments (project_id, milestone_id, user_id, created_at) VALUES (?, ?, ?, ?)`, p2, m2["Cable replacement"], people["crew"], now)
		}
		t2 := tasks(p2, m2,
			seedTask{ms: "Survey & design", name: "Topographic survey", crew: "Survey", due: -62, status: "Done", prio: "Normal", doneAgo: -60},
			seedTask{ms: "Survey & design", name: "Load assessment", crew: "Engineering", due: -58, status: "Done", prio: "High", doneAgo: -55},
			seedTask{ms: "Deck repairs", name: "Replace expansion joints", crew: "Bridge crew", due: 18, status: "In progress", prio: "Critical", assign: []string{jointsAssignee}},
			seedTask{ms: "Deck repairs", name: "Repaint steelwork", crew: "Painters", due: 24, status: "Not started", prio: "High", preds: []string{"Replace expansion joints"}},
			seedTask{ms: "Deck repairs", name: "Deck resurfacing", crew: "Roadworks", due: 30, status: "Blocked", prio: "Normal", preds: []string{"Replace expansion joints"}},
			seedTask{ms: "Cable replacement", name: "Order stay cables", crew: "Procurement", due: 40, status: "In progress", prio: "High"},
			seedTask{ms: "Cable replacement", name: "Install stay cables", crew: "Cable crew", due: 60, status: "Not started", prio: "Critical", preds: []string{"Order stay cables"}},
		)
		joints := t2["Replace expansion joints"]
		note(p2, "task", joints, "Night-works permit approved for lane closures.")
		note(p2, "task", joints, "Two joints already replaced; four remaining.")
		file(p2, "milestone", m2["Deck repairs"], "deck-repair-method.pdf", "application/pdf", demoPDF("Deck repair method statement"))
		file(p2, "task", joints, "bridge-joint-photo.png", "image/png", png1px)

		// Northgate Apartments
		northgateGuest := map[string]Grant{"crew": crew}
		if people["crew"] == "" {
			northgateGuest = map[string]Grant{"planner": crew}
		}
		p3 := project("Northgate Apartments", "Northgate", "S. Patel", 10, 300, "Planning", northgateGuest)
		m3 := milestones(p3, [3]any{"Planning & permits", 15, "Upcoming"}, [3]any{"Groundworks", 75, "Upcoming"})
		t3 := tasks(p3, m3,
			seedTask{ms: "Planning & permits", name: "Submit planning application", crew: "Consultants", due: 12, status: "Not started", prio: "High", assign: []string{"crew"}},
			seedTask{ms: "Planning & permits", name: "Geotechnical survey", crew: "Survey", due: 18, status: "Not started", prio: "Normal"},
			seedTask{ms: "Planning & permits", name: "Appoint main contractor", crew: "Procurement", due: 30, status: "Not started", prio: "High", preds: []string{"Submit planning application"}},
			seedTask{ms: "Groundworks", name: "Piling works", crew: "Groundworks", due: 75, status: "Not started", prio: "Critical", preds: []string{"Submit planning application"}},
		)
		planning := t3["Submit planning application"]
		note(p3, "task", planning, "Awaiting heritage impact report before submission.")
		file(p3, "task", planning, "planning-application.txt", "text/plain", []byte("Planning application draft\n"))

		// City Library Renovation
		p4 := project("City Library Renovation", "City Centre", "L. Chen", -120, -10, "On hold", map[string]Grant{"crew": crew})
		m4 := milestones(p4, [3]any{"Strip-out", -95, "Complete"}, [3]any{"Fit-out", -15, "Complete"})
		t4 := tasks(p4, m4,
			seedTask{ms: "Strip-out", name: "Strip out shelving", crew: "Demolition", due: -97, status: "Done", prio: "Normal", doneAgo: -90},
			seedTask{ms: "Strip-out", name: "Asbestos survey & removal", crew: "Specialist", due: -88, status: "Done", prio: "Critical", doneAgo: -85},
			seedTask{ms: "Fit-out", name: "Install raised flooring", crew: "Fit-out", due: -32, status: "Done", prio: "Normal", doneAgo: -30},
			seedTask{ms: "Fit-out", name: "Install new shelving", crew: "Joinery", due: -20, status: "Done", prio: "High", doneAgo: -18},
			seedTask{ms: "Fit-out", name: "Install signage", crew: "Fit-out", due: -5, status: "Blocked", prio: "Normal", assign: []string{"crew"}},
		)
		note(p4, "task", t4["Install signage"], "Signage artwork pending client approval.")
		file(p4, "task", t4["Install signage"], "signage-layout.png", "image/png", png1px)
		if err != nil {
			return err
		}

		// A re-run puts the demo projects back in the slots they had. A demo
		// project renamed since then keeps its slot, so the seed pays for any
		// project the slots no longer cover.
		exec(`UPDATE workspaces SET slots_used = greatest(slots_used, (SELECT count(*) FROM projects WHERE workspace_id = ?)) WHERE id = ?`, workspaceID, workspaceID)
		if err == nil {
			err = coverSlots(ctx, tx, workspaceID, demoWorkspace)
		}
		if err != nil {
			return err
		}

		// Roll deadlines up from children, exactly as edits do.
		taskIDs, err := list(ctx, tx, scanString, `SELECT id FROM tasks`)
		for _, id := range taskIDs {
			if err == nil {
				err = syncTaskDeadline(ctx, tx, id, nil) // the demo data has no history
			}
		}
		return err
	})
	if err != nil {
		return "", err
	}
	s.removeFiles(stale)
	return fmt.Sprintf("Seeded %d demo projects in %q, owned by %q.", len(demoProjects), demoWorkspace, owner), nil
}

// coverSlots records a comp payment for any project the workspace's paid
// slots no longer cover, after a seed counted its projects in slots_used.
func coverSlots(ctx context.Context, tx db.Tx, workspaceID, name string) error {
	topUp := `INSERT INTO payments (id, workspace_id, currency, method, note, slots, storage_bytes, received_on, created_at)
		SELECT ?, w.id, 'INR', 'comp', 'Demo data', w.slots_used - paid.slots, 0, ?, ? FROM workspaces w,
			(SELECT coalesce(sum(slots), 0) AS slots FROM payments WHERE workspace_id = ?) paid
		WHERE w.id = ? AND w.slots_used > paid.slots`
	paid, err := changed(tx.ExecContext(ctx, topUp, db.NewID(), time.Now().Format("2006-01-02"), db.Now(), workspaceID, workspaceID))
	if err != nil || !paid {
		return err
	}
	return auditWorkspace(ctx, tx, "", workspaceID, "payment.record", "Recorded a comp payment for workspace %q to cover the demo projects", name)
}
