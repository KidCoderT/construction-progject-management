# Fieldline → Go rewrite plan

Branch: `go-rewrite`. Status: plan only, no code yet.

## 1. Goal and scope

Rewrite the backend as one Go binary. The binary serves the API and the frontend, and it adds:

- platform admins
- multiple owners per project
- email and Telegram notifications
- Telegram as a sign-in method

The product is SaaS-ready, but the model stays invite-only:

- **You (superadmin)** create **admins**.
- **Admins** create projects and invite people into them.
- **Nobody** can sign up on their own.

**Frontend (decided):** keep the existing vanilla-JS Vite SPA, embed `dist/` in the binary with `embed.FS`, and keep `/projects/api/*` wire-compatible.

- It puts the least load on the server: static assets have hashed names and are served with `Cache-Control: immutable`, so after the first visit the server only sends JSON.
- One `/workspace` load is followed by small PATCH calls. Server-rendered htmx would render HTML for every click.
- It uses no framework (~950 lines), so the browser cost is already small.

The browser needs two changes:

- replace the Better Auth client (`src/auth-ui.js`, plus `signOut` in `src/app.js`) with plain `fetch` calls
- add new screens for admin, Telegram and notification preferences

### On "100x faster"

Go alone won't make a SQLite CRUD app 100x faster. These are the real gains:

- **Remove the N+1 queries in `loadWorkspace`.** It runs one query per membership, then per project. A set-based load makes it a fixed number of queries.
- **Ship one static binary.** No Node, tsx or `node_modules`. Startup drops to milliseconds, RSS to roughly 20–40 MB, and memory stays bounded under load.
- **Use prepared statements, one writer connection and a pool of readers.**

Phase 0 records a baseline. Every performance claim afterwards is measured against it.

## 2. Stack (modern Go, minimal dependencies)

| Concern | Choice | Why |
|---|---|---|
| Go | 1.27 (installed) | `net/http` routing patterns (`POST /projects/{id}`), `log/slog`, `testing/synctest` |
| HTTP | stdlib `net/http` | The 1.22+ router covers this app, so no framework is needed |
| DB | SQLite (WAL) via **`modernc.org/sqlite`** | Pure Go with no cgo, so it builds and cross-compiles cleanly on Windows |
| Queries | Hand-written `database/sql` in `internal/store` | No ORM. sqlc was dropped: its SQLite engine needs cgo, and this Windows box has no C toolchain. The parity suite covers every query |
| Migrations | SQL files embedded with `embed`, applied by a ~40-line runner (`schema_migrations` table) | No migration framework needed |
| Passwords | `golang.org/x/crypto/argon2` (argon2id) + `x/crypto/scrypt` (only to verify legacy hashes) | |
| Validation | Plain Go `Validate() error` methods on request structs | No reflection validator |
| Email | **Gmail SMTP** via `net/smtp` (STARTTLS, app password) behind a small `internal/mail` package; Resend stays an option for production volume | One mailbox now, no extra provider; the sender is swappable behind one type |
| Telegram | Bot API via `net/http` (sendMessage, setWebhook, answerCallbackQuery) | No SDK needed for ~4 calls |
| Config | env vars parsed into one `Config` struct at startup, fail fast | |
| Lint/sec | `go vet`, `staticcheck`, `govulncheck`, `gosec` in CI | |

**SQLite connection rules.** Each DSN sets all of these on every connection:

- `foreign_keys=ON`. This is required: the composite-FK cascades depend on it, and without it deletes silently orphan rows.
- `journal_mode=WAL`, `busy_timeout=5000`, `synchronous=NORMAL`.
- Writer pool: `SetMaxOpenConns(1)`. Reader pool: N connections.

**SQLite now, Postgres soon.** These rules keep the later switch cheap:

- Timestamps are set by the app as RFC 3339 UTC text, never `CURRENT_TIMESTAMP` or `strftime`. Booleans are `0/1` and map to `boolean`.
- Use only SQL that works in both databases: `INSERT … ON CONFLICT`, partial unique indexes, CHECK constraints and `RETURNING`. Avoid `rowid`, `INSERT OR REPLACE` and `PRAGMA` outside `db.Open`.
- All SQL lives in `internal/db/queries/*.sql` and `migrations/*.sql`. Nothing outside `internal/db` imports the driver.
- Transactions go through one `db.Tx(ctx, func(q *Queries) error)` helper, so isolation and retries change in one place.

