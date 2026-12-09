# Next features: plan

Status: **agreed, 8 Dec 2026**, after council round 1 (Fable and Astra). There are five streams of work. Each runs in its own worktree, branched off `go-rewrite`.

## Decisions

| Topic | Decision |
|---|---|
| Invalid email | Reject an address whose domain can't receive mail, such as `coder5205@gmail.con`. |
| Email suggestions | Suggest only people from projects where you can invite. A brand-new email can still be typed in full. |
| Invite name field | Remove it. New users enter their own name when they sign up. Pending people show by email to anyone who can assign work. |
| Roles | Four fixed roles: viewer, editor, **manager**, owner. No per-person switches. |
| Viewers | Viewers see every milestone, plus their own assigned tasks. On those tasks they update status and add notes and photos. This role covers subcontractors and clients. |
| Owners | Each project has one **primary owner**, who has power over the co-owners (see "Owners"). |
| Email notifications | Only for "you were assigned". Everything else goes to Telegram only. |
| Deleted notes and files | Restorable for **3 days**, then removed for good. The audit log keeps a permanent record. Authors can delete their own. |
| Deleted tasks, subtasks and milestones | Still permanent. The confirm dialog says what goes with them, and the audit log lists every file and note lost. |
| Project lead | Chosen as a person, by email, with the same suggestions as invites. When the lead isn't the creator, they become a **co-owner**: straight away if they have an account, otherwise when they accept. Only owners can change the lead. |
| Admin portals | **Admin** (a paying customer) sees only the projects they own and the people in them, plus those projects' audit log. **Superadmin** sees everything and handles every account-level action. Several customers share one deployment; the company and billing model is parked in `docs/later/companies-model.md`. |
| Projects | Owners archive. Only a superadmin deletes, and only a project that is already archived. |
| Later round | Phone card layout; drawing revisions, RFIs and inspections; blocking completion while work is still open. |

## Roles

| Can… | Viewer | Editor | Manager | Owner |
|---|---|---|---|---|
| See every milestone (name, date, status) | ✓ | ✓ | ✓ | ✓ |
| See tasks | assigned to them | all | all | all |
| Update status, add notes and photos | on assigned tasks | ✓ | ✓ | ✓ |
| Add and edit tasks and subtasks | | ✓ | ✓ | ✓ |
| Delete their own notes and files (restorable for 3 days) | ✓ | ✓ | ✓ | ✓ |
| Delete any note or file; restore; delete tasks and subtasks | | | ✓ | ✓ |
| Create, edit and delete milestones | | | ✓ | ✓ |
| Edit project details | | | ✓ | ✓ |
| Invite people; change and remove editors and viewers | | | ✓ | ✓ |
| Make someone a manager or owner; change managers | | | | ✓ |
| Archive and unarchive the project | | | | ✓ |
| Demote or remove co-owners; hand over the primary title | | | | primary owner only |

Creating projects stays a **platform** permission, for admins and superadmins only. Deleting a project is for superadmins only.

Who usually gets which role:

| Person | Role |
|---|---|
| Office principal who creates the project | primary owner |
| Project manager over everyone | co-owner |
| Site PM, deputy | manager |
| Architect, design lead, site supervisor | editor |
| Subcontractor crew lead (for example, electrical) | viewer |
| Client | viewer |

```mermaid
flowchart TD
  subgraph Platform["Platform role (whole app)"]
    SA[Superadmin] -->|manages| AD[Admin]
    AD -->|manages| ME[Member]
    SA -->|can| CP[Create a project]
    AD -->|can| CP
    SA -->|only one who can| DP[Delete an archived project]
  end
  CP -->|creator becomes| PO
  SA -.->|"CLI: set-owner (recovery)"| PO
  subgraph Project["Project role (per project)"]
    PO[Primary owner] -->|"makes, demotes, removes"| OW2[Co-owner]
    PO -->|hands title to| OW2
    OW2 -->|"makes more co-owners; steps down"| OW2
    OW2 -.->|"can't touch"| PO
    OW["Any owner"] -->|makes, changes, removes| MG[Manager]
    OW -->|invite, change, remove| ED[Editor]
    MG -->|invite, change, remove| ED
    OW -->|invite, change, remove| VW[Viewer]
    MG -->|invite, change, remove| VW
  end
```

```mermaid
flowchart LR
  V["Viewer: all milestones, own tasks; status, notes and photos on own tasks"] -->|"+ see and edit all tasks"| E[Editor]
  E -->|"+ milestones, + delete and restore anything, + project details, + invite and manage editors and viewers"| M[Manager]
  M -->|"+ make managers and owners, + archive and unarchive"| O[Owner]
```

### Owners

