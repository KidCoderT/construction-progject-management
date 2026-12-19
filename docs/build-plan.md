# Build plan

The working plan for taking Fieldline to its first paying client. It replaces
`docs/later/companies-model.md`. Tick a task when its check passes.

`docs/findings.md` records what the planning and review established, and why
each step exists. Nothing is live: the Railway deployment is a demo with test
data.

## Decisions

- **Tenancy.** One app and one database for every client. Each client has a
  workspace.
- **Pricing.** A fixed fee per project, paid once, forever. Archived or active
  makes no difference. Prices are decided last and are never in the code.
- **Payments.** A superadmin records each payment by hand. A payment grants
  project slots, storage, or both. A gateway comes later; the payment row has
  `method = 'gateway'` and provider reference columns reserved.
- **Storage.** Each workspace has a storage allowance. Uploads stop when it is
  full, and only a recorded payment raises it.
- **Projects.** The client creates a project against a slot. Archive and delete
  never return the slot.
- **Roles.** Platform: `superadmin`, `member`. Project: `owner`, `manager`,
  `member`. Viewer, editor and platform admin are removed.
- **Members.** Two switches each: sees the whole project or their part; plans
  their part or only updates it. A member never changes someone else's task.
  "Their part" still shows every milestone name.
- **Co-owners.** Only the workspace owner makes or removes them.
- **Invitations.** Email only for new people; email and Telegram for existing
  accounts. The inviter never sees the link.
- **Database.** PostgreSQL. Plain Postgres only, nothing vendor-specific. The
  dev build uses a local server, the December demo uses a Postgres service in
  the Railway project, and the final database and host are chosen in step 10.
- **Existing data.** Test data. Nothing is migrated.
- **Phone.** One installable web app, phone layout first. No native apps.

## Order

| # | Step | State |
| --- | --- | --- |
| 1 | PostgreSQL | done |
| 2 | Safe invitations | done |
| 3 | Workspaces, payments, slots, storage | done |
| 4 | Members, switches, milestone assignment, task history | done |
| 5 | Phone layout and installable app | done, not yet tried on real phones |
| 6 | Demo on Railway with Postgres (December 2026), done by Tejas | |
| 7 | Reports | next |
| 8 | Telegram reminders and daily report | |
| 9 | AI assistant connection (MCP) | |
| 10 | Launch: final database, host, mail, backups | |

Step 6 deploys whatever is finished by then. It is not a gate for steps 7 to 9.

## How each step is done

1. **Tests first.** Write the step's check as tests that fail on the current
   code. Where `docs/findings.md` names a finding, its repro becomes a test.
2. **Build.** The smallest change that makes them pass.
3. **Verify.** `go vet ./...`, `go test ./... -count=1`, and `npm run build`
   when `web/` changed. Then use the feature in the running app, at 360 px
   wide for anything with a screen.
4. **Attack.** Steps that change who can see or do what (2, 3, 4, 9) get an
   independent review that tries to break them with runs against the code.
5. **Fix.** Each verified finding is fixed with a test, and step 3 is rerun.
6. **Record.** Tick the tasks, update `AGENTS.md` where a rule changed, and
   note anything deferred under Open.

## Step 1: PostgreSQL

The dev build, the tests and CI all run on Postgres. SQLite is removed.

Local server: `scoop install postgresql`, then `pg_ctl start`. Superuser
`postgres`, no password, databases `fieldline` and `fieldline_test`.

- [x] `internal/db`: open with `pgx` through `database/sql`, from
      `DATABASE_URL`. Drop `DATABASE_PATH`, the pragmas and the read pool split.
- [x] `db.Tx` type that wraps `*sql.Tx` and rewrites `?` to `$n`, so the 128
      queries keep their text. Store signatures change from `*sql.Tx` to it.
- [x] Writers take `pg_advisory_xact_lock` at the start of `DB.Tx`. This keeps
      today's one-writer-at-a-time behaviour. Ceiling: one write at a time for
      the whole app; move to per-project locks if writes ever queue.
- [x] One baseline migration for Postgres replacing `0001` to `0007`.
- [x] Fix the SQL that only SQLite accepts (found by running the tests).
- [x] Delete `internal/store/import.go`, the `import` command, `IsLegacy`, and
      Better Auth scrypt verification. No old data is carried.
- [x] `DB.Size` from `pg_database_size`.
- [x] Tests: each test gets its own schema in `TEST_DATABASE_URL`
      (default `postgres://postgres@127.0.0.1:5432/fieldline_test`).
- [x] CI: a Postgres service container in `.github/workflows/ci.yml`.
- [x] `Dockerfile`, `.env.example`, `README.md`, `AGENTS.md`.

**Check.** `go vet ./...` and `go test ./...` pass on Postgres, the server
starts against `fieldline`, and `seed` loads the demo data.

