// Admin page: the people in the projects you own and those projects' audit
// log, read-only. People change through each project's People dialog. The
// server answers 404 to members and scopes everything to your projects.
import { api } from './api.js';

const $ = (selector) => document.querySelector(selector);
export const escapeHtml = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
export const when = (stamp) => stamp ? new Date(stamp).toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: 'numeric', minute: '2-digit' }) : 'Never';

export function auditTable(entries, projectNames) {
  if (!entries.length) return '<div class="empty"><strong>No activity yet</strong>Account and project changes appear here.</div>';
  return `<table><thead><tr><th>When</th><th>Who</th><th>Project</th><th>What</th></tr></thead><tbody>${entries.map((entry) => `<tr><td><span class="secondary">${escapeHtml(when(entry.at))}</span></td><td>${escapeHtml(entry.actor ?? 'Command line')}</td><td>${escapeHtml(projectNames.get(entry.projectId) ?? '')}</td><td>${escapeHtml(entry.summary)}</td></tr>`).join('')}</tbody></table>`;
}

let filters = { project: '', user: '' };
let projectNames = new Map();

function userRow(user) {
  const projects = user.projects.map((project) => `<span class="dep-chip done">${escapeHtml(project.name)} · ${escapeHtml(project.role)}</span>`).join('');
  return `<tr class="${user.disabled ? 'admin-disabled' : ''}"><td><strong>${escapeHtml(user.name)}</strong>${user.disabled ? ' <span class="badge amber">Disabled</span>' : ''}<span class="secondary">@${escapeHtml(user.username)} · ${escapeHtml(user.email)}</span></td><td><div class="admin-projects">${projects}</div></td><td><span class="secondary">${escapeHtml(when(user.lastSeenAt))}</span></td></tr>`;
}

const options = (all, list, selected) => `<option value="">${all}</option>${list.map(([value, label]) => `<option value="${escapeHtml(value)}" ${value === selected ? 'selected' : ''}>${escapeHtml(label)}</option>`).join('')}`;

export async function renderAdmin() {
  const view = $('#view');
  view.innerHTML = '<div class="content"><p class="muted">Loading people…</p></div>';
  let users, entries;
  try {
    [{ users }, { entries }] = await Promise.all([api.adminUsers(), api.adminAudit(filters)]);
  } catch (error) {
    view.innerHTML = `<div class="content"><div class="empty"><strong>Admin page unavailable</strong>${escapeHtml(error.message)}</div></div>`;
    return;
  }
  projectNames = new Map(users.flatMap((user) => user.projects.map((project) => [project.id, project.name])));
  view.innerHTML = `<div class="content">
    <div class="page-title-row"><div><p class="eyebrow">Your projects</p><h1>Admin</h1><p class="subhead">The people in the projects you own, and a record of who changed what. To invite someone, change a role or remove a person, open the project's People &amp; access.</p></div></div>
    <section class="stats" aria-label="People"><div class="stat"><span>Projects</span><strong>${projectNames.size}</strong><small>You own</small></div><div class="stat"><span>People</span><strong>${users.length}</strong><small>Across those projects</small></div><div class="stat"><span>Never signed in</span><strong>${users.filter((user) => !user.lastSeenAt).length}</strong><small>Accounts not used yet</small></div></section>
    <div class="section-heading"><h2>People</h2><span>${users.length} total</span></div>
    <div class="panel table-wrap">${users.length ? `<table><thead><tr><th>Person</th><th>Projects and roles</th><th>Last active</th></tr></thead><tbody>${users.map(userRow).join('')}</tbody></table>` : '<div class="empty"><strong>No people yet</strong>Invite people from a project\'s People &amp; access.</div>'}</div>
    <div class="section-heading"><h2>Activity</h2><span class="filter-row"><select id="adminAuditProject" aria-label="Filter activity by project">${options('All projects', [...projectNames], filters.project)}</select> <select id="adminAuditUser" aria-label="Filter activity by person">${options('Everyone', users.map((user) => [user.id, user.name]), filters.user)}</select></span></div>
    <div class="panel table-wrap" id="adminActivity">${auditTable(entries, projectNames)}</div>
  </div>`;
}

document.addEventListener('change', async (event) => {
  const key = { adminAuditProject: 'project', adminAuditUser: 'user' }[event.target.id];
  if (!key) return;
  filters = { ...filters, [key]: event.target.value };
  const panel = $('#adminActivity');
  try {
    panel.innerHTML = auditTable((await api.adminAudit(filters)).entries, projectNames);
  } catch (error) {
    panel.innerHTML = `<div class="empty"><strong>Activity unavailable</strong>${escapeHtml(error.message)}</div>`;
  }
});

export function leaveAdmin() { filters = { project: '', user: '' }; projectNames = new Map(); }
