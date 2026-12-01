// T25 PWA 回归测试：manifest / service worker / 离线提示 / 安装入口 / 响应式。
//
// 两块：
//   1) 静态断言：dist 里的 manifest / sw.js / 图标结构正确；index.html 正确接线；
//      sw.js 明确不缓存 /api（安全红线）；响应式断点存在。
//   2) 端到端（无感）：本地起一个只读静态 HTTP 服务（模拟浏览器/LAN 访问），用
//      headless Edge 打开 index.html，验证：
//        · manifest 可 fetch、SW 能注册并接管页面（PWA 可安装的前提）；
//        · 请求 /api/state 与 /api/ics?token=... 后，Cache Storage 里**没有**任何
//          /api 响应、也没有任何业务数据/令牌内容（SW 不缓存敏感 API）；
//        · 断网重载仍能打开应用壳，并显示离线横幅。
// 跑法：node pwa.test.js
const fs = require('fs');
const path = require('path');
const http = require('http');

const DIST = path.join(__dirname, 'dist');
const INDEX = path.join(DIST, 'index.html');
const SW = path.join(DIST, 'sw.js');
const MANIFEST = path.join(DIST, 'manifest.webmanifest');
const src = fs.readFileSync(INDEX, 'utf8');

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}
const has = (name, val) => eq(name, typeof val === 'boolean' ? val : val.test(src), true);

// ---------- 1) 文件存在且结构正确 ----------
eq('manifest 文件存在', fs.existsSync(MANIFEST), true);
eq('sw.js 文件存在', fs.existsSync(SW), true);

