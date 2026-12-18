// All project data goes through the same-origin server. The browser never caches a writable copy.
const API_ROOT = `${import.meta.env.BASE_URL}api`;

// Every request reports whether the server answered, which drives the
// connection banner. A failed request says plainly that it needs a connection.
const connection = (ok) => window.dispatchEvent(new Event(ok ? 'fieldline:connection-ok' : 'fieldline:connection-lost'));
function connectionError() {
  connection(false);
  const error = new Error(navigator.onLine === false
    ? 'You are offline. This needs a connection; try again when you have signal.'
    : 'Fieldline can\'t be reached. This needs a connection; try again in a moment.');
  error.offline = true;
  return error;
}

async function request(path, { method = 'GET', body } = {}) {
  if (navigator.onLine === false) throw connectionError();
  let response;
  try {
    response = await fetch(`${API_ROOT}${path}`, {
      method,
      credentials: 'same-origin',
      headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw connectionError();
  }
  const contentType = response.headers.get('content-type') || '';
  // A 5xx without our JSON body came from a proxy, not the app: the server is down.
  // The app's own 5xx (e.g. 503 "email isn't set up") is shown like any other error.
  if (response.status >= 500 && !contentType.includes('application/json')) throw connectionError();
  connection(true);
  const result = contentType.includes('application/json') ? await response.json() : await response.text();
  if (!response.ok) {
    const message = typeof result === 'object' && result !== null
      ? result.message || result.error || result.detail
      : result;
    const error = new Error(message || `Request failed (${response.status})`);
    error.status = response.status;
    throw error;
  }
  return result;
}

const segment = (value) => encodeURIComponent(value);

// One upload attempt over XHR, since fetch reports no upload progress.
// onProgress gets the fraction sent. A stall of STALL_MS counts as a dropped connection.
const STALL_MS = 30000;
function sendFile(url, file, onProgress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    let stall;
    const watch = () => { clearTimeout(stall); stall = setTimeout(() => xhr.abort(), STALL_MS); };
    const dropped = () => { clearTimeout(stall); reject(connectionError()); };
    xhr.open('POST', url);
    xhr.upload.onprogress = (event) => { watch(); if (event.lengthComputable) onProgress(event.loaded / event.total); };
    xhr.onerror = dropped;
    xhr.onabort = dropped;
    xhr.onload = () => {
      clearTimeout(stall);
      const json = (xhr.getResponseHeader('content-type') || '').includes('application/json');
      if (xhr.status >= 500 && !json) { reject(connectionError()); return; }
      connection(true);
      let result = null;
      try { result = json ? JSON.parse(xhr.responseText) : null; } catch { /* the status still says what happened */ }
      if (xhr.status >= 200 && xhr.status < 300) { resolve(result); return; }
      const error = new Error(result?.message || `Upload failed (${xhr.status})`);
      error.status = xhr.status;
      reject(error);
    };
    const form = new FormData();
    form.append('file', file);
    watch();
    xhr.send(form);
  });
}

// Uploads a file, retrying by itself when the connection drops: 5 attempts,
// waiting 2, 4, 8 and 16 s between them. The server's refusals (storage full,
// wrong type, too large, no permission) are never retried.
// ponytail: if the server saved the file but its answer was lost, the retry adds it a second time; an idempotency key fixes that if it bites.
async function uploadFile(url, file, onProgress) {
  for (let attempt = 1; ; attempt += 1) {
    try {
      if (navigator.onLine === false) throw connectionError();
      return await sendFile(url, file, (fraction) => onProgress({ fraction, attempt }));
    } catch (error) {
      if (!error.offline || attempt === 5) throw error;
      const seconds = 2 ** attempt;
      onProgress({ retryIn: seconds, attempt });
      await new Promise((resolve) => { setTimeout(resolve, seconds * 1000); });
    }
  }
}