The switch itself is Phase 10: `?` to `$n` (or a tiny rebind helper), `pgx` driver, and an `export → import` path. The `import` subcommand is reused.

**Not adding:** ORM, DI container, Redis, external queue, organization/tenant layer, self-serve signup.

> ponytail: no org layer. When SaaS billing arrives, it is one `org_id` column on `projects` plus an `organizations` table.

## 3. Layout

```
cmd/fieldline/main.go         subcommands: serve | migrate | admin create | user reset-password | import | seed
internal/config/              env → Config
internal/db/                  migrations/*.sql (embedded), Open() with pragmas
internal/auth/                passwords, sessions, email OTP, Telegram login, rate limiter, middleware
internal/app/                 domain services: projects, milestones, tasks, subtasks, deps, deadlines,
                              invitations, members, notes, files (transactions live here)
internal/httpapi/             handlers + routing + JSON/error helpers (thin: decode → service → encode)
internal/notify/              outbox writer, worker, email + telegram senders, templates (embedded)
internal/telegram/            webhook handler, bot commands, link/login flows
web/                          Vite SPA (moved from src/); dist embedded via //go:embed
```

There is one `sender` interface, implemented by email and by Telegram. It is the only interface in the design, and it exists because two implementations exist.

## 4. Roles and access

**Platform role** (`users.platform_role`):

| Role | Can |
|---|---|
| `superadmin` | Everything an admin can do. Also creates, disables and promotes admins, and sees delivery failures. Created by `fieldline admin create --superadmin` |
| `admin` | Create projects. Invite users to projects they own |
| `member` | Work only inside projects they are invited to |

**Project role** (`project_memberships.role`): `owner | editor | viewer`.

- `projects.owner_user_id` is removed. A backfill turns it into a membership row with role `owner`, and `created_by_user_id` keeps the history.
- A project can have several owners. The last owner can't be removed or demoted, and the server returns 409.
- Owners invite people, change roles and remove members. Only a platform admin can promote a member to project `owner`.
- Every route resolves `(project, role)` from memberships. A non-member gets **404**, not 403, as today. A member without the right role gets 403.
- The free-text `owner`, `crew` and `lead` fields stay display-only.

**Admin panel** (`/projects/admin`, API `/projects/api/admin/*`):

- The nav link renders only when `/session` reports `platformRole` admin or superadmin.
- The server enforces access on every admin route. A non-admin gets **404**, so the panel's existence isn't revealed. Hiding it in the UI is not the security.
- **Superadmin can:** create, disable and re-enable admins; promote or demote; reset passwords (issues a reset link); view all projects; view failed notifications and the audit log.
- **Admin can:** see users in their own projects only.
- The CLI `fieldline admin create <username> <email> [--superadmin]` does the same as the panel. It's needed for the first account and for recovery.

## 5. Behavior parity checklist (must not regress)

- Mutations use `WHERE id=? AND version=?`. A conflict returns **409**.
- `tasks.completed_at` is stamped only on the transition into Done and cleared when the task leaves Done. Re-saving a Done task keeps the original stamp.
- **Deadline rollup.** Due dates roll up subtask → task → milestone: each parent's due is its latest child's due. When the last child is removed, `planned_due` is restored. All of this runs in one transaction.
- **Dependencies.**
  - Several predecessors are allowed.
  - Self, cycle and cross-project edges are rejected.
  - Deleting a task cascades its edges.
  - Blocked is display-only: a blocked task can still be marked Done.
- **Pending assignments.** `pending_task_assignments` survive an invite reissue and are cleared by revocation. Acceptance moves them into `task_assignments` in the same transaction as the membership.
- **Files.**
  - A viewer can fetch a file only if they can see its parent.
  - Images and PDFs are served inline. Other types are always downloaded.
  - Size cap: `FILES_MAX_BYTES`.
  - On disk, the file name is the row UUID.
