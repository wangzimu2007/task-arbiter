# 待修清单（非谷时每小时收集）

> 规则：**非谷时只收集、不修**。每小时轻检查一次，把发现追加到下面；
> 谷时开局先按这张单子批量修，修完标 ✅ 并写 commit / 验证方式。

## 收集格式

```
### YYYY-MM-DD HH:mm
- [ ] 严重度(P0/P1/P2) 位置（文件:行 或 接口）— 现象 — 证据（日志行/命令输出）
```

## 检查项（每次照做，1 分钟内）

1. `GET http://127.0.0.1:8787/api/state` → `mode` / `leases` / `expiredLeases`
2. `GET http://127.0.0.1:8788/api/state` → 观察实例是否还在（在就记一笔，不需要就停）
3. `D:\AI\task-arbiter\logs\wrap-<今天>.log` 尾部 20 行 → 有无 ERROR / 拒绝 / 延期 / fail-open
4. `E:\task-arbiter-v2\logs\service.log` → 有无「监听失败」「启动失败」
5. `E:\task-arbiter-v2\logs\shadow-writes.log` → 影子演练后是否还在增长（不该增长）
6. 进程：`arbiter.exe` 有几个、有没有僵尸；`TaskArbiterV2` 服务是否 Running
7. 磁盘：`E:` 剩余空间 < 5 GB 要记

## 发现

（暂无；12:00 前的检查从这里开始累积）

### 2026-12-01 09:1x（初始化）
- [ ] P2 `logs/` 目录下已有 `service.log`、`auto-test.err` 等临时文件，未清理 — 谷时顺手清
- [ ] P2 便携包 `dist\arbiter-0.0.1-dev-2d3bc25-win64.zip` 早于当前源码 — 谷时重新打包
- [ ] P1 `go build` 尚未验证（shadow.go / service 签名 / 路径环境变量）— **12:00 第一件事**
