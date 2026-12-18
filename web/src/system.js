// System page, for superadmins: health and storage, every workspace with its
// payments, every account, every project and the full audit log. The server
// answers 404 to everyone else.
import { api } from './api.js';
import { auditTable, escapeHtml, paymentList, usageBar, when } from './admin.js';

const $ = (selector) => document.querySelector(selector);
const roleNames = { superadmin: 'Superadmin', member: 'Member' };
const roleTone = { superadmin: 'red', member: 'gray' };
const GB = 1024 ** 3;
const VOLUME_BYTES = 0.5 * 1024 ** 3; // the deployment's volume holds the database and the files
const megabytes = (bytes) => `${(bytes / 1024 ** 2).toFixed(1)} MB`;
const duration = (seconds) => (seconds >= 86400
  ? `${Math.floor(seconds / 86400)} d ${Math.floor((seconds % 86400) / 3600)} h`
  : `${Math.floor(seconds / 3600)} h ${Math.floor((seconds % 3600) / 60)} min`);

let me = null;
let users = [];
let projects = [];
let workspaces = [];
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
  return `<tr class="${user.disabled ? 'admin-disabled' : ''}"><td><strong>${escapeHtml(user.name)}</strong>${user.disabled ? ' <span class="badge amber">Disabled</span>' : ''}<span class="secondary">@${escapeHtml(user.username)} · ${escapeHtml(user.email)}</span></td><td>${roleCell}</td><td><div class="admin-projects">${projectChips}</div></td><td data-label="Last active"><span class="secondary">${escapeHtml(when(user.lastSeenAt))}</span></td><td><div class="admin-actions">${actions}</div></td></tr>`;
}

function projectRow(project) {
  const id = escapeHtml(project.id);
  return `<tr><td><strong>${escapeHtml(project.name)}</strong>${project.archivedAt ? ' <span class="badge gray">Archived</span>' : ''}<span class="secondary">${escapeHtml(project.workspace)} · ${escapeHtml(project.stage)} · ${project.members} people · ${project.files} files</span></td><td data-label="Primary owner">${project.primaryOwner ? escapeHtml(project.primaryOwner) : '<span class="muted">None</span>'}</td><td><div class="admin-actions">${project.archivedAt ? `<button class="button danger" type="button" data-system-delete="${id}">Delete</button>` : ''}</div></td></tr>`;
}

function workspaceCard(workspace) {
  const id = escapeHtml(workspace.id);
  return `<div class="workspace-card"><div class="workspace-card-head"><div><strong>${escapeHtml(workspace.name)}</strong><span class="secondary">${escapeHtml(workspace.ownerName)} · ${escapeHtml(workspace.ownerEmail)} · ${workspace.projects} ${workspace.projects === 1 ? 'project' : 'projects'}</span></div><div class="workspace-actions"><button class="button primary" type="button" data-system-pay="${id}">Record payment</button><button class="button subtle" type="button" data-system-payments="${id}">Payments</button><button class="button subtle" type="button" data-system-workspace-owner="${id}">Change owner</button></div></div>${usageBar(workspace)}</div>`;
}

