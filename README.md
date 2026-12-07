# Fieldline construction project tracker

Fieldline tracks construction projects, milestones, and tasks in a shared web
app. Beyond the schedule it records timestamped notes, file attachments,
subtask checklists, task completion dates, and predecessor ("blocked by")
links. The UI is vanilla JavaScript built with Vite. A single Go binary serves
the API, the built UI, and uploaded files from one SQLite database. Data access
is online only.

## Access rules

- **Platform roles.** A *superadmin* or *admin* can create projects. Everyone
  else is a *member* and works only in projects they were added to. The first
  account is created from the command line and is always a superadmin.
- **Admin panel.** Admins and superadmins see an *Admin* entry in the sidebar;
  for everyone else it doesn't exist (the server answers 404).
  - It lists every account with its platform role, projects and last activity,
    plus an activity log of account and project-access changes.
  - You manage only accounts ranked below you: admins manage members, and a
    superadmin manages everyone else. Nobody changes their own account there.
  - Managing means: create an account with a temporary password, disable or
    re-enable it (disabling signs the person out at once), or reset its
    password. Only a superadmin changes platform roles.
- **Adding people.** A project owner adds people by email, with an optional
  name and a role. If the email already has an account, that person joins
  immediately. Otherwise the owner gets a one-time sign-up link. The invitee
  opens it, picks a name, username, and password, and is signed in. Opening
  the link accepts every open invitation for that email at once.
- **Sign-in.** Use your email or username, plus your password.
- **Forgot password.** "Forgot password?" on the sign-in page emails a link
  from "Fieldline Support". It works once, expires in 1 hour, and signs the
  account out everywhere else. It needs email set up (see below); without it,
  an admin resets the password from the admin panel.
- **Project roles.** Each person can have a different role in each project:
  - Owners manage the project, its people, and its milestones.
  - Editors can view and change every task.
  - Viewers see only the tasks assigned to them, and the milestones that
    contain those tasks. They cannot edit.
- **Assigning invited people.** Owners and editors can assign tasks and
  subtasks to a pending invitee. The invitee sees that work as soon as they
  sign up.
- **Deadlines.** Tasks can have subtasks, each with its own name, owner,
  deadline, and status.
  - A task's deadline is the latest subtask deadline, and a milestone's
    deadline is the latest task deadline.
  - When the last child is removed, the date entered by hand comes back.
  - Owners and editors add or edit subtasks; only owners delete them.
- **Labels.** The free-text owner/crew label is only a label. It never grants
  access.
- **Notes.** Tasks and subtasks carry timestamped notes, which are
  append-only. Anyone who can see the item sees its notes. Owners and editors
  add and delete them.
- **Files.** Tasks and milestones can store images and PDFs.
  - The files themselves live in `FILES_DIR`; the database only indexes them.
  - The server checks a file's real type from its contents, not the name it
    was uploaded with.
  - SVGs always download.
  - Viewers see files only for items they can see. Only owners and editors
    upload or delete.
- **Predecessors ("blocked by").** A task can list predecessor tasks from the
  same project. The task shows "Blocked by" chips and a *Blocked* badge, but
  you can still mark it Done. The server rejects a task that lists itself, a
  task from another project, or a cycle.
- **Completion and sorting.** Marking a task Done stamps a completion date,
  which is cleared if the task is reopened. The task list sorts in the browser
  by due date, recently finished, or priority.

## Project structure

```
.
├─ cmd/fieldline/        # The binary: serve, migrate, admin create, user reset-password, seed, import
├─ internal/
│  ├─ api/               # HTTP handlers, routing, security headers, uploads, SPA serving + tests
│  ├─ auth/              # Password hashing (argon2id; verifies old Better Auth scrypt), tokens, rate limits
│  ├─ db/                # SQLite connection (one writer, read pool), embedded migrations
│  │  └─ migrations/     # Plain SQL, applied in order
│  └─ store/             # All data access and business rules (roles, deadlines, invitations, import)
├─ web/                  # Frontend (Vite root)
│  ├─ index.html
│  ├─ src/               # app.js, api.js, auth-ui.js, styles
│  ├─ dist/              # Build output, embedded into the binary (git-ignored except .gitkeep)
│  └─ embed.go
├─ docs/go-rewrite-plan.md
├─ vite.config.js        # root "web", base "/projects/", proxies /projects/api to :3000
└─ .env.example
```

## Local development

You need Go (see `go.mod`) and Node.js 22 or newer for the Vite tooling. No C
compiler is needed, because the SQLite driver is pure Go.

```sh
cp .env.example .env
npm install            # Vite only
go run ./cmd/fieldline migrate
go run ./cmd/fieldline admin create your.username you@example.com   # prompts for a password
go run ./cmd/fieldline                                                # API on :3000
```

1. In a second terminal, run `npm run dev:web`.
2. Open `http://localhost:5173/projects/`.

Notes on the dev setup:

- `APP_ORIGIN` must match the address you browse from (`http://localhost:5173`
  for Vite). The server rejects cross-origin writes.
- Vite uses `strictPort`, so close any earlier Vite instance first.

**Demo data.** `go run ./cmd/fieldline seed` fills the database with demo
projects. It is re-runnable and only replaces projects whose names are in the
demo list.

**Invitations.** With `GMAIL_ACCOUNT` and `APP_PASSWORD` (a Gmail app
password) set, adding someone who has no account emails them the link from
"<your name> via Fieldline". Sending is best effort and failures are logged;
the "Share the creation link" dialog always shows the link too. Check the
credentials with `fieldline mail test <address>`. The link uses `APP_ORIGIN`,
so set it to the public address before inviting real people.

**Telegram.** Two separate bots, both optional, both use long polling (no
public URL or webhook needed):

