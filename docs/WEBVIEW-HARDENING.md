# WebView2 桌面硬化（T73）

> 适用于桌面端（Wails v2 + WebView2）。服务端/API 的安全模型见 `docs/SECURITY.md`。

## 已做

| 项 | 实现 | 位置 |
|---|---|---|
| CSP | `<meta http-equiv="Content-Security-Policy">`：`default-src 'self'`；`object-src/frame-src 'none'`；`connect-src` 只放行本机服务（`http://127.0.0.1:*`、`http://localhost:*` 与同源）；`worker-src/manifest-src 'self'` | `cmd/desktop/frontend/dist/index.html` |
| 外链 | 所有 `http(s)/mailto` 链接在 capture 阶段拦截，交给 `window.runtime.BrowserOpenURL`（系统默认浏览器）；不留在 WebView 内导航 | 同上，body 末尾 t73 脚本 |
| 内部链接 | 仅外部协议被拦截；`#锚点`、站内相对链接保持原行为 | 同上 |
| 文件拖放 | `options.DragAndDrop.DisableWebViewDrop=true`，并在页面捕获 `dragover/drop` 阻止默认行为（应用不支持拖入文件） | `cmd/desktop/main.go`、`index.html` |
| 捏合缩放 | `windows.Options.DisablePinchZoom=true`（看板不需要手势缩放） | `cmd/desktop/main.go` |
| 开发者工具 | 生产版 Wails 构建不启用 DevTools（仅 `wails dev`/debug 构建可用）；发布时不得使用 debug 构建 | Wails 构建模式 |

## 为什么 CSP 仍保留 `unsafe-inline` / `unsafe-eval`

整个界面是单文件内联脚本/样式（`index.html`），Wails 绑定与运行时也依赖内联和 eval。
CSP 在这里的作用是**收窄网络/对象/框架来源**（禁止加载远程脚本、object、frame、外部连接），
而不是消灭内联脚本面。残余风险：如果页面存在 XSS，攻击者仍可执行内联脚本。

## 残余风险（如实）

- 内联脚本 + `unsafe-eval`：XSS 一旦发生，CSP 不能阻止脚本执行；必须靠输入转义（`escHtml`）
  与服务端校验。发布评审时应继续跑 XSS/转义相关测试（harness 里已有大量 `escHtml` 断言）。
- 外部链接依赖 Wails 运行时；纯浏览器/PWA 环境退回 `window.open(..., noopener,noreferrer)`，
  弹窗策略由浏览器决定。
- 生产版 DevTools 由构建模式决定；如果用 debug 构建分发，DevTools 仍可用——发布清单需检查构建命令。
- 未做 WebView2 的 `WebviewDisableRendererCodeIntegrity` 等兼容开关（默认开启更安全）。

## 测试

`ui-headless-test.ps1 -Scenario t73-security` 覆盖：CSP 存在与关键指令、外链走系统浏览器、
内部链接不拦截、drop 被阻止、无 console error。Wails 真实窗口仍需发布前人工冒烟（CSP 对真实
WebView2 的影响无法由 headless 完全替代）。

## 页面自检（T4，2026-12-03）

- 页面加载即安装环形缓冲（最多 50 条）：`window.onerror`、`unhandledrejection`、
  `securitypolicyviolation`；数据只在本页面内存，不上传、不新增网络端点。
- 设置 → 关于与更新 → 「页面自检（WebView）」显示：URL、UA、CSP 内容、WebView/runtime
  可用性、最近 20 条错误；提供刷新按钮。
- harness `t4-diagnostics` 覆盖：错误进缓冲、面板显示 URL/CSP、错误可见、诊断本身不制造错误。
