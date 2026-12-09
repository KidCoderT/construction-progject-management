// System page, for superadmins: health and storage, every account, every
// project and the full audit log. The server answers 404 to everyone else.
import { api } from './api.js';
import { auditTable, escapeHtml, when } from './admin.js';

const $ = (selector) => document.querySelector(selector);
const roleNames = { superadmin: 'Superadmin', admin: 'Admin', member: 'Member' };
const roleTone = { superadmin: 'red', admin: 'blue', member: 'gray' };
const VOLUME_BYTES = 0.5 * 1024 ** 3; // the deployment's volume holds the database and the files
const megabytes = (bytes) => `${(bytes / 1024 ** 2).toFixed(1)} MB`;
const duration = (seconds) => (seconds >= 86400
  ? `${Math.floor(seconds / 86400)} d ${Math.floor((seconds % 86400) / 3600)} h`
  : `${Math.floor(seconds / 3600)} h ${Math.floor((seconds % 3600) / 60)} min`);

let me = null;
let users = [];
let projects = [];
let toast = () => {};
let refresh = async () => {};

function userRow(user) {
  const roleCell = user.canManage
    ? `<select data-system-role="${escapeHtml(user.id)}" aria-label="Platform role for ${escapeHtml(user.name)}">${Object.keys(roleNames).map((role) => `<option value="${role}" ${role === user.platformRole ? 'selected' : ''}>${roleNames[role]}</option>`).join('')}</select>`
    : `<span class="badge ${roleTone[user.platformRole]}">${roleNames[user.platformRole]}</span>`;
  const projectChips = user.projects.length
    ? user.projects.map((project) => `<span class="dep-chip done">${escapeHtml(project.name)} · ${escapeHtml(project.role)}</span>`).join('')
    : '<span class="muted">No projects</span>';
  const actions = user.canManage
    ? `<button class="button subtle" type="button" data-system-password="${escapeHtml(user.id)}">Reset password</button><button class="button ${user.disabled ? 'subtle' : 'danger'}" type="button" data-system-disable="${escapeHtml(user.id)}">${user.disabled ? 'Enable' : 'Disable'}</button>`
    : '<span class="muted">You</span>';
  return `<tr class="${user.disabled ? 'admin-disabled' : ''}"><td><strong>${escapeHtml(user.name)}</strong>${user.disabled ? ' <span class="badge amber">Disabled</span>' : ''}<span class="secondary">@${escapeHtml(user.username)} · ${escapeHtml(user.email)}</span></td><td>${roleCell}</td><td><div class="admin-projects">${projectChips}</div></td><td><span class="secondary">${escapeHtml(when(user.lastSeenAt))}</span></td><td><div class="admin-actions">${actions}</div></td></tr>`;
}

function projectRow(project) {
  const id = escapeHtml(project.id);
  return `<tr><td><strong>${escapeHtml(project.name)}</strong>${project.archivedAt ? ' <span class="badge gray">Archived</span>' : ''}<span class="secondary">${escapeHtml(project.stage)} · ${project.members} people · ${project.files} files</span></td><td>${project.primaryOwner ? escapeHtml(project.primaryOwner) : '<span class="muted">None</span>'}</td><td><div class="admin-actions"><button class="button subtle" type="button" data-system-owner="${id}">Set owner</button>${project.archivedAt ? `<button class="button danger" type="button" data-system-delete="${id}">Delete</button>` : ''}</div></td></tr>`;
}

export async function renderSystem(currentUser, notify, onChange) {
  me = currentUser;
  toast = notify;
  refresh = onChange;
  const view = $('#view');
  view.innerHTML = '<div class="content"><p class="muted">Loading system status…</p></div>';
  let status, entries;
  try {
    [status, { users }, { projects }, { entries }] = await Promise.all([api.systemStatus(), api.systemUsers(), api.systemProjects(), api.systemAudit()]);
  } catch (error) {
    view.innerHTML = `<div class="content"><div class="empty"><strong>System page unavailable</strong>${escapeHtml(error.message)}</div></div>`;
    return;
  }
  const used = status.databaseBytes + status.filesBytes;
  const percent = Math.min(100, Math.round((used / VOLUME_BYTES) * 100));
  view.innerHTML = `<div class="content">
    <div class="page-title-row"><div><p class="eyebrow">Platform</p><h1>System</h1><p class="subhead">Health, storage, every account and project, and the full record of who changed what.</p></div><div class="title-actions"><button class="button primary" type="button" data-system-create>＋ New account</button></div></div>
    <section class="stats" aria-label="Status"><div class="stat"><span>Accounts</span><strong>${status.accounts}</strong><small>${users.filter((user) => user.disabled).length} disabled</small></div><div class="stat"><span>Projects</span><strong>${status.projects}</strong><small>${projects.filter((project) => project.archivedAt).length} archived</small></div><div class="stat"><span>Files</span><strong>${status.files}</strong><small>Uploaded</small></div><div class="stat"><span>Uptime</span><strong>${escapeHtml(duration(status.uptimeSeconds))}</strong><small>${escapeHtml(status.version)}</small></div></section>
    <div class="section-heading"><h2>Storage</h2><span>${megabytes(used)} of 0.5 GB</span></div>
    <div class="panel storage-panel"><div class="progress" role="progressbar" aria-valuenow="${percent}" aria-valuemin="0" aria-valuemax="100"><i style="width:${percent}%"></i></div><p class="secondary">Database ${megabytes(status.databaseBytes)} · Files ${megabytes(status.filesBytes)} · ${percent}% of the volume used</p></div>
    <div class="section-heading"><h2>Accounts</h2><span>${users.length} total</span></div>
    <div class="panel table-wrap"><table><thead><tr><th>Person</th><th>Platform role</th><th>Projects</th><th>Last active</th><th></th></tr></thead><tbody>${users.map(userRow).join('')}</tbody></table></div>
    <div class="section-heading"><h2>Projects</h2><span>Archived first</span></div>
    <div class="panel table-wrap">${projects.length ? `<table><thead><tr><th>Project</th><th>Primary owner</th><th></th></tr></thead><tbody>${projects.map(projectRow).join('')}</tbody></table>` : '<div class="empty"><strong>No projects yet</strong></div>'}</div>
    <div class="section-heading"><h2>Activity</h2><span>Latest ${entries.length}</span></div>
    <div class="panel table-wrap">${auditTable(entries, new Map(projects.map((project) => [project.id, project.name])))}</div>
  </div>`;
}

