// Caller app-shell service worker: stale-while-revalidate for same-origin GETs,
// so the page opens instantly on bad arena signal. Cross-origin requests (ESPN status) and the schedule are not cached.
'use strict';
const CACHE = 'caller-v42';

self.addEventListener('install', () => self.skipWaiting());

self.addEventListener('activate', (e) => {
  e.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (e) => {
  const req = e.request;
  const url = new URL(req.url);
  if (req.method !== 'GET' || url.origin !== self.location.origin) return;
  if (url.pathname === '/caller/hist' || url.pathname === '/caller/schedule') return; // live data: never from the cache

  const key = url.origin + url.pathname; // one entry per path (query ignored)
  const net = fetch(req);
  // Clone as soon as the response arrives (before the page reads the body).
  const update = net.then((res) => {
    if (!res.ok || res.type !== 'basic' || res.redirected) return;
    const copy = res.clone();
    return caches.open(CACHE).then((c) => c.put(key, copy));
  }).catch(() => {});
  e.respondWith(
    caches.open(CACHE)
      .then((c) => c.match(req, { ignoreSearch: true }))
      .then((hit) => hit || net)
  );
  e.waitUntil(update);
});
