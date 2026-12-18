# Findings

What the December 2026 planning and review established, and where each item is
handled in `docs/build-plan.md`. The repro tests are in `docs/review-tests/` as
reference text. They were written against the SQLite harness, so each step
rewrites the ones it needs as real tests.

## State of things

- Nothing is live. The Railway deployment is a demo with test data.
- Railway: project `fieldline`, service `fieldline`, trial plan, region US East,
  volume `fieldline-volume` at `/data`. It deploys branch `go-rewrite` from the
  `KidCoderT` GitHub repository. Outgoing Gmail SMTP works there with the
  credentials from `.env`.
- Two public GitHub repositories hold the code: `KidCoderT/…` and
  `suniltejas/…`.
- The Railway service and the local `.env` share the same Telegram bot tokens
  and Gmail account. Two running processes cannot both poll one bot token.

## Design review: six verified findings

Three independent reviewers attacked the workspace design against commit
`4544e5b`. Each finding below was reproduced by a test and rerun.

| # | Finding | Cause | Handled in |
| --- | --- | --- | --- |
| 1 | One client becomes an owner of another client's project. Client B invites an address as lead. Client A invites the same address to a throwaway project, opens the link himself, and the new account joins both. | The inviter is given the link, nothing proves who opens it, and one link accepts every open invitation for that address. | Step 2 |
| 2 | Any owner can test whether an address has an account. The person is added without consent, and the owner's people list shows their app-wide last-seen time. | Existing accounts join at once, with a different response. | Step 2 |
| 3 | Mapping the old roles onto the new ones both removes and grants access. | The first draft had no role that matched manager, editor or viewer exactly. | Step 4 defines the roles afresh. Its migration maps editors to members with both switches on and viewers to both off; an editor loses changes to others' tasks, which is intended. |
| 4 | Building a workspace per existing primary owner puts clients' projects in the admin's workspace. | Today an admin creates the project and the client is only the lead. | No migration. Step 3 makes the workspace owner the primary owner. |
| 5 | One paid project can be emptied, renamed and reused for another job. | The fee is charged only when the project row is created. | Accepted. Step 3 logs renames and location changes and caps storage. |
| 6 | Rebuilding `projects` or `users` the way migration 0005 rebuilt tables deletes every child row, with no error. | `DROP TABLE` cascades while foreign keys are on. | Gone with SQLite in step 1. |

Held up under test: the slot statement. 40 concurrent creates against 3 paid
slots produced exactly 3 projects.

## Step 2 review: three verified findings

| # | Finding | Outcome |
| --- | --- | --- |
| 7 | A lead invitation that was declined, revoked or expired left the email in `projects.lead`. Accepting any later invitation to that project, even one a manager sent, made the person lead. | Fixed in step 2 |
| 8 | The decline audit entry carried the declining account as actor, so the inviter's audit view showed that person's name. | Fixed in step 2 |
| 9 | A pending assignee id is `pending:` plus an unsalted SHA-256 of the email. A member who sees one on a subtask can confirm a guessed address offline. This predates step 2. | Fixed in step 4 (`TestPendingIDs`) |

Held up: eight concurrent accepts of one invitation made one membership, and
an address in upper case with spaces bound to the right account.

## Step 3 review: seven verified findings

All fixed in step 3.

| # | Finding |
| --- | --- |
| 10 | A correcting payment could leave a workspace with fewer paid slots or bytes than it already used. |
| 11 | Posting a junk file with a chosen length showed any uploader the workspace's free storage to the byte, without storing anything. |
| 12 | `seed` used any workspace named "Demo workspace", including a client's, and deleted that client's project of the same name. |
| 13 | Renaming a demo project and seeding again left five projects on four paid slots. |
| 14 | A payment amount had no bounds. `--amount 1e20` and `--amount NaN` were stored as the most negative 64-bit number. |
| 15 | An amount between -0.99 and -0.01 was audited without its minus sign. |
| 16 | The owner's audit view named the superadmin who recorded a payment. |

Held up: 20 concurrent corrections against one slot, a chunked upload past
the allowance, a Telegram photo that understated its size, restoring a file
when storage is full, moving a task into another workspace's project, and
every `/admin` and `/system` route as another workspace's owner or a former
owner.

Tests for each finding:

- 1: `TestAdvInviteLinkTakeover`, `TestAdvEmailSquatting`,
  `TestAdvInviteLinkTakesOverOtherClientsInvitation`
