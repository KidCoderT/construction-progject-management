// Admin panel: accounts and the audit log. Only admins and superadmins see the
// nav entry; the server answers 404 to everyone else and enforces every rule.
import { api } from './api.js';

const $ = (selector) => document.querySelector(selector);
const escapeHtml = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
const roleNames = { superadmin: 'Superadmin', admin: 'Admin', member: 'Member' };
const roleTone = { superadmin: 'red', admin: 'blue', member: 'gray' };
const when = (stamp) => stamp ? new Date(stamp).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: 'numeric', minute: '2-digit' }) : 'Never';

let me = null;
let users = [];
let toast = () => {};

// Roles this admin may hand out: a superadmin any, an admin only "member".
const grantable = () => (me.platformRole === 'superadmin' ? ['member', 'admin', 'superadmin'] : ['member']);

function userRow(user) {
  const isMe = user.id === me.id;
  const roleCell = user.canManage && me.platformRole === 'superadmin'
    ? `<select data-admin-role="${escapeHtml(user.id)}" aria-label="Platform role for ${escapeHtml(user.name)}">${grantable().map((role) => `<option value="${role}" ${role === user.platformRole ? 'selected' : ''}>${roleNames[role]}</option>`).join('')}</select>`
    : `<span class="badge ${roleTone[user.platformRole]}">${roleNames[user.platformRole]}</span>`;
  const projects = user.projects.length
    ? user.projects.map((project) => `<span class="dep-chip done" title="${escapeHtml(project.role)}">${escapeHtml(project.name)} · ${escapeHtml(project.role)}</span>`).join('')
    : '<span class="muted">No projects</span>';
  const actions = user.canManage
    ? `<button class="button subtle" type="button" data-admin-password="${escapeHtml(user.id)}">Reset password</button><button class="button ${user.disabled ? 'subtle' : 'danger'}" type="button" data-admin-disable="${escapeHtml(user.id)}">${user.disabled ? 'Enable' : 'Disable'}</button>`
    : isMe ? '<span class="muted">You</span>' : '';
  return `<tr class="${user.disabled ? 'admin-disabled' : ''}"><td><strong>${escapeHtml(user.name)}</strong>${user.disabled ? ' <span class="badge amber">Disabled</span>' : ''}<span class="secondary">@${escapeHtml(user.username)} · ${escapeHtml(user.email)}</span></td><td>${roleCell}</td><td><div class="admin-projects">${projects}</div></td><td><span class="secondary">${escapeHtml(when(user.lastSeenAt))}</span></td><td><div class="admin-actions">${actions}</div></td></tr>`;
}

export async function renderAdmin(currentUser, notify) {
  me = currentUser;
  toast = notify;
  const view = $('#view');
  view.innerHTML = '<div class="content"><p class="muted">Loading accounts…</p></div>';
  let entries;
  try {
    [{ users }, { entries }] = await Promise.all([api.adminUsers(), api.adminAudit()]);
  } catch (error) {
    view.innerHTML = `<div class="content"><div class="empty"><strong>Admin panel unavailable</strong>${escapeHtml(error.message)}</div></div>`;
    return;
  }
  const active = users.filter((user) => !user.disabled);
  view.innerHTML = `<div class="content">
    <div class="page-title-row"><div><p class="eyebrow">Platform</p><h1>Admin</h1><p class="subhead">Accounts, platform roles and a record of who changed what.${me.platformRole === 'superadmin' ? '' : ' You can manage member accounts; a superadmin manages admins.'}</p></div><div class="title-actions"><button class="button primary" type="button" data-admin-create>＋ New account</button></div></div>
    <section class="stats" aria-label="Accounts"><div class="stat"><span>Active accounts</span><strong>${active.length}</strong><small>${users.length - active.length} disabled</small></div><div class="stat"><span>Admins</span><strong>${active.filter((user) => user.platformRole !== 'member').length}</strong><small>Can create projects</small></div><div class="stat"><span>Members</span><strong>${active.filter((user) => user.platformRole === 'member').length}</strong><small>Join by invitation</small></div><div class="stat"><span>Never signed in</span><strong>${active.filter((user) => !user.lastSeenAt).length}</strong><small>Accounts not used yet</small></div></section>
    <div class="section-heading"><h2>Accounts</h2><span>${users.length} total</span></div>
    <div class="panel table-wrap"><table><thead><tr><th>Person</th><th>Platform role</th><th>Projects</th><th>Last active</th><th></th></tr></thead><tbody>${users.map(userRow).join('')}</tbody></table></div>
    <div class="section-heading"><h2>Activity</h2><span>Latest ${entries.length}</span></div>
    <div class="panel table-wrap">${entries.length ? `<table><thead><tr><th>When</th><th>Who</th><th>What</th></tr></thead><tbody>${entries.map((entry) => `<tr><td><span class="secondary">${escapeHtml(when(entry.at))}</span></td><td>${escapeHtml(entry.actor ?? 'Command line')}</td><td>${escapeHtml(entry.summary)}</td></tr>`).join('')}</tbody></table>` : '<div class="empty"><strong>No activity yet</strong>Account and project access changes appear here.</div>'}</div>
  </div>`;
}

