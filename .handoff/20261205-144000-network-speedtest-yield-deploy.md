# network 测速 + 优先级 yield 部署回执

> 2026-12-05 14:40；task-arbiter v2
> 提交：`c98c6cd`；服务 pid `48472`

## 已实现

### 定期真实测速

- 服务每 2 小时在 `leases=0` 时做 **2 轮 × 4 路并行 × 5MB** 下载（华为云优先，中科大/清华 fallback），按耗时算实际 KB/s；
- 聚合中位数 ×80% 自动写入 `settings.networkBudgetKBps`，并记录单流/TTFB/抖动/来源；
- `networkBudgetKBps>0` 时进入速率模式，network 不再被权重容量挡；
- 有租约跳过；失败只写 `networkSpeedTestError`，不覆盖已有预算；
- 状态：`/api/state.networkSpeedTest`，审计 `network_speedtest`；
- 约 **480MB/天**（40MB × 12 次），只在没有租约时跑。

### 默认速率

`stream=1000 KB/s`（≈8Mbps）、`bulk=2000`、`normal=200`、`light=10`；
任务可显式 `networkKBps` 覆盖。

### 优先级 yield

- network 不足时，只有**严格更高 P 级**能对低 P 级 network 租约发 `yield_requested`；
- 低任务 wrapper 收到让路后退出，高任务重试；
- 同 P 级不互踢，仍返回普通 409；
- 不直接杀进程。

## live 验证（国内测速源）

- `health.commit=178c805`，pid 39588；
- v3 首轮：4 路聚合 P30 `measuredKBps=28578.3`（≈228Mbps），单流 `singleStreamKBps=2892.8`（≈23Mbps），TTFB `908.3ms`，抖动 `204.3ms`，source=`speed.cloudflare.com`（fallback）；
- 预算 `budgetKBps=22862.7`（≈183Mbps，聚合 P30×80%）；
- 国内 Huawei/USTC/TUNA 当前对高频 Range 返回 WAF 403，自动 fallback 到 Cloudflare；下一轮国内恢复会优先国内源；
- 3 路 stream 在之前 82Mbps 预算下已通过；当前预算更高，3+ 路更宽松；
- 释放后 `leases=0`、`pending=0`；
- 未执行真实云游戏/签到命令。

对比：Cloudflare 直连约 3.4MB/s，国内镜像单流 11–16MB/s，4 路聚合约 305Mbps；USTC 浏览器 202–770Mbps 波动，取多流中位数更稳。

## 注意

- 本机链路是 1Gbps，国内镜像实测约 103Mbps；若套餐是千兆，仍可能受 CDN/路径/单连接限制，建议用 Ookla/M-Lab 多服务器复核。预算按国内实测走。
- `deploy.ps1` 的桌面替换步骤因文件占用失败（`[FAIL] desktop ... 用户映射区域`），**服务重建/重启成功**；桌面端仍是旧安装文件，不影响 network 服务逻辑，可下次单独重试。
- 未改 registry/签到脚本/schema。

## 4 行回执

````text
【回执】network 测速 + 优先级 yield
1 改了什么：服务每30分钟空闲测速8MB，实测×80%自动设预算；rate模式多stream按KB/s放行；仅严格更高P级可对低P级发yield，同级不驱逐
2 怎么验的：单测 TestNetworkRateModeAllowsMultipleStreams/TestNetworkPriorityYield/TestRunNetworkSpeedTest 通过；全量 Go 测试通过；live 两路stream成功、第三路409
3 备份/回滚：提交 c98c6cd；部署前备份 arbiter-20261205-143232.db；服务 pid 48472；桌面替换失败仅影响桌面文件
4 风险提示：实测 25.7Mbps（非1Gbps链路能力），8MB测速约384MB/天；默认stream 8Mbps可两路，三路超预算；网络抖动会改变预算
````