const manifest = JSON.parse(fs.readFileSync(MANIFEST, 'utf8'));
eq('manifest name', typeof manifest.name === 'string' && manifest.name.length > 0, true);
eq('manifest short_name', typeof manifest.short_name === 'string' && manifest.short_name.length > 0, true);
eq('manifest start_url', manifest.start_url, './index.html');
eq('manifest display standalone', manifest.display, 'standalone');
eq('manifest theme/background 颜色', /^#[0-9a-f]{6}$/i.test(manifest.theme_color) && /^#[0-9a-f]{6}$/i.test(manifest.background_color), true);
const icons = Array.isArray(manifest.icons) ? manifest.icons : [];
eq('manifest 有 192 图标', icons.some((i) => i.sizes === '192x192' && i.type === 'image/png'), true);
eq('manifest 有 512 图标', icons.some((i) => i.sizes === '512x512' && i.type === 'image/png'), true);
eq('manifest 有 maskable 图标', icons.some((i) => String(i.purpose || '').indexOf('maskable') >= 0), true);

// 图标文件存在、是 PNG、尺寸与声明一致（读 IHDR，不依赖图片库）
function pngSize(file) {
  const buf = fs.readFileSync(file);
  const sig = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  if (!buf.subarray(0, 8).equals(sig)) return null;
  return { w: buf.readUInt32BE(16), h: buf.readUInt32BE(20) };
}
for (const icon of icons) {
  const file = path.join(DIST, icon.src);
  const size = fs.existsSync(file) ? pngSize(file) : null;
  eq('图标存在且是 PNG：' + icon.src, !!size, true);
  eq('图标尺寸与声明一致：' + icon.src, size && String(size.w) + 'x' + String(size.h) === icon.sizes, true);
}
eq('apple-touch-icon 存在', fs.existsSync(path.join(DIST, 'icons', 'apple-touch-icon.png')), true);

// ---------- 2) index.html 接线 ----------
has('head 里 link rel=manifest 指向本地文件', /<link rel="manifest" href="\.\/manifest\.webmanifest" \/>/);
has('head 里有 theme-color', /<meta name="theme-color" content="#1f2933"/);
has('head 里有 apple-touch-icon', /<link rel="apple-touch-icon" href="\.\/icons\/apple-touch-icon\.png"/);
has('viewport 仍是 width=device-width', /<meta name="viewport" content="width=device-width, initial-scale=1\.0" \/>/);
has('有离线横幅元素', /id="offlineBanner"/);
has('离线横幅由 online/offline 事件驱动', /addEventListener\("online", syncOfflineBanner\)/);
has('有顶栏安装按钮（默认 hidden）', /id="pwaInstall"[\s\S]{0,200}hidden/);
has('监听 beforeinstallprompt', /addEventListener\("beforeinstallprompt"/);
has('监听 appinstalled', /addEventListener\("appinstalled"/);
has('SW 只在 http(s) 下注册', /if \("serviceWorker" in navigator && \/\^https\?:\$\/\.test\(location\.protocol\)\)/);
has('注册的相对路径是 ./sw.js', /register\("\.\/sw\.js"\)/);
has('有排期建议面板', /id="foldSuggest"[\s\S]{0,1200}id="schedList"/);
has('有 ICS 订阅卡片', /id="setCardIcs"[\s\S]{0,600}id="icsUrl"/);

// ---------- 3) sw.js：只缓存壳，绝不缓存 /api（安全红线） ----------
const swSrc = fs.readFileSync(SW, 'utf8');
eq('SW 缓存名带版本前缀', /CACHE_PREFIX = "arbiter-shell-"/.test(swSrc), true);
eq('SW 安装时预缓存 index.html', /SHELL_ASSETS[\s\S]{0,400}"\.\/index\.html"/.test(swSrc), true);
eq('SW 有 /api 短路（不拦截不缓存）', /path\.indexOf\("\/api\/"\) === 0/.test(swSrc), true);
eq('SW 对带 token 的 URL 直接放行', /searchParams\.has\("token"\)/.test(swSrc), true);
eq('SW 不写 localStorage', /localStorage/.test(swSrc), false);
// 只检查 SHELL_ASSETS 数组本身，别把后面 fetch 处理器里的 /api 守卫误判成"预缓存了 API"
const shellList = (/const SHELL_ASSETS = \[([\s\S]*?)\];/.exec(swSrc) || [])[1] || '';
eq('SW 预缓存列表里没有 API 路径', /\/api/.test(shellList), false);
eq('SW 只缓存同源 GET 静态资源', /request\.method !== "GET"/.test(swSrc) && /url\.origin !== self\.location\.origin/.test(swSrc), true);

// 动态脚本里不把令牌写进 localStorage（T25 新增脚本块单独检查；注释提到不算）
const t25Start = src.indexOf('// ---------- T25：移动与外部生态');
const t25End = src.indexOf('// ---------- 6) 语言切换后重画动态区块', t25Start);
const t25Script = t25Start >= 0 && t25End > t25Start ? src.slice(t25Start, t25End) : '';
eq('T25 脚本块存在', t25Script.length > 500, true);
eq('T25 脚本不写 localStorage（令牌只存在内存/DOM）', /localStorage\s*\.\s*(setItem|removeItem|clear)/.test(t25Script), false);
eq('订阅地址由 icsSubscriptionURL 统一拼接', /icsSubscriptionURL\(/.test(t25Script), true);

// ---------- 4) 响应式断点 ----------
eq('有 719px 移动断点', /@media \(max-width: 719px\)/.test(src), true);
eq('有 479px 小屏断点', /@media \(max-width: 479px\)/.test(src), true);
eq('手机上设置抽屉全宽', /\.set-drawer \{ width: 100vw; border-left: 0; \}/.test(src), true);
eq('表格容器允许横向滚动', /\.fold-body \{ overflow-x: auto; \}/.test(src), true);
eq('窄屏按钮有触控高度', /button \{ min-height: 34px;/.test(src), true);
eq('窄屏输入框字号 16px（iOS 不缩放）', /input, select, textarea \{ font-size: 16px; \}/.test(src), true);

// ---------- 5) 端到端：真 HTTP 源 + headless Edge ----------
const CONTENT_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
  '.png': 'image/png',
  '.ico': 'image/x-icon',
};

function startStaticServer() {
  return new Promise((resolve, reject) => {
    const server = http.createServer((req, res) => {
      const url = new URL(req.url, 'http://127.0.0.1');
      const pathname = decodeURIComponent(url.pathname);
      // 假 API：故意回带敏感内容，用来验证 SW 不会把它们写进 Cache Storage
      if (pathname === '/api/state') {
        res.writeHead(200, { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store' });
        res.end(JSON.stringify({ ok: true, secret: 'SHOULD-NOT-BE-CACHED' }));
        return;
      }
      if (pathname === '/api/ics') {
        res.writeHead(200, { 'content-type': 'text/calendar; charset=utf-8', 'cache-control': 'no-store' });
        res.end('BEGIN:VCALENDAR\r\nX-SECRET:SECRET-ICS-DATA\r\nEND:VCALENDAR\r\n');
        return;
      }
      const rel = pathname === '/' ? 'index.html' : pathname.replace(/^\/+/, '');
      const file = path.join(DIST, rel);
      if (!file.startsWith(DIST) || !fs.existsSync(file) || !fs.statSync(file).isFile()) {
        res.writeHead(404, { 'content-type': 'text/plain' });
        res.end('not found');
        return;
      }
      const ext = path.extname(file).toLowerCase();
      res.writeHead(200, { 'content-type': CONTENT_TYPES[ext] || 'application/octet-stream' });
      fs.createReadStream(file).pipe(res);
    });
    server.on('error', reject);
    server.listen(0, '127.0.0.1', () => resolve(server));
  });
}

async function runE2E() {
  // headless.mjs 是 ESM：CommonJS 里用动态 import 加载（node 18+ 可用）。
  const { launch, installStubBridge } = await import('./tools/headless.mjs');
  const server = await startStaticServer();
  const port = server.address().port;
  const base = 'http://127.0.0.1:' + port;
  let page = null;
  try {
    page = await launch({ width: 1200, height: 900 });
    await installStubBridge(page, { state: {}, handlers: {}, reload: false });
    await page.goto(base + '/index.html');

    // PWA 前提 1：manifest 能取到且是合法 JSON
    const manifestFetch = await page.evaluate(async (url) => {
      const res = await fetch(url);
      const text = await res.text();
      let parsed = null;
      try { parsed = JSON.parse(text); } catch (err) { parsed = null; }
      return { status: res.status, name: parsed && parsed.name, icons: parsed && parsed.icons ? parsed.icons.length : 0 };
    }, base + '/manifest.webmanifest');
    eq('e2e: manifest 可 fetch（200）', manifestFetch.status, 200);
    eq('e2e: manifest 可解析且有图标', !!manifestFetch.name && manifestFetch.icons >= 3, true);

    // PWA 前提 2：SW 注册成功并激活（可安装的必要条件）
    const swState = await page.evaluate(async () => {
      if (!('serviceWorker' in navigator)) return { supported: false };
      const reg = await navigator.serviceWorker.ready;
      return {
        supported: true,
        scope: reg.scope,
        active: !!reg.active,
        scriptURL: reg.active ? reg.active.scriptURL : '',
      };
    });
    eq('e2e: 环境支持 service worker', swState.supported, true);
    eq('e2e: SW 已激活', swState.active, true);
    eq('e2e: SW 脚本是 /sw.js', swState.scriptURL.endsWith('/sw.js'), true);

    // 重载后页面应被 SW 接管（缓存壳生效）
    await page.reload();
    const controlled = await page.evaluate(() => !!navigator.serviceWorker.controller);
    eq('e2e: 重载后页面受 SW 控制', controlled, true);

    // 请求 API（含带 token 的 ICS）：全部不应进入 Cache Storage
    await page.evaluate(async (b) => {
      await fetch(b + '/api/state', { cache: 'no-store' });
      await fetch(b + '/api/state?token=SECRET-TOKEN', { cache: 'no-store' });
      await fetch(b + '/api/ics?token=SECRET-TOKEN');
      await fetch(b + '/icons/icon-192.png');
    }, base);

    const cacheAudit = await page.evaluate(async () => {
      const keys = await caches.keys();
      const urls = [];
      const leaks = [];
      for (const key of keys) {
        const cache = await caches.open(key);
        for (const req of await cache.keys()) {
          urls.push(req.url);
          const resp = await cache.match(req);
          if (!resp) continue;
          const text = await resp.text();
          for (const needle of ['SHOULD-NOT-BE-CACHED', 'SECRET-ICS-DATA', 'SECRET-TOKEN']) {
            if (text.indexOf(needle) >= 0) leaks.push({ url: req.url, needle });
          }
        }
      }
      return { keys, urls, leaks };
    });
    eq('e2e: Cache Storage 有应用壳缓存', cacheAudit.keys.length > 0, true);
    eq('e2e: 缓存里没有任何 /api 请求', cacheAudit.urls.filter((u) => /\/api(\/|$|\?)/.test(u)), []);
    eq('e2e: 缓存响应体不含业务数据/令牌/敏感内容', cacheAudit.leaks, []);
    eq('e2e: 静态图标进了缓存', cacheAudit.urls.some((u) => u.endsWith('/icons/icon-192.png')), true);

    // 离线：仍然能打开应用壳，并显示离线横幅
    await page.send('Network.enable');
    await page.send('Network.emulateNetworkConditions', {
      offline: true,
      latency: 0,
      downloadThroughput: 0,
      uploadThroughput: 0,
    });
    try {
      await page.reload();
      const offlineView = await page.evaluate(() => ({
        online: navigator.onLine,
        bannerHidden: document.getElementById('offlineBanner').hidden,
        title: document.title,
        hasShell: !!document.getElementById('settingsOpen'),
      }));
      eq('e2e: 离线时 navigator.onLine=false', offlineView.online, false);
      eq('e2e: 离线重载仍能打开应用壳', offlineView.hasShell, true);
      eq('e2e: 离线时显示离线横幅', offlineView.bannerHidden, false);
      eq('e2e: 离线时标题正常', offlineView.title.length > 0, true);
    } finally {
      await page.send('Network.emulateNetworkConditions', {
        offline: false,
        latency: 0,
        downloadThroughput: -1,
        uploadThroughput: -1,
      });
    }

    // 在线后横幅应消失（页面恢复联网）
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    eq('e2e: 恢复联网后离线横幅隐藏', await page.evaluate(() => document.getElementById('offlineBanner').hidden), true);

    eq('e2e: 0 未捕获异常', page.errors.filter((e) => e.kind !== 'console').length, 0);
  } finally {
    if (page) await page.close();
    await new Promise((resolve) => server.close(resolve));
  }
}

(async () => {
  try {
    await runE2E();
  } catch (err) {
    fail++;
    console.log('FAIL e2e: ' + ((err && err.stack) || err));
  }
  console.log(`pwa.test.js: ${pass} passed, ${fail} failed`);
  if (fail) process.exit(1);
  console.log('RESULT=OK');
})();