const findUser = (id) => users.find((user) => user.id === id);

async function act(operation, message) {
  try {
    await operation();
    toast(message);
  } catch (error) { toast(error.message); }
  await renderAdmin(me, toast);
}

function showError(form, message) {
  const error = form.querySelector('.form-error');
  error.textContent = message;
  error.hidden = !message;
}

document.addEventListener('click', (event) => {
  const target = event.target.closest('button');
  if (!target || !me) return;
  if ('adminCreate' in target.dataset) {
    const form = $('#adminUserForm');
    form.reset();
    showError(form, '');
    form.elements.platformRole.innerHTML = grantable().map((role) => `<option value="${role}">${roleNames[role]}</option>`).join('');
    $('#adminUserDialog').showModal();
  } else if (target.dataset.adminPassword) {
    const user = findUser(target.dataset.adminPassword);
    const form = $('#adminPasswordForm');
    form.reset();
    showError(form, '');
    form.elements.userId.value = user.id;
    $('#adminPasswordFor').textContent = `${user.name} (@${user.username}) will be signed out everywhere.`;
    $('#adminPasswordDialog').showModal();
  } else if (target.dataset.adminDisable) {
    const user = findUser(target.dataset.adminDisable);
    if (!user.disabled && !confirm(`Disable ${user.name}? They are signed out now and can't sign in until re-enabled. Their project memberships stay.`)) return;
    act(() => api.adminUpdateUser(user.id, { disabled: !user.disabled }), `${user.name} ${user.disabled ? 're-enabled' : 'disabled'}`);
  }
});

document.addEventListener('change', (event) => {
  const select = event.target.closest('[data-admin-role]');
  if (!select) return;
  const user = findUser(select.dataset.adminRole);
  const role = select.value;
  if (!confirm(`Make ${user.name} ${roleNames[role].toLowerCase()}?${role === 'member' ? ' They will no longer be able to create projects.' : ''}`)) {
    select.value = user.platformRole;
    return;
  }
  act(() => api.adminUpdateUser(user.id, { platformRole: role }), `${user.name} is now ${roleNames[role].toLowerCase()}`);
});

$('#adminUserForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const values = Object.fromEntries(new FormData(form));
  if (values.password !== values.confirmPassword) return showError(form, 'Passwords do not match');
  delete values.confirmPassword;
  try {
    const user = await api.adminCreateUser(values);
    $('#adminUserDialog').close();
    await act(async () => {}, `Created @${user.username}. Share the password with them privately.`);
  } catch (error) { showError(form, error.message); }
});

$('#adminPasswordForm').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const { userId, password, confirmPassword } = Object.fromEntries(new FormData(form));
  if (password !== confirmPassword) return showError(form, 'Passwords do not match');
  try {
    await api.adminSetPassword(userId, password);
    $('#adminPasswordDialog').close();
    await act(async () => {}, 'Password changed. Share it with them privately.');
  } catch (error) { showError(form, error.message); }
});

export function leaveAdmin() { me = null; users = []; }