- 2: `TestAdvAccountOracle`, `TestAdvInviteProbesAnotherClientsPeople`
- 3: `TestAdvMigrationMapping`, `TestAdvMigrationMappingChangesAccess`,
  `TestProbeManagerToOwnerGains`, `TestProbeEditorMigrationLosesEdits`,
  `TestProbeViewerMigration`, `TestProbeOpenInvitations*`
- 4: `TestProbeMigrationWorkspaceOwner`, `TestProbeMigrationNullPrimaryOwner`
- 5: `TestAdvOneSlotManyJobs`, `TestAdvOnePaidProjectServesEveryJob`
- 6: `TestAdvSchemaChangeRebuildWipesData`
- Slots: `TestAdvSlotRace`, `TestAdvSlotStatement`

## Step 4 review: six verified findings

All fixed in step 4.

| # | Finding |
| --- | --- |
| 17 | A planning member who owned one subtask of a task could move the task under their own milestone, gain every sibling subtask, and remove the task from the original milestone assignee's part. |
| 18 | A member could delete their own notes and files on a task they no longer had access to. |
| 19 | The "X is done, so Y can start" notice named X to a member who could not see X. |
| 20 | A task update response listed hidden predecessor ids. With an id, a planning member could link a new task to the hidden one and follow its status through the blocked flag. |
| 21 | An invitation kept granting manager after its sender was demoted to member. |
| 22 | A co-owner could withdraw the primary owner's lead invitation, directly or by clearing the lead. |

Held up: version conflicts on hidden tasks, cross-project milestone ids,
assignee changes, self-promotion, the removed viewer and editor roles,
pending ids from another project, Telegram `/done` and `/today`, concurrent
identical updates writing one `task_events` row, and archived projects.

## Facts about the current code that shape later steps

- A superadmin has no access to project content without a membership
  (`projectAccess` reads only `project_memberships`).
- Since step 4 only the workspace owner (the primary owner) makes, changes or
  removes co-owners, including by naming someone else lead (`memberChange`).
- Since step 4 `task_events` records each change of a task's status or due
  date, for the reports in step 7.
- The page narrows below 760 px, but tables keep `min-width:650px`. There is no
  web app manifest and no camera capture on the file input.
- The file input accepts images and PDF. HEIC is not in the server allowlist,
  so step 5 converts photos to JPEG in the browser.
- Reminders are one fixed message at 08:00 for tasks due tomorrow.
- Deleting a task or milestone is permanent. Notes and files are soft-deleted
  for three days.

## Launch audit: open items

| Item | Handled in |
| --- | --- |
| Go 1.27.4 has six standard-library vulnerabilities fixed in 1.27.5 (GO-2026-7037, 7038, 7039, 7049, 7051, 7052). | Step 6 |
| Vite 8.3.x has one high-severity advisory, fixed in 8.4.4. Development only. | Step 6 |
| `APP_ORIGIN` on Railway has no `https://`, so cookies are not marked secure and emailed links are malformed. | Step 6 |
| Railway stops reading `railway.json` on 1 January 2027. | Step 6 |
| The container runs as root. | Step 10 |
| Uploaded files have no backup. | Step 10 |
| A full disk during upload is not handled. | Step 10 |
| Both GitHub repositories are public. | Step 10 |

## AI assistant connection: what the vendors require

Read on 18 December 2026.

- Claude accepts a remote MCP server with OAuth through dynamic client
  registration or a client ID metadata document, or with no authentication,
  without approval from Anthropic. Its redirect URI is
  `https://claude.ai/api/mcp/auth_callback`.
  ([source](https://claude.com/docs/connectors/building/authentication.md))
- ChatGPT accepts OAuth, no authentication, or a mix. It asks the user to
  confirm write actions and treats a tool without `readOnlyHint` as a write.
  Which plans allow write actions is not stated.
  ([source](https://developers.openai.com/api/docs/guides/developer-mode.md))
- The official Go SDK is `github.com/modelcontextprotocol/go-sdk`. Its `auth`
  package has OAuth helpers. Confirm the Streamable HTTP handler when step 9
  starts.

## Pricing research, for when prices are set

- Most construction software that states a policy lets subcontractors and
  clients in free.
- The one public Indian benchmark found was Onsite, at ₹12,000 per user per
  year with a five-user minimum.
- Charging per project is rare as a headline price. It usually appears as a
  cap inside a tier.
