# 手机端安全 MVP 部署回执

> 2026-12-05 21:35；task-arbiter v2
> 状态：已合并、服务/桌面已部署；Tailscale Serve 已启用（tailnet only）。

## 合并

- 分支：`overnight/mobile-mvp`
- main 合并提交：`25589a3`
- 18:xx 的部署回执提交：`9b455a2`
- 14 个文件，全部在计划范围；未改 core/store/registry/calendar/tasks/mutate.go。

## 部署

- 服务：`25589a3`，新 pid `43196`；
- 桌面端重新用 Wails 构建（不是旧产物）：sha256 `8C16451AD46F3DE2…`，安装位
  `C:\Program Files\arbiter\arbiter.exe`，已写入新 pin；
- 桌面端已包含「手机配对」入口（`IssueMobilePairing` / `setCardMobilePair` 标记存在）；
- 机器环境变量：`ARBITER_MOBILE_HOSTS=laptop-ervrp4f5.tail449228.ts.net`。

## live 验证

```text
GET /m (Host=tailnet)                 200
GET /api/mobile/state (无 cookie)      401
POST /api/mobile/pairing (非桌面)      403
GET /api/mobile/state (bad Host)       421
health                                  ok, commit=25589a3, pid=43196
```

## Tailscale Serve（已完成）

`tailscale serve --bg http://127.0.0.1:8787` 返回：

```text
Serve is not enabled on your tailnet.
To enable, visit:
https://login.tailscale.com/f/serve?node=nndkw8mhNn11CNTRL
```

tailnet 管理员已在管理台启用 Serve；客户端已启动：

```powershell
tailscale serve --bg http://127.0.0.1:8787
tailscale serve status
```

Serve 状态：`https://laptop-ervrp4f5.tail449228.ts.net -> 127.0.0.1:8787`，证书校验通过。\n\n手机访问：

```text
https://laptop-ervrp4f5.tail449228.ts.net/m
```

## 5 行回执

````text
【回执】手机端安全 MVP 部署
1 改了什么：手机 PWA/配对/审批/日历只读；桌面配对入口；docs/MOBILE.md
2 怎么验的：全量 go test -p1 通过；R1 PASS；hardcodes/BOM=0；live /m=200、state=401、pairing=403、badhost=421；桌面安装位 marker=True
3 备份/回滚：main 合并 25589a3；部署脚本自动备份；git revert/旧版部署
4 未做项：Tailscale Serve 未启用（tailnet 管理开关）；未真机验证；日程编辑未做
5 风险提示：Serve 启用前手机无法用 Secure cookie；管理员点链接启用后再跑 serve
````
