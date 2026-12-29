// Keeps a copy of the app for when the relay can't be reached. Clips never go
// through here.
const CACHE = "clipsync";

self.addEventListener("install", (e) => {
  self.skipWaiting();
  // The first page loaded without us, so get what it consists of.
  e.waitUntil(
    (async () => {
      const cache = await caches.open(CACHE);
      await cache.add("./");
      const html = await (await cache.match("./")).text();
      await cache.addAll(html.match(/\.\/assets\/[^"]+/g));
    })(),
  );
});
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("fetch", (e) => {
  const { origin, pathname } = new URL(e.request.url);
  if (e.request.method !== "GET" || origin !== location.origin) return;
  e.respondWith(
    (async () => {
      const cache = await caches.open(CACHE);
      const saved = await cache.match(pathname);
      if (saved && pathname.includes("/assets/")) return saved; // their names change with their content
      // A computer that is asleep doesn't answer at all, so don't wait long.
      const signal = saved && AbortSignal.timeout(3_000);
      // A page's query may hold shared text, which the relay must not see.
      const res = await fetch(e.request.mode === "navigate" ? new Request(pathname, { redirect: "manual" }) : e.request, { signal }).catch(() => Response.error());
      if (res.ok) e.waitUntil(cache.put(pathname, res.clone()));
      // A proxy in front of a stopped relay answers with an error of its own.
      const failed = res.type === "error" || res.status >= 500;
      return failed && saved ? saved : res;
    })(),
  );
});