## Step 2: Safe invitations

Closes a hole proven by test: an inviter could open the link himself and become
an owner of another client's project that had invited the same address.

- [x] `internal/store/invitations.go`: stop returning `InviteURL`. The link goes
      out only through `internal/mail`. Remove the "Share the creation link"
      dialog from `web/src`.
- [x] `AcceptInvitation` joins only the token's project, not every open
      invitation for the email.
- [x] Inviting an existing account creates a pending invitation, not a
      membership. `POST /invitations/{id}/accept|decline` for the signed-in
      person. Notice by email and Telegram.
- [x] `GET /invitations/mine`, shown after sign-in.
- [x] Same response to the inviter whether or not the account exists.
- [x] Remove `lastSeenAt` from the people list owners get.
- [x] A lead named by email becomes a co-owner only after accepting.
- [x] Inviting needs a configured mailer: 503 without one.

**Check.** New tests: cross-client takeover, registering another person's
address, probing for an account. All three fail on the code before this step.

**Review.** An independent review proved two more faults, both fixed with
tests in `internal/api/invite_review_test.go`:

- [x] A lead invitation that was declined, revoked or expired left the email
      in `projects.lead`, so accepting any later invitation made that person
      lead. Only the `owner` invitation sets the lead now, and revoking or
      declining clears the pending lead.
- [x] Changing or clearing the lead left the earlier lead's invitation open.
      It is revoked now.
- [x] The decline audit entry named the declining account to the inviter. It
      has no actor now.

## Step 3: Workspaces, payments, slots, storage

```
workspaces  (id, name, owner_user_id, slots_used, created_at)
payments    (id, workspace_id, amount_minor, currency, method, reference, note,
             slots, storage_bytes, received_on, recorded_by_user_id,
             provider, provider_ref, created_at)
projects.workspace_id      NOT NULL
audit_log.workspace_id
```

`payments` is append-only. A mistake is fixed with a correcting row, which may
carry negative `slots` or `storage_bytes`. `method` is one of
`bank | upi | cheque | cash | comp | gateway`.

**Slots.** `CreateProject` runs one statement and fails with 402 when it
changes no row:

```sql
UPDATE workspaces SET slots_used = slots_used + 1
WHERE id = ? AND owner_user_id = ?
  AND slots_used < (SELECT coalesce(sum(slots), 0) FROM payments WHERE workspace_id = ?)
```

**Storage.** A workspace's allowance is `sum(payments.storage_bytes)`. Its use
is `sum(attachments.size_bytes)` across its projects, counting soft-deleted
files until `PurgeDeleted` removes them. `AddAttachment` and `UploadTarget`
refuse with 402 "Storage is full" when `used + new > allowance`. Everything
else keeps working. The check runs inside the write transaction, so two
uploads cannot both squeeze through. Telegram photo uploads get the same
answer as a reply.

Nothing about price is in the code. The superadmin types the amount, the slots
and the storage on each payment.

- [x] Migration `0002` with the tables above.
- [x] `internal/store/workspaces.go`: create workspace, change owner, record
      payment, list payments, usage (`slots`, `storage`).
- [x] `/system/workspaces`, `/system/workspaces/{id}/payments` for superadmins.
- [x] `CreateProject` takes `workspaceId`, uses a slot, sets the workspace
      owner as primary owner. `SetPrimaryOwner` is removed for clients and
      kept for superadmins as a workspace owner change.
- [x] Storage check in `AddAttachment`, `UploadTarget` and the Telegram photo
      path.
- [x] `users.platform_role` loses `admin`. `CanCreateProjects` becomes "owns a
      workspace with a free slot".
- [x] `GET /workspace` groups projects by workspace. A workspace is listed for
      its owner and for anyone in one of its projects.
- [x] `GET /contacts` limited to the same workspace.
- [x] `/admin/*` becomes the workspace owner's view: projects, people, audit,
      payments, slots left, storage used.
- [x] Audit `project.update` when the name or location changes.
- [x] `web/src`: workspace home, "Contact us for your own workspace" message,
      storage bar, "Storage is full" message, System page forms.

**Check.** Tests: no slot gives 402; 40 concurrent creates against 3 slots give
3 projects; a person in two workspaces sees both with only their projects;
an upload past the allowance gives 402 and the same upload passes after a
storage payment; a correcting payment lowers the allowance.

**Review.** An independent review proved seven faults, all fixed with tests
in `internal/api/workspaces_test.go`:

- [x] A correcting payment could take paid slots or storage below what the
      workspace already uses. It is a 400 now.
- [x] The check before an upload's bytes are read revealed the exact free
      storage to anyone who could upload. It now refuses only when the
      workspace is already full; the exact check runs when the file is recorded.
- [x] `seed` could take over another person's workspace named "Demo
      workspace", and a re-run could leave more projects than paid slots.
