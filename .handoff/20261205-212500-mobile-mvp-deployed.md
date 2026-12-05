# 手机端安全 MVP 部署回执

> 2026-12-05 21:25；task-arbiter v2
> 状态：已合并、已部署；Tailscale Serve 待 tailnet 管理台启用。

## 合并

- 分支：`overnight/mobile-mvp`
- main 合并提交：`25589a3`
- 14 个文件，全部在计划范围；未改 core/store/registry/calendar/tasks/mutate.go。

## 部署

- `scripts\deploy.ps1 -Force` 成功；
- service rebuilt+restarted：新 pid `47388`；
- desktop 替换并 pin：`C:\Program Files\arbiter\arbiter.exe`，sha256 `953AADA9…`；
- health：`commit=25589a3 pid=47388`，`/m` 200；
- 机器环境变量：`ARBITER_MOBILE_HOSTS=laptop-ervrp4f5.tail449228.ts.net`。

## live 验证

```text
GET /m (Host=tailnet)                 200
GET /api/mobile/state (无 cookie)      401
POST /api/mobile/pairing (非桌面)      403
GET /api/mobile/state (bad Host)       421
```

## 未完成：Tailscale Serve

`tailscale serve --bg http://127.0.0.1:8787` 返回：

```text
Serve is not enabled on your tailnet.
To enable, visit:
https://login.tailscale.com/f/serve?node=nndkw8mhNn11CNTRL
```

需要 tailnet 管理员在浏览器打开该链接，启用 Serve（一次性设置）；启用后再执行：

```powershell
tailscale serve --bg http://127.0.0.1:8787
tailscale serve status
```

然后手机访问：

```text
https://laptop-ervrp4f5.tail449228.ts.net/m
```

## 5 行回执

````text
【回执】手机端安全 MVP 部署
1 改了什么：手机 PWA/配对/审批/日历只读；桌面配对入口；docs/MOBILE.md
2 怎么验的：全量 go test -p1 通过；R1 PASS；hardcodes/BOM=0；live /m=200、state=401、pairing=403、badhost=421
3 备份/回滚：main 合并 25589a3；服务部署前脚本自动备份；回滚 git revert/旧版部署
4 未做项：Tailscale Serve 未启用（tailnet 管理开关）；未真机验证；日程编辑未做
5 风险提示：Serve 启用前手机无法用 Secure cookie；先登录管理台启用，再重跑 serve
````