const findUser = (id) => users.find((user) => user.id === id);
const findProject = (id) => projects.find((project) => project.id === id);

// The workspace reloads after every change, since the sidebar can change too; that renders this page again.
async function act(operation, message) {
  try {
    await operation();
    await refresh(message);
  } catch (error) { toast(error.message); }
}

function showError(form, message) {
  const error = form.querySelector('.form-error');
  error.textContent = message;
  error.hidden = !message;
}

document.addEventListener('click', (event) => {
  const target = event.target.closest('button');
  if (!target || !me) return;
  if ('systemCreate' in target.dataset) {
    const form = $('#systemUserForm');
    form.reset();
    showError(form, '');
    $('#systemUserDialog').showModal();
  } else if (target.dataset.systemPassword) {
    const user = findUser(target.dataset.systemPassword);
    const form = $('#systemPasswordForm');
    form.reset();
    showError(form, '');
    form.elements.userId.value = user.id;
    $('#systemPasswordFor').textContent = `${user.name} (@${user.username}) will be signed out everywhere.`;
    $('#systemPasswordDialog').showModal();
  } else if (target.dataset.systemDisable) {
    const user = findUser(target.dataset.systemDisable);
    if (!user.disabled && !confirm(`Disable ${user.name}? They are signed out now and can't sign in until re-enabled. Their project memberships stay.`)) return;
    act(() => api.systemUpdateUser(user.id, { disabled: !user.disabled }), `${user.name} ${user.disabled ? 're-enabled' : 'disabled'}`);
  } else if (target.dataset.systemOwner) {
    const project = findProject(target.dataset.systemOwner);
    const user = prompt(`Make whom the primary owner of “${project.name}”? Enter their username or email. They become an owner if they aren't one.`);
    if (!user?.trim()) return;
    act(() => api.systemSetOwner(project.id, user.trim()), `Primary owner of ${project.name} changed`);
  } else if (target.dataset.systemDelete) {
    const project = findProject(target.dataset.systemDelete);
    const typed = prompt(`Delete “${project.name}” for good, with all its tasks, notes and files? This cannot be undone. Type the project name to confirm.`);
    if (typed === null) return;
    if (typed.trim() !== project.name) { toast('The name did not match, so nothing was deleted'); return; }
    act(() => api.systemDeleteProject(project.id), `${project.name} deleted`);
  }
});

document.addEventListener('change', (event) => {
  const select = event.target.closest('[data-system-role]');
  if (!select) return;
  const user = findUser(select.dataset.systemRole);
  const role = select.value;
  if (!confirm(`Make ${user.name} ${roleNames[role].toLowerCase()}?${role === 'member' ? ' They will no longer be able to create projects.' : ''}`)) {
    select.value = user.platformRole;
    return;
  }
  act(() => api.systemUpdateUser(user.id, { platformRole: role }), `${user.name} is now ${roleNames[role].toLowerCase()}`);
});

$('#systemUserForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const values = Object.fromEntries(new FormData(form));
  if (values.password !== values.confirmPassword) return showError(form, 'Passwords do not match');
  delete values.confirmPassword;
  try {
    const user = await api.systemCreateUser(values);
    $('#systemUserDialog').close();
    await act(async () => {}, `Created @${user.username}. Share the password with them privately.`);
  } catch (error) { showError(form, error.message); }
});

$('#systemPasswordForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const { userId, password, confirmPassword } = Object.fromEntries(new FormData(form));
  if (password !== confirmPassword) return showError(form, 'Passwords do not match');
  try {
    await api.systemSetPassword(userId, password);
    $('#systemPasswordDialog').close();
    await act(async () => {}, 'Password changed. Share it with them privately.');
  } catch (error) { showError(form, error.message); }
});

export function leaveSystem() { me = null; users = []; projects = []; }
