# Quality Metrics（2026-12-12，滚动）

- 全量 lint：699 → 682 → 614 → 581 → 578 → 557 → 556 → 565 → 559 → 586 → 603
- 新增 lint：60 → 45
- P0：0 已确认
- P1：3 条修复（errors.Is）+ 10 条 P1 候选已处理
- P2/P3：全量台账；dogfood 降 store/desktop P2；AppendEvent 调用点 32 处；P3 修复 3 条
- 测试：go test -p 1 ./internal/... 通过
- 门禁：only-new 红/绿样例通过
- 技能：quality-gate-triage / legacy-project-remediation / new-project-delivery v1.0
- 未做：GitHub CI 实跑（push 待授权）、全量 682 清零