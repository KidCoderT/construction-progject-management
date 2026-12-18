// Service worker: keeps the app shell so Fieldline opens at once on a weak
// signal. The build (vite.config.js) fills in VERSION and SHELL, so every
// build changes these bytes and the browser installs the new worker.
// Project data is never cached: /projects/api/ (files included) always goes
// to the network.
const VERSION = '__VERSION__';
const SHELL = __SHELL__; // './' (index.html) and the hashed assets
const CACHE = `fieldline-${VERSION}`;
const INDEX = new URL('./', self.registration.scope).href;
const API = new URL('api/', self.registration.scope).pathname;
const NETWORK_WAIT_MS = 3000;

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (event) => {
  event.waitUntil(caches.keys()
    .then((keys) => Promise.all(keys.filter((key) => key.startsWith('fieldline-') && key !== CACHE).map((key) => caches.delete(key))))
    .then(() => self.clients.claim()));
});

self.addEventListener('fetch', (event) => {
  const { request } = event;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== location.origin || url.pathname.startsWith(API)) return;
  if (request.mode === 'navigate') event.respondWith(page(request));
  else if (url.pathname.includes('/assets/')) event.respondWith(asset(request));
});

// The HTML: network first, this version's shell (stored at install, never
// from a page) when the network fails, answers 5xx from a proxy, or is slow.
async function page(request) {
  const network = fetch(request);
  const answered = network.then((response) => (response.status >= 500 ? null : response), () => null);
  // ponytail: a fixed wait, not a signal-quality guess.
  const slow = new Promise((resolve) => { setTimeout(resolve, NETWORK_WAIT_MS); });
  const first = await Promise.race([answered, slow]);
  if (first) return first;
  return (await (await caches.open(CACHE)).match(INDEX)) || network;
}

// Hashed assets never change, so the cached copy is always right.
async function asset(request) {
  const cached = await caches.match(request);
  if (cached) return cached;
  const response = await fetch(request);
  if (response.ok) (await caches.open(CACHE)).put(request, response.clone());
  return response;
}
