# AGENTS.md

Fieldline is a small construction project tracker. It has two parts:

- **Backend.** One Go binary that serves the API, the embedded Vite build and
  uploaded files, backed by one PostgreSQL database.
- **Frontend.** Vanilla JS, built with Vite.

The browser only talks to the same-origin server under `/projects/api/`.

## Toolchain

- **Go.** The version is in `go.mod`.
  - The database driver is `github.com/jackc/pgx/v5/stdlib`, which is pure Go.
    There is **no cgo**: no gcc, and no `-race`.
  - Data access is hand-written `database/sql`. There is no ORM and no sqlc.
- **PostgreSQL.** Locally on `127.0.0.1:5432`, superuser `postgres` with no
  password, databases `fieldline` (dev) and `fieldline_test` (tests). The
  server reads `DATABASE_URL`.
- **Node 22+.** Used for Vite only. `package.json` has a single dev dependency.
  - `package-lock.json` is the lockfile, so use `npm`.
  - The old pnpm/corepack shim on this machine is broken.

## Commands

- `go run ./cmd/fieldline` starts the server on `HOST:PORT`, default
  `127.0.0.1:3000`. Config comes from the environment or `.env`; see
  `.env.example`.
- `go run ./cmd/fieldline migrate`. The server refuses to start while
  migrations are pending.
- `go run ./cmd/fieldline user create [--superadmin] [--name N] <username> <email>`
  makes a member, or a superadmin with `--superadmin`.
  - The first account is always a superadmin.
  - It prompts for the password, or reads it from stdin when piped.
- `go run ./cmd/fieldline user reset-password <username|email>`.
- `go run ./cmd/fieldline workspace create <name> <username|email>`,
  `workspace set-owner <workspace> <username|email>` and
  `workspace pay <workspace> --slots N --storage-gb N [--amount A] [--currency C]
  [--method M] [--reference R] [--note N] [--received YYYY-MM-DD]` do from the
  command line what the System page does (workspace by id or exact name;
  `--amount` in major units, `--method` defaults to `comp`).
  `workspace set-owner` is the recovery path when a client's owner leaves.