- `/workspace` eager-loads notes and files, and keeps its current JSON shape.
- Same-origin only, under `/projects/api/`. The SPA is served under `/projects/`.

## 6. Auth (replaces Better Auth)

**Sessions**

- 32 random bytes, sent as cookie `fl_session`. Only `SHA-256(token)` is stored.
- Cookie flags: `HttpOnly; Secure; SameSite=Lax; Path=/projects`.
- Sessions expire after 30 days idle or 90 days absolute. The token is rotated on login and on privilege change.
- Password reset revokes all sessions.

**CSRF.** Every non-GET request must carry an `Origin` header equal to `APP_ORIGIN`. Together with SameSite this is enough, with no token dance.

**Ways to sign in.** All of them apply only to existing accounts.

1. **Email or username + password.**
   - Hash: argon2id (`m=64MiB, t=3, p=2`).
   - Legacy Better Auth hashes are `hex(salt):hex(scrypt(NFKC(pw), salt_hex_string, N=16384, r=16, p=1, 64))`. Note that the salt is the hex *string*, not decoded bytes.
   - A legacy hash is verified once, then rehashed to argon2id.
2. **One-time code via Telegram** (see §8). The user enters their email or username, taps "Send code to Telegram" and types the 6-digit code into the same browser. It works only for accounts that have already linked Telegram.

There is no email-code sign-in. Email is used for invites, password resets and notifications.

**How accounts are created** (invite-only):

1. An admin or project owner enters an **email** and a project role. Entering a name is optional.
2. If the email already has an account, the person is added to the project immediately and notified. Otherwise an invite is emailed, and the one-time link is also shown in the "copy link" dialog.
3. The invitee opens the link and sets a **name**, a **username** (prefilled from the email, editable) and a **password**. The email comes from the invite and can't be changed.
4. From then on they can sign in with **email or username**, either one, plus their password.
5. They can link Telegram in Settings at any time after signing in. Telegram is never part of onboarding.

**Recovery:**

- Forgot password: a reset link is sent by email.
- Lost Telegram: sign in with the password and relink.
- Lost both: a superadmin issues a reset link from the admin panel.

**Rate limits.** In memory, token bucket keyed by IP and by account, on login, invitation accept and Telegram code requests.

> ponytail: in-memory limiter, single process only. It moves into SQLite or Redis if the app is ever run on more than one instance.

**Invite acceptance.**

- The flow keeps the current hashed one-time token.
- The invitee sets a password, or chooses "email code only".
- The email must match the invite.

## 7. Notifications (email + Telegram, one pipeline)

```
domain change ──(same tx)──► notifications + notification_outbox(channel, dedupe_key UNIQUE, status, attempts, next_at)
                                         │
                       one worker goroutine (wakes on commit signal or every 5s)
                                ├── email sender  → Resend
                                └── telegram sender → Bot API
```

**Events (v1):**

- assigned to a task or subtask
- a note on a task you're assigned to
- a task you're waiting on is now unblocked
- invitation sent
- daily digest of items due soon or overdue (opt-in)

**Delivery rules**

- Delivery is at-least-once. `dedupe_key` (e.g. `assigned:<task>:<user>`) prevents double sends.
- Backoff: 1m, 5m, 30m, 2h, then `dead`.
- Telegram **429** honors `retry_after`. A **403** (bot blocked or chat not found) marks the link revoked and stops retries.

**Preferences** (`notification_prefs`): user × channel × event, on or off. Quiet hours are skipped for v1.

**Templates.** Email uses `html/template` and `text/template`, embedded. Telegram uses HTML parse mode with escaped values and a 4096-char cap.

Email in dev uses a `log` sender that prints to stdout. This replaces the current copy-the-link workaround, and the link dialog stays too.

### Email transport and display names

One Gmail mailbox sits behind every message (`GMAIL_ACCOUNT` + `APP_PASSWORD`). That address is the envelope `From`; personalisation is the **display name only**, so recipients see a clean human name while a single account does the sending. `internal/mail` builds the header safely (quoted display name, CR/LF stripped, RFC 2047 subject) and is wired in now for invitations.

