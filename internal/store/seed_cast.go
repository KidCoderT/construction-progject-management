package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

// The demo cast: two construction clients, their site manager and five
// tradespeople, for signing in as each kind of person. SeedCast recognises
// its own data by these usernames (an account that exists is reused as is),
// by the workspace names owned by the clients' accounts, and by the project
// names inside those workspaces. Nothing else is touched.

const castDomain = "demo.fieldline.test"

var castPeople = []struct{ username, name string }{
	{"anita", "Anita Rao"},
	{"vikram", "Vikram Shah"},
	{"ravi", "Ravi Kumar"},
	{"imran", "Imran Sheikh"},
	{"joseph", "Joseph D'Souza"},
	{"sunita", "Sunita Patil"},
	{"deepak", "Deepak Verma"},
	{"farah", "Farah Khan"},
}

type castWorkspace struct {
	name, owner string
	payments    []castPayment
	projects    []castProject
}

type castPayment struct {
	amountMinor          int64
	method, ref, note    string
	slots, storageGB, on int // on: days from today
}

type castProject struct {
	name, location, stage string
	start, end            int    // days from today
	lead                  string // an owner: the workspace owner or a co-owner in members
	manager               string // who plans, moves dates and posts milestone files
	members               map[string]Grant
	invites               []castInvite
	milestones            []castMilestone
}

// castInvite is an open invitation. email is empty for a cast account.
type castInvite struct {
	who, email, by string
	grant          Grant
}

type castMilestone struct {
	name string
	who  []string
	file string
	ts   []castTask
}

// castTask: due is days from today; a Done task was finished on its due day
// (today at the latest). slip records a due date moved that many days later.
type castTask struct {
	name, crew, prio, status string
	due, slip                int
	who, after               []string
	subs                     []castSub
	notes                    []castNote
	file                     string
}

type castSub struct {
	name, who, status string
	due               int
}

type castNote struct {
	who  string
	ago  int
	body string
}

var (
	allPlans  = Grant{Role: MemberRole, SeesAll: true, Plans: true}
	allUpdate = Grant{Role: MemberRole, SeesAll: true}
	partPlans = Grant{Role: MemberRole, Plans: true}
	partOnly  = Grant{Role: MemberRole}
	asManager = Grant{Role: Manager}
	asOwner   = Grant{Role: Owner}
)