- Every project has exactly one **primary owner**, starting with whoever created it.
- The primary owner can demote or remove any co-owner, and can hand the primary title to a co-owner. After a handover, the old primary owner stays on as a co-owner.
- Co-owners can make more co-owners and managers, but can't change the primary owner or each other. Each co-owner can step down.
- Nobody can remove or demote the primary owner from inside the app, so a project always has one. If the primary owner leaves, a superadmin runs `fieldline project set-owner` (B5).
- A manager can't change another manager or any owner.

## Stream A: Invites (`feat/invites`)

**A1. `feat(api)`: reject email domains that can't receive mail.**
- The handler checks the domain **before** the store transaction, so a slow lookup never holds the single writer connection. The lookup has a 2-second timeout.
- It uses `net.LookupMX`, falling back to `LookupHost`.
- The check is skipped when the email already belongs to an account.
- If the domain has no records, or has a null MX record (host `.`), the invite is refused with 400: "gmail.con can't receive email. Check the spelling."
- If the lookup itself fails (a timeout, or no network), the invite goes through.
- The lookup goes in `api.Options`. Tests pass nil, which skips the check.

**A2. `feat(store)`: contacts for suggestions.**
- Add `Store.Contacts` and `GET /contacts?project={id}`. The `project` parameter is optional, so the Create project dialog can use it too.
- It returns `{email, name}` for members of projects where the caller is a manager or owner, leaving out anyone already in the given project.
- Platform admins and superadmins can always call it, so they can create projects. Otherwise only managers and owners can. Everyone else gets an empty list.

**A3. `feat(store,web)`: suggestions in the invite form; remove the name field.**
- The email input gets a native `<datalist>` filled from A2.
- When the typed email matches a contact, the form shows "Ravi Kumar · joins right away".
- The name field is removed from the form, from `InviteInput` and from the API. The `invitations.name` column stays, left empty.
- Pending invitation emails become visible to editors, managers and owners, so assigning work to a pending person shows their email instead of "Invited person". Today only owners see them ([projects.go:315](../internal/store/projects.go)).

**A4. `feat(web)`: cancel pending invitations.**
- Add a "Cancel" button, with a confirm step, next to each pending invitation.
- It calls the existing `DELETE /projects/{id}/invitations/{invitationId}`.

## Stream B: Roles (`feat/roles`)

**B1. `refactor(store)`: permissions instead of role lists.**
- Add `type Perm`, one table `perms map[Role][]Perm`, and `requirePerm(…, PermX)`. These replace `canEdit` and every role list passed to `requireRole`.
- Also convert the role names written directly into SQL and responses:
  - `MatchTasks`, which serves Telegram `/done` and photos ([telegram.go:172](../internal/store/telegram.go))
  - `p.Role = Owner` ([projects.go:110](../internal/store/projects.go))
  - the owner-only email lists ([projects.go:301](../internal/store/projects.go) and 315)
  - the notice recipient queries in `telegram.go`
- Behaviour doesn't change, so the existing tests must pass unchanged.

**B2. `feat(db)`: migration `0005_roles.sql`.**
- Rebuild `project_memberships` and `invitations` so their `CHECK` allows `manager`.
- Recreate their indexes, including the partial unique index on invitations.
- Add `projects.primary_owner_id`. Fill it with `created_by_user_id` if that person is still an owner, otherwise with the earliest owner membership.
- Add `projects.lead_user_id`, which can be null. The existing free-text `lead` stays as the label for older projects, and holds the email while a lead's invitation is pending.
- Allow `owner` in `invitations.role`. Only the project-lead path in B8 creates such an invitation.

**B3. `feat(store)`: the manager role, co-owners and the primary owner.**
- Fill in `perms` from the role table.
- `SetMemberRole` and `RemoveMember` follow the rules under "Owners".
- A co-owner can step down: make themselves a manager, or leave the project.
- `POST /projects/{id}/primary-owner {userId}` hands over the primary title. Only the primary owner can call it, and the target must be a co-owner.
- Invitations can carry the manager role, but never owner.
- Every role change, step-down and handover goes through `audit()`.
- Tests cover every row of the role table and every owner rule.

**B4. `feat(store)`: viewers work on their own tasks.**
- A viewer assigned to a task, or owning one of its subtasks, can:
  - change the status of that task and its subtasks
  - add notes and files to them
  - use Telegram `/done` and send photos for it
- This covers `UpdateTask` (status only), `UpdateSubtask` (status only), `AddNote`, `UploadTarget` and `MatchTasks`.
- Every other field stays editor-only, and the server rejects attempts to change it.

**B5. `feat(store)`: what viewers can see.**
- Viewers see every milestone's name, date and status ([workspace.go:256](../internal/store/workspace.go) stops filtering milestones). Milestone notes and files stay hidden from them.
- Each task in the workspace gets a server-computed `blocked` flag. A viewer's tasks lose the links to tasks they can't see, so today the UI never shows those as blocked.

