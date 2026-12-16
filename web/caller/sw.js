// Caller service worker: serves the caller pages from the cache first and refreshes the cache in the background
// (stale-while-revalidate), so the page opens instantly on bad arena signal.
// Not cached: other sites (ESPN, team logos), live data (history, schedule, replays), and anything that isn't a GET.
'use strict';
const CACHE_NAME = 'caller-v54'; // bump to drop every cached file on the next visit
const LIVE_PATHS = ['/caller/history', '/caller/schedule', '/caller/replays'];

self.addEventListener('install', () => self.skipWaiting());

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((names) => Promise.all(names.filter((name) => name !== CACHE_NAME).map((name) => caches.delete(name))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== self.location.origin) return;
  if (LIVE_PATHS.includes(url.pathname)) return;

  const cacheKey = url.origin + url.pathname; // one entry per path (the query string is ignored)
  const fromNetwork = fetch(request);
  // Copy the response into the cache as soon as it arrives (before the page reads the body).
  const updateCache = fromNetwork.then((response) => {
    if (!response.ok || response.type !== 'basic' || response.redirected) return;
    const copy = response.clone();
    return caches.open(CACHE_NAME).then((cache) => cache.put(cacheKey, copy));
  }).catch(() => {});

  event.respondWith(
    caches.open(CACHE_NAME)
      .then((cache) => cache.match(request, { ignoreSearch: true }))
      .then((cached) => cached || fromNetwork)
  );
  event.waitUntil(updateCache);
});