- [x] Payment amounts, slots and storage had no bounds, and a huge or NaN
      amount on the command line became a large negative number.
- [x] A small negative amount lost its sign in the audit summary.
- [x] The owner's audit view named the superadmin who recorded a payment.
      Superadmin actors are hidden from owners now.
- [x] A disabled account could be made a workspace owner.

## Step 4: Members, switches, milestone assignment, task history

```
project_memberships (…, role owner|manager|member, sees_all, plans)
invitations         (…, role, sees_all, plans)
milestone_assignments         (project_id, milestone_id, user_id, created_at)
pending_milestone_assignments (project_id, milestone_id, email, created_at)
task_events (id, project_id, task_id, user_id, kind status|due, old, new, at, via)
```

- [x] `rolePerms` keyed by role, with member permissions computed from the two
      switches.
- [x] Pending assignee ids come from the invitation row's id, not from a hash
      of the email. Today a member who sees `pending:<sha256(email)>` on a
      subtask can confirm a guessed address offline, and the id is the same in
      every project. Repro: `docs/review-tests/pending_id_test.go.txt`.
- [x] One `mine(userID)` SQL fragment for "their part": assigned tasks, tasks
      under an assigned milestone, tasks holding a subtask they own. Used by
      every read, by `requireWork`, by Telegram and later by reports. A task
      held only through a subtask is theirs to see and update, never to plan.
- [x] `plans` on: create tasks under a milestone that is theirs or already
      holds one of their tasks (the task is assigned to them), and change any
      field of the tasks directly theirs except assignees and milestone. Only
      owners and managers move a task to another milestone. `plans` off:
      status, notes and files only.
- [x] Delete stays with owners and managers.
- [x] Only the workspace owner changes co-owners (`memberChange`).
- [x] `task_events` written in the same transaction as each status or due
      change. `via` is `app | telegram | assistant`.
- [x] `web/src`: two toggles per member, milestone assignee picker.

**Check.** Tests for the four switch combinations, a 403 when a member changes
someone else's task, and a milestone assignee updating every task under it.
They are in `internal/api/members_test.go`; `TestRoles` covers a member who
sees all and plans and one who does neither next to the other roles.

Migration `0003` maps the old roles (editor: member with both switches on;
viewer: both off), gives every invitation a random `assignee_id` and rewrites
subtasks owned by the old hashed ids. The independent attack review (step 4
of "How each step is done") has not run yet.

**Review.** An independent review proved six faults, all fixed with tests in
`internal/api/members_test.go`:

- [x] A planning member who held a task only through one subtask could move
      it under their own milestone and take it over. Holding through a
      subtask now gives update rights only, and members never move tasks.
- [x] A member could delete their own notes and files on a task after losing
      access to it.
- [x] The "can start" notice named a finished task the member could not see.
- [x] Task responses listed dependencies on hidden tasks, and a member could
      link to a hidden task and follow its status through the blocked flag.
- [x] An invitation still granted its role after the inviter was demoted or
      removed. A demotion, removal or leaving now revokes their open
      invitations in that project.
- [x] A co-owner could withdraw the primary owner's lead invitation.

Two reported behaviours are the intended rules and now have tests: a member
changes the status of every subtask under a task that is directly theirs,
and a member who sees only their part can read the files of a milestone that
holds their work.

## Step 5: Phone layout and installable app

Browser side only, so it runs alongside steps 2 to 4.

- [x] Bottom navigation under 760 px. Tables in `web/src/styles.css` become
      stacked cards (they keep `min-width:650px` today). Full-screen dialogs.
      44 px touch targets.
- [x] "My work" as the first screen for members.
- [x] Camera button: `<input type="file" accept="image/*" capture="environment">`.
      Resize on a canvas to about 2000 px JPEG before upload.
- [x] Upload progress and automatic retry.
- [x] `manifest.webmanifest`, icons, a service worker that caches the app shell.
- [x] Offline state on every screen.
- [x] Every later screen is built at 360 px first (a rule in `AGENTS.md`).
- [x] No sideways scroll at 360 px, checked in a browser on every screen.
- [ ] Checked on a real Android phone and a real iPhone.

**Check.** No sideways scroll at 360 px. Checked on a real Android phone and a
real iPhone.

## Step 6: Demo on Railway with Postgres

Tejas does this step himself, once the local version is final. Nothing here
is done from the development machine by anyone else.

- [ ] Push the `deploy` branch and point the Railway service at it. The
      steps are in the README under "On Railway".
- [ ] Add a Postgres service to the Railway project and set `DATABASE_URL` on
      the app service. The server refuses to start without it.
- [ ] Replace `railway.json` with dashboard settings. Railway stops reading it
      on 1 January 2027.
- [ ] `APP_ORIGIN` with `https://`. The server refuses to start on an invalid
      origin.
