# 检查点 2026-12-06 12:08：S3 automation 写权限

> 自动检查点；未部署、未重启。

## 本轮完成

- `POST /api/calendar`、`POST /api/reserved` 中只要请求带 `automation` 字段，
  必须通过 `RequireDesktopIdentity`（完整桌面身份链）；AI/普通本机代理写入被拒绝。
- 不带 `automation` 的普通日程/保留段写不受影响（保持现有 UI 行为）。
- 新增 `TestS3AutomationWriteRequiresDesktop`：
  - 非桌面 `automation=open` → 403；
  - 桌面身份同一请求 → 200。

## 门禁

```text
go build ./cmd/... ./internal/...        exit 0
go test -p 1 ./cmd/... ./internal/...    exit 0
i18n 84/84、ui 280/280、pwa 62/62、mobilepair 58/58
```

## 状态

- 提交：`c3df934`
- 未部署；live 仍是 `4cc4a3c`。
- 下次维护窗口需同时部署 service（S3/S2/前台 grant）+ desktop，避免旧 reporter 与
  provider-token 端点版本不一致。

## 回滚

- revert `c3df934` 即恢复“非桌面也可改 automation”的旧行为；
- 无 schema/迁移。
