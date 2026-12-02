# 影子模式（shadow）

## 路径安全说明

`ShadowHandler` 的 `logPath` 由服务端配置（`ARBITER_LOG_DIR` 或显式参数）决定，**不来自 HTTP 请求**；仅用于写演练日志。gosec G703 的三处告警已用 `#nosec G703 -- 运维配置路径` 标注（devices 的 SystemRoot 同理：环境变量 + 固定 DLL 名）。不要把该路径改成请求可控。
