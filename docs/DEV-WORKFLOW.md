# 开发流程：并行分支 + 独立 review

> 这份是 `parallel-dev-review` skill 的项目版，给不加载 skill 的协作者看。
> 流程本身在 2026-12-01 实际跑过一遍（分支 A/B/C + 两轮 review），下面的坑都是踩出来的。

## 一、什么时候套这套流程

- 一项工作能拆成 2 个以上互不依赖的子块
- 需要"别人审一遍"而不是自己说没问题
- 长任务要跨多个时间窗

**单文件小改动不要套**，直接做。

## 二、第一步：先划文件所有权

**规则：同一文件只归一个分支。**

| 分支 | 拥有 | 本项目的例子 |
|---|---|---|
| A | `cmd/arbiter/**` | 服务子命令、端口自适应、`runServe` 重构 |
| B | `cmd/desktop/**`、`cmd/desktop/frontend/dist/index.html` | 课表/保留段/设置界面 |
| C | 新建 `internal/api/durationstats*.go` | duration-stats 端点 |
| **公共** | `internal/api/server.go` 的路由表、`internal/core/types.go` 等 | **lead 串行改**，不交给分支 |

两个 subagent 同时改一个文件，合并时必冲突，而且没人能说清是谁改坏的。

## 三、第二步：派 review（fresh subagent，只读）

派单时必须写清三件事：

1. **范围**：`git diff <base>..HEAD --stat` + 主要文件
2. **必跑命令（自己跑，不信作者自述）**

```powershell
$env:Path='E:\Go\bin;E:\Go\go\bin;'+$env:Path
$env:GOCACHE='E:\Go\cache'; $env:GOMODCACHE='E:\Go\mod'
cd E:\task-arbiter-v2
go build -p 2 ./...
go vet ./...
go test -p 1 -count=1 ./...
python scripts\ab_compare.py          # 必须「共 46 项，差异 0 项」
powershell -NoProfile -File scripts\check-bom.ps1
```

3. **输出格式**：结论（PASS / PASS-WITH-NITS / FAIL）+ 问题（`文件:行 — 问题 — 证据`）+ 命令结果数字

**reviewer 不改代码、不 commit、不 push。**

## 四、第三步：修完复验一次

```
分支完工 → review #1 → lead 按结论修 → review #2（复验）→ 通过 → 合并
```

复验要让它验证"你声称修好的那几条是否真的消失"。**最好做变异测试**：把修复改回去，看测试是否失败。

本项目实例：reviewer 指出"持久读错误会死循环"缺回归测试，我补了测试后，把 `errors.As` 分支改回无条件 `continue`，测试在 4.5 秒超时失败——证明测试有效。

## 五、合并门禁（lead 自己再跑一遍）

任何一项红，**不许合并**，也不许"先合并后面再修"。

## 六、goal / 时间窗纪律

- **模型不能自己 pause 目标**：pause 之后无法 resume（系统只允许人恢复），会永久锁死，还挡住以后新建
- 谷时结束只**降速**（只写文档 + commit），不 pause
- 轮次用尽但工作未完 → 新建接续目标，读 `PROGRESS.md` + 完成标准继续

## 七、实测踩过的坑

| 坑 | 现象 | 解法 |
|---|---|---|
| 两分支改同一文件 | 合并冲突/互相覆盖 | 先划 ownership；公共改动 lead 串行 |
| 作者自测通过、reviewer 环境不同 | 结论不一致 | reviewer 自己跑命令并贴数字 |
| 只测正向 | NaN/空标题/目录当文件/超限漏掉 | review 清单里强制列边界 |
| 测试只断言 200 | 实现改坏也绿 | 做一次变异测试验证测试有效性 |
| 自己写测试自己打分 | 自证清白 | 测试也算分支产物，进 review 范围 |
| review 期间别人提交 | reviewer 在脏工作区跑出假结论 | reviewer 用 `git archive <commit>` 导出干净副本 |
| 引入 vet 能抓的错 | `x = x`、变量未使用 | 合并门禁必须跑 `go vet` |
| **多会话同一仓库** | `git add -A` 会把另一个会话未提交的改动扫进你的提交，内容不丢但提交信息失真 | commit 用**显式路径**：`git add docs/某文件.md`；提交前先 `git status` 看清自己改了什么 |
| 打包脚本坏了没人发现 | `package.ps1` 里 `Join-Path $PSScriptRoot` 被展开成空，dist 里一直是旧包 | 产物本身要进验收（比对 zip 里的版本号） |

## 八、一个分支算完工的标准

- [ ] 代码 + 测试（含边界用例）
- [ ] `build` / `vet` / `test` / A-B 全绿（贴数字）
- [ ] 文档（设计或使用说明）
- [ ] review #1 结论 + 修复记录
- [ ] review #2 复验通过
- [ ] commit + push + `PROGRESS.md` 更新