| Purpose | Display name | Used by |
|---|---|---|
| Brand / transactional | **Fieldline** | default, security and account mail |
| Product and project updates | **Fieldline Updates** | assignments, unblocked tasks, digests, status changes |
| Support and recovery | **Fieldline Support** | password resets, support replies |
| Person-triggered | **`<Name> via Fieldline`** | invitations and member-triggered updates |

Rationale: a site crew opens mail from a person they know more readily than mail from an app. Invitations and member-triggered updates therefore use `ViaName(actor)` → `"Raj via Fieldline"`; the address never changes. Batch and system mail use `Fieldline Updates`, and account or support mail uses the safe defaults above.

The API injects the interface via `api.Options.Mailer`, so tests and dev run without credentials (`Enabled()` is false and sending is skipped). Invitation mail is best effort: the invite and its link exist even if delivery fails, and the failure is logged.

## 8. Telegram

> **As built (2026-12-07).** Two bots, both on long polling; no webhook.
> The *client bot* (`TELEGRAM_BOT_TOKEN`) links accounts with an 8-character
> one-time code in `t.me/<bot>?start=<code>` (typed by hand as a fallback) and
> sends task-done, milestone-complete and assignment notices, best effort.
> The *ops bot* (`TELEGRAM_OPS_TOKEN`) sends every `slog.Error` to the
> developer, linked once with `fieldline telegram connect-ops`. The webhook,
> the outbox and Telegram sign-in codes below are not built yet.

**Setup.** Settings: `TELEGRAM_BOT_TOKEN` and `TELEGRAM_WEBHOOK_SECRET`.

- `fieldline serve` calls `setWebhook` with `secret_token` at startup.
- Updates arrive at `POST /projects/api/telegram/webhook`, and the handler checks the header `X-Telegram-Bot-Api-Secret-Token` in constant time.
- Dev uses `--telegram-poll` (long polling) instead of a public URL.
- The bot token is treated as a top-tier secret: never logged and never sent to the browser.

**Link an account** (requires a web session):

1. Settings → "Connect Telegram". The server creates a one-time token (hashed, 10-minute TTL) and returns `t.me/<bot>?start=link_<token>`.
2. The bot receives `/start link_<token>`, consumes the token and stores `telegram_links(user_id, chat_id, tg_user_id)`.
3. A `chat_id` is never accepted from the browser.

**Sign in with a Telegram one-time code:**

1. On the login page the user enters their email or username and taps "Send code to Telegram".
2. The browser sends `POST /auth/telegram/code {identifier}`.
   - If the account has a live link, the server creates a 6-digit code and stores only its hash. The code lives 5 minutes, allows 5 attempts, is single use, and is bound to this browser by a `fl_tgcode` cookie.
   - The response is **identical** whether or not the account exists or is linked, so this endpoint can't be used to discover accounts.
3. The bot sends the code to the linked chat with context: "Fieldline sign-in code **483 921**. Requested from *Chrome on Windows, IP 1.2.3.4*. Never share it. Not you? Ignore this."
4. The user types the code into the same browser, which sends `POST /auth/telegram/verify {code}` with its cookie. If it matches, that browser gets the session.

**Why a code and not a magic link.** A link tapped inside Telegram opens Telegram's in-app browser, so it would sign in *that* browser and not the laptop the user is on. A code typed into the original browser keeps the session where the user wants it. The browser binding also means a code leaked on its own is useless.

**Abuse limits:**

- 3 codes per account per 10 minutes, and a new code invalidates the previous one
- per-IP limits on both endpoints
- after 5 wrong attempts the code is burned
- every code issue and use is recorded in `audit_log`

Telegram never creates accounts, and an unlinked account never receives a code.

**Notifications.** The same linked chat receives the notifications from §7, controlled per event and channel in Settings.

**Bot commands:** `/mytasks`, `/today`, `/overdue`, `/mute 8h`, `/unlink`, `/help`. They are read-only and reuse the same queries as the web app.

## 9. Security hardening (beyond auth)