**B6. `feat(api,web)`: the UI follows permissions.**
- Each project returns `permissions: [...]`, and the UI checks `can('milestones')` instead of comparing role names.
- Buttons the user can't use are hidden.
- The role picker offers Manager, plus Owner for owners.
- Picking Owner asks for confirmation: "Make Ravi a co-owner? Only the primary owner can undo this."
- The project dialog's Lead field becomes an email input with the A2 suggestions. It's read-only for anyone who isn't an owner.
- The primary owner gets a "Primary owner" badge and a "Make primary owner" button on each co-owner. A co-owner gets "Step down" on their own row.

**B8. `feat(store)`: the project lead is a person and becomes a co-owner.**
- `ProjectInput` and `ProjectPatch` take `leadEmail` in place of the free-text `lead`. The value is checked with `normalizeEmail`, and the A1 domain check runs in the handler.
- When creating a project:
  - If the lead is the creator, they're set as the lead and nothing else happens.
  - If the lead has an account, they're added as an **owner** (a co-owner) in the same transaction, and `lead_user_id` is set.
  - Otherwise an invitation with role `owner` is created, and `lead` holds the email. When it's accepted, `AcceptInvitation` sets `lead_user_id`.
- Only owners can change the lead, because the change creates a co-owner. Managers can still edit the other project details.
- The new lead becomes a co-owner. The previous lead stays a co-owner until the primary owner demotes them.
- The workspace shows the lead's name.
- Audited, and the new lead gets an "assigned" notice (see C2).

**B7. `feat(cli)`: superadmin recovery.**
- `fieldline project set-owner <project> <username|email>` makes that person the primary owner, adding them as an owner if needed.
- It is audited.
- A superadmin screen for this is deferred.

## Stream C: Notifications (`feat/notify`)

**C1. `refactor`: one dispatcher for notices.**
- `store.Notice` carries `UserIDs`. The Telegram sender resolves them to linked chats.
- `emit` stops dropping notices that have no chats ([telegram.go:35](../internal/store/telegram.go)).
- `OnNotice` moves out of `telegram.Start` ([client.go:193](../internal/telegram/client.go)) into a dispatcher in `cmd/fieldline`, so notices flow even without Telegram.
- Behaviour doesn't change.

**C2. `feat(notify)`: email for assignments.**
- `Notice` gets `Email bool` and `Subject`. The dispatcher sends mail through `internal/mail`: best effort, in a goroutine.
- Only `assignedNotice` sets `Email`. `pending:` assignees are skipped, because their invitation already covers them.
- Tests use the fake mailer.

**C3. `feat(store)`: completed tasks go to owners, managers and assignees.**
- Today every editor hears about every completed task. Only these people should.
- The person who completed it is never notified.

**C4. `feat(store)`: notices for shared files and notes.**
- Adding a note or a file to a task or subtask notifies the project's owners and managers, plus the task's assignees, except the person who added it.
- This goes out on Telegram only.
- A Telegram photo with a caption sends **one** combined notice.

## Stream D: Archive and history (`feat/archive`), after B is merged

**D1. `feat(db)`: migration `0006_soft_delete_archive.sql`.**
- Add `deleted_at` and `deleted_by_user_id` to `notes` and `attachments`.
- Add `archived_at` to `projects`.

**D2. `feat(store)`: soft-delete and restore notes and files.**
- Deleting sets the two columns and writes `audit()`.
- Authors can delete their own notes and files. Managers and owners can delete anyone's.
- Every **user-facing** read adds `deleted_at IS NULL`. Grep `FROM notes` and `FROM attachments`, and start with `Store.Attachment`, the download route.
- Cleanup paths must **still include** soft-deleted rows, or their files stay on disk forever:
  - `deleteAttachmentsOf` ([content.go:242](../internal/store/content.go))
  - project delete ([projects.go:123](../internal/store/projects.go))
  - task, subtask and milestone deletes
- `GET …/deleted` lists the last 3 days' deletions to managers and owners. `POST …/restore` brings an item back, and is audited.

**D3. `feat(serve)`: purge after 3 days.**
- An hourly goroutine removes rows deleted more than 3 days ago, together with their files.

**D4. `feat(web)`: "Recently deleted" in the task view.**
- Managers and owners see "Note deleted by Ravi · 8 Dec", with a Restore button.

**D5. `feat(store)`: archive projects.**
- Owners archive and unarchive.
- `requirePerm` refuses changes to an archived project with 409 "Project is archived". Reads and unarchiving are exempt.
- These paths skip `requirePerm`, so each needs its own archived check:
  - Accepting an invitation to an archived project skips that project ([invitations.go:199](../internal/store/invitations.go), [:219](../internal/store/invitations.go)).
  - Morning reminders and `/today` leave archived projects out.
