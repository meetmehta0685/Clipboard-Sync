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
      const res = await fetch(e.request).catch(() => Response.error());
      // By path, because the query may hold text someone shared.
      if (res.ok) e.waitUntil(cache.put(pathname, res.clone()));
      // A proxy in front of a stopped relay answers with an error of its own.
      const failed = res.type === "error" || res.status >= 500;
      return (failed && (await cache.match(pathname))) || res;
    })(),
  );
});
