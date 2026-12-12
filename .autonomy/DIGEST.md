# Autonomy Digest
- 本批债务 431→424（累计 483→424）；gosec 386→379；only-new 0
- T13：apibase G304 路径来源逐条审计 7 处（access/publish×2/desktop_identity×2/duration/guard；数据目录、ProgramData/LOCALAPPDATA、环境目录 + 常量文件名，行内具体理由，不改逻辑）
- 注：duration.go:61 本轮从 G302 报成 G304（uniq-by-line 抖动），gosec 净减 7 与抑制数一致，以总量为准
- 最近提交 92b2270