- **`http.Server` timeouts:**
  - `ReadHeaderTimeout` 5s
  - `ReadTimeout` 30s
  - `WriteTimeout` 60s
  - `IdleTimeout` 120s
- **Body limits.** `http.MaxBytesReader` on JSON bodies (100 KB) and on uploads (`FILES_MAX_BYTES`).
- **Uploads.**
  - The MIME type is sniffed with `http.DetectContentType` and must match the allowlist. The client's claim is not trusted.
  - `original_name` is sanitized for `Content-Disposition`.
- **SVG fix.** SVG is currently served inline, which is a stored-XSS risk. The rewrite either serves SVG only as a download or adds `Content-Security-Policy: sandbox` on file responses.
- **Headers:**
  - strict CSP for the SPA (`default-src 'self'`)
  - `X-Content-Type-Options: nosniff`
  - `Referrer-Policy: same-origin`
  - `frame-ancestors 'none'`
  - HSTS in production
- **Errors.** One `apiError{status, msg}` type. Internal errors are logged with a request ID and return a generic 500 that never leaks SQL.
- **Logging.** `slog` writes JSON, with tokens, passwords, OTPs and chat tokens redacted.
- **Audit.** `audit_log` (actor, action, project, target, at) records role changes, invites, admin actions and Telegram links.
- **CI.** `govulncheck` and `gosec`. Dependencies are pinned in `go.mod`.

## 10. Data migration from the Node DB

`fieldline import --from ./data/fieldline.sqlite --to ./data/fieldline-go.sqlite`. It always writes a new file and never modifies the source.

- The app tables copy almost 1:1, because the first Go migration is the current drizzle schema plus the new tables.
- Better Auth `user` + `account(password)` become `users` (`password_hash` keeps the legacy scrypt string and is rehashed on first login).
- `projects.owner_user_id` becomes an `owner` membership.
- The first owner becomes `superadmin`. Other users who own projects become `admin`, and everyone else becomes `member`.
- Sessions and verification tokens are dropped, so everyone signs in again once.
- Attachment files on disk are reused as they are (same `FILES_DIR`, same UUID names).
- The import is verified by row counts per table and printed.

## 11. Testing

- **Parity gate.** `server/api/integration.test.ts` already drives the real server over HTTP. Make the spawn command configurable (`FIELDLINE_BIN`), and replace its two Better Auth dependencies:
  - the in-process `createInvitedUser` becomes `fieldline user create`
  - `/auth/sign-in/*` paths become the new ones

  The **unchanged assertions** then run against the Go binary. Green here is the condition for starting new feature work.
- **Go tests.** `httptest` + a temp SQLite file per test. Table-driven unit tests cover the tricky rules: deadline rollup, cycle detection, `completed_at`, the last-owner guard, legacy scrypt verify, Telegram nonce lifecycle, and outbox retry. Time-dependent code uses `testing/synctest`.
- `go test -race ./...` runs in CI (Linux, cgo available). Locally there is no cgo, so `-race` is unavailable.

## 12. Phases and exit criteria

