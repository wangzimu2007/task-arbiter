# 诊断包（Support Bundle，T6）

## 用途

排查调度/通知/备份/审计问题时，把**排障必需且已脱敏**的事实打成一个 zip，便于归档、
发给维护者或事后对比。参考 Grafana support bundle / Elastic diagnostic 的做法。

## 命令

```powershell
# 服务运行中也可以执行（只读打开 DB，不迁移/不写库）
arbiter support bundle -db data\arbiter.db -data-dir data -out support-bundle.zip
```

参数：

| 参数 | 默认 | 说明 |
|---|---|---|
| `-db` | `<数据目录>/arbiter.db` | 只读打开；不存在会报错 |
| `-out` | `support-bundle-<时间>.zip` | 输出路径 |
| `-data-dir` | DB 所在目录 | 日志在 `<data-dir>/logs` |
| `-log-lines` | 300 | 日志/指标/通知记录保留的尾部行数 |

退出码：0 成功；1 生成失败；2 用法错误。

## 包内容

| 文件 | 内容 |
|---|---|
| `manifest.json` | 工具/版本/commit/构建时间/生成时间/DB basename |
| `state-summary.json` | 任务/租约/保护名单/债务/签到/规则计数（**不含任务标题**） |
| `settings-redacted.json` | 设置（推送 URL 等密钥字段经 `core.RedactSettings` 脱敏） |
| `health.json` | DB 健康、schema/verify 结果 |
| `audit-verify.json` | 审计哈希链校验结果（ok/total/badIndex/reason） |
| `service-log-tail.txt` | 服务日志尾部（token/password/secret 等 key=value 已替换为 `***`） |
| `metrics-tail.csv` | 资源趋势尾部 |
| `notify-tail.jsonl` | 通知投递记录尾部（正文只存 hash/长度） |
| `README.txt` | 说明 |

## 明确不包含

数据库本体、`lan-token`、`notify-channels.json`、`backup-key.bin`、force-kill 凭据、
任务/通知正文、绝对路径。发送前仍建议人工打开 zip 复核一遍。

## T6 运维优化（2026-12-03）

- 新增 `arbiter support bundle` CLI：只读打开 DB，生成脱敏 zip（manifest/state-summary/
  settings-redacted/health/audit-verify/service-log-tail/metrics-tail/notify-tail/README）；
  不含 DB 本体、令牌、密钥、任务/通知正文。可服务运行时执行。
  用法：`arbiter support bundle -db data\arbiter.db -data-dir data -out support.zip`。
- 过期租约清理后的孤儿任务：MarkExpired 释放「持有进程已死」的租约后，若任务仍 running，
  自动标记 `failed` + `FailureReason` 并清 LeaseID，写 `task_orphaned` 审计；活跃租约不受影响。
- 测试：core orphan 单测、support bundle 脱敏/缺日志单测；生产诊断包已生成并核对条目。
