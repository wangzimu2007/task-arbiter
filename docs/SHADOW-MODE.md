# 影子模式（shadow）

> 一句话：`serve -shadow` 时写请求**只记录、不执行**，用于切换前验证「请求形状对不对、
> v2 会怎么处理」。日志在 `logs/shadow-writes.log`（`ARBITER_LOG_DIR` 可改目录）。
> 因为请求体里可能有密码/密钥/订阅令牌，影子日志**必须脱敏后再落盘**（T78）。

## 1. 判定规则

| 方法 | 行为 |
|---|---|
| `GET` / `HEAD` / `OPTIONS` | 原样放行到业务 handler（读路径安全） |
| 其它（`POST` / `PUT` / `PATCH` / `DELETE`） | 不落业务 handler，写一行 JSON 到日志，返回 `{"ok":true,"shadow":true}` |

放行读请求意味着影子实例仍会读真实（副本）库；这是演练目的，不是缺陷。

## 2. 日志格式

每行一条 JSON（追加写，不长期持有文件句柄）：

```json
{
  "at": "2026-12-02T19:38:41",
  "method": "POST",
  "path": "/api/preempt/guard/enable",
  "query": "",
  "body": "{\"password\":\"[REDACTED]\",\"ttlMin\":5}",
  "bodyBytes": 51,
  "remote": "127.0.0.1:53194"
}
```

非 JSON body 没有 `body` 字段，改为：

```json
{"bodyBytes": 46, "bodySHA256": "778137dd…d728e", ...}
```

## 3. 脱敏规则（T78）

影子日志按**日志**对待：能用来对形状的信息保留，敏感原值一律不进磁盘。
实现复用 `internal/core/redact.go`（与审计 detail 的 `RedactAuditDetail` 同一套思路）：

### 3.1 body

| body 形态 | 记录方式 |
|---|---|
| 空 | `"body":""` |
| JSON 对象 / 数组 | 递归遍历，键名命中敏感清单 → 值替换成 `[REDACTED]`；其余字段原样记录 |
| 非 JSON（表单 / 二进制 / 明文串） | **不记原文**，只记 `bodyBytes`（长度）+ `bodySHA256`（摘要） |

敏感键清单（`core.SensitivePayloadKeys`，大小写不敏感，先规范化去掉 `_`/`-`/空格，
按「包含」匹配命名变体）：

- `password` / `passwd` / `pwd`（含 `oldPassword`、`newPassword` 等变体）
- `token`（含 `deviceToken`、`accessToken` 等变体）
- `secret`（含 `clientSecret`、`appSecret` 等变体）
- `sendkey`、`appsecret`、`devicetoken`
- `notifywechaturl`
- `config`（**整块替换**：通知渠道的 config 里装着 appsecret / devicetoken / sendkey，
  逐个子键登记容易漏）
- `authorization`、`cookie`、`key` / `apikey`（`key` 只做精确匹配，避免误杀 `cardKey`）

覆盖的典型请求：

| 端点 | 敏感内容 | 日志里 |
|---|---|---|
| `POST /api/preempt/guard/enable` | `password` | `[REDACTED]` |
| `POST /api/notify/channels` | `config.appsecret` / `config.devicetoken` | `"config":"[REDACTED]"` |
| `POST /api/ics?token=…` | 订阅令牌 | `token=[REDACTED]` |
| `POST /api/settings` | `notifyWechatURL` | `[REDACTED]` |

### 3.2 query

`RedactQueryString` 逐段处理 `k=v`：键名命中同一份敏感清单 → 值替换成字面量
`[REDACTED]`（不转义，便于 grep），**其余参数、顺序、转义原样保留**。
例如 `?token=ICS-SECRET&include=calendar` → `?token=[REDACTED]&include=calendar`。

### 3.3 不脱敏什么

`path`、`method`、`remote`、`bodyBytes`、非敏感 body 字段（`title`、`resources`、
`durationMin`、`ttlMin`、`include` 等）照旧记录 —— 影子演练的价值就在这些形状数据上。
规则是「最小必要」而不是把整条请求丢掉。

## 4. 路径安全说明

`ShadowHandler` 的 `logPath` 由服务端配置（`ARBITER_LOG_DIR` 或显式参数）决定，
**不来自 HTTP 请求**；仅用于写演练日志。gosec G703 的三处告警已用
`#nosec G703 -- 运维配置路径` 标注（devices 的 SystemRoot 同理：环境变量 + 固定 DLL 名）。
不要把该路径改成请求可控。

## 5. 演练脚本

`scripts/rehearse-shadow.ps1` 对影子实例发一批典型写请求（任务/租约/课表/签到），
校验：① 日志行数增长；② 副本库任务数不变；③ 读接口仍然真实可用。
T78 改动只改变日志内容（脱敏），不改变日志行数与业务行为，脚本照常通过。

## 6. 测试

| 层 | 位置 |
|---|---|
| 脱敏基元（键名判定 / JSON 递归 / query 替换） | `internal/core/redact_payload_test.go` |
| 影子日志端到端（三类敏感请求 + 普通字段 + 非 JSON） | `internal/api/shadow_test.go` |
