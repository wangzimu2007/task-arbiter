// task-arbiter 的 service worker：只缓存「应用壳」，绝不缓存任何 API 响应。
//
// 安全红线（与 AGENTS §1 / docs/MOBILE-PWA-ICS.md 一致）：
//   · 令牌、任务、课表、租约、耗时历史都是私有数据：/api/** 一律**不拦截、不缓存**，
//     请求原样交给浏览器/网络；即使请求里带 ?token= 也直接放行，避免把令牌写进 Cache Storage。
//   · 只预缓存静态壳（index.html / manifest / 图标）；导航请求离线时回退到缓存的壳，
//     由页面自己显示「离线」提示与上次数据（页面本来就只通过 Wails 桥读数据）。
//   · 缓存名用版本前缀，升级时清掉旧版本；不对跨域请求、非 GET 请求做任何处理。
//
// 注意：本文件必须放在 dist 根目录（与 index.html 同级），这样默认作用域是整站。

const CACHE_PREFIX = "arbiter-shell-";
const CACHE_VERSION = CACHE_PREFIX + "v1";
const SHELL_ASSETS = [
  "./index.html",
  "./manifest.webmanifest",
  "./icons/icon-192.png",
  "./icons/icon-512.png",
  "./icons/icon-512-maskable.png",
  "./icons/apple-touch-icon.png",
  "./icons/favicon-64.png",
];

// 这些扩展名按「静态资源」处理：优先用缓存，联网时后台更新（stale-while-revalidate）。
const STATIC_EXTS = [".png", ".webmanifest", ".svg", ".ico", ".css", ".woff2"];

self.addEventListener("install", (event) => {
  event.waitUntil(
    (async () => {
      const cache = await caches.open(CACHE_VERSION);
      // 逐个加：某一个图标缺失不应该让整个 SW 安装失败（壳仍然可用）。
      await Promise.all(
        SHELL_ASSETS.map((url) =>
          cache.add(new Request(url, { cache: "reload" })).catch(() => undefined)
        )
      );
      await self.skipWaiting();
    })()
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      // 清掉旧版本壳缓存（只碰自己的前缀，别的站点/版本数据不动）。
      const keys = await caches.keys();
      await Promise.all(
        keys
          .filter((key) => key.indexOf(CACHE_PREFIX) === 0 && key !== CACHE_VERSION)
          .map((key) => caches.delete(key))
      );
      await self.clients.claim();
    })()
  );
});

self.addEventListener("fetch", (event) => {
  const request = event.request;
  if (request.method !== "GET") return;

  let url;
  try {
    url = new URL(request.url);
  } catch (err) {
    return;
  }
  // 跨域请求不接管（外部链接、下载、其它服务都按默认行为走）。
  if (url.origin !== self.location.origin) return;

  // 第一道闸：API 一律不碰。带 token 的 URL（含 /api/ics?token=...）也绝不进缓存。
  const path = url.pathname;
  if (path === "/api" || path.indexOf("/api/") === 0) return;
  if (url.searchParams && url.searchParams.has("token")) return;

  // 导航请求：在线走网络，离线回退到缓存的壳（页面自己显示离线提示）。
  if (request.mode === "navigate") {
    event.respondWith(
      (async () => {
        try {
          return await fetch(request);
        } catch (err) {
          const cached = await caches.match("./index.html", { ignoreSearch: true });
          if (cached) return cached;
          throw err;
        }
      })()
    );
    return;
  }

  // 静态资源：缓存优先 + 网络更新；失败时用缓存兜底。
  const isStatic = STATIC_EXTS.some((ext) => path.slice(-ext.length) === ext);
  if (!isStatic) return; // 其余（脚本/其它 html）不缓存
  event.respondWith(
    (async () => {
      const cache = await caches.open(CACHE_VERSION);
      const cached = await cache.match(request, { ignoreSearch: false });
      if (cached) {
        // 后台更新，不阻塞当前响应
        event.waitUntil(
          fetch(request)
            .then((resp) => (resp && resp.ok ? cache.put(request, resp.clone()) : undefined))
            .catch(() => undefined)
        );
        return cached;
      }
      const resp = await fetch(request);
      if (resp && resp.ok) {
        event.waitUntil(cache.put(request, resp.clone()));
      }
      return resp;
    })()
  );
});
