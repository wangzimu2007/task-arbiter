// 手机端 PWA 的离线壳：只缓存 /m 静态资源，绝不缓存 /api/**。
const CACHE = 'arbiter-mobile-v3';
const ASSETS = [
  '/m',
  '/m/manifest.webmanifest',
  '/m/icon-192.png',
  '/m/icon-512.png',
  '/m/icon-512-maskable.png',
  '/m/apple-touch-icon.png',
  '/m/favicon-64.png',
  '/m/jsQR.js'
];

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll(ASSETS)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys().then((keys) => Promise.all(keys.filter((key) => key !== CACHE).map((key) => caches.delete(key))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  if (event.request.method !== 'GET') return;
  const url = new URL(event.request.url);
  if (url.origin !== self.location.origin || (url.pathname !== '/m' && !url.pathname.startsWith('/m/'))) return;
  if (url.pathname.startsWith('/api/')) return;

  // 导航请求网络优先，离线时回退到壳；静态资源缓存优先。
  if (event.request.mode === 'navigate') {
    event.respondWith(
      fetch(event.request).then((response) => {
        const copy = response.clone();
        caches.open(CACHE).then((cache) => cache.put('/m', copy));
        return response;
      }).catch(() => caches.match('/m'))
    );
    return;
  }
  event.respondWith(
    caches.match(event.request).then((hit) => hit || fetch(event.request).then((response) => {
      if (response.ok) {
        const copy = response.clone();
        caches.open(CACHE).then((cache) => cache.put(event.request, copy));
      }
      return response;
    }))
  );
});
