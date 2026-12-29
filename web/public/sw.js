// Keeps a copy of the app for when the relay can't be reached. Clips never go
// through here.
const CACHE = "clipsync";

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("fetch", (e) => {
  const { origin, pathname } = new URL(e.request.url);
  if (e.request.method !== "GET" || origin !== location.origin) return;
  e.respondWith(
    (async () => {
      const cache = await caches.open(CACHE);
      try {
        const res = await fetch(e.request);
        // By path, because the query may hold text someone shared.
        if (res.ok) e.waitUntil(cache.put(pathname, res.clone()));
        return res;
      } catch (err) {
        const saved = await cache.match(pathname);
        if (saved) return saved;
        throw err;
      }
    })(),
  );
});
