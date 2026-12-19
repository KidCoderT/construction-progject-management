// Admin page: the workspace owner's view of the workspaces they own: projects
// left, storage, payments, the people in their projects and the audit log,
// read-only. People change through each project's People dialog. The server
// answers 404 to anyone who owns no workspace and scopes everything to theirs.
// A superadmin sees every workspace.
import { api } from './api.js';

const $ = (selector) => document.querySelector(selector);
export const escapeHtml = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
export const when = (stamp) => stamp ? new Date(stamp).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: 'numeric', minute: '2-digit' }) : 'Never';

export const formatBytes = (bytes) => {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let value = Math.abs(bytes);
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${bytes < 0 ? '−' : ''}${value.toFixed(unit === 0 || value >= 10 ? 0 : 1)} ${units[unit]}`;
};
const money = (minor, currency) => {
  try { return new Intl.NumberFormat(undefined, { style: 'currency', currency }).format(minor / 100); } catch { return `${(minor / 100).toFixed(2)} ${currency}`; }
};
const signed = (n, text) => `${n > 0 ? '+' : ''}${text}`;
const methodNames = { bank: 'Bank transfer', upi: 'UPI', cheque: 'Cheque', cash: 'Cash', comp: 'Complimentary', gateway: 'Online' };

// paymentList shows payments as stacked rows, newest first, so it fits a phone.
export function paymentList(payments) {
  if (!payments.length) return '<div class="empty"><strong>No payments yet</strong>Project slots and storage come with each payment.</div>';
  return `<div class="payment-list">${[...payments].reverse().map((payment) => `<div class="payment-row"><div><strong>${escapeHtml(money(payment.amountMinor, payment.currency))}</strong><span>${escapeHtml(payment.receivedOn)} · ${escapeHtml(methodNames[payment.method] ?? payment.method)}${payment.reference ? ` · ${escapeHtml(payment.reference)}` : ''}</span>${payment.note ? `<span>${escapeHtml(payment.note)}</span>` : ''}${payment.recordedBy ? `<span>Recorded by ${escapeHtml(payment.recordedBy)}</span>` : ''}</div><div class="payment-grant">${payment.slots ? `<span>${escapeHtml(signed(payment.slots, `${payment.slots} ${Math.abs(payment.slots) === 1 ? 'project' : 'projects'}`))}</span>` : ''}${payment.storageBytes ? `<span>${escapeHtml(signed(payment.storageBytes, formatBytes(payment.storageBytes)))}</span>` : ''}</div></div>`).join('')}</div>`;
}

// usageBar shows a workspace's projects left and storage used; storageBar only the storage.
export const usageBar = (workspace) => `<div class="usage-slots"><strong>${Math.max(0, workspace.slotsBought - workspace.slotsUsed)}</strong> of ${workspace.slotsBought} paid projects left · ${workspace.slotsUsed} used</div>${storageBar(workspace)}`;
export function storageBar(workspace) {
  const percent = workspace.storageBytes > 0 ? Math.min(100, Math.round((workspace.storageUsed / workspace.storageBytes) * 100)) : 100;
  const full = workspace.storageUsed >= workspace.storageBytes;
  return `<div class="usage-storage"><div class="progress${full ? ' full' : ''}" role="progressbar" aria-label="Storage used" aria-valuenow="${percent}" aria-valuemin="0" aria-valuemax="100"><i style="width:${percent}%"></i></div><span>${full ? '<strong>Storage is full.</strong> ' : ''}${escapeHtml(formatBytes(workspace.storageUsed))} of ${escapeHtml(formatBytes(workspace.storageBytes))} storage used</span></div>`;
}

export function auditTable(entries, projectNames, noActor = 'Command line') {
  if (!entries.length) return '<div class="empty"><strong>No activity yet</strong>Account and project changes appear here.</div>';
  return `<table><thead><tr><th>When</th><th>Who</th><th>Project</th><th>What</th></tr></thead><tbody>${entries.map((entry) => `<tr><td><span class="secondary">${escapeHtml(when(entry.at))}</span></td><td data-label="Who">${escapeHtml(entry.actor ?? noActor)}</td><td data-label="Project">${escapeHtml(projectNames.get(entry.projectId) ?? '')}</td><td>${escapeHtml(entry.summary)}</td></tr>`).join('')}</tbody></table>`;
}

let filters = { project: '', user: '' };
let projectNames = new Map();

function userRow(user) {
  const projects = user.projects.map((project) => `<span class="dep-chip done">${escapeHtml(project.name)} · ${escapeHtml(project.role)}</span>`).join('');
  return `<tr class="${user.disabled ? 'admin-disabled' : ''}"><td><strong>${escapeHtml(user.name)}</strong>${user.disabled ? ' <span class="badge amber">Disabled</span>' : ''}<span class="secondary">@${escapeHtml(user.username)} · ${escapeHtml(user.email)}</span></td><td><div class="admin-projects">${projects}</div></td></tr>`;
}

const options = (all, list, selected) => `<option value="">${all}</option>${list.map(([value, label]) => `<option value="${escapeHtml(value)}" ${value === selected ? 'selected' : ''}>${escapeHtml(label)}</option>`).join('')}`;

export async function renderAdmin() {
  const view = $('#view');
  view.innerHTML = '<div class="content"><p class="muted">Loading people…</p></div>';
  let users, entries, workspaces;
  try {
    [{ users }, { entries }, { workspaces }] = await Promise.all([api.adminUsers(), api.adminAudit(filters), api.adminWorkspaces()]);
  } catch (error) {
    view.innerHTML = `<div class="content"><div class="empty"><strong>Admin page unavailable</strong>${escapeHtml(error.message)}</div></div>`;
    return;
  }
  projectNames = new Map(users.flatMap((user) => user.projects.map((project) => [project.id, project.name])));
  view.innerHTML = `<div class="content">
    <div class="page-title-row"><div><p class="eyebrow">Your workspace</p><h1>Admin</h1><p class="subhead">What your payments bought, the people in your projects, and a record of who changed what. To invite someone, change a role or remove a person, open the project's People &amp; access.</p></div></div>
    <section class="stats" aria-label="People"><div class="stat"><span>Projects</span><strong>${projectNames.size}</strong><small>In your workspace</small></div><div class="stat"><span>People</span><strong>${users.length}</strong><small>Across those projects</small></div></section>
    ${workspaces.map((workspace) => `<div class="section-heading"><h2>${escapeHtml(workspace.name)}</h2><span>${workspace.projects} ${workspace.projects === 1 ? 'project' : 'projects'}</span></div>
    <div class="panel workspace-usage">${usageBar(workspace)}</div>
    <div class="panel payments-panel"><h3>Payments</h3>${paymentList(workspace.payments ?? [])}</div>`).join('')}
    <div class="section-heading"><h2>People</h2><span>${users.length} total</span></div>
    <div class="panel table-wrap">${users.length ? `<table><thead><tr><th>Person</th><th>Projects and roles</th></tr></thead><tbody>${users.map(userRow).join('')}</tbody></table>` : '<div class="empty"><strong>No people yet</strong>Invite people from a project\'s People &amp; access.</div>'}</div>
    <div class="section-heading"><h2>Activity</h2><span class="filter-row"><select id="adminAuditProject" aria-label="Filter activity by project">${options('All projects', [...projectNames], filters.project)}</select> <select id="adminAuditUser" aria-label="Filter activity by person">${options('Everyone', users.map((user) => [user.id, user.name]), filters.user)}</select></span></div>
    <div class="panel table-wrap" id="adminActivity">${auditTable(entries, projectNames, '—')}</div>
  </div>`;
}

document.addEventListener('change', async (event) => {
  const key = { adminAuditProject: 'project', adminAuditUser: 'user' }[event.target.id];
  if (!key) return;
  filters = { ...filters, [key]: event.target.value };
  const panel = $('#adminActivity');
  try {
    panel.innerHTML = auditTable((await api.adminAudit(filters)).entries, projectNames, '—');
  } catch (error) {
    panel.innerHTML = `<div class="empty"><strong>Activity unavailable</strong>${escapeHtml(error.message)}</div>`;
  }
});

export function leaveAdmin() { filters = { project: '', user: '' }; projectNames = new Map(); }