var castWorkspaces = []castWorkspace{{
	name: "Rao Constructions", owner: "anita",
	payments: []castPayment{
		{15000000, "bank", "UTR HDFC000123456", "First project, Rao Residence", 1, 2, -95},
		{13500000, "bank", "UTR HDFC000198765", "Second project, Koramangala office", 1, 3, -40},
	},
	projects: []castProject{{
		name: "Rao Residence, Whitefield", location: "Whitefield, Bengaluru", stage: "In progress", start: -90, end: 100,
		lead: "ravi", manager: "ravi",
		members: map[string]Grant{"ravi": asOwner, "imran": allPlans, "joseph": allUpdate, "sunita": partPlans, "deepak": partOnly},
		invites: []castInvite{{who: "suresh", email: "suresh@" + castDomain, by: "ravi", grant: partOnly}},
		milestones: []castMilestone{
			{name: "Foundation", file: "footing-pour.png", ts: []castTask{
				{name: "Site clearing and setting out", crew: "Survey", status: "Done", due: -60, who: []string{"ravi"}},
				{name: "Excavation for footings", crew: "Earthworks", prio: "High", status: "Done", due: -55, who: []string{"ravi"}},
				{name: "PCC bed under footings", crew: "Civil", status: "Done", due: -52},
				{name: "Footing and column reinforcement", crew: "Steel", prio: "Critical", status: "Done", due: -48, after: []string{"Excavation for footings"}},
				{name: "Pour footing concrete", crew: "Concrete", prio: "Critical", status: "Done", due: -45, after: []string{"Footing and column reinforcement"},
					notes: []castNote{{"ravi", -45, "Cube samples taken. 7-day results came back fine."}}},
				{name: "Plinth beam and backfilling", crew: "Civil", status: "Done", due: -38},
				{name: "Anti-termite treatment", crew: "Specialist", status: "Done", due: -36},
			}},
			{name: "Structure", ts: []castTask{
				{name: "Ground floor columns", crew: "Civil", prio: "High", status: "Done", due: -28},
				{name: "First floor slab shuttering", crew: "Formwork", prio: "High", status: "Done", due: -21, who: []string{"deepak"}},
				{name: "First floor slab pour", crew: "Concrete", prio: "Critical", status: "Done", due: -18, after: []string{"First floor slab shuttering", "Conduit in first floor slab", "Sleeves through slab"},
					file:  "first-floor-slab.png",
					notes: []castNote{{"ravi", -18, "Pour done in one go, 38 m³. Curing for 14 days, watering twice a day."}}},
				{name: "First floor columns", crew: "Civil", prio: "High", status: "Done", due: -9},
				{name: "Roof slab shuttering", crew: "Formwork", prio: "High", status: "Done", due: -6, who: []string{"deepak"},
					notes: []castNote{{"deepak", -7, "Props at 2 ft spacing. Ravi sir please check before the pour."}}},
				{name: "Roof slab pour", crew: "Concrete", prio: "Critical", status: "Done", due: -1, after: []string{"Roof slab shuttering", "First floor columns"}},
				{name: "Blockwork, ground floor", crew: "Masonry", status: "In progress", due: 4, who: []string{"suresh"},
					subs: []castSub{{"Outer walls", "suresh", "In progress", 2}, {"Internal partitions", "suresh", "Not started", 4}, {"Lintel shuttering over doors", "deepak", "Not started", 3}}},
				{name: "Blockwork, first floor", crew: "Masonry", due: 12, who: []string{"suresh"}, after: []string{"Blockwork, ground floor"}},
			}},
			{name: "Electrical", who: []string{"imran"}, ts: []castTask{
				{name: "Conduit in first floor slab", crew: "Electrical", prio: "High", status: "Done", due: -19,
					notes: []castNote{{"imran", -19, "Conduits laid and tied before the pour. Checked continuity on every run."}}},
				{name: "Chase walls for ground floor wiring", crew: "Electrical", status: "In progress", due: -2, slip: 3,
					notes: []castNote{{"ravi", -3, "Imran, please finish chasing before the plaster crew comes on Monday."}, {"imran", -2, "Hall and kitchen done. Two bedrooms left."}}},
				{name: "Ground floor wiring", crew: "Electrical", prio: "High", status: "In progress", due: 0,
					subs:  []castSub{{"Lighting circuits", "imran", "Done", -1}, {"Power sockets", "imran", "In progress", 0}, {"Inverter wiring", "ravi", "Not started", 0}},
					notes: []castNote{{"imran", -1, "Sockets done in hall and kitchen. Bedrooms tomorrow."}},
					file:  "ground-floor-db.png"},
				{name: "First floor wiring", crew: "Electrical", due: 14, after: []string{"Blockwork, first floor"}},
				{name: "Distribution board and MCBs", crew: "Electrical", prio: "High", due: 18, after: []string{"Ground floor wiring"}},
				{name: "Earthing pit and lightning arrester", crew: "Electrical", due: 20},
			}},
			{name: "Plumbing", who: []string{"joseph"}, ts: []castTask{
				{name: "Sleeves through slab", crew: "Plumbing", status: "Done", due: -19},
				{name: "Ground floor drainage lines", crew: "Plumbing", prio: "High", status: "Done", due: -8,
					notes: []castNote{{"joseph", -8, "Slope checked at 1 in 40. All joints solvent welded."}}},
				{name: "Concealed water lines, ground floor", crew: "Plumbing", prio: "High", status: "In progress", due: -3,
					subs:  []castSub{{"Kitchen lines", "joseph", "Done", -5}, {"Bathroom lines", "joseph", "In progress", -3}, {"Pressure test", "ravi", "Not started", -3}},
					notes: []castNote{{"joseph", -2, "CPVC fittings short by 12 elbows. Material coming tomorrow morning."}}},
				{name: "Septic tank connection", crew: "Plumbing", prio: "Critical", status: "Blocked", due: 3, slip: 7,
					notes: []castNote{{"joseph", -4, "Waiting for the municipal approval for the sewer connection."}}},
				{name: "Overhead tank and pump", crew: "Plumbing", due: 9},
				{name: "First floor water lines", crew: "Plumbing", due: 15, after: []string{"Blockwork, first floor"}},
			}},
			{name: "Finishes", ts: []castTask{
				{name: "Door frames and shutters", crew: "Carpentry", status: "In progress", due: 6, who: []string{"deepak"},
					notes: []castNote{{"deepak", -2, "Teak frames delivered. Fixing ground floor frames this week."}}},
				{name: "Internal plaster, ground floor", crew: "Plaster", prio: "High", due: 8, who: []string{"ravi"}, after: []string{"Ground floor wiring", "Concealed water lines, ground floor"}},
				{name: "Wall putty and primer, ground floor", crew: "Painting", due: 16, who: []string{"sunita"}, after: []string{"Internal plaster, ground floor"}},
				{name: "Floor tiling, ground floor", crew: "Tiling", prio: "High", due: 20, who: []string{"sunita"}, after: []string{"Internal plaster, ground floor"},
					subs:  []castSub{{"Kitchen and dining", "sunita", "Not started", 18}, {"Bathrooms", "sunita", "Not started", 20}},
					notes: []castNote{{"sunita", -1, "Client chose 600x600 matt vitrified. Ordering 92 boxes with 5% wastage."}}},
				{name: "Bathroom wall tiles", crew: "Tiling", due: 22, who: []string{"sunita"}, after: []string{"Concealed water lines, ground floor"}},
				{name: "Kitchen cabinets", crew: "Carpentry", due: 25, who: []string{"deepak"}, after: []string{"Floor tiling, ground floor"}},
				{name: "Exterior paint", crew: "Painting", due: 35, who: []string{"sunita"}, after: []string{"Wall putty and primer, ground floor"}},
			}},
			{name: "Handover", ts: []castTask{
				{name: "Snag list walkthrough", crew: "Site", due: 80, who: []string{"ravi"}},
				{name: "Final cleaning", crew: "Housekeeping", due: 85},
				{name: "Handover to Anita", crew: "Site", prio: "High", due: 95, who: []string{"ravi"}, after: []string{"Snag list walkthrough"}},
			}},
		},
	}, {
		name: "Koramangala Office Fit-out", location: "Koramangala, Bengaluru", stage: "In progress", start: -35, end: 45,
		lead: "anita", manager: "ravi",
		members: map[string]Grant{"ravi": asManager, "farah": allPlans, "imran": partPlans},
		milestones: []castMilestone{
			{name: "Strip-out and survey", ts: []castTask{
				{name: "Measure up and as-built drawings", crew: "Survey", status: "Done", due: -30, who: []string{"farah"}},
				{name: "Building society work permit", crew: "Admin", prio: "High", status: "Done", due: -28, who: []string{"anita"},
					notes: []castNote{{"anita", -28, "Society NOC received. Work hours 9 to 6 only, no drilling on Sundays."}}},
				{name: "Strip old carpet and ceiling tiles", crew: "Demolition", status: "Done", due: -26},
				{name: "Debris removal", crew: "Demolition", status: "Done", due: -22},
				{name: "Disconnect old AC ducts", crew: "HVAC", status: "Done", due: -24},
				{name: "Fire safety layout approval", crew: "Consultants", prio: "Critical", status: "Done", due: -20, who: []string{"farah"}},
			}},
			{name: "Partitions and ceiling", file: "ceiling-layout.png", ts: []castTask{
				{name: "Gypsum partition framing", crew: "Drywall", prio: "High", status: "Done", due: -12, who: []string{"ravi"}},
				{name: "False ceiling grid", crew: "Ceiling", status: "Done", due: -5, who: []string{"farah"}},
				{name: "Glass partitions for cabins", crew: "Glazing", prio: "High", status: "In progress", due: 3, slip: 4, who: []string{"farah"},
					notes: []castNote{{"farah", -3, "One panel arrived cracked. Supplier is replacing it by Thursday."}}},
				{name: "Ceiling boards", crew: "Ceiling", due: 4, after: []string{"Data cabling, Cat6", "Light fixture wiring"}},
				{name: "Acoustic panels in meeting room", crew: "Ceiling", due: 10, after: []string{"Ceiling boards"}},
				{name: "Partition putty and paint", crew: "Painting", due: 12, after: []string{"Gypsum partition framing"}},
			}},
			{name: "Electrical and data", who: []string{"imran"}, ts: []castTask{
				{name: "Raceways and floor boxes", crew: "Electrical", prio: "High", status: "Done", due: -7},
				{name: "Data cabling, Cat6", crew: "Data", prio: "High", status: "In progress", due: -2,
					subs:  []castSub{{"Workstation drops", "imran", "In progress", -2}, {"Server rack patching", "farah", "Not started", -3}},
					notes: []castNote{{"imran", -2, "84 of 120 drops pulled. Labelling as we go."}}},
				{name: "Light fixture wiring", crew: "Electrical", status: "In progress", due: 0,
					notes: []castNote{{"imran", -1, "Panel lights fitted on the east side. West side needs the grid levelled first."}},
					file:  "panel-lights.png"},
				{name: "UPS and DB installation", crew: "Electrical", prio: "Critical", due: 6, slip: 5},
				{name: "Test and commission circuits", crew: "Electrical", prio: "High", due: 14, after: []string{"UPS and DB installation"}},
				{name: "Access control and CCTV", crew: "Security", due: 16},
			}},
			{name: "Flooring and furniture", ts: []castTask{
				{name: "Pantry plumbing", crew: "Plumbing", prio: "High", status: "Done", due: -1, who: []string{"ravi"},
					notes: []castNote{{"ravi", -1, "Sink and RO point connected. No leaks after an hour."}}},
				{name: "Vinyl flooring in pantry", crew: "Flooring", due: 18, after: []string{"Pantry plumbing"}},
				{name: "Carpet tiles in workstations", crew: "Flooring", due: 20, after: []string{"Ceiling boards"}},
				{name: "Workstation furniture install", crew: "Furniture", prio: "High", due: 25, after: []string{"Carpet tiles in workstations"}},
				{name: "Signage and branding", crew: "Branding", due: 28},
				{name: "Deep cleaning", crew: "Housekeeping", due: 32},
			}},
			{name: "Handover", ts: []castTask{
				{name: "Fire NOC inspection", crew: "Consultants", prio: "Critical", due: 38, who: []string{"farah"}},
				{name: "Snag list", crew: "Site", due: 40, who: []string{"ravi"}},
				{name: "Handover to client", crew: "Site", prio: "High", due: 45, who: []string{"anita"}, after: []string{"Fire NOC inspection", "Snag list"}},
			}},
		},
	}},
}, {
	name: "Shah Builders", owner: "vikram",
	payments: []castPayment{
		{30000000, "upi", "UPI 402177881234", "Three projects, 2 GB", 3, 2, -30},
		{0, "comp", "", "Complimentary 1 GB for site photos", 0, 1, -7},
	},
	projects: []castProject{{
		name: "Andheri Apartment Renovation", location: "Andheri West, Mumbai", stage: "In progress", start: -25, end: 50,
		lead: "vikram", manager: "ravi",
		members: map[string]Grant{"ravi": asManager, "deepak": partPlans, "joseph": partOnly, "farah": allUpdate},
		invites: []castInvite{{who: "sunita", by: "vikram", grant: partPlans}},
		milestones: []castMilestone{
			{name: "Demolition", ts: []castTask{
				{name: "Cover lift lobby and corridor", crew: "Site", status: "Done", due: -22, who: []string{"ravi"}},
				{name: "Remove old bathroom tiles", crew: "Demolition", status: "Done", due: -20},
				{name: "Remove old kitchen tiles", crew: "Demolition", status: "Done", due: -19},
				{name: "Break kitchen platform", crew: "Demolition", status: "Done", due: -18},
				{name: "Debris disposal", crew: "Demolition", status: "Done", due: -15, who: []string{"ravi"},
					notes: []castNote{{"ravi", -16, "Society allows the debris lift only before 10 am."}}},
				{name: "Structural check of beams", crew: "Engineering", prio: "High", status: "Done", due: -14, who: []string{"farah"},
					notes: []castNote{{"farah", -14, "No cracks in the beams. One column near the balcony needs minor repair."}}},
			}},
			{name: "Plumbing and electrical", ts: []castTask{
				{name: "Replace GI pipes with CPVC", crew: "Plumbing", prio: "High", status: "Done", due: -6, who: []string{"joseph"},
					notes: []castNote{{"joseph", -6, "All GI lines out. CPVC done in both bathrooms."}},
					file:  "cpvc-lines.png"},
				{name: "Kitchen plumbing points", crew: "Plumbing", status: "In progress", due: -4, who: []string{"joseph"},
					subs: []castSub{{"Sink point", "joseph", "Done", -6}, {"Water purifier point", "joseph", "In progress", -4}}},
				{name: "New DB and MCBs", crew: "Electrical", status: "Done", due: -1, who: []string{"ravi"}},
				{name: "Rewire bedrooms", crew: "Electrical", prio: "High", status: "In progress", due: 2, slip: 3, who: []string{"ravi"}},
				{name: "Pressure test water lines", crew: "Plumbing", prio: "Critical", due: 0, who: []string{"joseph"}, after: []string{"Replace GI pipes with CPVC", "Kitchen plumbing points"}},
				{name: "Exhaust fan points in bathrooms", crew: "Electrical", due: 4, who: []string{"ravi"}},
			}},
			{name: "Waterproofing and tiling", ts: []castTask{
				{name: "Bathroom waterproofing", crew: "Waterproofing", prio: "Critical", due: 5, after: []string{"Pressure test water lines"}},
				{name: "Pond test, 48 hours", crew: "Waterproofing", prio: "High", due: 8, after: []string{"Bathroom waterproofing"}},
				{name: "Kitchen dado tiles", crew: "Tiling", due: 12, who: []string{"sunita"}, after: []string{"Kitchen plumbing points"}},
				{name: "Bathroom floor and wall tiles", crew: "Tiling", due: 15, who: []string{"sunita"}, after: []string{"Pond test, 48 hours"}},
				{name: "Living room vitrified flooring", crew: "Tiling", prio: "High", due: 18},
				{name: "Grouting and tile cleaning", crew: "Tiling", due: 21, who: []string{"sunita"}, after: []string{"Bathroom floor and wall tiles", "Living room vitrified flooring"}},
			}},
			{name: "Carpentry", who: []string{"deepak"}, ts: []castTask{
				{name: "Modular kitchen measurement", crew: "Carpentry", status: "Done", due: -10,
					notes: []castNote{{"deepak", -10, "Client wants soft-close hinges everywhere. Updated the quote."}}},
				{name: "Master bedroom wardrobe", crew: "Carpentry", status: "In progress", due: 6,
					subs: []castSub{{"Carcass", "deepak", "In progress", 3}, {"Shutters and handles", "deepak", "Not started", 6}}},
				{name: "Main door replacement", crew: "Carpentry", due: 14},
				{name: "Kitchen cabinets install", crew: "Carpentry", prio: "High", due: 20, after: []string{"Kitchen dado tiles"}},
				{name: "TV unit", crew: "Carpentry", due: 24},
				{name: "Shoe rack and crockery unit", crew: "Carpentry", due: 28},
			}},
			{name: "Painting and handover", ts: []castTask{
				{name: "Wall putty, all rooms", crew: "Painting", due: 30, after: []string{"Rewire bedrooms"}},
				{name: "Two coats of emulsion", crew: "Painting", due: 38, after: []string{"Wall putty, all rooms"}},
				{name: "Fix lights and fans", crew: "Electrical", due: 36, who: []string{"ravi"}, after: []string{"Rewire bedrooms"}},
				{name: "Polish main door", crew: "Carpentry", due: 40, after: []string{"Main door replacement"}},
				{name: "Deep cleaning", crew: "Housekeeping", due: 42},
				{name: "Handover to the flat owner", crew: "Site", prio: "High", due: 45, who: []string{"vikram"}, after: []string{"Two coats of emulsion", "Deep cleaning"}},
			}},
		},
	}},
}}