- *Client bot* (`TELEGRAM_BOT_TOKEN`). Users press **Connect Telegram** in the
  top bar, tap the link, and tap **Start**; the bot receives a one-time code
  and links that chat. They then get a message when a task they can see is
  finished, a milestone is completed, they are assigned work, or a task
  assigned to them can start because its last predecessor is done. Never for
  their own changes. Every morning from 08:00 (in `TZ`) each linked user also
  gets a list of their open tasks due tomorrow. In the chat, `/today` lists
  their open tasks and `/done <task name>` marks one done (owners and editors
  only; part of the name is enough when it is unique). A photo whose caption
  starts with a task's name is attached to that task, and the caption is
  added as a note. `/stop` in Telegram or **Disconnect** in the app unlinks.
- *Ops bot* (`TELEGRAM_OPS_TOKEN`). Every error the server logs is sent to the
  developer's chat (repeats of one error are muted for 10 minutes), plus a
  message on start and on clean stop. Link it once with
  `fieldline telegram connect-ops`, then restart the server.

A dead server can't report itself. For downtime alerts, point a free uptime
monitor (UptimeRobot, Healthchecks.io) at the site; both can message Telegram.

## Commands

| Command | Purpose |
| --- | --- |
| `fieldline` / `fieldline serve` | Run the server (`HOST`:`PORT`, default `127.0.0.1:3000`). |
| `fieldline migrate` | Apply pending migrations (the server refuses to start until this is done). |
| `fieldline admin create [--superadmin] [--name N] <username> <email>` | Create an admin. The first account is always a superadmin. Password is prompted, or read from stdin when piped. |
| `fieldline user reset-password <username or email>` | Set a new password and sign that user out everywhere. |
| `fieldline seed` | Demo data (development only). |
| `fieldline import --from <old.sqlite>` | Copy a database from the previous Node server into an empty, migrated one. |
| `fieldline mail test <address>` | Send one test email with the configured Gmail account. |
| `fieldline telegram connect-ops` | Link your Telegram chat to the alerts bot (prints a link, waits for Start). |
| `npm run dev:web` | Vite dev server on 5173. |
| `npm run build` | Build the UI into `web/dist/` (embedded on the next `go build`). |
| `go test ./...` | API parity suite (in-process, temp DB) and auth tests. |
| `go vet ./...` | Static checks. |

During development, `go run ./cmd/fieldline <command>` works the same as the
built binary.

## Build and deploy at `/projects/`

```sh
npm ci && npm run build
go build -o fieldline ./cmd/fieldline       # one self-contained binary with the UI embedded
```

Copy the binary to the server.

### Environment

Set these in the environment or in a private `.env` next to the binary:

| Variable | Value |
| --- | --- |
| `APP_ORIGIN` | The public origin, e.g. `https://iot.iquad.in`, without `/projects/`. Session cookies are `Secure` when it is `https`. |
| `DATABASE_PATH` | An absolute path outside any public web directory. |
| `FILES_DIR` | An absolute path outside any public web directory. `FILES_MAX_BYTES` caps uploads (default 25 MB). |
| `HOST`, `PORT` | `127.0.0.1` and an unused local port. |
| `GMAIL_ACCOUNT`, `APP_PASSWORD` | Optional. Invitation and password reset email. |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_OPS_TOKEN` | Optional. The client notifications bot and the developer alerts bot; must be two different bots. |
| `TZ` | The local time zone, e.g. `Asia/Kolkata`. Telegram reminders go out from 08:00 in it. Unset uses the system zone. |

Treat the app password and bot tokens as secrets. Sessions are random tokens,
and the database stores only their hashes.

### First start and upgrades

On first start, run these once:

```sh
./fieldline migrate
./fieldline admin create your.username you@example.com
./fieldline serve
```

Run it under systemd (or a similar service manager) so it restarts on crash.
It shuts down gracefully on SIGTERM.

To upgrade:

1. Back up the database and `FILES_DIR`. Use SQLite's online backup or the
   `sqlite3` `.backup` command; with WAL, copying only the main file can miss
   recent writes.
2. Replace the binary.
3. Run `./fieldline migrate`.
4. Restart the service.

### nginx

Proxy `/projects/` to the binary without replacing the existing `/` location:

```nginx
location = /projects { return 301 /projects/; }
location /projects/ {
    proxy_pass http://127.0.0.1:3000;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

The server trusts `X-Forwarded-For` only from loopback, for rate limiting.

## Moving from the Node server

The Go server uses its own schema. It will not open a database written by the
old Node/Better Auth server; it stops with an error that explains the import
step below.

1. Stop the old server and back up its database and `FILES_DIR`.
2. Point `DATABASE_PATH` at a new file, e.g. `./data/fieldline.db`.
3. Run `fieldline migrate`.
4. Run `fieldline import --from ./data/fieldline.sqlite`. The old file is only
   read.
5. Keep `FILES_DIR` pointing at the same folder, because file names are
   unchanged.

What the import carries over:

- **Passwords keep working.** Old hashes are verified once and upgraded to
  argon2id at the next sign-in.
- **Open invitation links keep working.**
- **Everyone signs in again once,** because sessions are not copied.
- **Roles.** The first project owner becomes superadmin, other project owners
  become admins, and everyone else becomes a member.

## Schema changes

Add a numbered file under `internal/db/migrations/`. Migrations are applied in
order and recorded in `schema_migrations`. Test against a copy of the database
before production.

Keep the SQL portable for the planned Postgres move:

- timestamps as RFC 3339 UTC text
- no SQLite-only functions in application queries

## Roadmap

See [`docs/go-rewrite-plan.md`](docs/go-rewrite-plan.md). Next up:

- a notifications outbox, with email and Telegram delivery
- Telegram account linking and one-time sign-in codes
- Postgres