- `go run ./cmd/fieldline seed` loads demo data. It is re-runnable and replaces
  only the demo projects in the "Demo workspace" that the first superadmin
  owns (never another account's workspace of that name), creating it on the
  first run. `comp` payments keep its paid slots at least `slots_used`. It
  also removes the files of the projects it replaces.
- `go run ./cmd/fieldline seed --demo-password <password>` also loads the
  demo cast (`internal/store/seed_cast.go`), with every new account on that
  password:
  - The accounts are `anita` and `vikram` (clients), `ravi` (site manager),
    and `imran`, `joseph`, `sunita`, `deepak` and `farah` (tradespeople, every
    combination of switches between them), at `@demo.fieldline.test`.
  - Anita's "Rao Constructions" holds two projects and Vikram's "Shah
    Builders" one, with payments, tasks dated from the day of the run, notes,
    `task_events` history, small PNG files and two open invitations.
  - It knows its own data by those usernames, which are reused unchanged if
    they exist, by the workspace names their owners hold, and by the project
    names in those workspaces. A re-run replaces those projects and touches
    nothing else.
  - It writes directly, so it sends no notice, email or Telegram message.
    The plain seed never draws its demo people from `@demo.fieldline.test`
    accounts.
  - The invitations expire a week after the run, so re-run it to bring the
    invitation banner back.
- `go run ./cmd/fieldline mail test <address>` sends one email to check the
  Gmail credentials.
- `go run ./cmd/fieldline telegram connect-ops` links the developer's chat to
  the ops bot (saved in the `settings` table).
- `npm run dev:web` starts Vite on **5173, with `strictPort`**. Kill any earlier
  Vite first. It proxies `/projects/api` to `127.0.0.1:3000`.
- `npm run build` writes `web/dist/`. **Run it before `go build`**, because the
  UI is embedded with `//go:embed`.
  - A Vite plugin re-creates `web/dist/.gitkeep`, so the binary still builds on
    a clean checkout.
  - Another plugin turns `web/sw.js` into `web/dist/sw.js`, filling in this
    build's hashed assets and a version hash, so every build is a new service
    worker. `web/public/` (manifest, icons) is copied as is. The worker is
    registered only in the built app, never under `npm run dev:web`.
  - Without a build, `/projects/` returns 503.
- `go test ./...` runs in-process API parity tests, plus auth tests. Each API
  test creates its own schema in `TEST_DATABASE_URL` (default
  `postgres://postgres@127.0.0.1:5432/fieldline_test?sslmode=disable`),
  migrates it and drops it afterwards. An unreachable database fails the test;
  it never skips.
- `go vet ./...`, `gofmt -l .`

## Layout

- `cmd/fieldline`: the CLI and config loading.
- `internal/db`: the connection and migrations.
  - One pool. Queries are written with `?`; `db.DB` and `db.Tx` rewrite them
    to `$1..$n` (outside single-quoted literals). Store functions take `db.Tx`.
  - `DB.Tx` takes `pg_advisory_xact_lock` first, so one write transaction
    runs at a time across the app. `DB.Read` is a read-only repeatable-read
    snapshot.
  - Migrations are embedded from `internal/db/migrations/*.sql` and recorded in
    `schema_migrations`.
- `internal/store`: every query and business rule. Errors are `*store.Error{Status, Msg}`.
- `internal/api`: the HTTP layer.
  - Standard-library mux.
  - `http.CrossOriginProtection`, trusting `APP_ORIGIN`.
  - JSON decoding is strict: unknown fields and trailing data are rejected, and
    the body limit is 100 KB.
- `internal/auth`: password hashing, tokens and rate limiting.
  - Passwords use argon2id.
  - A hash with outdated argon2id parameters is rehashed at sign-in.
  - Session tokens are opaque; only their SHA-256 hash is stored.
  - Rate limiting is an in-memory fixed window.
- `web/`: the Vite root (`index.html`, `src/`, `sw.js`, `public/`) and `embed.go`.
  - `src/api.js` is the only place that talks to the server. Every request
    reports whether the server answered, which drives the connection banner,
    and a request that can't reach it fails with "needs a connection". Uploads
    go through `api.upload` (XHR, for progress), which makes up to 5 attempts
    when the connection drops, waiting 2, 4, 8 and 16 s, and never retries a
    refusal from the server.
  - `src/photo.js` shrinks a photo to 2000 px JPEG before upload.
  - The static handler (`spa` in `internal/api/files.go`) serves `assets/`
    as immutable for a year and everything else (`index.html`, `sw.js`, the
    manifest, icons) as `no-cache`, and sets the `.js` and `.webmanifest`
    content types itself.

## Rules that matter

- **Platform roles** are `superadmin` and `member`. There is no platform admin.
- **Workspaces** (`internal/store/workspaces.go`). Each client owns a workspace;
  every project belongs to one (`projects.workspace_id`).
  - Only superadmins create workspaces (for an existing, enabled account; a
    disabled one is 400 here and as a new owner), change a
    workspace's owner and record payments: `GET|POST /system/workspaces`,
    `POST /system/workspaces/{id}/owner {user}`,
    `GET|POST /system/workspaces/{id}/payments`.
  - **Payments** are append-only; no route changes or deletes one. A mistake is
    fixed with a correcting row, which may carry negative `slots` or
    `storage_bytes` but never leaves fewer slots than `slots_used` or less
    storage than the workspace stores (400, checked in the inserting
    transaction). Bounds, in the API and the CLI: `amountMinor` within ±10^13
    (negative is a refund), `slots` within ±10000, `storageBytes` within ±2^50;
    anything else, NaN or infinite is 400. Manual methods are
    `bank`, `upi`, `cheque`, `cash` and `comp`; `gateway`, `provider` and
    `provider_ref` are reserved for a payment gateway. No price is in the code.
  - **Slots.** A workspace's slots are `sum(payments.slots)`. `CreateProject`
    needs a workspace the caller owns (`workspaceId`, or their only one) and
    takes a slot with one `UPDATE … WHERE slots_used < sum(slots)` (`useSlot`):
    no row changed is **402**; owning no workspace is **403** "Contact us to get
    your own workspace". Archive and delete never return a slot.
  - The workspace owner is the primary owner of every project in it. Changing
    the owner (`SetWorkspaceOwner`) makes the new person an owner member and
    primary owner of every project, archived ones too; the old owner stays a
    co-owner.
  - `GET /workspace` lists `workspaces` (those the caller owns or holds a
    project in, each with `owned` and `ownerName`, never the owner's email) and
    tags each project with `workspaceId`. Only the owner gets `slotsBought`,
    `slotsUsed`, `storageBytes` and `storageUsed`.
  - The UI groups projects by workspace everywhere (`workspaceGroups` in
    `web/src/app.js`): the sidebar, the Projects page, a project's heading and,
    for someone in more than one workspace, each My work card. A workspace is
    titled with its name and its owner's name, yours first. Everyone who isn't
    a superadmin has a "Your workspace" group; for an account that owns no
    workspace it is drawn empty by the UI (there is no row), and its New
    project button opens the contact card.
  - The admin panel (`/admin/*` routes, `internal/store/admin.go`,
    `web/src/admin.js`, read-only) is the workspace owner's view: the projects
    in the workspaces they own (`ownedBy`), the people in them (without when
    their account was created or last seen: that is app-wide activity, which
    only `/system/users` shows), those workspaces' audit entries
    (`GET /admin/audit?project=&user=&before=&limit=`; an entry a superadmin
    made shows no actor, and `user` doesn't match superadmins, to anyone but a
    superadmin) and `GET /admin/workspaces` (usage and payments, without the
    internal note or who recorded them).
    It is 404 to anyone who owns no workspace, co-owners included; a
    superadmin sees everything.
  - Account actions (create, disable, set a password, change the platform
    role) live under `/system/users` and are for superadmins only; everyone
    else gets 404 on every `/system/*` route. Nobody changes their own account
    there. Owners manage people per project, through the People routes. The
    System portal (`web/src/system.js`, shown only to superadmins) also has
    `GET /system/status`, `GET /system/audit` (everything),
    `GET /system/projects` (every project, archived ones first) and the
    workspace routes above.
  - Owners archive projects; only a superadmin deletes one, and only once it
    is archived (`DELETE /system/projects/{id}`, 409 otherwise).
- **Audit log.** Account changes, workspace creation and owner changes,
  payments, project create/delete/archive, a project's rename or new location
  (`project.update`, so reuse of a paid project shows), member role changes
  and removals, invitations (sent, revoked, accepted, declined), note and file
  deletes and restores, and task, subtask and milestone deletes call `audit()`
  (or `auditWorkspace()`) inside the same transaction. Summaries are written
  as text at the time, so they survive deletions. Each entry records its
  project (`audit_log.project_id`) and workspace (`audit_log.workspace_id`,
  taken from the project), both kept after deletes; account-level actions
  have neither.
  - A task, subtask or milestone delete names every file and note lost with
    it (`auditDelete`). `GET /tasks|subtasks|milestones/{id}/delete-preview`
    gives the confirm their counts (`{files, notes}`).
- **Project roles** are membership rows: `owner`, `manager` or `member`
  (`store.MemberRole`; `store.Member` is the platform role). A member has two
  switches, `sees_all` and `plans`; they mean nothing for owners and managers.
  A role with its switches is a `store.Grant` (`{role, seesAll, plans}` on the
  wire).
  - What each grant may do lives only in `rolePerms`, `switchPerms` and
    `primaryPerms` (`internal/store/store.go`): owners and managers by role,
    `seesAll` adds `PermSeeAll`, `plans` adds `PermPlan`, and the primary owner
    adds `PermCoOwners`. Store methods call `requirePerm` (any of the perms)
    for changes and `requireRole` for reads; SQL conditions come from
    `holds(pm, perm)`. Each project the API returns carries the caller's
    `role`, `seesAll`, `plans` (true for owners and managers) and
    `permissions`; the UI checks permissions (`can(projectId, perm)`) and each
    item's `access`, never role names.
  - Every store method re-checks membership.
  - Non-members get **404**; a member without the permission gets **403**.
  - `projects.primary_owner_id` is one of the owners: the workspace owner.
    Nobody can demote or remove the primary owner, and clients can't hand the
    title over; only a workspace owner change moves it. Only the primary owner
    makes, changes or removes co-owners, including by naming someone else lead;
    a co-owner may step down or leave (`memberChange`). Only owners make or
    change managers. Managers and owners add members and change their switches.
  - Owners and managers do everything to tasks, subtasks and milestones,
    including deletes and assigning people. Only owners archive.
  - **Their part.** A member's part is defined once, as SQL fragments in
    `store.go`: a task is theirs (`mineTask`) when it is assigned to them,
    sits under a milestone assigned to them, or holds a subtask they own; a
    subtask is theirs (`mineSubtask`) when they own it or its task is assigned
    to them directly or through its milestone (owning one subtask doesn't open
    its siblings); a milestone is theirs (`mineMilestone`) when it is assigned
    to them or holds a task of theirs. Reads, `requireWork`, file downloads,
    `/today` and `/done` all use them (`inPart`).
  - A task is **directly** theirs (`direct`, `isDirect`) when it is assigned
    to them or sits under a milestone assigned to them. A task they hold only
    through a subtask they own is theirs to see and update (status, notes and
    files), never to plan: even with `plans` on they can't edit its other
    fields, add subtasks to it, touch its other subtasks or set its
    dependencies (`access.level(theirs, direct)`).
  - `sees_all` off: the member sees every milestone's name and dates and only
    their part. On: they read the whole project, and the people list (no
    emails, no invitations).
  - A member works only on their part, whatever they see: changing a task
    outside it is **403**. With `plans` off they change the status of their
    tasks and subtasks and add notes and files (`requireWork`); any other field
    is **403**. That includes every subtask under a task directly theirs,
    whoever owns it, but not under a task held only through a subtask. With
    `plans` on they also change any field of the tasks directly theirs except
    assignees and milestone, set their dependencies, and add and edit
    subtasks (the ones they add are theirs), and edit the subtasks they own.
    They add a task only under a milestone of theirs, and it is assigned to
    them. Only owners and managers move a task to another milestone.
  - A member who sees only their part links a task only to tasks they see; any
    other id is **400**, as an unknown one. Every response they get, mutations
    included (`fullTask`), lists only the links they see, as `/workspace` does,
    and their edits keep the links they can't see.
  - Of milestone files, a member who sees only their part reads those on a
    milestone of theirs (`mineMilestone`), so also one that only holds work
    in their part; any other milestone's file is not listed and is **404**.
  - A member never deletes tasks, subtasks or milestones, never creates,
    edits or assigns milestones (or adds their files), never changes who is
    assigned and never manages people.
  - `GET /workspace` puts `access` (`edit`, `update` or `read`, from
    `access.level`, the function the writes use) on every task and subtask,
    and `canAddTasks` on every milestone. Archived projects are `read`.
  - Never use the free-text `owner`, `crew` or `lead` fields for access.
- **Milestone assignment.** Owners and managers assign a milestone like a
  task (`assigneeUserIds` on `POST /milestones` and `PATCH /milestones/{id}`,
  pending ids included; `milestone_assignments` and
  `pending_milestone_assignments`). Its assignees work on every task under it,
  including later ones. A newly assigned person gets the same notice and email
  as for a task. Removing a member drops their milestone assignments.
- **Task history.** Every change of a task's status or due date writes a
  `task_events` row (kind `status` or `due`, old, new, user, `via` `app`,
  `telegram` or `assistant`) in the same transaction (`taskEvent`). Due
  changes rolled up from subtasks count, as made by whoever changed the subtask. Creating a
  task and the seed write none. Rows go with their task. Telegram's `/done`
  sets `TaskPatch.Via`; nothing writes `assistant` yet.
- **Archived projects** (`projects.archived_at`) are read-only. Owners archive
  and unarchive (`PermArchive`, `POST /projects/{id}/archive|unarchive`).
  - `requirePerm` answers every change with **409** "Project is archived";
    writes that skip it (`requireWork`, `requireAuthorOr`) call
    `requireActive`. A workspace owner change reaches archived projects too. Reads and unarchiving use `requireRole`.
  - `GET /workspace` leaves archived projects out unless `?archived=1`
    (`memberOf`). Reminders, `/today` and `/done` leave them out too.
  - Invitations to an archived project stay open but can't be accepted or
    declined (409), and `GET /invitations/mine` leaves them out.
- **Optimistic concurrency.** Mutations run `WHERE id = ? AND version = ?`, and
  a conflict returns **409**.
- **Completion stamp.** `tasks.completed_at` is set only on the transition into
  `Done` and cleared when the task leaves `Done`.
- **Deadline roll-up.** `subtasks.due` sets `tasks.due`, which sets
  `milestones.due`.
  - Each parent's date is the latest of its children's dates.
  - `planned_due` restores the date entered by hand once the last child is
    gone.
  - The recalculation runs in the same transaction as the change.
- **Task dependencies.**
  - Self links, cycles and cross-project links are rejected.
  - "Blocked" is display-only. The server computes each task's `blocked` flag
    (a predecessor isn't Done), so a member sees it even when the predecessor
    is outside what they see.
- **Invitations.** Managers and owners add people by email only; new users
  enter their own name when they sign up (`invitations.name` stays empty).
  An invitation carries the grant (`{email, role, seesAll, plans}`, role
  `member` or `manager`), applied on accepting. Managers invite members, only
  owners invite managers; nobody invites an owner. Owners and managers, who
  assign work, see pending invitations' emails.
  - Nobody joins a project without accepting. Inviting always creates an open
    invitation and answers **204** with no body, whether or not the email has
    an account, so it can't be used to look up accounts. Both cases get the
    same checks: a domain that can't receive mail (null MX, or no MX and no
    address records) is a 400. The DNS check (`api.Options.CheckMailDomain`,
    2 s) runs before the transaction, and a failed lookup lets the invite
    through.
  - Inviting needs a configured mailer: **503** without one. The one-time
    sign-up link (`?invite=`) goes only to the invited mailbox; no API
    response or screen ever carries it. An existing account gets a notice
    instead (Telegram when linked, and email) naming the inviter, the project
    and the role.
  - `GET /contacts?project=` suggests the people from the projects in that
    project's workspace (without `project`: the workspaces you own) where you
    are an owner or manager, minus yourself and that project's members. With
    `project`, it's empty unless you are an owner or manager there.
  - Accepting the link creates the account (name, username, password), signs
    the person in, and joins **only that link's project**. A link for an email
    that already has an account creates nothing: 409, sign in and accept there.
  - A signed-in person lists their own open invitations
    (`GET /invitations/mine`: id, project name, inviter name, role, expiry)
    and accepts or declines one (`POST /invitations/{id}/accept|decline`,
    204). Only an invitation whose email is the account's email; anyone else
    gets 404. Both are audited. The decline entry has no actor, so the
    inviter's audit view never names the declining account. The UI shows them
    above every page.
  - Accounts made from the command line or the System portal join nothing;
    their open invitations wait in that list.
  - Work assigned while an invitation is pending (tasks, milestones, subtask
    ownership) uses the invitation's `assignee_id`: `pending:` + a random id,
    so it says nothing about the email and differs between projects.
    Reissuing an expired invitation keeps its id. Accepting moves that
    project's pending work to the person.
  - Revoking or declining an invitation clears that pending work; an
    invitation that expires keeps it.
  - Only the primary owner revokes an `owner` (lead) invitation
    (`requireInviter`), by hand or by changing the lead: while one is open, a
    co-owner's lead change is **403**.
  - When someone's role in a project is lowered, or they are removed or
    leave, every open, unexpired invitation they sent there is revoked as by
    hand: audited, pending work dropped (`revokeInvitesBy`, from
    `memberChange`).
- **Project lead** is a person, chosen by email (`leadEmail`). Only owners
  change it, and only the primary owner names someone other than themselves,
  since the lead becomes a co-owner. Naming yourself makes you lead at once. Anyone else, with or
  without an account, gets an `owner` invitation (the only kind) and becomes
  lead and co-owner only by accepting it; until then `projects.lead` holds the
  email, then `lead_user_id` is set. Naming someone else needs a mailer (503
  otherwise) and goes through the same domain check as invitations.
  - Only accepting the `owner` invitation sets `lead_user_id`; accepting any
    other invitation never does.
  - Revoking or declining the lead's invitation clears `projects.lead`
    (`dropPending`). Changing or clearing the lead revokes the earlier lead's
    open invitation (`setLead`).
- **Password reset.** `POST /auth/password-reset` always answers 204, so it
  never reveals whether an account exists (503 when mail isn't configured).
  Links live in `password_resets` (token SHA-256 only, 1 hour). `setPassword`
  deletes the account's sessions and reset links, so every password change
  voids outstanding links.
- **Files.** Each attachment's `id` is its filename on disk inside `FILES_DIR`.
  - The MIME type is sniffed from the content.
  - Allowed types are jpeg, png, gif, webp, svg and pdf.
  - SVG is always served as an attachment, with a sandbox CSP.
  - The size cap is `FILES_MAX_BYTES`.
  - **Storage.** A workspace's allowance is `sum(payments.storage_bytes)`; its
    use is `sum(attachments.size_bytes)` over its projects, soft-deleted files
    included until purged. An upload past it is **402** "Storage is full":
    before any bytes are read, `UploadTarget` refuses only a workspace that is
    already full (stored >= allowance); it never compares a declared size (body
    length, Telegram's `file_size`), which would reveal the free storage to
    anyone who can upload. `AddAttachment` checks the real size inside the
    write, after the type was accepted, holding the workspace row. A refused
    upload leaves no file. Everything else keeps working.
- **Deleted notes and files** are soft-deleted (`deleted_at`,
  `deleted_by_user_id`) and audited. Authors delete their own while they may
  still work on its task or subtask (`requireWork`; otherwise the same 403 as
  any write there); `PermDelete`
  deletes anyone's, lists them (`GET /projects/{id}/deleted`, the last
  `store.RestoreWindow`) and restores them (`POST /notes|files/{id}/restore`).
  - Every user-facing read adds `deleted_at IS NULL`; a deleted file's URL is
    404.
  - Cleanup paths (task, milestone and project deletes) include deleted rows,
    so no file is left on disk.
  - `serve` runs `Store.PurgeDeleted` at start and hourly, which removes the
    rows deleted more than 3 days ago and their files.
- **Phone layout.** Build every screen at 360 px first, then check 1280 px.
  - Under 760 px the sidebar becomes a bottom navigation bar (My work,
    Projects, Admin and System when the server would let you open them,
    Account), every table stacks into cards (`td[data-label]` names a value
    shown on its own), and dialogs are full-screen sheets with sticky actions.
  - Inputs are 16 px and tap targets 44 px on phones and touch screens.
    Nothing scrolls sideways at any width.
  - Everything the computer layout can do, the phone layout can do. The top
    bar's actions live in the Account sheet on a phone; Connect Telegram also
    stays in the phone header until the account is connected.
  - "My work" (`renderMyWork`) is the landing screen for anyone who owns no
    workspace, holds `tasks` in no project and isn't a superadmin. It lists
    their open tasks (assigned, under a milestone assigned to them, or
    holding a subtask they own) from `GET /workspace`, overdue first.
- **Installed app and offline.** The service worker caches only the app
  shell, stored when it installs: the HTML network first (the cached copy
  after 3 s, on a network error or on a 5xx), hashed assets cache first. Nothing under `/projects/api/` is ever cached, file downloads
  included. Offline, what is on screen stays readable under a banner, and
  every change says it needs a connection. There is no offline editing.
- **Timestamps** are RFC 3339 UTC text, and dates `YYYY-MM-DD` text.

## Local quirks

- Invitation email goes through Gmail SMTP (`internal/mail`) when
  `GMAIL_ACCOUNT` and `APP_PASSWORD` are set. It is sent in a goroutine after
  the response and is best effort. Without credentials, inviting answers 503.
- Notices marked `Email` ("you were assigned" and an invitation to an existing
  account) are also mailed to each
  recipient by `api.Notices`, the dispatcher `cmd/fieldline` wires to
  `Store.OnNotice`, the same best-effort way. It runs with or without a
  Telegram bot. Pending assignees get no mail; their invitation covers them.
- Telegram (`internal/telegram`) is two bots over long polling:
  - Client bot (`TELEGRAM_BOT_TOKEN`): links a chat with an 8-character
    one-time code (hashed, 10 minutes) carried by `t.me/<bot>?start=<code>`.
    Store mutations build `store.Notice`s (user ids and text) inside their
    transaction and emit them after commit through `Store.OnNotice`, which
    `cmd/fieldline` wires to `api.Notices`; `telegram.Deliver` looks up the
    users' linked chats with `Store.TelegramChats`. The actor is never notified.
    A finished task, and a note or file added to a task or its subtasks, goes
    to the project's owners and managers plus the task's assignees. A completed
    milestone goes to everyone who sees the whole project. Finishing a task's last open predecessor tells its assignees
    it can start; the notice names only that task, never the predecessor,
    which they may not see. `SendReminders` runs at start and every 15 minutes; from
    08:00 in `time.Local` (`TZ`) it sends "due tomorrow" lists once a day,
    recording the day in `settings` first. `telegram.Client.Reply` answers
    `/today` (open tasks in the user's part) and `/done <task>`; `/done` goes
    through `Store.UpdateTask` with `Via: "telegram"`, so roles, the version
    check, notices and task history apply as in the app. A captioned
    photo is fetched with `Client.Download` and saved with `Store.SaveFile`;
    one `AddAttachment` call records it on the task the caption names, with
    the caption as a note, and sends one notice. Delivery is best effort; a blocked bot unlinks the chat.
  - Ops bot (`TELEGRAM_OPS_TOKEN`): `telegram.Alerts` wraps the slog handler,
    so any `slog.Error` alerts the developer. Never log at Error level from the
    alert path itself.
  - Bot API errors drop the request URL, because it contains the token.
- Tests read emitted notices from the harness's `notices` channel and call
  `telegram.Client.Reply` directly; nothing talks to Telegram.
- Tests inject a fake `api.Options.Mailer`; never send real mail from tests.
- `APP_ORIGIN` must be the address the browser uses, which is
  `http://localhost:5173` with Vite.
- `.env` and `data/` are git-ignored.
- `DATABASE_URL` defaults to
  `postgres://postgres@127.0.0.1:5432/fieldline?sslmode=disable`.