- [ ] Railway uses the same Telegram bots as the local `.env` (decided 19
      Dec). Two processes cannot poll one bot token, so stop the local server
      while the Railway service runs.
- [ ] Send one invitation email from the Railway service to confirm Gmail
      SMTP works there with the `.env` credentials.
- [x] Go 1.27.5 and Vite 8.4.4, on the `deploy` branch. `go.mod` asks for
      1.27.5, so an older toolchain refuses to build.

**Check.** The demo address serves the app on Postgres with seeded demo data.

## Step 7: Reports

Reads `task_events` from step 4. Every report is filtered by `mine()` for
members.

- [ ] Project status: progress by milestone, late milestones against
      `planned_due`, overdue, blocked, due in 7 days.
- [ ] Daily site report for a date: finished, started, dates moved, notes and
      photos, by person.
- [ ] People: open, overdue, finished in 7 and 30 days.
- [ ] Workspace overview for the workspace owner.
- [ ] Print stylesheet for each report, and CSV export of tasks.

**Check.** Numbers match a hand count on the seeded project, and a member's
report holds nothing outside their part.

## Step 8: Telegram reminders and daily report

```
notification_prefs (user_id, morning_at, lead_days, overdue, milestone_days,
                    report_at, report_channel, …)
reminders          (id, user_id, task_id, note, at, sent_at)
notification_log   (user_id, kind, day)   -- unique; written before sending
```

- [ ] Replace the single 08:00 `SendReminders` with a per-user pass on the
      existing 15-minute tick. Times follow `TZ`.
- [ ] Daily report message, Telegram and email.
- [ ] "Remind me" on a task.
- [ ] `/report` bot command.
- [ ] Notifications screen.

**Check.** Two users with different settings each get their own messages once.

## Step 9: AI assistant connection

- [ ] OAuth 2.1 authorization server in the app: consent page, authorization
      code with PKCE, tokens stored as SHA-256 like sessions, refresh, revoke,
      metadata documents, dynamic client registration and client ID metadata
      documents. Claude's redirect URI is `https://claude.ai/api/mcp/auth_callback`.
- [ ] `/mcp` over Streamable HTTP with `github.com/modelcontextprotocol/go-sdk`.
      Each tool calls the same `Store` method the API uses, as the signed-in
      user.
- [ ] Tools carry `readOnlyHint` or `destructiveHint`. No tool deletes,
      removes people, archives, records payments or uploads files.
- [ ] Paged results. `via = 'assistant'` on audit and task events.
- [ ] Connected assistants list with revoke in Settings.

**Check.** From Claude, a member lists their work and marks a task done, and
gets 403 changing someone else's task.

## Step 10: Launch

- [ ] Choose the final database and host. Move by `pg_dump` and restore.
- [ ] File backups to object storage, and a database restore drill.
- [ ] Disk-full error on upload.
- [ ] Production secrets separate from development.
- [ ] Make the official GitHub repository private.
- [ ] Client terms and a privacy notice: one fee, one project, forever; the
      storage allowance; where data is kept.
- [ ] Clear test data, create the first superadmin and the first workspace.

## Not now

Payment gateway, subscriptions and trials, native apps, offline editing,
WhatsApp, a report builder, cost reports, per-user time zones, other languages.

## Open

- A lead invitation that expires keeps its email in `projects.lead` as a
  label until an owner changes the lead. It grants nothing.
- Migration `0002` deletes every project, because the data was test data.
  The deleted projects' files stay in `FILES_DIR`; clear that folder when
  the database is recreated.
- `seed` adds every other account to the demo projects, so accounts in a
  seeded database can see each other. It is a development tool only.
- The API tests take about a minute, because each test migrates its own
  schema. Cloning a migrated template schema would bring that down.
- Anyone who can upload can still learn roughly how much storage is free by
  uploading files until one is refused. That is inherent to a hard limit.
- A signed-in person who opens a sign-up link lands on the sign-up screen
  with no shortcut to sign in.
- What the December demo must show.
- Step 4: a member's task or subtask in a mutation response (`PATCH /tasks/…`)
  still lists every assignee, as it did for viewers; `GET /workspace` filters
  them. The new pending ids reveal nothing, but the other assignees' ids do
  show.
- Step 4: milestone assignees aren't added to a task's followers, so they
  aren't told when someone else finishes a task or adds a note under their
  milestone. Reminders (step 8) still go only to task assignees.
- Whether crews need a language other than English.- "Your workspace" for an account that owns none is drawn by the UI only;
  there is no workspace row until a superadmin creates one. If every account
  should hold a real, empty workspace from the day it is made, the rules that
  ask "owns a workspace" (the Admin panel, the My work landing, the 403 on
  creating a project) change with it.
- The phone header and the grouped sidebar (19 Dec) were built and tested, but
  not looked at on a screen by me. Tejas checks them in the local app.
