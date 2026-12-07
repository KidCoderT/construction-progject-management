import { api } from './api.js';

const authScreen = document.querySelector('#authScreen');
const escapeHtml = (value) => String(value ?? '').replace(/[&<>"']/g, (char) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[char]);
const brand = '<div class="auth-brand"><span class="brand-mark">F<span></span></span><span>Fieldline<small>Project tracker</small></span></div>';

function card(html) {
  authScreen.hidden = false;
  authScreen.innerHTML = `<div class="auth-card">${html}</div>`;
}

// Wires a form's submit to `action`, with a disabled button and an inline error while it runs.
function onSubmit(form, action) {
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const error = form.querySelector('.auth-error');
    const button = form.querySelector('button[type="submit"]');
    error.hidden = true;
    button.disabled = true;
    try { await action(Object.fromEntries(new FormData(form))); }
    catch (failure) { error.textContent = failure.message; error.hidden = false; }
    finally { button.disabled = false; }
  });
}

function renderLogin(onAuthenticated) {
  card(`${brand}<p class="eyebrow">Welcome back</p><h1>Sign in to your workspace</h1><p class="auth-intro">Use your email or username.</p><form id="loginForm"><label>Email or username<input name="identifier" required autocomplete="username" autofocus></label><label>Password<input name="password" type="password" required autocomplete="current-password"></label><p class="auth-error" role="alert" hidden></p><button class="button primary" type="submit">Sign in</button></form><button class="auth-link" id="forgotPassword" type="button">Forgot password?</button>`);
  onSubmit(authScreen.querySelector('#loginForm'), async ({ identifier, password }) => {
    await api.signIn(identifier.trim(), password);
    await onAuthenticated();
  });
  authScreen.querySelector('#forgotPassword').addEventListener('click', () => renderForgot(onAuthenticated, authScreen.querySelector('#loginForm').elements.identifier.value));
}

function renderForgot(onAuthenticated, identifier = '') {
  card(`${brand}<p class="eyebrow">Password help</p><h1>Reset your password</h1><p class="auth-intro">Enter your email or username. If it matches an account, we'll email a link to choose a new password.</p><form id="forgotForm"><label>Email or username<input name="identifier" required autocomplete="username" autofocus></label><p class="auth-error" role="alert" hidden></p><button class="button primary" type="submit">Email me a link</button></form><button class="auth-link" id="backToLogin" type="button">Back to sign in</button>`);
  const form = authScreen.querySelector('#forgotForm');
  form.elements.identifier.value = identifier;
  authScreen.querySelector('#backToLogin').addEventListener('click', () => renderLogin(onAuthenticated));
  onSubmit(form, async ({ identifier: value }) => {
    await api.requestPasswordReset(value.trim());
    card(`${brand}<h1>Check your email</h1><p class="auth-intro">If <strong>${escapeHtml(value.trim())}</strong> matches an account, a reset link is on its way. It works once and expires in 1 hour. Check spam if it doesn't arrive.</p><button class="button primary" id="backToLogin" type="button">Back to sign in</button>`);
    authScreen.querySelector('#backToLogin').addEventListener('click', () => renderLogin(onAuthenticated));
  });
}

function renderReset(token, onAuthenticated) {
  const leave = () => history.replaceState({}, '', location.pathname);
  card(`${brand}<p class="eyebrow">Password help</p><h1>Choose a new password</h1><p class="auth-intro">You'll be signed out on every other device.</p><form id="resetForm"><label>New password<input name="password" type="password" required minlength="12" maxlength="128" autocomplete="new-password" autofocus></label><label>Confirm password<input name="confirmPassword" type="password" required minlength="12" autocomplete="new-password"></label><p class="auth-error" role="alert" hidden></p><button class="button primary" type="submit">Set password and sign in</button></form><button class="auth-link" id="backToLogin" type="button">Back to sign in</button>`);
  authScreen.querySelector('#backToLogin').addEventListener('click', () => { leave(); renderLogin(onAuthenticated); });
  onSubmit(authScreen.querySelector('#resetForm'), async ({ password, confirmPassword }) => {
    if (password !== confirmPassword) throw new Error('Passwords do not match');
    await api.resetPassword(token, password);
    leave();
    await onAuthenticated();
  });
}

async function renderInvitation(token, onAuthenticated) {
  card('<p>Checking your invitation…</p>');
  const leave = () => history.replaceState({}, '', location.pathname);
  let invitation;
  try { invitation = await api.invitation(token); }
  catch (error) {
    card(`<h1>Invitation unavailable</h1><p class="auth-intro">${escapeHtml(error.message)}</p><button id="showLogin" class="button primary" type="button">Sign in</button>`);
    authScreen.querySelector('#showLogin').addEventListener('click', () => { leave(); renderLogin(onAuthenticated); });
    return;
  }
  const suggested = invitation.email.split('@')[0].toLowerCase().replace(/[^a-z0-9_.]/g, '').slice(0, 30);
  card(`${brand}<p class="eyebrow">Project invitation</p><h1>Join ${escapeHtml(invitation.projectName)}</h1><p class="auth-intro">Create your account for <strong>${escapeHtml(invitation.email)}</strong> to get ${escapeHtml(invitation.role)} access.</p><form id="acceptForm"><label>Your name<input name="name" required maxlength="80" autocomplete="name"></label><label>Username<input name="username" required minlength="3" maxlength="30" pattern="[a-z0-9_.]+" title="3–30 lowercase letters, numbers, dots or underscores" autocomplete="username"></label><label>Password<input name="password" type="password" required minlength="12" maxlength="128" autocomplete="new-password"></label><label>Confirm password<input name="confirmPassword" type="password" required minlength="12" autocomplete="new-password"></label><p class="auth-error" role="alert" hidden></p><button class="button primary" type="submit">Create account and join</button></form>`);
  const form = authScreen.querySelector('#acceptForm');
  form.elements.name.value = invitation.name;
  form.elements.username.value = suggested;
  onSubmit(form, async ({ name, username, password, confirmPassword }) => {
    if (password !== confirmPassword) throw new Error('Passwords do not match');
    await api.acceptInvitation({ token, name: name.trim(), username: username.trim(), password });
    leave();
    await onAuthenticated();
  });
}

export async function showAuthScreen(onAuthenticated) {
  document.querySelector('#appShell').hidden = true;
  const params = new URLSearchParams(location.search);
  if (params.get('invite')) await renderInvitation(params.get('invite'), onAuthenticated);
  else if (params.get('reset')) renderReset(params.get('reset'), onAuthenticated);
  else renderLogin(onAuthenticated);
}

export function hideAuthScreen() {
  authScreen.hidden = true;
  document.querySelector('#appShell').hidden = false;
}