- `GET /workspace` hides archived projects unless `?archived=1`. The filter goes in `memberOf` ([store.go:134](../internal/store/store.go)).

**D6. `feat(admin)`: only a superadmin deletes, and only archived projects.**
- `DELETE /system/projects/{id}` (E4) skips the membership check. It requires a superadmin and an archived project.
- The System portal lists archived projects, each with a Delete button. You confirm by typing the project name.
- The owner's Delete button becomes Archive.

**D7. `feat(store,web)`: say what a cascading delete destroys.**
- Deleting a task, subtask or milestone shows how many files and notes go with it. The audit record names each one.
- Milestone delete keeps refusing while the milestone still has tasks.

**D8. `feat(web)`: archive in the UI.**
- An Archive or Unarchive button, an "Archived" filter, and a read-only banner on archived projects.

## Stream E: Admin and System portals (`feat/portals`)

**Model.**
- A platform **admin** is a paying customer. They can create projects, and they see only the projects they own (as primary owner or co-owner) and the people in them.
- A **superadmin** (the developers and app managers) sees everything.
- Several paying customers share one deployment; nothing is scoped by company. The company and billing model is parked in [docs/later/companies-model.md](later/companies-model.md).

| Portal | Who | What |
|---|---|---|
| **Admin** (`/admin`) | admins | People in the projects they own, with each person's role in those projects. The audit log for those projects only. |
| **System** (`/system`) | superadmins | Every account (create, disable, reset password, change platform role, make someone an admin); the full audit log; health and storage; deleting archived projects (D6); setting a project owner (B7). |

**Account actions move to the System portal.** One person can be in several admins' projects, so one admin disabling a login or setting a password would affect other admins' projects. Admins manage people **per project**, through the People dialog: invite, change role, remove.

**E1. `feat(db,store)`: record each audit entry's project.**
- Migration `0007_audit_project.sql` adds `audit_log.project_id`, which can be null.
- `audit()` fills it in for every project-level action.
- Older entries stay without a project, so only superadmins see them.

**E2. `feat(store)`: an admin's view is scoped to the projects they own.**
- `AuditLog`: an admin sees entries whose `project_id` is a project where they are an owner. A superadmin sees everything.
- `AdminUsers`: an admin sees only members of the projects they own, and each person's role there. Superadmin accounts never appear.
- Paging and filters: `GET /admin/audit?project=&user=&before=`.

**E3. `feat(store,api)`: account actions become superadmin-only.**
- `AdminCreateUser`, `AdminUpdateUser` (disable, platform role) and `AdminSetPassword` move under `/system/users`. Admins get 404 on them.
- Only a superadmin can make someone an admin, which is the "customer we decide on".

**E4. `feat(api)`: the System API.**
- `GET /system/status`: version, uptime, database size, size of `FILES_DIR`, free disk, and counts.
- `POST /system/projects/{id}/owner`: B7, available from the UI.
- `DELETE /system/projects/{id}`: D6's delete.
- Each route is superadmin-only and returns 404 for anyone else.

**E5. `feat(web)`: separate Admin and System pages.**
- `admin.js` shows the people and the audit log for the admin's own projects, read-only. Changes to people go through each project's People dialog.
- A new `system.js` holds accounts, status, archived projects and owner recovery.
- The navigation shows System only to superadmins.

## How it runs

- **Backend in parallel, UI one branch at a time.** The page templates in `web/src/app.js` are single long lines, so parallel UI edits conflict badly.
- **Wave 1 (backend, three worktrees in parallel):** A1 and A2; B1, B2, B3, B4, B5, B7 and B8; C1 to C4.
- **Merge order:** B, then C, then A. Each branch is rebased on the previous one, and `go test`, `go vet` and `gofmt` run after every merge.
- **Wave 2 (UI, in order, on `go-rewrite`):** A4, A3, B6.
- **Wave 3 (two worktrees in parallel):**
  - Stream D backend: D1, D2, D3, D5, D6, D7.
  - Stream E backend: E1 to E4. D6's delete lands in E4's System routes; whichever merges second adapts.
- **Wave 4 (UI, in order):** D4, D8, E5.
- **Finish:**
  - Update `AGENTS.md`: roles, viewers, owners, notices, archive.
  - Run `npm run build` and the full test suite.
  - Do a manual pass in the browser.
  - Run council round 2 on the finished branch.
- **Every branch:**
  - One Conventional Commit per task.
  - Tests in the same commit as the code they cover.
  - Nothing is pushed to GitHub until you say so.

## Council review

Rounds: 1 (review of the plan)

| Delegate | Round 1 |
| --- | --- |
| Claude Fable | 5/10 |
| GPT Astra | 6/10 |