export const api = {
  session: () => request('/session'),
  signIn: (identifier, password) => request('/auth/sign-in', { method: 'POST', body: { identifier, password } }),
  signOut: () => request('/auth/sign-out', { method: 'POST' }),
  requestPasswordReset: (identifier) => request('/auth/password-reset', { method: 'POST', body: { identifier } }),
  resetPassword: (token, password) => request('/auth/password-reset/confirm', { method: 'POST', body: { token, password } }),
  workspace: (archived) => request(`/workspace${archived ? '?archived=1' : ''}`),
  archive: (projectId, archived) => request(`/projects/${segment(projectId)}/${archived ? 'archive' : 'unarchive'}`, { method: 'POST' }),
  create: (type, values) => request(`/${type}s`, { method: 'POST', body: values }),
  update: (type, id, values) => request(`/${type}s/${segment(id)}`, { method: 'PATCH', body: values }),
  remove: (type, id) => request(`/${type}s/${segment(id)}`, { method: 'DELETE' }),
  deletePreview: (type, id) => request(`/${type}s/${segment(id)}/delete-preview`),
  members: (projectId) => request(`/projects/${segment(projectId)}/members`),
  invite: (projectId, values) => request(`/projects/${segment(projectId)}/invitations`, { method: 'POST', body: values }),
  revokeInvitation: (projectId, invitationId) => request(`/projects/${segment(projectId)}/invitations/${segment(invitationId)}`, { method: 'DELETE' }),
  // grant is { role, seesAll, plans }; the switches matter only for a member.
  updateMember: (projectId, userId, grant) => request(`/projects/${segment(projectId)}/members/${segment(userId)}`, { method: 'PATCH', body: grant }),
  removeMember: (projectId, userId) => request(`/projects/${segment(projectId)}/members/${segment(userId)}`, { method: 'DELETE' }),
  contacts: (projectId) => request(`/contacts${projectId ? `?project=${segment(projectId)}` : ''}`),
  invitation: (token) => request(`/invitations/${segment(token)}`),
  acceptInvitation: (values) => request('/invitations/accept', { method: 'POST', body: values }),
  myInvitations: () => request('/invitations/mine'),
  answerInvitation: (invitationId, accept) => request(`/invitations/${segment(invitationId)}/${accept ? 'accept' : 'decline'}`, { method: 'POST' }),
  addTaskNote: (taskId, body) => request(`/tasks/${segment(taskId)}/notes`, { method: 'POST', body: { body } }),
  addSubtaskNote: (subtaskId, body) => request(`/subtasks/${segment(subtaskId)}/notes`, { method: 'POST', body: { body } }),
  deleteNote: (noteId) => request(`/notes/${segment(noteId)}`, { method: 'DELETE' }),
  // parentType is task or milestone; onProgress gets { fraction, attempt } or { retryIn, attempt }.
  upload: (parentType, parentId, file, onProgress) => uploadFile(`${API_ROOT}/${parentType}s/${segment(parentId)}/files`, file, onProgress),
  deleteFile: (fileId) => request(`/files/${segment(fileId)}`, { method: 'DELETE' }),
  deleted: (projectId) => request(`/projects/${segment(projectId)}/deleted`),
  restore: (kind, id) => request(`/${kind}s/${segment(id)}/restore`, { method: 'POST' }),
  adminUsers: () => request('/admin/users'),
  adminAudit: (filters) => request(`/admin/audit?${new URLSearchParams(filters)}`),
  adminWorkspaces: () => request('/admin/workspaces'),
  systemStatus: () => request('/system/status'),
  systemUsers: () => request('/system/users'),
  systemCreateUser: (values) => request('/system/users', { method: 'POST', body: values }),
  systemUpdateUser: (userId, values) => request(`/system/users/${segment(userId)}`, { method: 'PATCH', body: values }),
  systemSetPassword: (userId, password) => request(`/system/users/${segment(userId)}/password`, { method: 'POST', body: { password } }),
  systemProjects: () => request('/system/projects'),
  systemWorkspaces: () => request('/system/workspaces'),
  systemCreateWorkspace: (values) => request('/system/workspaces', { method: 'POST', body: values }),
  systemSetWorkspaceOwner: (workspaceId, user) => request(`/system/workspaces/${segment(workspaceId)}/owner`, { method: 'POST', body: { user } }),
  systemPayments: (workspaceId) => request(`/system/workspaces/${segment(workspaceId)}/payments`),
  systemRecordPayment: (workspaceId, values) => request(`/system/workspaces/${segment(workspaceId)}/payments`, { method: 'POST', body: values }),
  systemDeleteProject: (projectId) => request(`/system/projects/${segment(projectId)}`, { method: 'DELETE' }),
  systemAudit: () => request('/system/audit'),
  telegram: () => request('/telegram'),
  telegramLink: () => request('/telegram/link', { method: 'POST' }),
  telegramUnlink: () => request('/telegram', { method: 'DELETE' }),
  fileUrl: (fileId, download = false) => `${API_ROOT}/files/${segment(fileId)}${download ? '?download=1' : ''}`,
};
