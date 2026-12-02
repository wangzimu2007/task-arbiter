# 早报 2026-12-03

## 交付

- UI：CPU 卡可读性、长卡折叠、P/E 分组、顶部 6 Tab（设备/历史拆分）、历史分类、设备明细并入模块。
- 资源趋势 v2：多 GPU 每卡/磁盘/网络/提交内存 + 指标勾选。
- T69 发布：`dist/arbiter-0.0.1-dev-1abd954-win64.zip`（sha256 506a8d33…）+ NSIS + SBOM。
- T71 库外锚：`arbiter audit anchor`，生产首个锚 total=21/lastHash 4fb657b3…。
- T73 WebView 硬化：CSP + 外链系统浏览器 + 禁拖放/捏合缩放；harness t73 8 断言，桌面已部署验证。
- T80 CI flake 修复；CI #78-#84 连续 success（最新 run 排队中）。
- 其余历史任务（T50/T52/T53/T56/T63/T67/T68/T72/T74/T81/T83/T85/T87/T89）核对完成。

## 剩余

- T54 soak：00:54 起 7h 连续监控（最终稳定实例）。
- T55 v1 退役 / T65 签名 / T66 服务账号：等你授权/决策。
- 代码签名仍未签名（需采购证书）。
- 小项：服务重启首次 metrics 采样瞬时 ACL 拒绝（建议加短重试）。

## 质量

- Go build/vet/test、A/B 49/0、JS 22 套、harness 32/32 全绿。
- 发布物 sha256 可校验；恢复演练/库外锚已验证。