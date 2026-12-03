# 发布记录 2026-12-03（第二轮，T7）

- 版本：0.0.1-dev
- commit：修复后 HEAD（桌面 UI 修复 + 早报器去硬编码）（P0 通知审计/去重/归属、P1 通知历史/渠道健康、ADB 增强、WebView 自检、support bundle、孤儿任务清理）
- 产物：
  - `dist/arbiter-0.0.1-dev-59aa0b7-win64.zip`（9,170,110 B）
  - sha256：`88793ef13723f9ae896c77b73e7b66d2249615e50f674206bcc266bf4e8706ff`
  - NSIS：`cmd/desktop/build/bin/arbiter-amd64-installer.exe`
  - SBOM：`dist/sbom.json`（CycloneDX 1.5，51 组件）
- 部署：service rebuilt+restarted（pid 38248）；desktop installed sha `0809F8A45FC4A2E0`；desktop pin 已 reload。
- 门禁：gofmt/build/vet 0；全量 go test 0；JS 22 套 0 fail；harness 33/33；A-B 49 项 0 diff；BOM/硬编码 OK。
- 烟测：`/api/health` ok；`/api/devices.adb.enabled=true`（当前无 adb 设备，明确报错）；
  `arbiter support bundle` 生产包 9483B/8 条目（service-log 已含）。
- 已知：桌面端安装期间需要先退出运行中的 arbiter.exe（否则文件锁失败）；soak 在部署后已重新起 6.2h 监控。

## 09:xx 修复补充

- 发现桌面端 index.html 曾被一次 UI 补丁破坏（丢失 <!DOCTYPE html>/<html><head> 头，
  并把少量 JS 行移到文件最前，导致页面顶部显示代码文本）。
- 已修复：补回头部、删除泄漏行、恢复 loadDeliveries/readNotifyForm 丢失逻辑；harness 新增
  “页面顶部不得出现 JS 源码”断言（33/33）。
- 坏备份已移出 rontend/dist（避免被 Wails 嵌入），桌面端重装 sha 50EA1589E1CD9C77。
- 当前发布包：arbiter-0.0.1-dev-cedbe5b-win64.zip（sha256 8927cfe7038a1bc46be9467f13b4887e092ea873fcd9fa2095cacf5bcb0e5a9a，SBOM 已刷新）。