// SeedCast loads the demo cast into the database, alongside SeedDemo's data:
// the accounts (all with password), the clients' workspaces and payments,
// their projects and work. A re-run replaces the cast's projects with fresh
// ones dated from today and leaves one copy of everything. It writes
// directly, as SeedDemo does: no notice, email or Telegram message.
func (s *Store) SeedCast(ctx context.Context, password string) (string, error) {
	if err := auth.ValidatePassword(password); err != nil {
		return "", invalid("%s", err.Error())
	}
	var stale, written []string // attachment files: the last run's, removed after commit; this run's, removed on failure
	created := 0
	err := s.db.Tx(ctx, func(tx db.Tx) error {
		ids, emails := map[string]string{}, map[string]string{}
		for _, p := range castPeople {
			var id, email string
			err := tx.QueryRowContext(ctx, `SELECT id, email FROM users WHERE username = ?`, p.username).Scan(&id, &email)
			if errors.Is(err, sql.ErrNoRows) {
				in := NewUser{Username: p.username, Email: p.username + "@" + castDomain, Name: p.name, Password: password}
				hash, err := in.normalize()
				if err != nil {
					return err
				}
				u, err := createUser(ctx, tx, in, hash)
				if err != nil {
					return fmt.Errorf("demo account %s: %w", p.username, err)
				}
				if err := audit(ctx, tx, "", "", "user.create", "Created %s as %s for the demo", describe(ctx, tx, u.ID), u.PlatformRole); err != nil {
					return err
				}
				id, email, created = u.ID, u.Email, created+1
			} else if err != nil {
				return err
			}
			ids[p.username], emails[p.username] = id, email
		}
		for _, w := range castWorkspaces {
			if err := s.seedCastWorkspace(ctx, tx, w, ids, emails, &stale, &written); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.removeFiles(written)
		return "", err
	}
	s.removeFiles(stale)
	return fmt.Sprintf("Seeded the demo cast (%d new accounts): Rao Constructions (anita) and Shah Builders (vikram). Sign in as anita, vikram, ravi, imran, joseph, sunita, deepak or farah.", created), nil
}

func (s *Store) seedCastWorkspace(ctx context.Context, tx db.Tx, w castWorkspace, ids, emails map[string]string, stale, written *[]string) error {
	ownerID := ids[w.owner]
	var wsID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE name = ? AND owner_user_id = ? ORDER BY created_at, id LIMIT 1`, w.name, ownerID).Scan(&wsID)
	if errors.Is(err, sql.ErrNoRows) {
		// Payments are append-only, so they are recorded once, with the workspace.
		wsID = db.NewID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO workspaces (id, name, owner_user_id, created_at) VALUES (?, ?, ?, ?)`, wsID, w.name, ownerID, seedAt(w.payments[0].on-1, 11)); err != nil {
			return err
		}
		if err := auditWorkspace(ctx, tx, "", wsID, "workspace.create", "Created workspace %q for %s for the demo", w.name, describe(ctx, tx, ownerID)); err != nil {
			return err
		}
		for _, p := range w.payments {
			if _, err := tx.ExecContext(ctx, `INSERT INTO payments (id, workspace_id, amount_minor, currency, method, reference, note, slots, storage_bytes, received_on, created_at)
				VALUES (?, ?, ?, 'INR', ?, ?, ?, ?, ?, ?, ?)`, db.NewID(), wsID, p.amountMinor, p.method, p.ref, p.note, p.slots, int64(p.storageGB)<<30, seedDay(p.on), seedAt(p.on, 16)); err != nil {
				return err
			}
			if err := auditWorkspace(ctx, tx, "", wsID, "payment.record", "Recorded a %s payment for workspace %q: %+d slots, %d GB", p.method, w.name, p.slots, p.storageGB); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	for _, p := range w.projects {
		files, err := list(ctx, tx, scanString, `SELECT a.id FROM attachments a JOIN projects p ON p.id = a.project_id WHERE p.workspace_id = ? AND p.name = ?`, wsID, p.name)
		if err != nil {
			return err
		}
		*stale = append(*stale, files...)
		if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE workspace_id = ? AND name = ?`, wsID, p.name); err != nil {
			return err
		}
	}
	for _, p := range w.projects {
		if err := s.seedCastProject(ctx, tx, wsID, w.owner, p, ids, emails, written); err != nil {
			return fmt.Errorf("demo project %s: %w", p.name, err)
		}
	}
	// As in SeedDemo: the projects take their slots back, and a demo project
	// renamed since the last run keeps its own, paid for if need be.
	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET slots_used = greatest(slots_used, (SELECT count(*) FROM projects WHERE workspace_id = ?)) WHERE id = ?`, wsID, wsID); err != nil {
		return err
	}
	return coverSlots(ctx, tx, wsID, w.name)
}

func (s *Store) seedCastProject(ctx context.Context, tx db.Tx, wsID, ownerName string, p castProject, ids, emails map[string]string, written *[]string) error {
	var err error
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, query, args...)
		}
	}
	projectID, ownerID, created := db.NewID(), ids[ownerName], seedAt(p.start, 9)
	exec(`INSERT INTO projects (id, workspace_id, name, location, lead, lead_user_id, start_date, end_date, stage, created_by_user_id, primary_owner_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?)`, projectID, wsID, p.name, p.location, ids[p.lead], seedDay(p.start), seedDay(p.end), p.stage, ownerID, ownerID, created, created)
	members := map[string]Grant{ownerName: asOwner}
	for who, g := range p.members {
		members[who] = g
	}
	for who, g := range members {
		exec(`INSERT INTO project_memberships (project_id, user_id, role, sees_all, plans, created_at) VALUES (?, ?, ?, ?, ?, ?)`, projectID, ids[who], g.Role, g.SeesAll, g.Plans, created)
	}
	// Invitations sent yesterday, open for the usual week.
	pending := map[string][2]string{} // who: email, assignee id
	sent := time.Now().AddDate(0, 0, -1)
	for _, inv := range p.invites {
		email := cmp.Or(inv.email, emails[inv.who])
		pending[inv.who] = [2]string{email, "pending:" + db.NewID()}
		exec(`INSERT INTO invitations (id, project_id, email, role, sees_all, plans, assignee_id, token_hash, invited_by_user_id, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, db.NewID(), projectID, email, inv.grant.Role, inv.grant.SeesAll, inv.grant.Plans, pending[inv.who][1],
			auth.HashToken(auth.NewToken()), ids[inv.by], db.Time(sent.Add(invitationLifetime)), db.Time(sent))
	}
	unknown := func(who string) {
		if err == nil {
			err = fmt.Errorf("%s is neither a member nor invited", who)
		}
	}
	assign := func(kind, rowID, who string) {
		if _, ok := members[who]; ok {
			exec(`INSERT INTO `+kind+`_assignments (project_id, `+kind+`_id, user_id, created_at) VALUES (?, ?, ?, ?)`, projectID, rowID, ids[who], created)
		} else if inv, ok := pending[who]; ok {
			exec(`INSERT INTO pending_`+kind+`_assignments (project_id, `+kind+`_id, email, created_at) VALUES (?, ?, ?, ?)`, projectID, rowID, inv[0], created)
		} else {
			unknown(who)
		}
	}
	assigneeID := func(who string) string {
		if inv, ok := pending[who]; ok {
			return inv[1]
		}
		if _, ok := members[who]; !ok {
			unknown(who)
		}
		return ids[who]
	}
	// worker is who reports on a task: its first assignee with an account,
	// else its milestone's, else the manager.
	worker := func(lists ...[]string) string {
		for _, l := range lists {
			for _, who := range l {
				if _, ok := members[who]; ok {
					return who
				}
			}
		}
		return p.manager
	}
	file := func(parentType, parentID, name, uploader string) {
		id := db.NewID()
		if err == nil {
			err = os.WriteFile(s.FilePath(id), castPNG, 0o640)
		}
		if err == nil {
			*written = append(*written, id)
		}
		exec(`INSERT INTO attachments (id, project_id, parent_type, parent_id, original_name, mime_type, size_bytes, uploaded_user_id, created_at)
			VALUES (?, ?, ?, ?, ?, 'image/png', ?, ?, ?)`, id, projectID, parentType, parentID, name, len(castPNG), ids[uploader], seedAt(-3, 12))
	}

	const window = -21 // task history covers the last three weeks
	taskIDs := map[string]string{}
	for _, m := range p.milestones {
		milestoneID, due, status := db.NewID(), m.ts[0].due, "Complete"
		for _, t := range m.ts {
			due = max(due, t.due)
			if t.status != "Done" && status == "Complete" {
				status = "Upcoming"
			}
			if t.status != "Done" && t.due < 0 {
				status = "At risk"
			}
		}
		exec(`INSERT INTO milestones (id, project_id, name, due, planned_due, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			milestoneID, projectID, m.name, seedDay(due), seedDay(due), status, created, created)
		for _, who := range m.who {
			assign("milestone", milestoneID, who)
		}
		if m.file != "" {
			file("milestone", milestoneID, m.file, p.manager)
		}
		for _, t := range m.ts {
			taskID, status := db.NewID(), cmp.Or(t.status, "Not started")
			taskIDs[t.name] = taskID
			var completed any
			if status == "Done" {
				completed = seedAt(min(t.due, 0), 17)
			}
			exec(`INSERT INTO tasks (id, project_id, milestone_id, name, owner_label, due, planned_due, status, completed_at, priority, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, taskID, projectID, milestoneID, t.name, t.crew, seedDay(t.due), seedDay(t.due), status, completed, cmp.Or(t.prio, "Normal"), created, created)
			for _, who := range t.who {
				assign("task", taskID, who)
			}
			for _, sub := range t.subs {
				exec(`INSERT INTO subtasks (id, project_id, task_id, name, due, owner_assignee_id, crew_label, status, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, db.NewID(), projectID, taskID, sub.name, seedDay(sub.due), assigneeID(sub.who), t.crew, cmp.Or(sub.status, "Not started"), created, created)
			}
			for i, n := range t.notes {
				exec(`INSERT INTO notes (id, project_id, parent_type, parent_id, body, author_user_id, created_at) VALUES (?, ?, 'task', ?, ?, ?, ?)`,
					db.NewID(), projectID, taskID, n.body, ids[n.who], seedAt(n.ago, 11+i*3))
			}
			who := worker(t.who, m.who)
			if t.file != "" {
				file("task", taskID, t.file, who)
			}

			// History: the status changes of the last three weeks, by the
			// person doing the work; tradespeople finish work from Telegram.
			event := func(by, kind, old, new, at, via string) {
				exec(`INSERT INTO task_events (project_id, task_id, user_id, kind, old, new, at, via) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					projectID, taskID, ids[by], kind, old, new, at, via)
			}
			switch status {
			case "Done":
				day := min(t.due, 0)
				if day-3 >= window {
					event(who, "status", "Not started", "In progress", seedAt(day-3, 9), "app")
				}
				if day >= window {
					via := "app"
					if members[who].Role == MemberRole {
						via = "telegram"
					}
					event(who, "status", "In progress", "Done", completed.(string), via)
				}
			case "In progress", "Blocked":
				start := max(window+3, min(t.due-6, -2))
				event(who, "status", "Not started", "In progress", seedAt(start, 9), "app")
				if status == "Blocked" {
					event(who, "status", "In progress", "Blocked", seedAt(start+1, 15), "app")
				}
			}
			if t.slip > 0 {
				event(p.manager, "due", seedDay(t.due-t.slip), seedDay(t.due), seedAt(max(window+1, min(t.due-t.slip-2, -1)), 18), "app")
			}
		}
	}
	for _, m := range p.milestones {
		for _, t := range m.ts {
			for _, pred := range t.after {
				if taskIDs[pred] == "" && err == nil {
					err = fmt.Errorf("%s waits for unknown task %s", t.name, pred)
				}
				exec(`INSERT INTO task_dependencies (project_id, task_id, predecessor_task_id, created_at) VALUES (?, ?, ?, ?)`, projectID, taskIDs[t.name], taskIDs[pred], created)
			}
		}
	}
	// Roll deadlines up from the subtasks, as edits do; the history above
	// already says who moved which date.
	for _, id := range taskIDs {
		if err == nil {
			err = syncTaskDeadline(ctx, tx, id, nil)
		}
	}
	return err
}

// seedDay is the date offset days from today.
func seedDay(offset int) string { return time.Now().AddDate(0, 0, offset).Format("2006-01-02") }

// seedAt is hour o'clock on the day offset days from today, never later than now.
func seedAt(offset, hour int) string {
	now := time.Now()
	d := now.AddDate(0, 0, offset)
	if t := time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, time.Local); t.Before(now) {
		return db.Time(t)
	}
	return db.Time(now)
}

// castPNG is a small blueprint-blue tile, the stand-in for every site photo.
var castPNG = func() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 48, 32))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{0x1f, 0x5f, 0xbf, 0xff}}, image.Point{}, draw.Src)
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}()
