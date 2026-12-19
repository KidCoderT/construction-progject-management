# Fieldline construction project tracker

Fieldline tracks construction projects, milestones, and tasks in a shared web
app. Beyond the schedule it records timestamped notes, file attachments,
subtask checklists, task completion dates, and predecessor ("blocked by")
links. The UI is vanilla JavaScript built with Vite. A single Go binary serves
the API, the built UI, and uploaded files, and keeps its data in PostgreSQL.
Data access is online only.

## Access rules

- **Platform roles.** A *superadmin* runs the platform; everyone else is a
  *member*. The first account is created from the command line and is always
  a superadmin.
- **Workspaces and payments.** Each client owns a workspace. A superadmin
  creates it for the client's account and records each payment by hand on the
  System page; a payment grants project slots, storage, or both. The owner
  creates a project only against a free slot (archive and delete never return
  one) and is the primary owner of every project in the workspace. Uploads
  stop with "Storage is full" when the storage bought is used up. Payments are
  never edited: a correcting payment, which may be negative, fixes a mistake.
  Someone who owns no workspace sees "Contact us to get your own workspace".
- **Admin panel.** A workspace owner sees an *Admin* entry in the sidebar: the
  projects left, storage, payments, the people in their projects and an
  activity log, read-only. For everyone else it doesn't exist (404).
- **System page.** Superadmins only: workspaces and payments, every account
  (create with a temporary password, disable, reset a password, change the
  platform role; nobody changes their own account), every project and the full
  activity log.
- **Adding people.** A project owner adds people by email, with an optional
  name and a role. If the email already has an account, that person joins
  immediately. Otherwise the owner gets a one-time sign-up link. The invitee
  opens it, picks a name, username, and password, and is signed in. Opening
  the link accepts every open invitation for that email at once.
- **Sign-in.** Use your email or username, plus your password.
- **Forgot password.** "Forgot password?" on the sign-in page emails a link
  from "Fieldline Support". It works once, expires in 1 hour, and signs the
  account out everywhere else. It needs email set up (see below); without it,
  a superadmin resets the password from the System page.
- **Project roles.** Each person can have a different role in each project:
  - Owners manage everything. The workspace owner is the primary owner, and
    only they make or remove co-owners.
  - Managers run tasks, milestones, people and project details, and delete.
  - Members work on their own part: tasks assigned to them, every task under
    a milestone assigned to them, and tasks holding a subtask they own. Two
    switches per member: "Sees the whole project" (otherwise they see every
    milestone but only their part) and "Can plan their own work" (otherwise
    they change only status, notes and photos of their part).
- **Assigning invited people.** Owners and managers can assign tasks,
  milestones and subtasks to a pending invitee. The invitee sees that work as
  soon as they sign up.
- **Deadlines.** Tasks can have subtasks, each with its own name, owner,
  deadline, and status.
  - A task's deadline is the latest subtask deadline, and a milestone's
    deadline is the latest task deadline.
  - When the last child is removed, the date entered by hand comes back.
  - Owners and managers add, edit and delete subtasks; a member who plans
    adds and edits them on their own tasks.
- **Labels.** The free-text owner/crew label is only a label. It never grants
  access.
- **Notes.** Tasks and subtasks carry timestamped notes, which are
  append-only. Anyone who can see the item sees its notes. Owners and managers
  add them anywhere, members on their own part; authors delete their own.
- **Files.** Tasks and milestones can store images and PDFs.
  - The files themselves live in `FILES_DIR`; the database only indexes them.
  - The server checks a file's real type from its contents, not the name it
    was uploaded with.
  - SVGs always download.
  - Members see files only for items they can see, and upload only to their
    own tasks. Owners and managers upload anywhere.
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
├─ cmd/fieldline/        # The binary: serve, migrate, user create, workspace, seed
├─ internal/
│  ├─ api/               # HTTP handlers, routing, security headers, uploads, SPA serving + tests
│  ├─ auth/              # Password hashing (argon2id), tokens, rate limits
│  ├─ db/                # PostgreSQL connection (pgx), ? to $n placeholders, embedded migrations
│  │  └─ migrations/     # Plain SQL, applied in order
│  └─ store/             # All data access and business rules (roles, deadlines, invitations)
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

You need Go (see `go.mod`), Node.js 22 or newer for the Vite tooling, and
PostgreSQL with a `fieldline` database (and `fieldline_test` for the tests). No
C compiler is needed, because the pgx driver is pure Go.