export async function renderSystem(currentUser, notify, onChange) {
  me = currentUser;
  toast = notify;
  refresh = onChange;
  const view = $('#view');
  view.innerHTML = '<div class="content"><p class="muted">Loading system status…</p></div>';
  let status, entries;
  try {
    [status, { users }, { projects }, { entries }, { workspaces }] = await Promise.all([api.systemStatus(), api.systemUsers(), api.systemProjects(), api.systemAudit(), api.systemWorkspaces()]);
  } catch (error) {
    view.innerHTML = `<div class="content"><div class="empty"><strong>System page unavailable</strong>${escapeHtml(error.message)}</div></div>`;
    return;
  }
  const used = status.databaseBytes + status.filesBytes;
  const percent = Math.min(100, Math.round((used / VOLUME_BYTES) * 100));
  view.innerHTML = `<div class="content">
    <div class="page-title-row"><div><p class="eyebrow">Platform</p><h1>System</h1><p class="subhead">Health, storage, workspaces and their payments, every account and project, and the full record of who changed what.</p></div><div class="title-actions"><button class="button primary" type="button" data-system-new-workspace>＋ New workspace</button><button class="button subtle" type="button" data-system-create>＋ New account</button></div></div>
    <section class="stats" aria-label="Status"><div class="stat"><span>Accounts</span><strong>${status.accounts}</strong><small>${users.filter((user) => user.disabled).length} disabled</small></div><div class="stat"><span>Projects</span><strong>${status.projects}</strong><small>${projects.filter((project) => project.archivedAt).length} archived</small></div><div class="stat"><span>Files</span><strong>${status.files}</strong><small>Uploaded</small></div><div class="stat"><span>Uptime</span><strong>${escapeHtml(duration(status.uptimeSeconds))}</strong><small>${escapeHtml(status.version)}</small></div></section>
    <div class="section-heading"><h2>Storage</h2><span>${megabytes(used)} of 0.5 GB</span></div>
    <div class="panel storage-panel"><div class="progress" role="progressbar" aria-valuenow="${percent}" aria-valuemin="0" aria-valuemax="100"><i style="width:${percent}%"></i></div><p class="secondary">Database ${megabytes(status.databaseBytes)} · Files ${megabytes(status.filesBytes)} · ${percent}% of the volume used</p></div>
    <div class="section-heading"><h2>Workspaces</h2><span>${workspaces.length} total</span></div>
    <div class="panel workspace-cards">${workspaces.length ? workspaces.map(workspaceCard).join('') : '<div class="empty"><strong>No workspaces yet</strong>Create one for a client\'s account, then record their payment.</div>'}</div>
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
const findWorkspace = (id) => workspaces.find((workspace) => workspace.id === id);
const today = () => new Date().toLocaleDateString('en-CA'); // YYYY-MM-DD, local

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
  } else if ('systemNewWorkspace' in target.dataset) {
    const form = $('#systemWorkspaceForm');
    form.reset();
    showError(form, '');
    $('#systemWorkspaceDialog').showModal();
  } else if (target.dataset.systemPay) {
    const workspace = findWorkspace(target.dataset.systemPay);
    const form = $('#systemPaymentForm');
    form.reset();
    showError(form, '');
    form.elements.workspaceId.value = workspace.id;
    form.elements.receivedOn.value = today();
    $('#systemPaymentFor').textContent = workspace.name;
    $('#systemPaymentDialog').showModal();
  } else if (target.dataset.systemPayments) {
    const workspace = findWorkspace(target.dataset.systemPayments);
    $('#systemPaymentsTitle').textContent = workspace.name;
    $('#systemPaymentsList').innerHTML = '<p class="muted">Loading payments…</p>';
    $('#systemPaymentsDialog').showModal();
    api.systemPayments(workspace.id)
      .then(({ payments }) => { $('#systemPaymentsList').innerHTML = paymentList(payments); })
      .catch((error) => { $('#systemPaymentsList').innerHTML = `<p class="form-error">${escapeHtml(error.message)}</p>`; });
  } else if (target.dataset.systemWorkspaceOwner) {
    const workspace = findWorkspace(target.dataset.systemWorkspaceOwner);
    const user = prompt(`Hand “${workspace.name}” to whom? Enter their username or email. They become primary owner of all ${workspace.projects} projects; ${workspace.ownerName} stays on as a co-owner.`);
    if (!user?.trim()) return;
    act(() => api.systemSetWorkspaceOwner(workspace.id, user.trim()), `${workspace.name} has a new owner`);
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
  if (!confirm(`Make ${user.name} ${roleNames[role].toLowerCase()}?${role === 'superadmin' ? ' They can see and change everything here.' : ''}`)) {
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

$('#systemWorkspaceForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  try {
    const workspace = await api.systemCreateWorkspace(Object.fromEntries(new FormData(form)));
    $('#systemWorkspaceDialog').close();
    await act(async () => {}, `Created ${workspace.name}. Record a payment to give it projects and storage.`);
  } catch (error) { showError(form, error.message); }
});

// Amounts are typed in major units and storage in GB; a correction is negative.
$('#systemPaymentForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const values = Object.fromEntries(new FormData(form));
  try {
    await api.systemRecordPayment(values.workspaceId, {
      amountMinor: Math.round(Number(values.amount || 0) * 100),
      currency: values.currency,
      method: values.method,
      reference: values.reference,
      note: values.note,
      slots: Number(values.slots || 0),
      storageBytes: Math.round(Number(values.storageGb || 0) * GB),
      receivedOn: values.receivedOn,
    });
    $('#systemPaymentDialog').close();
    await act(async () => {}, 'Payment recorded');
  } catch (error) { showError(form, error.message); }
});

export function leaveSystem() { me = null; users = []; projects = []; workspaces = []; }
