// Keeps the page openable with no connection, and shows notifications.
const CACHE = 'page-1';
const FILES = [
  './', 'app.css', 'manifest.webmanifest', 'icons/icon.svg', 'icons/icon-192.png', 'fonts/barlow-400.woff2',
  'fonts/barlow-500.woff2', 'fonts/barlow-600.woff2', 'fonts/barlow-semi-600.woff2', 'fonts/barlow-semi-700.woff2', 'js/api.js', 'js/auth.js',
  'js/board.js', 'js/diff.js', 'js/dom.js', 'js/gate.js', 'js/hunt.js', 'js/main.js', 'js/new.js',
  'js/parts.js', 'js/places.js', 'js/store.js', 'js/story.js', 'js/task.js', 'js/text.js', 'js/words.js',
];

self.addEventListener('install', (e) => {
  self.skipWaiting();
  e.waitUntil(caches.open(CACHE).then((c) => Promise.allSettled(FILES.map((f) => c.add(new Request(f, { cache: 'no-cache' }))))));
});
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

// The page's own files: newest from the network, the kept copy when there is none. Never anything under /api.
self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  const mine = url.origin === location.origin && url.pathname.startsWith(new URL(self.registration.scope).pathname);
  const file = /\/$|\.(html|js|css|woff2|svg|png|webmanifest)$/.test(url.pathname);
  if (e.request.method !== 'GET' || !mine || !file || url.pathname.startsWith('/api')) return;
  e.respondWith((async () => {
    const cache = await caches.open(CACHE);
    const key = url.origin + url.pathname;
    try {
      const res = await fetch(e.request);
      if (res.ok && !res.redirected) await cache.put(key, res.clone());
      return res;
    } catch (err) {
      const kept = await cache.match(key);
      if (kept) return kept;
      throw err;
    }
  })());
});

self.addEventListener('push', (e) => {
  let d = {};
  try { d = e.data.json(); } catch { /* an empty push still has to show something */ }
  e.waitUntil(self.registration.showNotification(d.title || 'An agent needs you', {
    body: d.body || 'Open Gatehouse to see what it is.', tag: d.tag || d.task || 'gatehouse', renotify: true,
    icon: 'icons/icon-192.png', badge: 'icons/icon-192.png', data: { open: d.task ? `#/task/${encodeURIComponent(d.task)}${d.org ? `/${encodeURIComponent(d.org)}` : ''}` : '#/' },
  }));
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const open = e.notification.data?.open || '#/';
  e.waitUntil((async () => {
    const [page] = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    if (page) { page.postMessage({ open }); return page.focus(); }
    return self.clients.openWindow(new URL('./' + open, self.registration.scope));
  })());
});