```sh
createdb -U postgres fieldline
createdb -U postgres fieldline_test
cp .env.example .env   # DATABASE_URL points at the local fieldline database
npm install            # Vite only
go run ./cmd/fieldline migrate
go run ./cmd/fieldline user create your.username you@example.com   # prompts for a password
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

**Invitations.** Inviting needs `GMAIL_ACCOUNT` and `APP_PASSWORD` (a Gmail
app password); without them it answers 503. Someone with no account gets the
sign-up link by email from "<your name> via Fieldline"; the link is never
shown in the app. Someone with an account is told by email (and Telegram, if
linked) and accepts or declines after signing in. Sending is best effort and
failures are logged. Check the credentials with
`fieldline mail test <address>`. The link uses `APP_ORIGIN`,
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
  their open tasks and `/done <task name>` marks one done (owners and managers
  any task, members their own; part of the name is enough when it is unique). A photo whose caption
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
| `fieldline user create [--superadmin] [--name N] <username> <email>` | Create a member, or a superadmin. The first account is always a superadmin. Password is prompted, or read from stdin when piped. |
| `fieldline workspace create <name> <username or email>` | Give an account a workspace. It holds no slots or storage until a payment. |
| `fieldline workspace set-owner <workspace> <username or email>` | Hand a workspace (by id or name) and all its projects to someone; they become primary owner of each. |
| `fieldline workspace pay <workspace> --slots N --storage-gb N [--amount A] [--currency INR] [--method comp] [--reference R] [--note N] [--received YYYY-MM-DD]` | Record a payment. Negative slots or storage correct an earlier one. |
| `fieldline user reset-password <username or email>` | Set a new password and sign that user out everywhere. |
| `fieldline seed` | Demo data in "Demo workspace" (development only). |
| `fieldline mail test <address>` | Send one test email with the configured Gmail account. |
| `fieldline telegram connect-ops` | Link your Telegram chat to the alerts bot (prints a link, waits for Start). |
| `npm run dev:web` | Vite dev server on 5173. |
| `npm run build` | Build the UI into `web/dist/` (embedded on the next `go build`). |
| `go test ./...` | API parity suite (in-process; each test gets its own schema in `TEST_DATABASE_URL`, default `postgres://postgres@127.0.0.1:5432/fieldline_test?sslmode=disable`) and auth tests. A test fails if that database is unreachable. |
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
| `DATABASE_URL` | The PostgreSQL connection URL, e.g. `postgres://fieldline:secret@127.0.0.1:5432/fieldline?sslmode=disable` (default: `postgres://postgres@127.0.0.1:5432/fieldline?sslmode=disable`). |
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
./fieldline user create your.username you@example.com
./fieldline serve
```

Run it under systemd (or a similar service manager) so it restarts on crash.
It shuts down gracefully on SIGTERM.

To upgrade:

1. Back up the database (`pg_dump`) and `FILES_DIR`.
2. Replace the binary.
3. Run `./fieldline migrate`.
4. Restart the service.

### On Railway

The `Dockerfile` builds the image and runs `fieldline migrate` before
`fieldline serve` on every start.

1. **Source.** Service → Settings → Source: the GitHub repository and the
   `deploy` branch. Every push to that branch deploys.
2. **Database.** Add a PostgreSQL service to the project. On the app service
   set `DATABASE_URL` to the reference `${{Postgres.DATABASE_URL}}`.
3. **Volume.** One volume mounted at `/data` (files are kept in `/data/files`).
4. **Variables.** `APP_ORIGIN` is the public address with `https://` and no
   trailing path. `GMAIL_ACCOUNT`, `APP_PASSWORD`, `TELEGRAM_BOT_TOKEN` and
   `TELEGRAM_OPS_TOKEN` as in `.env`. `CLIENT_IP_HEADER=X-Real-IP`. Don't set
   `HOST` or `FILES_DIR`; the image sets them.
5. **Settings.** Builder: Dockerfile. Healthcheck path: `/health`. Restart on
   failure. Set these in the dashboard: Railway stops reading `railway.json`
   on 1 January 2027.
6. **First account and demo data**, once, in the running container
   (`railway ssh` from the Railway CLI):

   ```sh
   fieldline user create --superadmin --name "Your Name" your.username you@example.com
   fieldline seed --demo-password '<a password for the demo accounts>'
   fieldline telegram connect-ops   # optional: developer alerts; restart after
   ```

Only one running copy may use a Telegram bot token. Stop any local server
that has the same `TELEGRAM_BOT_TOKEN` before the Railway service starts.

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

## Schema changes

Add a numbered file under `internal/db/migrations/`. Migrations are applied in
order and recorded in `schema_migrations`. Test against a copy of the database
before production.

Timestamps are stored as RFC 3339 UTC text and dates as `YYYY-MM-DD` text.
Queries are written with `?` placeholders; `internal/db` rewrites them to `$1`,
`$2`, … before they reach PostgreSQL.

## Roadmap

See [`docs/go-rewrite-plan.md`](docs/go-rewrite-plan.md). Next up:

- a notifications outbox, with email and Telegram delivery
- Telegram account linking and one-time sign-in codes
