// The server prepends BUILD and ASSETS. Only the app shell is cached, never /api.
self.addEventListener("install", (e) => {
  e.waitUntil((async () => {
    const cache = await caches.open(BUILD);
    await cache.addAll(ASSETS.filter((a) => a !== "/sw.js").map((a) => new Request(a, { cache: "reload" })));
    await self.skipWaiting();
  })());
});

self.addEventListener("activate", (e) => {
  e.waitUntil((async () => {
    for (const name of await caches.keys()) if (name !== BUILD) await caches.delete(name);
    await self.clients.claim();
  })());
});

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== location.origin || url.pathname.startsWith("/api/")) return;
  e.respondWith((async () => {
    const cache = await caches.open(BUILD);
    return (await cache.match(url.pathname === "/" ? "/index.html" : url.pathname)) ?? fetch(e.request);
  })());
});
