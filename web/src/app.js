/* Fieldline project workspace. Data and permissions are supplied by the server. */
import './styles.css';
import './subtasks.css';
import './auth.css';
import { api } from './api.js';
import { hideAuthScreen, showAuthScreen } from './auth-ui.js';
import { leaveAdmin, renderAdmin, storageBar } from './admin.js';
import { leaveSystem, renderSystem } from './system.js';
import { shrinkImage } from './photo.js';

(() => {
  'use strict';

  const $ = (selector) => document.querySelector(selector);
  const escapeHtml = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
  const localDate = (offset = 0) => {
    const date = new Date();
    date.setHours(12, 0, 0, 0);
    date.setDate(date.getDate() + offset);
    return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`;
  };
  const formatDate = (value, options = { day: 'numeric', month: 'short', year: 'numeric' }) => value ? new Date(`${value}T12:00:00`).toLocaleDateString(undefined, options) : '—';
  const daysUntil = (value) => Math.round((new Date(`${value}T12:00:00`) - new Date(`${localDate()}T12:00:00`)) / 86400000);
  const isOverdue = (value) => Boolean(value) && daysUntil(value) < 0;
  const formatDue = (value, status) => {
    if (!value) return '—';
    const days = daysUntil(value);
    const date = formatDate(value);
    if (status === 'Done') return date;
    if (days < 0) return `Overdue ${Math.abs(days)}d · ${date}`;
    if (days === 0) return `Today · ${date}`;
    if (days === 1) return `Tomorrow · ${date}`;
    if (days <= 7) return `In ${days} days · ${date}`;
    return date;
  };

  let data = { workspaces: [], projects: [], tasks: [], subtasks: [], milestones: [], notes: [], files: [], memberships: [] };
  let currentUser = null;
  const membersByProject = new Map();
  let contacts = [];
  let selectedProjectId = null;
  let portal = null; // 'work' (My work), 'admin' or 'system' while that page is open
  let taskFilter = 'All tasks';
  let taskOwnerFilter = 'all';
  let taskMilestoneFilter = 'all';
  let taskSearch = '';
  let taskSort = 'due-asc';
  let showArchived = false;
  // The open project's "Recently deleted" list, { projectId, items }; null while that section is closed.
  let recentlyDeleted = null;
  let toastTimer;
  let connectionGeneration = 0;

  async function refreshWorkspace(message) {
    const generation = connectionGeneration;
    try {
      const response = await api.workspace(showArchived);
      if (generation !== connectionGeneration) throw new Error('Signed out. Sign in to view your workspace.');
      if (!['workspaces', 'projects', 'tasks', 'subtasks', 'milestones', 'notes', 'files', 'memberships'].every((key) => Array.isArray(response[key]))) throw new Error('Invalid workspace response');
      data = response;
      membersByProject.clear();
      if (seesAll(selectedProjectId)) {
        await ensureMembers(selectedProjectId);
      }
      if (recentlyDeleted) recentlyDeleted = await loadDeleted(recentlyDeleted.projectId);
      if (generation !== connectionGeneration) throw new Error('Signed out. Sign in to view your workspace.');
      render();
      if (message) toast(message);
    } catch (error) {
      // Offline, what is on screen stays: the banner says why nothing updates.
      if (generation === connectionGeneration && error.status === 401) {
        connectionGeneration += 1;
        clearWorkspaceState();
        await showAuthScreen(start);
      }
      throw error;
    }
  }

  async function runMutation(operation, message) {
    try { await operation(); await refreshWorkspace(message); }
    catch (error) { toast(error.message || 'Could not save changes'); throw error; }
  }

  const projectFor = (projectId) => data.projects.find((item) => item.id === projectId);
  const isArchived = (projectId) => Boolean(projectFor(projectId)?.archivedAt);
  // perm is one of the server's permissions: seeAll, plan, tasks, delete, milestones, project, members, owners, archive, coOwners.
  // An archived project is read-only, so the only change left is unarchiving it.
  const can = (projectId, perm) => Boolean(projectFor(projectId)?.permissions.includes(perm)) && (perm === 'archive' || !isArchived(projectId));
  // Members who see only their part get their own tasks; everyone else sees all of them, archived or not.
  const seesAll = (projectId) => Boolean(projectFor(projectId)?.permissions.includes('seeAll'));
  // The server says what the caller may do to each task and subtask: edit, update (status, notes, files) or read.
  const canEdit = (item) => item?.access === 'edit';
  const canUpdate = (item) => item?.access === 'edit' || item?.access === 'update';
  // A member who plans adds tasks only under milestones the server marks canAddTasks.
  const canAddTask = (projectId) => can(projectId, 'tasks') || projectMilestones(projectId).some((milestone) => milestone.canAddTasks);
  const switchesLabel = ({ seesAll: all, plans }) => [all ? 'sees the whole project' : 'sees their part', plans ? 'plans their work' : 'updates their work'].join(', ');
  const roleLabel = (grant) => (grant.role === 'member' ? `member · ${switchesLabel(grant)}` : grant.role);
  // A workspace owner creates projects against the slots their payments bought.
  const ownedWorkspaces = () => data.workspaces.filter((workspace) => workspace.owned);
  const slotsLeft = (workspace) => workspace.slotsBought - workspace.slotsUsed;
  // Projects grouped by whose workspace they are in: yours first, then the
  // others by name. Everybody has a "Your workspace" group; for someone we
  // haven't given a workspace it is empty, and New project leads to us.
  // ponytail: that empty group is drawn here only, there is no row behind it.
  function workspaceGroups() {
    const groups = data.workspaces
      .map((workspace) => ({ workspace, projects: data.projects.filter((project) => project.workspaceId === workspace.id) }))
      .filter((group) => group.workspace.owned || group.projects.length)
      .sort((a, b) => b.workspace.owned - a.workspace.owned);
    if (ownedWorkspaces().length || currentUser?.platformRole === 'superadmin') return groups;
    return [{ workspace: { id: '', name: 'Your workspace', owned: true, none: true }, projects: [] }, ...groups];
  }
  const workspaceWho = (workspace) => (workspace.none ? 'No projects yet' : workspace.owned ? 'Your workspace' : workspace.ownerName);
  const workspaceTitle = (workspace) => (workspace.none ? workspace.name : `${workspace.name} · ${workspaceWho(workspace)}`);
  const workspaceOf = (projectId) => data.workspaces.find((workspace) => workspace.id === projectFor(projectId)?.workspaceId);
  // Where people reach us for another project or their own workspace. Change it here only.
  const CONTACT_US = { email: 'hello@fieldline.example', phone: '+91 90000 00000' };
  // Everybody gets the New project button; whoever can't create one is told why and how to reach us.
  const newProjectButton = (workspaceId = '') => `<button type="button" class="button primary" data-new-project="${escapeHtml(workspaceId || 'any')}">＋ New project</button>`;
  function showContact() {
    $('#contactReason').textContent = ownedWorkspaces().length
      ? 'Every project you have paid for is in use. To add another project, message or call us.'
      : 'Projects live in a workspace. To get your own workspace, message or call us.';
    $('#contactEmail').href = `mailto:${CONTACT_US.email}`;
    $('#contactEmail').textContent = `Email ${CONTACT_US.email}`;
    $('#contactPhone').href = `tel:${CONTACT_US.phone.replace(/[^+\d]/g, '')}`;
    $('#contactPhone').textContent = `Call ${CONTACT_US.phone}`;
    $('#contactDialog').showModal();
  }
  // Only owners change managers and owners, or cancel their invitations.
  const needsOwner = (role) => role === 'manager' || role === 'owner';

  function toast(message) {
    const element = $('#toast');
    element.textContent = message;
    element.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => element.classList.remove('show'), 2800);
  }

  function clearWorkspaceState() {
    currentUser = null;
    data = { workspaces: [], projects: [], tasks: [], subtasks: [], milestones: [], notes: [], files: [], memberships: [] };
    membersByProject.clear();
    selectedProjectId = null;
    recentlyDeleted = null;
    showArchived = false;
    portal = null;
    leaveAdmin();
    leaveSystem();
    $('#myInvitations').hidden = true;
    $('#myInvitations').innerHTML = '';
    $('#telegramCard').hidden = true;
    telegramStatus = null;
    document.querySelectorAll('dialog').forEach((dialog) => {
      if (dialog.open) dialog.close();
      dialog.querySelectorAll('form').forEach((form) => form.reset());
    });
    $('#taskForm').elements.milestoneId.replaceChildren();
    $('#subtaskForm').reset();
    $('#assigneeOptions').replaceChildren();
    $('#milestoneAssigneeOptions').replaceChildren();
    $('#membersList').replaceChildren();
    contacts = [];
    $('#contactOptions').replaceChildren();
    $('#view').replaceChildren();
    $('#projectNav').replaceChildren();
    $('#breadcrumbCurrent').textContent = 'Overview';
    $('#accountName').textContent = '';
    $('#toast').textContent = '';
    $('#toast').classList.remove('show');
  }

  // The banner over every screen while the device is offline or the server
  // can't be reached. It goes away by itself: the online event, any answer
  // from the server, and a check every 10 s while it shows.
  let connectionCheck = null;
  let waitingForConnection = false; // the first load failed; load again once connected
  const checkConnection = () => api.session().catch(() => {});
  function setConnection(ok) {
    const banner = $('#connectionBanner');
    const wasDown = !banner.hidden;
    banner.hidden = ok;
    if (!ok) {
      banner.textContent = navigator.onLine === false ? 'You\'re offline. Saving needs a connection.' : 'Can\'t reach Fieldline. Trying again…';
      connectionCheck ??= setInterval(checkConnection, 10000);
      return;
    }
    clearInterval(connectionCheck);
    connectionCheck = null;
    if (waitingForConnection) start();
    else if (wasDown && currentUser) refreshWorkspace().catch(() => {});
  }
  window.addEventListener('fieldline:connection-lost', () => setConnection(false));
  window.addEventListener('fieldline:connection-ok', () => setConnection(true));
  window.addEventListener('offline', () => setConnection(false));
  window.addEventListener('online', checkConnection);
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible' && !$('#connectionBanner').hidden) checkConnection(); });

  const loadDeleted = async (projectId) => (projectId === selectedProjectId && can(projectId, 'delete')
    ? { projectId, items: await api.deleted(projectId) }
    : null);

  const projectTasks = (id) => data.tasks.filter((task) => task.projectId === id);
  const projectMilestones = (id) => data.milestones.filter((milestone) => milestone.projectId === id);
  const progress = (id) => {
    const tasks = projectTasks(id);
    return tasks.length ? Math.round(tasks.filter((task) => task.status === 'Done').length / tasks.length * 100) : 0;
  };
  const badge = (status) => {
    const tone = ({ 'In progress': 'blue', 'Not started': 'gray', 'Planning': 'gray', 'On hold': 'amber', 'Blocked': 'red', 'At risk': 'amber', 'Upcoming': 'blue', 'Done': 'green', 'Complete': 'green', 'Completed': 'green' })[status] || 'gray';
    return `<span class="badge ${tone}">${escapeHtml(status)}</span>`;
  };
  const progressBar = (value) => `<div class="progress" role="progressbar" aria-valuenow="${value}" aria-valuemin="0" aria-valuemax="100"><i style="width:${value}%"></i></div><div class="progress-label">${value}% complete</div>`;
  const memberList = (projectId) => membersByProject.get(projectId) || [];
  const memberName = (member) => member.name || member.username || member.email || 'Member';
  const memberLabel = (member) => `${memberName(member)}${member.pending ? ' (invited)' : ''}`;
  const findMember = (projectId, userId) => memberList(projectId).find((member) => member.userId === userId);
  // Pending invitations are assignable too: work moves to the person when they sign up.
  const assignableMembers = (response) => [
    ...response.members,
    ...response.invitations.map((invite) => ({ userId: invite.assigneeId, email: invite.email, role: invite.role, pending: true })),
  ];
  function taskOwnerLabel(task) {
    const assigned = task.assigneeUserIds.map((id) => {
      if (id === currentUser?.id && !seesAll(task.projectId)) return 'You';
      const member = findMember(task.projectId, id);
      return member ? memberLabel(member) : id.startsWith('pending:') ? 'Pending invitation' : '';
    }).filter(Boolean);
    return [task.owner, ...assigned].filter(Boolean).join(' · ') || 'Unassigned';
  }

  // Names for a milestone's assignees; a member who sees only their part gets just themselves.
  const peopleLabel = (projectId, ids) => ids.map((id) => {
    if (id === currentUser?.id) return 'You';
    const member = findMember(projectId, id);
    return member ? memberLabel(member) : id.startsWith('pending:') ? 'Pending invitation' : 'Project member';
  }).join(', ');

  function subtaskOwnerLabel(subtask) {
    if (!subtask.ownerAssigneeId) return 'Unassigned';
    if (subtask.ownerAssigneeId === currentUser?.id) return 'You';
    const member = findMember(subtask.projectId, subtask.ownerAssigneeId);
    return member ? memberLabel(member) : subtask.ownerAssigneeId.startsWith('pending:') ? 'Pending invitation' : 'Project member';
  }

  const notesFor = (parentType, parentId) => data.notes.filter((note) => note.parentType === parentType && note.parentId === parentId);
  const filesFor = (parentType, parentId) => data.files.filter((file) => file.parentType === parentType && file.parentId === parentId);
  const formatStamp = (value) => (value ? new Date(value).toLocaleString() : '');
  const formatBytes = (bytes) => {
    if (!Number.isFinite(bytes) || bytes < 0) return '';
    const units = ['B', 'KB', 'MB', 'GB'];
    let value = bytes;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
    return `${value.toFixed(unit === 0 ? 0 : value < 10 ? 1 : 0)} ${units[unit]}`;
  };
  function notesLink(parentType, parentId) {
    const count = notesFor(parentType, parentId).length;
    return `<button class="link-button" type="button" data-open-notes="${parentType}:${escapeHtml(parentId)}">Notes${count ? ` (${count})` : ''}</button>`;
  }
  function filesLink(parentType, parentId) {
    const count = filesFor(parentType, parentId).length;
    return `<button class="link-button" type="button" data-open-files="${parentType}:${escapeHtml(parentId)}">Files${count ? ` (${count})` : ''}</button>`;
  }
  function itemLinks(parentType, parentId, { notes = true, files = true } = {}) {
    return `<span class="item-links">${notes ? notesLink(parentType, parentId) : ''}${files ? filesLink(parentType, parentId) : ''}</span>`;
  }
  const priorityRank = { Critical: 3, High: 2, Normal: 1 };
  function sortTasks(list) {
    const byDueAsc = (a, b) => a.due.localeCompare(b.due);
    switch (taskSort) {
      case 'due-desc':
        return [...list].sort((a, b) => b.due.localeCompare(a.due));
      case 'completed-desc':
        return [...list].sort((a, b) => {
          const at = a.completedAt || '';
          const bt = b.completedAt || '';
          if (at && bt) return bt.localeCompare(at);
          if (at) return -1;
          if (bt) return 1;
          return byDueAsc(a, b);
        });
      case 'priority':
        return [...list].sort((a, b) => (priorityRank[b.priority] || 0) - (priorityRank[a.priority] || 0) || byDueAsc(a, b));
      default:
        return [...list].sort(byDueAsc);
    }
  }

  function renderNavigation() {
    // Workspaces can change on any refresh, so these follow the data.
    const owner = ownedWorkspaces().length > 0;
    renderTelegramCard();
    $('#adminNav').hidden = !owner && currentUser?.platformRole !== 'superadmin';
    $('#systemNav').hidden = currentUser?.platformRole !== 'superadmin';
    const projectLink = (project) => `<button type="button" class="nav-link ${selectedProjectId === project.id ? 'active' : ''}" data-open-project="${escapeHtml(project.id)}"><span class="project-initial">${escapeHtml(project.name.slice(0, 1).toUpperCase())}</span><span class="truncate">${escapeHtml(project.name)}</span></button>`;
    $('#projectNav').innerHTML = workspaceGroups().map(({ workspace, projects }) => `<div class="side-group"><div class="side-heading row-between"><span class="truncate">${escapeHtml(workspace.name)}</span><span>${projects.length}</span></div><div class="side-who truncate">${escapeHtml(workspaceWho(workspace))}</div>${projects.map(projectLink).join('')}${workspace.owned ? `<button class="add-project-link" type="button" data-new-project="${escapeHtml(workspace.id || 'any')}">＋ Add project</button>` : ''}</div>`).join('');
    $('#crumbRoot').textContent = (!portal && workspaceOf(selectedProjectId) && workspaceTitle(workspaceOf(selectedProjectId))) || 'Workspace';
    $('#overviewNav').classList.toggle('active', !selectedProjectId && !portal);
    // On a phone the Projects tab stays lit inside a project too.
    $('#overviewNav').classList.toggle('in-projects', !portal);
    $('#myWorkNav').classList.toggle('active', portal === 'work');
    $('#adminNav').classList.toggle('active', portal === 'admin');
    $('#systemNav').classList.toggle('active', portal === 'system');
    document.querySelectorAll('.main-nav .nav-link').forEach((link) => {
      if (link.classList.contains('active')) link.setAttribute('aria-current', 'page'); else link.removeAttribute('aria-current');
    });
    $('#breadcrumbCurrent').textContent = { work: 'My work', admin: 'Admin', system: 'System' }[portal] ?? data.projects.find((project) => project.id === selectedProjectId)?.name ?? 'Overview';
  }

  // My work: the person's own open tasks across active projects, soonest
  // first, so overdue work leads. A task is theirs when it is assigned to them,
  // sits under a milestone assigned to them, or holds a subtask they own: the
  // server's "their part". Everything comes from GET /workspace.
  const mySubtasks = (task) => data.subtasks.filter((subtask) => subtask.taskId === task.id && subtask.ownerAssigneeId === currentUser?.id);
  const isMine = (task) => task.assigneeUserIds.includes(currentUser?.id)
    || Boolean(data.milestones.find((milestone) => milestone.id === task.milestoneId)?.assigneeUserIds?.includes(currentUser?.id))
    || mySubtasks(task).length > 0;
  // Owners and managers plan other people's work, so they land on the overview.
  const managesWork = () => currentUser?.platformRole === 'superadmin' || ownedWorkspaces().length > 0
    || data.projects.some((project) => project.permissions.includes('tasks'));

  function workCard(task) {
    const done = task.status === 'Done';
    const overdue = !done && isOverdue(task.due);
    const milestone = data.milestones.find((item) => item.id === task.milestoneId);
    const id = escapeHtml(task.id);
    const subtasks = mySubtasks(task).map((subtask) => `<label><span class="check-hit"><input class="task-check" type="checkbox" data-toggle-subtask="${escapeHtml(subtask.id)}" ${subtask.status === 'Done' ? 'checked' : ''} ${canUpdate(subtask) ? '' : 'disabled'}></span><span class="subtask-name ${subtask.status === 'Done' ? 'done' : ''}">${escapeHtml(subtask.name)}</span></label>`).join('');
    const notes = notesFor('task', task.id).length;
    const actions = !canUpdate(task) ? '' : done
      ? `<button class="button" type="button" data-work-undo="${id}">Undo</button>`
      : `<button class="button primary" type="button" data-work-done="${id}">Mark done</button><button class="button" type="button" data-open-notes="task:${id}">Note${notes ? ` (${notes})` : ''}</button><label class="button">Photo<input class="visually-hidden" type="file" accept="image/*" capture="environment" data-work-photo="${id}"></label>`;
    return `<article class="work-card ${overdue ? 'overdue' : ''} ${done ? 'done' : ''}" aria-label="${escapeHtml(task.name)}"><div class="work-head"><h3>${escapeHtml(task.name)}</h3>${task.blocked && !done ? badge('Blocked') : badge(task.status)}</div><p class="work-meta">${data.workspaces.length > 1 ? `${escapeHtml(workspaceOf(task.projectId)?.name || '')} · ` : ''}${escapeHtml(projectFor(task.projectId)?.name || '')} · ${escapeHtml(milestone?.name || 'No milestone')}</p><p class="work-due ${overdue ? 'due-overdue' : ''}">${done ? `Finished ${escapeHtml(formatDate(task.completedAt?.slice(0, 10)))}` : escapeHtml(formatDue(task.due, task.status))}</p>${subtasks ? `<div class="work-subtasks" aria-label="Your subtasks">${subtasks}</div>` : ''}${actions ? `<div class="work-actions">${actions}</div>` : ''}</article>`;
  }

  function renderMyWork() {
    const mine = data.tasks.filter((task) => isMine(task) && !isArchived(task.projectId));
    const open = mine.filter((task) => task.status !== 'Done').sort((a, b) => a.due.localeCompare(b.due) || a.name.localeCompare(b.name));
    const today = localDate();
    const groups = [
      ['Overdue', open.filter((task) => daysUntil(task.due) < 0), 'overdue'],
      ['Today', open.filter((task) => daysUntil(task.due) === 0)],
      ['Next 7 days', open.filter((task) => daysUntil(task.due) > 0 && daysUntil(task.due) <= 7)],
      ['Later', open.filter((task) => daysUntil(task.due) > 7)],
      // Finished today stays in view, so a wrong tap can be undone.
      ['Done today', mine.filter((task) => task.status === 'Done' && task.completedAt && new Date(task.completedAt).toLocaleDateString('en-CA') === today)],
    ].filter(([, tasks]) => tasks.length);
    $('#view').innerHTML = `<div class="content"><div class="page-title-row"><div><p class="eyebrow">My work</p><h1>${open.length ? `${open.length} open ${open.length === 1 ? 'task' : 'tasks'}` : 'All clear'}</h1><p class="subhead">Your tasks across every project, soonest first.</p></div></div>
      ${groups.length ? groups.map(([title, tasks, tone]) => `<section class="work-group ${tone || ''}"><h2>${title} · ${tasks.length}</h2><div class="work-list">${tasks.map(workCard).join('')}</div></section>`).join('') : '<div class="panel"><div class="empty"><strong>Nothing assigned to you</strong>When someone gives you work, it shows here.</div></div>'}</div>`;
  }

  // The owner's numbers for one workspace, and where a new project starts.
  const workspaceUsage = (workspace) => `<div class="panel workspace-usage">${storageBar(workspace)}<div class="usage-action">${newProjectButton(workspace.id)}</div></div>`;

  function renderOverview() {
    const hasPartProjects = data.projects.some((project) => !seesAll(project.id));
    const allPartProjects = data.projects.length > 0 && data.projects.every((project) => !seesAll(project.id));
    const active = data.projects.filter((project) => project.stage === 'In progress').length;
    const open = data.tasks.filter((task) => task.status !== 'Done');
    const dueSoon = open.filter((task) => daysUntil(task.due) >= 0 && daysUntil(task.due) <= 7).length;
    const overdue = open.filter((task) => daysUntil(task.due) < 0).length;
    const nextMilestones = data.milestones.filter((milestone) => milestone.status !== 'Complete').sort((a, b) => a.due.localeCompare(b.due)).slice(0, 5);
    const projectRow = (project) => {
      const nameCell = `<td><button type="button" class="text-button" data-open-project="${escapeHtml(project.id)}">${escapeHtml(project.name)}</button>${project.archivedAt ? ' <span class="badge gray">Archived</span>' : ''}${!seesAll(project.id) ? '' : `<span class="secondary">${escapeHtml(project.location || 'Location not set')}</span>`}</td>`;
      if (allPartProjects) return `<tr>${nameCell}<td>${progressBar(progress(project.id))}</td></tr>`;
      if (!seesAll(project.id)) return `<tr>${nameCell}<td colspan="3" class="muted">Your part only</td><td>${progressBar(progress(project.id))}</td></tr>`;
      return `<tr>${nameCell}<td>${badge(project.stage)}</td><td data-label="Lead">${escapeHtml(project.leadName || project.lead || 'Unassigned')}</td><td data-label="Target finish">${formatDate(project.end)}</td><td>${progressBar(progress(project.id))}</td></tr>`;
    };
    const projectTable = (projects) => `<table><thead><tr><th>Project</th>${allPartProjects ? '' : '<th>Stage</th><th>Lead</th><th>Target finish</th>'}<th>${allPartProjects ? 'My progress' : 'Progress'}</th></tr></thead><tbody>${projects.map(projectRow).join('')}</tbody></table>`;
    const workspaceSections = workspaceGroups().map(({ workspace, projects }) => `<div class="workspace-group"><div class="section-heading"><h3>${escapeHtml(workspaceTitle(workspace))}</h3><span>${projects.length} ${projects.length === 1 ? 'project' : 'projects'}</span></div>
      ${workspace.none ? `<div class="usage-action new-project-row">${newProjectButton()}</div>` : workspace.owned ? workspaceUsage(workspace) : ''}
      <div class="panel table-wrap">${projects.length ? projectTable(projects) : `<div class="empty"><strong>No projects yet</strong>${workspace.none ? 'Projects of your own show here. To start one, message or call us.' : 'Create your first project to start tracking work.'}</div>`}</div></div>`).join('');
    $('#view').innerHTML = `<div class="content">
      <div class="page-title-row"><div><p class="eyebrow">Site overview</p><h1>Good ${new Date().getHours() < 12 ? 'morning' : new Date().getHours() < 17 ? 'afternoon' : 'evening'}.</h1><p class="subhead">A clear view of your active work and upcoming dates.</p></div></div>
      <section class="overview-intro"><div class="intro-copy"><p class="eyebrow">Current workload</p><h2>${hasPartProjects ? `${data.projects.length} projects in your workspace` : `${active} active ${active === 1 ? 'project' : 'projects'} across your sites`}</h2><p>${hasPartProjects ? 'Track the work available to you and keep upcoming dates in view.' : 'Keep deadlines visible, resolve blocked work, and track each project from planning through completion.'}</p></div><div class="intro-right"><div><strong>${open.length}</strong><span>open tasks to move forward</span></div></div></section>
      <section class="stats" aria-label="Summary"><div class="stat"><span>Total projects</span><strong>${data.projects.length}</strong><small>Available to you</small></div><div class="stat"><span>${hasPartProjects ? 'Visible tasks' : 'Active projects'}</span><strong>${hasPartProjects ? data.tasks.length : active}</strong><small>${hasPartProjects ? 'In your workspace' : 'In progress now'}</small></div><div class="stat"><span>Due in 7 days</span><strong>${dueSoon}</strong><small>Open tasks</small></div><div class="stat"><span>Overdue tasks</span><strong>${overdue}</strong><small>Needs attention</small></div></section>
      <div class="section-heading"><h2>Projects</h2><span><label class="archived-filter"><input type="checkbox" id="archivedFilter" ${showArchived ? 'checked' : ''}> Archived</label> ${data.projects.length} total</span></div>
      ${workspaceSections || '<div class="panel"><div class="empty"><strong>No projects yet</strong>You will see a project here once someone adds you to it.</div></div>'}
      <div class="section-heading"><h2>Upcoming milestones</h2><span>Across all projects</span></div><div class="panel">${nextMilestones.length ? `<div class="mini-list">${nextMilestones.map((milestone) => milestoneRow(milestone, true)).join('')}</div>` : `<div class="empty"><strong>No upcoming milestones</strong>Add a milestone within a project to see it here.</div>`}</div>
    </div>`;
  }

  function milestoneRow(milestone, showProject = false) {
    const date = new Date(`${milestone.due}T12:00:00`);
    const project = data.projects.find((item) => item.id === milestone.projectId);
    const taskCount = data.tasks.filter((task) => task.milestoneId === milestone.id).length;
    const selected = selectedProjectId === milestone.projectId && taskMilestoneFilter === milestone.id;
    const assigned = milestone.assigneeUserIds?.length ? `<span class="milestone-people">Assigned: ${escapeHtml(peopleLabel(milestone.projectId, milestone.assigneeUserIds))}</span>` : '';
    return `<div class="milestone ${selected ? 'selected' : ''}"><div class="date-tile"><b>${date.toLocaleDateString(undefined, { month: 'short' })}</b><strong>${date.getDate()}</strong></div><div class="milestone-info"><button class="milestone-select" type="button" data-select-milestone="${escapeHtml(milestone.id)}" aria-pressed="${selected}" title="Show tasks for ${escapeHtml(milestone.name)}">${escapeHtml(milestone.name)}</button><span>${showProject ? escapeHtml(project?.name || 'Unknown project') : formatDate(milestone.due)} · ${taskCount} ${taskCount === 1 ? 'task' : 'tasks'}</span>${showProject ? '' : assigned}</div>${badge(milestone.status)}${!showProject ? `<div class="row-actions">${filesLink('milestone', milestone.id)}${can(milestone.projectId, 'milestones') ? `<button class="icon-button" type="button" data-edit-milestone="${escapeHtml(milestone.id)}" aria-label="Edit ${escapeHtml(milestone.name)}">⋯</button>` : ''}</div>` : ''}</div>`;
  }

  function taskRow(task, milestones) {
    // The server's access on each item decides: edit opens the dialog, update
    // changes the status and adds notes and files, read only looks.
    const editable = canEdit(task);
    const controls = `<div class="row-actions">${itemLinks('task', task.id)}<label class="check-hit"><input class="task-check" type="checkbox" data-toggle-task="${escapeHtml(task.id)}" ${task.status === 'Done' ? 'checked' : ''} ${canUpdate(task) ? '' : 'disabled'} aria-label="Mark ${escapeHtml(task.name)} done"></label>${editable ? `<button class="icon-button" type="button" data-edit-task="${escapeHtml(task.id)}" aria-label="Edit ${escapeHtml(task.name)}">⋯</button>` : ''}</div>`;
    const status = task.access !== 'update' ? badge(task.status) : `<select class="status-select" data-task-status="${escapeHtml(task.id)}" aria-label="Status of ${escapeHtml(task.name)}">${['Not started', 'In progress', 'Blocked', 'Done'].map((option) => `<option ${option === task.status ? 'selected' : ''}>${option}</option>`).join('')}</select>`;
    const preds = task.predecessorTaskIds
      .map((predId) => data.tasks.find((candidate) => candidate.id === predId))
      .filter(Boolean);
    const depLine = preds.length
      ? `<span class="task-deps"><span class="dep-label">Blocked by</span>${preds.map((pred) => `<span class="dep-chip ${pred.status === 'Done' ? 'done' : 'pending'}" title="${escapeHtml(`${pred.name} · ${pred.status}`)}">${pred.status === 'Done' ? '✓ ' : ''}${escapeHtml(pred.name)}</span>`).join('')}</span>`
      : '';
    const children = data.subtasks.filter((subtask) => subtask.taskId === task.id);
    const doneCount = children.filter((subtask) => subtask.status === 'Done').length;
    const childRows = children.map((subtask) => `<div class="subtask-item" role="listitem"><label class="subtask-state check-hit"><input class="task-check" type="checkbox" data-toggle-subtask="${escapeHtml(subtask.id)}" ${subtask.status === 'Done' ? 'checked' : ''} ${canUpdate(subtask) ? '' : 'disabled'} aria-label="Mark ${escapeHtml(subtask.name)} done"></label><span class="subtask-body"><span class="subtask-name ${subtask.status === 'Done' ? 'done' : ''}">${escapeHtml(subtask.name)}</span><small>Owner: ${escapeHtml(subtaskOwnerLabel(subtask))}${subtask.crewLabel ? ` · ${escapeHtml(subtask.crewLabel)}` : ''} · ${escapeHtml(formatDue(subtask.due || task.due, subtask.status))}</small></span>${badge(subtask.status)}${itemLinks('subtask', subtask.id, { files: false })}${canEdit(subtask) ? `<button class="icon-button" type="button" data-edit-subtask="${escapeHtml(subtask.id)}" aria-label="Edit subtask ${escapeHtml(subtask.name)}">⋯</button>` : ''}</div>`).join('');
    const childList = children.length ? `<div class="subtask-list"><span class="subtask-summary">Subtasks · ${doneCount}/${children.length} done</span><div role="list">${childRows}</div></div>` : '';
    const addSubtask = editable ? `<button class="text-button add-subtask" type="button" data-add-subtask="${escapeHtml(task.id)}">＋ Add subtask</button>` : '';
    return `<tr><td><strong>${escapeHtml(task.name)}</strong>${task.blocked ? ' <span class="badge red">Blocked</span>' : ''}<span class="secondary">Milestone: ${escapeHtml(milestones.find((milestone) => milestone.id === task.milestoneId)?.name || 'Unknown milestone')}</span><span class="secondary priority ${escapeHtml(task.priority.toLowerCase())}">${escapeHtml(task.priority)} priority</span>${depLine}${childList}${addSubtask}</td><td data-label="Assigned">${escapeHtml(taskOwnerLabel(task))}</td><td data-label="Due"><span class="${isOverdue(task.due) && task.status !== 'Done' ? 'due-overdue' : ''}">${escapeHtml(formatDue(task.due, task.status))}</span>${children.length ? '<span class="secondary">From subtasks</span>' : ''}${task.status === 'Done' && task.completedAt ? `<span class="secondary">Finished ${escapeHtml(formatDate(task.completedAt.slice(0, 10)))}</span>` : ''}</td><td>${status}</td><td>${controls}</td></tr>`;
  }

  // Managers and owners see notes and files deleted in the last 3 days. The list loads when the section opens.
  function deletedSection(projectId) {
    if (!can(projectId, 'delete')) return '';
    const items = recentlyDeleted?.projectId === projectId ? recentlyDeleted.items : null;
    const rows = items?.map((item) => {
      const parent = itemForDialog(item.parentType, item.parentId);
      const day = new Date(item.deletedAt).toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
      return `<div class="deleted-item"><div><strong>${item.kind === 'note' ? 'Note' : 'File'} deleted by ${escapeHtml(item.deletedBy || 'a former member')} · ${escapeHtml(day)}</strong><span class="secondary">${escapeHtml(item.name)}${parent ? ` · ${escapeHtml(parent.name)}` : ''}</span></div><button class="button subtle" type="button" data-restore="${item.kind}:${escapeHtml(item.id)}">Restore</button></div>`;
    }).join('');
    return `<details class="panel recently-deleted" id="recentlyDeleted" ${items ? 'open' : ''}><summary>Recently deleted</summary>${items ? rows || '<p class="muted">Nothing deleted in the last 3 days.</p>' : '<p class="muted">Loading…</p>'}</details>`;
  }

  function renderProject(project) {
    const tasks = projectTasks(project.id);
    const milestones = projectMilestones(project.id).sort((a, b) => a.due.localeCompare(b.due));
    if (taskMilestoneFilter !== 'all' && !milestones.some((milestone) => milestone.id === taskMilestoneFilter)) taskMilestoneFilter = 'all';
    const selectedMilestone = milestones.find((milestone) => milestone.id === taskMilestoneFilter);
    const milestoneFilterHtml = `<select id="taskMilestoneFilter" aria-label="Filter by milestone"><option value="all">All milestones</option>${milestones.map((milestone) => `<option value="${escapeHtml(milestone.id)}" ${taskMilestoneFilter === milestone.id ? 'selected' : ''}>${escapeHtml(milestone.name)}</option>`).join('')}</select>`;
    const owners = [...new Set(tasks.map((task) => String(task.owner || '').trim()).filter(Boolean))].sort((a, b) => a.localeCompare(b));
    const assignees = [...new Set([
      ...tasks.flatMap((task) => task.assigneeUserIds),
      ...data.subtasks.filter((subtask) => subtask.projectId === project.id)
        .map((subtask) => subtask.ownerAssigneeId).filter(Boolean),
    ])].map((id) => ({
      id,
      name: id === currentUser?.id && !seesAll(project.id)
        ? 'You'
        : (findMember(project.id, id) ? memberName(findMember(project.id, id)) : id.startsWith('pending:') ? 'Pending invitation' : 'Member'),
    })).sort((a, b) => a.name.localeCompare(b.name));
    const hasUnassigned = tasks.some((task) => !String(task.owner || '').trim()
      && !task.assigneeUserIds.length
      && !data.subtasks.some((subtask) => subtask.taskId === task.id && subtask.ownerAssigneeId));
    if (taskOwnerFilter.startsWith('owner:') && !owners.includes(taskOwnerFilter.slice(6))) taskOwnerFilter = 'all';
    if (taskOwnerFilter.startsWith('assignee:') && !assignees.some((assignee) => assignee.id === taskOwnerFilter.slice(9))) taskOwnerFilter = 'all';
    if (taskOwnerFilter === 'unassigned' && !hasUnassigned) taskOwnerFilter = 'all';
    const ownerFilterHtml = `<select id="taskOwnerFilter" aria-label="Filter by task owner or assignee"><option value="all">All owners / assignees</option>${owners.map((owner) => `<option value="owner:${escapeHtml(owner)}" ${taskOwnerFilter === `owner:${owner}` ? 'selected' : ''}>Owner label: ${escapeHtml(owner)}</option>`).join('')}${assignees.map((assignee) => `<option value="assignee:${escapeHtml(assignee.id)}" ${taskOwnerFilter === `assignee:${assignee.id}` ? 'selected' : ''}>Assigned: ${escapeHtml(assignee.name)}</option>`).join('')}${hasUnassigned ? `<option value="unassigned" ${taskOwnerFilter === 'unassigned' ? 'selected' : ''}>Unassigned</option>` : ''}</select>`;
    const filtered = tasks.filter((task) => {
      const owner = String(task.owner || '').trim();
      return (taskFilter === 'All tasks' || task.status === taskFilter)
        && (taskMilestoneFilter === 'all' || task.milestoneId === taskMilestoneFilter)
        && (taskOwnerFilter === 'all' || (taskOwnerFilter === 'unassigned'
          ? !owner && !task.assigneeUserIds.length
            && !data.subtasks.some((subtask) => subtask.taskId === task.id && subtask.ownerAssigneeId)
          : taskOwnerFilter.startsWith('assignee:')
            ? task.assigneeUserIds.includes(taskOwnerFilter.slice(9))
              || data.subtasks.some((subtask) => subtask.taskId === task.id
                && subtask.ownerAssigneeId === taskOwnerFilter.slice(9))
            : taskOwnerFilter === `owner:${owner}`))
        && (task.name.toLowerCase().includes(taskSearch.toLowerCase())
          || data.subtasks.some((subtask) => subtask.taskId === task.id
            && subtask.name.toLowerCase().includes(taskSearch.toLowerCase())));
    });
    const ordered = sortTasks(filtered);
    const filtersActive = taskMilestoneFilter !== 'all' || taskFilter !== 'All tasks' || taskOwnerFilter !== 'all' || taskSearch;
    const emptyTaskTitle = !tasks.length ? !seesAll(project.id) ? 'No tasks assigned to you yet' : 'No tasks yet' : selectedMilestone && !tasks.some((task) => task.milestoneId === selectedMilestone.id) ? 'No tasks under this milestone' : 'No tasks match this view';
    const emptyTaskDetail = !tasks.length ? !seesAll(project.id) ? 'A project manager can assign work to you.' : milestones.length ? 'Add the first task for this project.' : 'Create a milestone before adding tasks.' : selectedMilestone && !tasks.some((task) => task.milestoneId === selectedMilestone.id) ? selectedMilestone.canAddTasks ? 'Add a task to this milestone or show all tasks.' : 'Show all tasks or ask a manager for an assignment.' : 'Change the search or filters.';
    const milestoneContextHtml = selectedMilestone ? `<div class="milestone-context">Showing tasks for <strong>${escapeHtml(selectedMilestone.name)}</strong><button type="button" data-clear-milestone="true">Show all tasks</button></div>` : '';
    const sortHtml = `<select id="taskSort" aria-label="Sort tasks">${[['due-asc', 'Due soonest'], ['due-desc', 'Due latest'], ['completed-desc', 'Recently finished'], ['priority', 'Priority']].map(([value, label]) => `<option value="${value}" ${taskSort === value ? 'selected' : ''}>${label}</option>`).join('')}</select>`;
    $('#view').innerHTML = `<div class="content"><div class="page-title-row"><div><p class="eyebrow">${escapeHtml(workspaceOf(project.id) ? workspaceTitle(workspaceOf(project.id)) : 'Project workspace')}</p><h1>${escapeHtml(project.name)}</h1><p class="subhead">${!seesAll(project.id) ? 'Your part only' : `${escapeHtml(project.location || 'Location not set')} &nbsp;•&nbsp; ${badge(project.stage)}`} <span class="role-label">${escapeHtml(roleLabel(project))}</span></p></div><div class="title-actions">${can(project.id, 'members') ? `<button class="button subtle" type="button" data-manage-members="${escapeHtml(project.id)}">People & access</button>` : ''}${can(project.id, 'project') ? `<button class="button subtle" type="button" data-edit-project="${escapeHtml(project.id)}">Edit project</button>` : ''}${can(project.id, 'project') && !project.archivedAt ? `<button class="button subtle" type="button" data-complete-project="${escapeHtml(project.id)}">${project.stage === 'Completed' ? 'Reopen' : 'Mark complete'}</button>` : ''}${can(project.id, 'archive') ? `<button class="button subtle" type="button" data-archive-project="${escapeHtml(project.id)}">${project.archivedAt ? 'Unarchive' : 'Archive'}</button>` : ''}</div></div>${project.archivedAt ? `<div class="archived-banner" role="status"><strong>Archived ${escapeHtml(new Date(project.archivedAt).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }))}.</strong> This project is read-only${can(project.id, 'archive') ? '. Unarchive it to make changes.' : '.'}</div>` : ''}
      <section class="project-hero ${!seesAll(project.id) ? 'part-project-hero' : ''}">${!seesAll(project.id) ? '' : `<div class="hero-meta"><div><p>Project lead</p><strong>${escapeHtml(project.leadName || project.lead || 'Unassigned')}</strong></div><div><p>Start date</p><strong>${formatDate(project.start)}</strong></div><div><p>Target finish</p><strong>${formatDate(project.end)}</strong></div></div>`}<div class="hero-progress"><p>${!seesAll(project.id) ? 'My task progress' : 'Task progress'}</p><strong>${progress(project.id)}%</strong>${progressBar(progress(project.id)).split('<div class="progress-label">')[0]}</div></section>
      <div class="two-columns"><section id="tasksSection"><div class="section-heading"><h2>Tasks <span class="muted">(${filtersActive ? filtered.length + " of " + tasks.length : tasks.length})</span></h2>${canAddTask(project.id) ? '<button class="button primary" type="button" data-add="task">＋ Add task</button>' : ''}</div><div class="panel"><div class="panel-footer filter-row"><input class="search-input" id="taskSearch" type="search" placeholder="Search tasks" aria-label="Search tasks" value="${escapeHtml(taskSearch)}">${milestoneFilterHtml}<select id="taskFilter" aria-label="Filter tasks">${['All tasks', 'Not started', 'In progress', 'Blocked', 'Done'].map((option) => `<option ${option === taskFilter ? 'selected' : ''}>${option}</option>`).join('')}</select>${ownerFilterHtml}${sortHtml}</div>${milestoneContextHtml}<div class="table-wrap">${filtered.length ? `<table><thead><tr><th>Task</th><th>Owner / assignees</th><th>Due</th><th>Status</th><th></th></tr></thead><tbody>${ordered.map((task) => taskRow(task, milestones)).join('')}</tbody></table>` : `<div class="empty"><strong>${emptyTaskTitle}</strong>${emptyTaskDetail}</div>`}</div></div>${deletedSection(project.id)}</section>
      <section><div class="section-heading"><h2>Milestones <span class="muted">(${milestones.length})</span></h2>${can(project.id, 'milestones') ? '<button class="button" type="button" data-add="milestone">＋ Add</button>' : ''}</div><div class="panel">${milestones.length ? `<div class="mini-list">${milestones.map((milestone) => milestoneRow(milestone)).join('')}</div>` : `<div class="empty"><strong>No milestones yet</strong>${can(project.id, 'milestones') ? 'Add a target date to map the schedule.' : ''}</div>`}</div></section></div></div>`;
  }

  function render() {
    if (selectedProjectId && !data.projects.some((project) => project.id === selectedProjectId)) selectedProjectId = null;
    if (portal) selectedProjectId = null;
    renderNavigation();
    const project = data.projects.find((item) => item.id === selectedProjectId);
    if (portal === 'admin') renderAdmin();
    else if (portal === 'system') renderSystem(currentUser, toast, refreshWorkspace);
    else if (portal === 'work') renderMyWork();
    else if (project) renderProject(project);
    else renderOverview();
  }

  function showFormError(form, message) {
    let error = form.querySelector('.form-error');
    if (!error) {
      error = document.createElement('p');
      error.className = 'form-error';
      error.setAttribute('role', 'alert');
      form.querySelector('.dialog-actions').before(error);
    }
    error.textContent = message;
    error.hidden = false;
  }

  function resetTaskRefinements() {
    taskFilter = 'All tasks';
    taskOwnerFilter = 'all';
    taskSearch = '';
  }

  async function ensureMembers(projectId, force = false) {
    if (!force && membersByProject.has(projectId)) return membersByProject.get(projectId);
    const response = await api.members(projectId);
    const members = assignableMembers(response);
    membersByProject.set(projectId, members);
    return members;
  }

  async function openDialog(type, item = null, workspaceId = null) {
    const projectId = item?.projectId || selectedProjectId;
    if (type === 'project' && !item) {
      const target = ownedWorkspaces().find((workspace) => workspace.id === workspaceId);
      if (!(target ? slotsLeft(target) > 0 : ownedWorkspaces().some((workspace) => slotsLeft(workspace) > 0))) return showContact();
    }
    if (type === 'project' && item && !can(item.id, 'project')) return;
    if (type === 'milestone' && !can(projectId, 'milestones')) return;
    if (type === 'task' && !(item ? canEdit(item) : canAddTask(projectId))) return;
    // A member who plans edits their own tasks but never chooses who does them.
    const planner = type === 'task' && !can(projectId, 'tasks');
    const dialog = $(`#${type}Dialog`);
    const form = $(`#${type}Form`);
    form.reset();
    const error = form.querySelector('.form-error');
    if (error) error.hidden = true;
    if (type === 'project') loadContacts();
    if (type !== 'project') form.elements.due.disabled = false;
    form.elements.id.value = item?.id || '';
    if (type !== 'project') form.elements.projectId.value = item?.projectId || selectedProjectId;
    if (type === 'task') {
      const milestones = projectMilestones(form.elements.projectId.value)
        // A member adds tasks under milestones marked canAddTasks and never moves one.
        .filter((milestone) => !planner || (item ? milestone.id === item.milestoneId : milestone.canAddTasks))
        .sort((a, b) => a.due.localeCompare(b.due));
      form.elements.milestoneId.innerHTML = `<option value="">Select milestone</option>${milestones.map((milestone) => `<option value="${escapeHtml(milestone.id)}">${escapeHtml(milestone.name)}</option>`).join('')}`;
      $('#assigneeOptions').closest('fieldset').hidden = planner;
      if (planner) $('#assigneeOptions').replaceChildren();
      else {
        try { $('#assigneeOptions').innerHTML = assigneeChecks(await ensureMembers(form.elements.projectId.value), item?.assigneeUserIds, 'tasks'); }
        catch (error) { toast(error.message); return; }
      }
      const otherTasks = projectTasks(form.elements.projectId.value)
        .filter((candidate) => candidate.id !== item?.id)
        .sort((a, b) => a.due.localeCompare(b.due) || a.name.localeCompare(b.name));
      const predecessorSet = new Set(item?.predecessorTaskIds || []);
      $('#predecessorOptions').innerHTML = otherTasks.length
        ? otherTasks.map((candidate) => `<label class="assignee-option"><input type="checkbox" name="predecessorTaskIds" value="${escapeHtml(candidate.id)}" ${predecessorSet.has(candidate.id) ? 'checked' : ''}><span>${escapeHtml(candidate.name)}<small>${escapeHtml(candidate.status)} · ${escapeHtml(formatDue(candidate.due, candidate.status))}</small></span></label>`).join('')
        : '<p class="muted">No other tasks in this project yet.</p>';
    }
    if (type === 'milestone') {
      try { $('#milestoneAssigneeOptions').innerHTML = assigneeChecks(await ensureMembers(form.elements.projectId.value), item?.assigneeUserIds, 'milestones'); }
      catch (error) { toast(error.message); return; }
    }
    if (item) Object.keys(item).forEach((key) => { if (key !== 'assigneeUserIds' && key !== 'predecessorTaskIds' && form.elements[key]) form.elements[key].value = item[key]; });
    else if (type === 'project') { form.elements.start.value = localDate(); form.elements.end.value = localDate(90); }
    else form.elements.due.value = localDate(7);
    if (type === 'task' && !item && taskMilestoneFilter !== 'all') form.elements.milestoneId.value = taskMilestoneFilter;
    // Naming a lead makes a co-owner, so only the primary owner may; the field is sent only when it changed.
    if (type === 'project') {
      form.elements.leadEmail.readOnly = Boolean(item) && !can(item.id, 'coOwners');
      form.dataset.leadEmail = form.elements.leadEmail.value;
      // A new project takes a slot in a workspace you own; the choice shows only when there are several.
      const open = ownedWorkspaces().filter((workspace) => slotsLeft(workspace) > 0);
      const select = form.elements.workspaceId;
      select.innerHTML = item ? '' : open.map((workspace) => `<option value="${escapeHtml(workspace.id)}">${escapeHtml(workspace.name)} · ${slotsLeft(workspace)} left</option>`).join('');
      if (workspaceId) select.value = workspaceId;
      select.disabled = Boolean(item);
      $('#projectWorkspaceField').hidden = Boolean(item) || open.length < 2;
    }
    if (item && type !== 'project') {
      const derived = type === 'task'
        ? data.subtasks.some((subtask) => subtask.taskId === item.id)
        : data.tasks.some((task) => task.milestoneId === item.id);
      form.elements.due.disabled = derived;
      let note = form.querySelector('.derived-deadline-note');
      if (!note) {
        note = document.createElement('small');
        note.className = 'derived-deadline-note';
        form.elements.due.after(note);
      }
      note.textContent = type === 'task' ? 'Set by the latest subtask deadline.' : 'Set by the latest task deadline.';
      note.hidden = !derived;
    } else {
      const note = form.querySelector('.derived-deadline-note');
      if (note) note.hidden = true;
    }
    if (type !== 'project') $(`#delete${type[0].toUpperCase() + type.slice(1)}Button`).hidden = !item || !can(projectId, type === 'milestone' ? 'milestones' : 'delete');
    $(`#${type}DialogTitle`).textContent = `${item ? 'Edit' : 'New'} ${type}`;
    dialog.showModal();
    form.querySelector('input[name="name"]').focus();
  }

  // Checkboxes for assigning people (and pending invitations) to a task or milestone.
  function assigneeChecks(members, assigneeIds = [], what) {
    const assigned = new Set(assigneeIds);
    return members.length
      ? members.map((member) => `<label class="assignee-option"><input type="checkbox" name="assigneeUserIds" value="${escapeHtml(member.userId)}" ${assigned.has(member.userId) ? 'checked' : ''}><span>${escapeHtml(memberName(member))}<small>${member.pending ? 'Invited · ' : ''}${escapeHtml(member.role)}</small></span></label>`).join('')
      : `<p class="muted">Invite someone to assign them ${what}.</p>`;
  }

  async function openSubtaskDialog(task, item = null) {
    if (!task || !canEdit(item || task) || (item && item.taskId !== task.id)) return;
    // A member who plans adds and edits subtasks; the ones they add are theirs.
    const planner = !can(task.projectId, 'tasks');
    const form = $('#subtaskForm');
    form.reset();
    const error = form.querySelector('.form-error');
    if (error) error.hidden = true;
    form.elements.id.value = item?.id || '';
    form.elements.taskId.value = task.id;
    form.elements.name.value = item?.name || '';
    form.elements.due.value = item?.due || task.due;
    const owner = form.elements.ownerAssigneeId;
    owner.closest('label').hidden = planner;
    owner.required = !planner;
    if (planner) owner.replaceChildren();
    else {
      try {
        const members = await ensureMembers(task.projectId);
        owner.innerHTML = `<option value="">Select owner</option>${members.map((member) => `<option value="${escapeHtml(member.userId)}">${escapeHtml(memberLabel(member))}</option>`).join('')}`;
        owner.value = item?.ownerAssigneeId || '';
      } catch (error) { toast(error.message); return; }
    }
    form.elements.crewLabel.value = item?.crewLabel || '';
    form.elements.status.value = item?.status || 'Not started';
    $('#subtaskParent').textContent = `Under ${task.name}`;
    $('#subtaskDialogTitle').textContent = item ? 'Edit subtask' : 'New subtask';
    $('#deleteSubtaskButton').hidden = !item || !can(task.projectId, 'delete');
    $('#subtaskDialog').showModal();
    form.elements.name.focus();
  }

  function itemForDialog(parentType, parentId) {
    if (parentType === 'task') return data.tasks.find((item) => item.id === parentId);
    if (parentType === 'subtask') return data.subtasks.find((item) => item.id === parentId);
    return data.milestones.find((item) => item.id === parentId);
  }

  function renderNotes(parentType, parentId) {
    const item = itemForDialog(parentType, parentId);
    const canDelete = (authorId) => Boolean(item) && ((authorId === currentUser?.id && !isArchived(item.projectId)) || can(item.projectId, 'delete'));
    const list = notesFor(parentType, parentId).slice().sort((a, b) => String(a.createdAt).localeCompare(String(b.createdAt)));
    $('#notesList').innerHTML = list.length
      ? list.map((note) => `<article class="note-item"><p class="note-body">${escapeHtml(note.body)}</p><div class="note-meta"><span>${escapeHtml(note.authorUsername || 'Member')}</span><time datetime="${escapeHtml(note.createdAt)}">${escapeHtml(formatStamp(note.createdAt))}</time>${canDelete(note.authorUserId) ? `<button class="icon-button" type="button" data-delete-note="${escapeHtml(note.id)}" aria-label="Delete note">×</button>` : ''}</div></article>`).join('')
      : '<p class="muted">No notes yet.</p>';
  }

  function openNotesDialog(parentType, parentId) {
    const item = itemForDialog(parentType, parentId);
    if (!item) return;
    const dialog = $('#notesDialog');
    dialog.dataset.parentType = parentType;
    dialog.dataset.parentId = parentId;
    renderNotes(parentType, parentId);
    $('#noteForm').hidden = !canUpdate(item);
    $('#notesDialogTitle').textContent = `Notes · ${item.name}`;
    dialog.showModal();
  }

  function fileCard(file, canManage) {
    const kind = file.mimeType === 'application/pdf' ? 'pdf' : file.mimeType.startsWith('image/') ? 'image' : 'other';
    const previewUrl = api.fileUrl(file.id);
    const downloadUrl = api.fileUrl(file.id, true);
    const preview = kind === 'image'
      ? `<a class="file-preview" href="${downloadUrl}" target="_blank" rel="noopener"><img class="file-thumb" src="${previewUrl}" alt="${escapeHtml(file.originalName)}" loading="lazy"></a>`
      : kind === 'pdf'
        ? `<a class="file-preview" href="${previewUrl}" target="_blank" rel="noopener" aria-label="Open ${escapeHtml(file.originalName)}"><span class="file-icon">PDF</span></a>`
        : '<span class="file-icon" aria-hidden="true">FILE</span>';
    return `<article class="file-item">${preview}<div class="file-meta"><a class="file-name" href="${downloadUrl}">${escapeHtml(file.originalName)}</a><small>${escapeHtml(formatBytes(file.sizeBytes))}</small></div>${canManage ? `<button class="icon-button" type="button" data-delete-file="${escapeHtml(file.id)}" aria-label="Delete file">×</button>` : ''}</article>`;
  }

  function renderFiles(parentType, parentId) {
    const item = itemForDialog(parentType, parentId);
    const canDelete = (uploaderId) => Boolean(item) && ((uploaderId === currentUser?.id && !isArchived(item.projectId)) || can(item.projectId, 'delete'));
    const list = filesFor(parentType, parentId).slice().sort((a, b) => String(a.createdAt).localeCompare(String(b.createdAt)));
    $('#filesList').innerHTML = list.length
      ? list.map((file) => fileCard(file, canDelete(file.uploadedUserId))).join('')
      : '<p class="muted">No files yet.</p>';
  }

  function openFilesDialog(parentType, parentId) {
    if (parentType !== 'task' && parentType !== 'milestone') return;
    const item = itemForDialog(parentType, parentId);
    if (!item) return;
    const dialog = $('#filesDialog');
    dialog.dataset.parentType = parentType;
    dialog.dataset.parentId = parentId;
    renderFiles(parentType, parentId);
    $('#filesDialogTitle').textContent = `Files · ${item.name}`;
    $('#fileForm').hidden = parentType === 'milestone' ? !can(item.projectId, 'tasks') : !canUpdate(item);
    dialog.showModal();
  }

  async function upsert(type, values) {
    const id = values.id;
    delete values.id;
    if (id) {
      if (type !== 'project') delete values.projectId;
      const collection = data[`${type}s`];
      const current = collection.find((item) => item.id === id);
      if (current?.version !== undefined) values.version = current.version;
      await api.update(type, id, values);
    } else {
      const created = await api.create(type, values);
      if (type === 'project') selectedProjectId = created.id;
    }
    await refreshWorkspace(`${type[0].toUpperCase() + type.slice(1)} saved`);
  }

  // A member's two switches as plain toggles, disabled where the caller can't change them.
  const SWITCHES = [['seesAll', 'Sees the whole project'], ['plans', 'Can plan their own work']];
  const switchToggles = (id, grant, enabled) => `<div class="member-switches">${SWITCHES.map(([key, label]) => `<label class="switch"><input type="checkbox" data-member-switch="${id}" data-switch="${key}" ${grant[key] ? 'checked' : ''} ${enabled ? '' : 'disabled'}><span>${label}</span></label>`).join('')}</div>`;

  function renderMembers(projectId, response) {
    membersByProject.set(projectId, assignableMembers(response));
    const primaryId = projectFor(projectId)?.primaryOwnerId;
    // Managers change members; owners make managers too; only the primary owner makes co-owners.
    const roles = ['member', ...(can(projectId, 'owners') ? ['manager'] : []), ...(can(projectId, 'coOwners') ? ['owner'] : [])];
    const title = (role) => role[0].toUpperCase() + role.slice(1);
    const tag = (label) => `<span class="badge blue">${label}</span>`;
    const rows = response.members.map(({ userId, ...member }) => {
      const { role } = member;
      const name = escapeHtml(memberName(member));
      const id = escapeHtml(userId);
      // The same rules as memberChange on the server.
      const changeable = role === 'owner' ? primaryId === currentUser?.id : !needsOwner(role) || can(projectId, 'owners');
      let controls;
      if (userId === primaryId) controls = tag('Primary owner');
      else if (role === 'owner' && userId === currentUser?.id) controls = `${tag('Owner')}<button class="button subtle" type="button" data-step-down="${id}">Step down</button>`;
      else if (!changeable) controls = tag(title(role));
      else controls = `<select data-member-role="${id}" data-member-name="${name}" aria-label="Role for ${name}">${[...new Set([...roles, role])].map((value) => `<option value="${value}" ${role === value ? 'selected' : ''}>${title(value)}</option>`).join('')}</select><button class="icon-button" type="button" data-remove-member="${id}" aria-label="Remove ${name}">×</button>`;
      const switches = role === 'member' ? switchToggles(id, member, changeable && userId !== currentUser?.id) : '';
      return `<div class="member-row"><div><strong>${name}</strong><span>@${escapeHtml(member.username)}${member.email ? ` · ${escapeHtml(member.email)}` : ''}</span>${switches}</div><div class="member-controls">${controls}</div></div>`;
    });
    const invitations = response.invitations.map((invite) => `<div class="member-row"><div><strong>${escapeHtml(invite.email)}</strong><span>Invitation pending${invite.role === 'member' ? ` · ${escapeHtml(switchesLabel(invite))}` : ''}</span></div><div class="member-controls"><span class="badge amber">${escapeHtml(invite.role)}</span>${!needsOwner(invite.role) || can(projectId, 'owners') ? `<button class="button subtle" type="button" data-revoke-invitation="${escapeHtml(invite.id)}">Cancel</button>` : ''}</div></div>`);
    $('#membersList').innerHTML = `<h3>Project members</h3>${rows.length ? rows.join('') : '<p class="muted">No members yet.</p>'}${invitations.length ? `<h3>Invitations</h3>${invitations.join('')}` : ''}`;
    $('#membersDialog').dataset.projectId = projectId;
  }

  // Member changes can move work and change my own permissions, so the
  // workspace reloads before the people list renders again.
  async function memberAction(projectId, operation, message) {
    try {
      await operation();
      await refreshWorkspace(message);
      renderMembers(projectId, await api.members(projectId));
    } catch (error) {
      toast(error.message);
      try { renderMembers(projectId, await api.members(projectId)); } catch { $('#membersDialog').close(); }
    }
  }

  // Suggestions for the invite and lead email fields. Only one of those
  // dialogs is open at a time, so they share one datalist.
  async function loadContacts(projectId) {
    try { contacts = (await api.contacts(projectId)).contacts; } catch { contacts = []; }
    $('#contactOptions').innerHTML = contacts.map((contact) => `<option value="${escapeHtml(contact.email)}">${escapeHtml(contact.name)}</option>`).join('');
  }
  // The switches apply only to a member.
  const showInviteSwitches = () => { $('#inviteSwitches').hidden = $('#inviteForm').elements.role.value !== 'member'; };
  const showInviteHint = () => {
    const email = $('#inviteForm').elements.email.value.trim().toLowerCase();
    const contact = contacts.find((item) => item.email === email);
    $('#inviteHint').textContent = contact ? `${contact.name} · joins after accepting` : '';
  };

  async function openMembersDialog(projectId) {
    if (!can(projectId, 'members')) return;
    try {
      const [response] = await Promise.all([api.members(projectId), loadContacts(projectId)]);
      renderMembers(projectId, response);
      $('#inviteForm').reset();
      showInviteSwitches();
      const manager = $('#inviteForm').elements.role.querySelector('option[value="manager"]');
      manager.hidden = manager.disabled = !can(projectId, 'owners');
      showInviteHint();
      $('#membersDialogTitle').textContent = `People · ${data.projects.find((project) => project.id === projectId)?.name || 'Project'}`;
      $('#membersDialog').showModal();
    } catch (error) { toast(error.message); }
  }

  document.addEventListener('click', async (event) => {
    const target = event.target.closest('button');
    if (!target) return;
    if (target.dataset.close) return $(`#${target.dataset.close}`).close();
    // The account sheet on a phone stands in for the top bar's buttons.
    if (target.dataset.account) { $('#accountDialog').close(); return $(`#${target.dataset.account}`).click(); }
    if (target.dataset.workDone || target.dataset.workUndo) {
      const task = data.tasks.find((item) => item.id === (target.dataset.workDone || target.dataset.workUndo));
      if (!task || !canUpdate(task)) return;
      const done = Boolean(target.dataset.workDone);
      target.disabled = true;
      return runMutation(() => api.update('task', task.id, { status: toggledStatus(task, done), version: task.version }), done ? `${task.name} is done` : `${task.name} reopened`)
        .catch(() => { target.disabled = false; });
    }
    if (target.dataset.openProject) {
      portal = null;
      selectedProjectId = target.dataset.openProject;
      taskMilestoneFilter = 'all'; resetTaskRefinements(); render();
      window.scrollTo(0, 0);
      if (seesAll(selectedProjectId)) ensureMembers(selectedProjectId).then(render).catch(() => {});
      return;
    }
    if (target.dataset.selectMilestone) {
      const milestone = data.milestones.find((item) => item.id === target.dataset.selectMilestone);
      if (!milestone) return;
      const alreadySelected = selectedProjectId === milestone.projectId && taskMilestoneFilter === milestone.id;
      selectedProjectId = milestone.projectId;
      taskMilestoneFilter = alreadySelected ? 'all' : milestone.id;
      resetTaskRefinements();
      render();
      if (seesAll(selectedProjectId)) ensureMembers(selectedProjectId).then(render).catch(() => {});
      if (window.innerWidth <= 760) $('#tasksSection')?.scrollIntoView({ block: 'start' });
      return;
    }
    if (target.dataset.clearMilestone) { taskMilestoneFilter = 'all'; resetTaskRefinements(); render(); return; }
    if (target.dataset.add) {
      if (target.dataset.add === 'task' && !canAddTask(selectedProjectId)) return;
      if (target.dataset.add === 'milestone' && !can(selectedProjectId, 'milestones')) return;
      if (target.dataset.add === 'task' && !projectMilestones(selectedProjectId).length) {
        toast(can(selectedProjectId, 'milestones') ? 'Create a milestone before adding tasks' : 'Ask a project manager to create a milestone first');
        return can(selectedProjectId, 'milestones') ? openDialog('milestone') : undefined;
      }
      return openDialog(target.dataset.add);
    }
    if (target.dataset.newProject) return openDialog('project', null, target.dataset.newProject === 'any' ? null : target.dataset.newProject);
    if (target.dataset.manageMembers) return openMembersDialog(target.dataset.manageMembers);
    if (target.dataset.editProject) return openDialog('project', data.projects.find((item) => item.id === target.dataset.editProject));
    if (target.dataset.editTask) return openDialog('task', data.tasks.find((item) => item.id === target.dataset.editTask));
    if (target.dataset.addSubtask) return openSubtaskDialog(data.tasks.find((item) => item.id === target.dataset.addSubtask));
    if (target.dataset.editSubtask) {
      const subtask = data.subtasks.find((item) => item.id === target.dataset.editSubtask);
      return openSubtaskDialog(data.tasks.find((item) => item.id === subtask?.taskId), subtask);
    }
    if (target.dataset.editMilestone) return openDialog('milestone', data.milestones.find((item) => item.id === target.dataset.editMilestone));
    if (target.dataset.openNotes) {
      const [parentType, parentId] = target.dataset.openNotes.split(':');
      openNotesDialog(parentType, parentId);
      // From My work the button means "add a note", so the keyboard opens.
      if (portal === 'work' && !$('#noteForm').hidden) $('#noteForm').elements.body.focus();
      return;
    }
    if (target.dataset.openFiles) {
      const [parentType, parentId] = target.dataset.openFiles.split(':');
      return openFilesDialog(parentType, parentId);
    }
    if (target.dataset.deleteNote) {
      if (!confirm('Delete this note? A manager or owner can restore it for 3 days.')) return;
      try {
        await api.deleteNote(target.dataset.deleteNote);
        await refreshWorkspace();
        const { parentType, parentId } = $('#notesDialog').dataset;
        renderNotes(parentType, parentId);
      } catch (error) { toast(error.message); }
      return;
    }
    if (target.dataset.deleteFile) {
      if (!confirm('Delete this file? A manager or owner can restore it for 3 days.')) return;
      try {
        await api.deleteFile(target.dataset.deleteFile);
        await refreshWorkspace();
        const { parentType, parentId } = $('#filesDialog').dataset;
        renderFiles(parentType, parentId);
      } catch (error) { toast(error.message); }
      return;
    }
    if (target.dataset.restore) {
      const [kind, id] = target.dataset.restore.split(':');
      return runMutation(() => api.restore(kind, id), `${kind === 'note' ? 'Note' : 'File'} restored`).catch(() => {});
    }
    if (target.dataset.completeProject) {
      const project = projectFor(target.dataset.completeProject);
      if (!project || !can(project.id, 'project')) return;
      const done = project.stage !== 'Completed';
      if (done && !confirm(`Mark “${project.name}” as completed?`)) return;
      return runMutation(() => api.update('project', project.id, { stage: done ? 'Completed' : 'In progress', version: project.version }), done ? 'Project completed' : 'Project reopened').catch(() => {});
    }
    if (target.dataset.archiveProject) {
      const project = projectFor(target.dataset.archiveProject);
      if (!project || !can(project.id, 'archive')) return;
      const archive = !project.archivedAt;
      if (archive && !confirm(`Archive “${project.name}”? It becomes read-only and is listed only under Archived. An owner can unarchive it.`)) return;
      // Keep archived projects in the workspace so this one stays open with its banner.
      if (archive) showArchived = true;
      return runMutation(() => api.archive(project.id, archive), archive ? 'Project archived' : 'Project unarchived').catch(() => {});
    }
    if (target.dataset.revokeInvitation) {
      const projectId = $('#membersDialog').dataset.projectId;
      if (!can(projectId, 'members') || !confirm('Cancel this invitation? The link stops working and work assigned to them is unassigned.')) return;
      return memberAction(projectId, () => api.revokeInvitation(projectId, target.dataset.revokeInvitation), 'Invitation cancelled');
    }
    if (target.dataset.stepDown) {
      const projectId = $('#membersDialog').dataset.projectId;
      if (!confirm('Step down to manager? Another owner can make you an owner again.')) return;
      return memberAction(projectId, () => api.updateMember(projectId, target.dataset.stepDown, { role: 'manager' }), 'You are now a manager');
    }
    if (target.dataset.removeMember) {
      const projectId = $('#membersDialog').dataset.projectId;
      if (!can(projectId, 'members') || !confirm('Remove this person from the project? Their task assignments will be removed.')) return;
      return memberAction(projectId, () => api.removeMember(projectId, target.dataset.removeMember), 'Member removed');
    }
  });

  // Unticking Done restores the status the item had when it was ticked here;
  // otherwise it goes back to In progress, since someone already worked on it.
  const statusBeforeDone = new Map();
  const toggledStatus = (item, checked) => {
    if (checked) { statusBeforeDone.set(item.id, item.status); return 'Done'; }
    const before = statusBeforeDone.get(item.id);
    statusBeforeDone.delete(item.id);
    return before && before !== 'Done' ? before : 'In progress';
  };
  document.addEventListener('change', async (event) => {
    if (event.target.id === 'taskFilter') { taskFilter = event.target.value; render(); }
    if (event.target.id === 'taskOwnerFilter') { taskOwnerFilter = event.target.value; render(); }
    if (event.target.id === 'taskMilestoneFilter') { taskMilestoneFilter = event.target.value; resetTaskRefinements(); render(); }
    if (event.target.id === 'taskSort') { taskSort = event.target.value; render(); }
    if (event.target.id === 'archivedFilter') {
      showArchived = event.target.checked;
      refreshWorkspace().catch(() => {});
    }
    if (event.target.dataset.toggleTask) {
      const task = data.tasks.find((item) => item.id === event.target.dataset.toggleTask);
      if (task) {
        try { await runMutation(() => api.update('task', task.id, { status: toggledStatus(task, event.target.checked), version: task.version }), 'Task updated'); }
        catch { render(); }
      }
    }
    if (event.target.dataset.toggleSubtask) {
      const subtask = data.subtasks.find((item) => item.id === event.target.dataset.toggleSubtask);
      if (subtask) {
        try { await runMutation(() => api.update('subtask', subtask.id, {
          status: toggledStatus(subtask, event.target.checked), version: subtask.version,
        }), 'Subtask updated'); }
        catch { render(); }
      }
    }
    if (event.target.dataset.taskStatus) {
      const task = data.tasks.find((item) => item.id === event.target.dataset.taskStatus);
      if (task) {
        try { await runMutation(() => api.update('task', task.id, { status: event.target.value, version: task.version }), 'Task updated'); }
        catch { render(); }
      }
    }
    if (event.target.dataset.memberRole) {
      const select = event.target;
      const projectId = $('#membersDialog').dataset.projectId;
      if (!can(projectId, 'members')) return;
      if (select.value === 'owner' && !confirm(`Make ${select.dataset.memberName} a co-owner? Only the primary owner can undo this.`)) {
        select.value = [...select.options].find((option) => option.defaultSelected).value;
        return;
      }
      await memberAction(projectId, () => api.updateMember(projectId, select.dataset.memberRole, { role: select.value }), 'Role updated');
    }
    if (event.target.dataset.memberSwitch) {
      const projectId = $('#membersDialog').dataset.projectId;
      if (!can(projectId, 'members')) return;
      const userId = event.target.dataset.memberSwitch;
      const grant = { role: 'member' };
      document.querySelectorAll(`[data-member-switch="${CSS.escape(userId)}"]`).forEach((input) => { grant[input.dataset.switch] = input.checked; });
      await memberAction(projectId, () => api.updateMember(projectId, userId, grant), 'Access updated');
    }
    if (event.target === $('#inviteForm').elements.role) showInviteSwitches();
    // A photo from My work opens the task's files, where the upload shows.
    if ('uploadFile' in event.target.dataset || event.target.dataset.workPhoto) {
      const file = event.target.files[0];
      event.target.value = ''; // the same photo can be picked again
      if (event.target.dataset.workPhoto) openFilesDialog('task', event.target.dataset.workPhoto);
      const { parentType, parentId } = $('#filesDialog').dataset;
      if (file && parentType && parentId) uploadTo(parentType, parentId, file);
    }
  });
  // toggle doesn't bubble, so listen in the capture phase.
  document.addEventListener('toggle', async (event) => {
    if (event.target.id !== 'recentlyDeleted') return;
    if (!event.target.open) { recentlyDeleted = null; return; }
    if (recentlyDeleted?.projectId === selectedProjectId) return;
    try { recentlyDeleted = await loadDeleted(selectedProjectId); render(); }
    catch (error) { toast(error.message); }
  }, true);
  document.addEventListener('input', (event) => {
    if (event.target === $('#inviteForm').elements.email) showInviteHint();
    if (event.target.id === 'taskSearch') {
      const position = event.target.selectionStart;
      taskSearch = event.target.value;
      render();
      $('#taskSearch').focus();
      $('#taskSearch').setSelectionRange(position, position);
    }
  });

  ['project', 'task', 'milestone'].forEach((type) => {
    $(`#${type}Form`).addEventListener('submit', async (event) => {
      event.preventDefault();
      const values = Object.fromEntries(new FormData(event.target));
      if (type === 'task' || type === 'milestone') values.assigneeUserIds = new FormData(event.target).getAll('assigneeUserIds');
      if (type === 'task') values.predecessorTaskIds = new FormData(event.target).getAll('predecessorTaskIds');
      // Only owners and managers choose who does the work.
      if (type === 'task' && !can(values.projectId, 'tasks')) delete values.assigneeUserIds;
      if (type === 'project' && values.leadEmail === event.target.dataset.leadEmail) delete values.leadEmail;
      if (type === 'project' && values.end < values.start) { showFormError(event.target, 'Target finish must be after start date'); return; }
      if (type === 'task' && !data.milestones.some((milestone) => milestone.id === values.milestoneId && milestone.projectId === values.projectId)) {
        showFormError(event.target, 'Select a milestone from this project');
        return;
      }
      const button = event.target.querySelector('button[type="submit"]');
      button.disabled = true;
      try { await upsert(type, values); $(`#${type}Dialog`).close(); }
      catch (error) { showFormError(event.target, error.message); }
      finally { button.disabled = false; }
    });
  });

  // Says how many files and notes go with the item, which a delete takes for good.
  async function confirmDelete(type, item) {
    const { files, notes } = await api.deletePreview(type, item.id);
    const lost = [files && `${files} ${files === 1 ? 'file' : 'files'}`, notes && `${notes} ${notes === 1 ? 'note' : 'notes'}`].filter(Boolean).join(' and ');
    return confirm(`Delete “${item.name}”?${lost ? ` This also deletes ${lost}.` : ''} This cannot be undone.`);
  }

  ['task', 'milestone'].forEach((type) => {
    $(`#delete${type[0].toUpperCase() + type.slice(1)}Button`).addEventListener('click', async () => {
      const form = $(`#${type}Form`);
      const collection = type === 'task' ? data.tasks : data.milestones;
      const item = collection.find((entry) => entry.id === form.elements.id.value);
      if (!item || !can(item.projectId, type === 'milestone' ? 'milestones' : 'delete')) return;
      if (type === 'milestone' && item) {
        const taskCount = data.tasks.filter((task) => task.milestoneId === item.id).length;
        if (taskCount) { showFormError(form, `Reassign ${taskCount} ${taskCount === 1 ? 'task' : 'tasks'} before deleting this milestone`); return; }
      }
      try {
        if (!await confirmDelete(type, item)) return;
        await runMutation(() => api.remove(type, item.id), `${type[0].toUpperCase() + type.slice(1)} deleted`);
        $(`#${type}Dialog`).close();
      } catch (error) { showFormError(form, error.message); }
    });
  });

  $('#subtaskForm').addEventListener('submit', async (event) => {
    event.preventDefault();
    const form = event.target;
    const { id, taskId, name, due, ownerAssigneeId, crewLabel, status } = Object.fromEntries(new FormData(form));
    const task = data.tasks.find((item) => item.id === taskId);
    if (!task || !canEdit(task)) return;
    // A member who plans owns the subtasks they add, so the owner isn't sent.
    const owner = can(task.projectId, 'tasks') ? { ownerAssigneeId } : {};
    const button = form.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      if (id) {
        const subtask = data.subtasks.find((item) => item.id === id && item.taskId === taskId);
        if (!subtask) throw new Error('Subtask changed elsewhere. Refresh and try again');
        await runMutation(() => api.update('subtask', id, {
          name, due, ...owner, crewLabel, status, version: subtask.version,
        }), 'Subtask saved');
      } else {
        await runMutation(() => api.create('subtask', { taskId, name, due, ...owner, crewLabel, status }), 'Subtask added');
      }
      $('#subtaskDialog').close();
    } catch (error) { showFormError(form, error.message); }
    finally { button.disabled = false; }
  });

  $('#deleteSubtaskButton').addEventListener('click', async () => {
    const form = $('#subtaskForm');
    const subtask = data.subtasks.find((item) => item.id === form.elements.id.value);
    if (!subtask || !can(subtask.projectId, 'delete')) return;
    try {
      if (!await confirmDelete('subtask', subtask)) return;
      await runMutation(() => api.remove('subtask', subtask.id), 'Subtask deleted');
      $('#subtaskDialog').close();
    } catch (error) { showFormError(form, error.message); }
  });

  $('#noteForm').addEventListener('submit', async (event) => {
    event.preventDefault();
    const form = event.target;
    const { parentType, parentId } = $('#notesDialog').dataset;
    const body = form.elements.body.value.trim();
    if (!parentType || !parentId || !body) return;
    const button = form.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      if (parentType === 'task') await api.addTaskNote(parentId, body);
      else await api.addSubtaskNote(parentId, body);
      form.reset();
      await refreshWorkspace();
      renderNotes(parentType, parentId);
    } catch (error) { showFormError(form, error.message); }
    finally { button.disabled = false; }
  });

  // One upload at a time. Its progress shows in the Files dialog, or above the
  // navigation once that closes. A failed upload stays, with Try again.
  let uploading = false;
  let failedUpload = null; // { parentType, parentId, file } after a failure
  function showUpload(text, { fraction, failed = false } = {}) {
    const box = $('#uploadStatus');
    if (!$('#filesDialog').open) document.body.append(box);
    else if (box.nextElementSibling !== $('#fileForm')) $('#fileForm').before(box);
    box.hidden = false;
    box.classList.toggle('failed', failed);
    box.querySelector('p').textContent = text;
    const bar = box.querySelector('progress');
    bar.hidden = failed;
    if (fraction === undefined) bar.removeAttribute('value'); else bar.value = fraction;
    box.querySelector('.upload-status-actions').hidden = !failed;
  }
  $('#filesDialog').addEventListener('close', () => { if (!$('#uploadStatus').hidden) document.body.append($('#uploadStatus')); });

  async function uploadTo(parentType, parentId, picked, prepared = null) {
    if (uploading) { toast('Wait for the current upload to finish'); return; }
    uploading = true;
    failedUpload = null;
    let file = prepared || picked;
    try {
      if (!prepared) { showUpload(`Preparing ${picked.name}…`); file = await shrinkImage(picked); }
      const label = `${file.name} (${formatBytes(file.size)})`;
      await api.upload(parentType, parentId, file, ({ fraction, retryIn, attempt }) => showUpload(retryIn
        ? `Connection lost while sending ${label}. Trying again in ${retryIn} s…`
        : `Sending ${label} · ${Math.round(fraction * 100)}%${attempt > 1 ? ` · attempt ${attempt} of 5` : ''}`, { fraction: retryIn ? undefined : fraction }));
      $('#uploadStatus').hidden = true;
      toast(`${file.name} added`);
      await refreshWorkspace().catch(() => {});
      const open = $('#filesDialog').dataset;
      if ($('#filesDialog').open && open.parentId === parentId) renderFiles(open.parentType, open.parentId);
    } catch (error) {
      failedUpload = { parentType, parentId, file };
      showUpload(`${file.name} was not uploaded. ${error.message}`, { failed: true });
      if (error.status === 401) refreshWorkspace().catch(() => {});
    } finally { uploading = false; }
  }
  $('#uploadStatus').addEventListener('click', (event) => {
    const button = event.target.closest('button');
    if (!button) return;
    const retry = failedUpload;
    failedUpload = null;
    $('#uploadStatus').hidden = true;
    if ('uploadRetry' in button.dataset && retry) uploadTo(retry.parentType, retry.parentId, retry.file, retry.file);
  });

  $('#inviteForm').addEventListener('submit', async (event) => {
    event.preventDefault();
    const projectId = $('#membersDialog').dataset.projectId;
    if (!can(projectId, 'members')) return;
    const { email, role, seesAll, plans } = Object.fromEntries(new FormData(event.target));
    const values = { email, role, seesAll: role === 'member' && Boolean(seesAll), plans: role === 'member' && Boolean(plans) };
    const button = event.target.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      await api.invite(projectId, values);
      const [response] = await Promise.all([api.members(projectId), loadContacts(projectId)]);
      renderMembers(projectId, response);
      event.target.reset();
      showInviteSwitches();
      showInviteHint();
      toast(`Invitation sent to ${values.email.trim()}`);
    } catch (error) { showFormError(event.target, error.message); }
    finally { button.disabled = false; }
  });

  // Open invitations for the signed-in person, above every page until answered.
  async function refreshMyInvitations() {
    let invitations = [];
    try { invitations = (await api.myInvitations()).invitations; } catch { /* the banner is optional */ }
    const banner = $('#myInvitations');
    banner.hidden = !invitations.length;
    banner.innerHTML = invitations.map((invite) => `<div class="my-invitation"><div><strong>${escapeHtml(invite.inviterName || 'Someone')} invited you to ${escapeHtml(invite.projectName)} as ${escapeHtml(invite.role === 'owner' ? 'lead and co-owner' : invite.role)}</strong><span>Open until ${escapeHtml(formatDate(invite.expiresAt.slice(0, 10)))}</span></div><div class="member-controls"><button class="button subtle" type="button" data-answer-invitation="${escapeHtml(invite.id)}" data-accept="0">Decline</button><button class="button primary" type="button" data-answer-invitation="${escapeHtml(invite.id)}" data-accept="1">Accept</button></div></div>`).join('');
  }
  $('#myInvitations').addEventListener('click', async (event) => {
    const button = event.target.closest('button[data-answer-invitation]');
    if (!button) return;
    const accept = button.dataset.accept === '1';
    button.disabled = true;
    try {
      await api.answerInvitation(button.dataset.answerInvitation, accept);
      await refreshWorkspace(accept ? 'Invitation accepted' : 'Invitation declined');
    } catch (error) { toast(error.message); }
    finally { await refreshMyInvitations(); }
  });

  const go = (page) => { selectedProjectId = null; portal = page; render(); window.scrollTo(0, 0); };
  $('#overviewNav').addEventListener('click', () => go(null));
  $('.brand').addEventListener('click', (event) => { event.preventDefault(); go(null); });
  $('#myWorkNav').addEventListener('click', () => go('work'));
  $('#adminNav').addEventListener('click', () => go('admin'));
  $('#systemNav').addEventListener('click', () => go('system'));
  $('#accountNav').addEventListener('click', () => {
    $('#accountDialogTitle').textContent = currentUser ? `${currentUser.name || currentUser.username} · @${currentUser.username}` : 'Account';
    const telegram = $('#accountDialog [data-account="telegramButton"]');
    telegram.hidden = $('#telegramButton').hidden;
    telegram.textContent = $('#telegramButton').textContent;
    $('#accountDialog').showModal();
  });
  // Telegram: the link opens the bot with a one-time code; tapping Start links
  // the chat. The dialog polls until the server sees the link.
  let telegramPoll = null;
  const stopTelegramPoll = () => { clearInterval(telegramPoll); telegramPoll = null; };
  // A card on My work and the overview offers Telegram until it is connected or
  // dismissed on this device; the top bar and the Account sheet always offer it.
  const TELEGRAM_CARD_KEY = 'fieldline.telegramCardDismissed';
  let telegramStatus = null;
  function renderTelegramCard() {
    let dismissed = false;
    try { dismissed = localStorage.getItem(TELEGRAM_CARD_KEY) === '1'; } catch { /* storage blocked: keep offering */ }
    $('#telegramCard').hidden = !currentUser || !telegramStatus?.enabled || telegramStatus.connected || dismissed || !(portal === 'work' || (!portal && !selectedProjectId));
  }
  $('#telegramCardConnect').addEventListener('click', () => $('#telegramButton').click());
  $('#telegramCardDismiss').addEventListener('click', () => {
    try { localStorage.setItem(TELEGRAM_CARD_KEY, '1'); } catch { /* storage blocked */ }
    renderTelegramCard();
  });
  function renderTelegram(status, link) {
    telegramStatus = status;
    renderTelegramCard();
    $('#telegramButton').hidden = !status.enabled;
    $('#telegramButton').textContent = status.connected ? 'Telegram connected ✓' : 'Connect Telegram';
    $('#telegramButton').classList.toggle('outline', !status.connected);
    $('#telegramButton').classList.toggle('subtle', status.connected);
    $('#telegramUnlinkButton').hidden = !status.connected;
    if (status.connected) {
      $('#telegramBody').innerHTML = '<p class="subhead">Connected. You get a Telegram message when a task you can see is finished, a milestone is completed, or you are assigned work.</p>';
    } else if (link) {
      $('#telegramBody').innerHTML = `<p class="subhead">1. Tap the button and Telegram opens.<br>2. Tap <strong>Start</strong>. That's it.</p><p><a class="button primary" href="${escapeHtml(link.url)}" target="_blank" rel="noopener">Open Telegram</a></p><p class="muted">No button in Telegram? Send <strong>@${escapeHtml(link.bot)}</strong> this code: <strong>${escapeHtml(link.code)}</strong> (valid for 10 minutes). This page updates when you're connected.</p>`;
    }
  }
  async function refreshTelegram() {
    try { renderTelegram(await api.telegram()); } catch { /* Telegram status is optional */ }
  }
  $('#telegramButton').addEventListener('click', async () => {
    try {
      const status = await api.telegram();
      renderTelegram(status, status.connected ? null : await api.telegramLink());
      $('#telegramDialog').showModal();
      stopTelegramPoll();
      if (!status.connected) {
        telegramPoll = setInterval(async () => {
          if (!$('#telegramDialog').open) { stopTelegramPoll(); return; }
          const next = await api.telegram().catch(() => null);
          if (next?.connected) { stopTelegramPoll(); renderTelegram(next); toast('Telegram connected'); }
        }, 3000);
      }
    } catch (error) { toast(error.message); }
  });
  $('#telegramUnlinkButton').addEventListener('click', async () => {
    try {
      await api.telegramUnlink();
      $('#telegramDialog').close();
      await refreshTelegram();
      toast('Telegram disconnected');
    } catch (error) { toast(error.message); }
  });
  const showAccount = () => {
    refreshTelegram();
    $('#accountName').textContent = currentUser.name || currentUser.username;
  };
  $('#refreshButton').addEventListener('click', async () => {
    try { membersByProject.clear(); refreshMyInvitations(); await refreshWorkspace('Workspace refreshed'); }
    catch (error) { toast(error.message); }
  });
  function downloadJson(contents, filename) {
    const blob = new Blob([contents], { type: 'application/json' });
    const link = document.createElement('a');
    link.href = URL.createObjectURL(blob);
    link.download = filename;
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }
  $('#exportButton').addEventListener('click', () => {
    downloadJson(JSON.stringify({ version: 4, exportedAt: new Date().toISOString(), projects: data.projects, milestones: data.milestones, tasks: data.tasks, subtasks: data.subtasks }, null, 2), `fieldline-visible-${localDate()}.json`);
    toast('Visible data exported');
  });

  $('#signOutButton').addEventListener('click', async () => {
    try {
      await api.signOut();
      connectionGeneration += 1;
      clearWorkspaceState();
      await showAuthScreen(start);
    } catch (error) { toast(error.message); }
  });

  async function start() {
    const generation = ++connectionGeneration;
    waitingForConnection = false;
    if (new URLSearchParams(location.search).has('invite')) { await showAuthScreen(start); return; }
    try {
      currentUser = (await api.session()).user;
      if (generation !== connectionGeneration) return;
      if (!currentUser) { clearWorkspaceState(); await showAuthScreen(start); return; }
      await refreshWorkspace();
      if (generation !== connectionGeneration) return;
      // Members land on their own work; owners and managers on the overview.
      if (!managesWork()) { portal = 'work'; render(); }
      showAccount();
      refreshMyInvitations();
      hideAuthScreen();
    } catch (error) {
      if (generation !== connectionGeneration) return;
      clearWorkspaceState();
      if (error.status === 401) { await showAuthScreen(start); return; }
      // Without a connection there is nothing to show yet; the banner's checks load it once back.
      waitingForConnection = Boolean(error.offline);
      $('#authScreen').hidden = false;
      $('#appShell').hidden = true;
      $('#authScreen').innerHTML = `<div class="auth-card"><h1>${error.offline ? 'Waiting for a connection' : 'Workspace unavailable'}</h1><p class="auth-intro" id="loadError"></p><button class="button primary" id="retryLoad" type="button">Try again</button></div>`;
      $('#loadError').textContent = error.offline ? 'Fieldline needs a connection to load your work. It loads by itself when you are back online.' : error.message || 'Try again in a moment.';
      $('#retryLoad').addEventListener('click', start);
    }
  }

  // The installed app: a service worker keeps the app shell (web/sw.js). Each
  // load takes the HTML from the network first, so a new version arrives on
  // the next open. An app left open in the background asks the server for its
  // HTML when it comes back, and reloads if that names another bundle, unless
  // the person is in the middle of something.
  if (import.meta.env.PROD && 'serviceWorker' in navigator) {
    navigator.serviceWorker.register(`${import.meta.env.BASE_URL}sw.js`).catch(() => {});
    const busy = () => uploading || Boolean(document.querySelector('dialog[open]'));
    document.addEventListener('visibilitychange', async () => {
      if (document.visibilityState !== 'visible' || busy()) return;
      try {
        const html = await (await fetch(import.meta.env.BASE_URL, { cache: 'no-store' })).text();
        // Checked again: coming back from the camera starts an upload meanwhile.
        if (html.includes('/assets/') && !html.includes(new URL(import.meta.url).pathname) && !busy()) location.reload();
      } catch { /* offline: stay on this version */ }
    });
  }

  $('#todayLabel').textContent = new Date().toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
  start();
})();
