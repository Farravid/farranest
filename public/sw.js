// Farranest service worker: caches the app shell so the PWA opens offline and shows
// "no connection" instead of a browser error. API responses are never cached.
const CACHE = 'farranest-shell-v1'
self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(['./', './index.html', './icon.svg', './theme-init.js'])))
  self.skipWaiting()
})
self.addEventListener('activate', (e) => {
  e.waitUntil(caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k)))))
  self.clients.claim()
})
self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url)
  if (e.request.method !== 'GET' || url.origin !== location.origin || url.pathname.includes('/api/')) return
  if (url.pathname.includes('/assets/')) {
    // Hashed file names: cache first.
    e.respondWith(
      caches.match(e.request).then(
        (hit) =>
          hit ||
          fetch(e.request).then((res) => {
            if (res.ok) {
              const copy = res.clone()
              caches.open(CACHE).then((c) => c.put(e.request, copy))
            }
            return res
          }),
      ),
    )
    return
  }
  // Everything else: network first, cached shell when offline.
  e.respondWith(fetch(e.request).catch(() => caches.match(e.request).then((hit) => hit || caches.match('./index.html'))))
})