| # | Phase | Exit criteria |
|---|---|---|
| 0 | **Baseline.** `seed:demo`, then load-test the Node server (`oha`/`k6`: `/workspace`, task PATCH, sign-in). Record p50/p99, RSS, cold start | Numbers recorded in this doc |
| 1 | **Skeleton.** `go.mod`, config, `db.Open` + pragmas, migrations (current schema), slog, server timeouts, `/healthz`, SPA embed | `fieldline serve` serves the existing UI. `migrate` creates an identical schema (`sqlite3 .schema` diff is empty apart from the new tables) |
| 2 | **Auth.** users, sessions, password (argon2id + legacy scrypt), Origin check, rate limits, `admin create`, `user reset-password` | Can sign in with a password hash imported from the Node DB |
| 3 | **Core API parity.** All 30 existing routes: workspace (set-based), projects, milestones, tasks, subtasks, dependencies, deadlines, notes, files, invitations, members | **Parity suite green against the Go binary.** Frontend works with only the auth-ui change |
| 4 | **Roles.** Platform roles, multi-owner memberships, last-owner guard, admin UI (superadmin manages admins), audit log | Tests: admin creates a project, owner promotes a co-owner, a member can't create projects, the last owner can't leave |
| 5 | **Import.** `fieldline import` + verification | The real DB imports. Every user can sign in. Files open |
| 6 | **Notifications.** Outbox, worker, email sender, templates, prefs UI | Invitations and assignment email delivered (Gmail now, Resend optional). Retry and dedupe tests pass |
| 7 | **Telegram.** Webhook/poll, link, one-time code sign-in, commands, Telegram sender | Link → get an assignment ping → enter email on a fresh browser → code arrives in Telegram → signed in. A code used from another browser fails, and the 6th wrong attempt fails. A blocked bot revokes the link |
| 8 | **Hardening + perf.** Security headers, SVG fix, govulncheck/gosec clean, rerun the Phase 0 load test | Beats the baseline on p99 and RSS. Report recorded here |
| 9 | **Cutover.** Remove `server/`, Node deps and drizzle. Update README/AGENTS.md. Single-binary deploy (systemd unit or Dockerfile `FROM scratch`) | `main` runs Go only |
| 10 | **Postgres.** Placeholder rebind, `pgx`, migrations ported, `import` from SQLite, Postgres container in the test run | Parity suite and Go tests green on Postgres. Real data moved |

Phases 1–3 are the rewrite. Phases 4–7 are the new product. Nothing new ships before Phase 3 is green.

## 13. Decisions

1. **Frontend:** keep the vanilla Vite SPA, embedded in the binary (§1).
2. **Database:** SQLite now, written to be portable. Postgres is Phase 10 (§2).
3. **Sign-in:** admins and owners invite by email. The invitee sets a name, username and password. Sign-in is email *or* username + password, or a one-time code via Telegram once linked. Telegram is linked after the first sign-in and also carries notifications (§6, §8).
4. **Admins:** CLI command + an admin panel hidden from non-admins and enforced by the server (§4).

## 14. Progress (2026-12-03)

Done on the `go-rewrite` branch:

- **Phases 1–3:** the Go server serves every route the UI uses. The ported parity suite (`internal/api/api_test.go`) passes.
- **Phase 2:** auth is done; legacy hashes verify against real Better Auth vectors.
- **Phase 4:** done (2026-12-04). Platform roles, the admin-only project rule, the admin panel (accounts, roles, disable, password reset) and `audit_log` (migration 0002, which also adds `users.last_seen_at`). Still open: an admin making someone else a project owner.
- **Phase 5:** import is done. It was verified on a copy of the real database: counts match, `foreign_key_check` is empty and `integrity_check` is ok.
- **Phase 9:**
  - The Node backend, drizzle and scripts are removed.
  - The frontend moved to `web/` and is embedded.
  - The Better Auth client is gone from the UI.
  - The invite form is now email + optional name.
  - Accepting an invitation creates the account and signs the person in.

### Phase 0 baseline vs Go

Setup:

- Same demo data: 4 projects, 27 tasks, 3 users. The Go server ran on an import of the Node database.
- Windows 11 laptop, loopback, 2000 requests per row.
- Node ran with `NODE_ENV=production`.
- The load client is a small Go program; it reuses one signed-in session.

| | Node (Express + Better Auth + drizzle) | Go |
|---|---|---|
| `GET /workspace`, 1 client | 150 req/s, p50 6.0 ms, p99 19.8 ms | 934 req/s, p50 1.0 ms, p99 2.6 ms |
| `GET /workspace`, 16 clients | 179 req/s, p50 84.8 ms, p99 204.7 ms | 2414 req/s, p50 6.2 ms, p99 15.3 ms |
| `GET /session`, 16 clients | 879 req/s, p99 37.1 ms | 21975 req/s, p99 4.2 ms |
| Sign-in (one request, includes hashing) | 191 ms | 106 ms |
| RSS after load | 230 MB | 69 MB |
| Cold start to first response | about 5.5 s (tsx) | about 0.6 s, including process spawn |

Not yet measured: task PATCH under load (single writer).
