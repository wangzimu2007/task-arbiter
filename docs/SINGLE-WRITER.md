# 单写者保证与库写锁（T75）

> 状态（2026-12-02）：**T75-A 已完成**——库写锁（操作系统内核级排他 + 诊断元数据）与
> `busy_timeout(5000)` 已落地，并接入长驻写者 `arbiter serve` / `arbiter service run`。
>
> **T75-B 尚未开始**：桌面壳的「默认只读回退 + `-allow-local-write`」还没实现。在那之前，
> 桌面壳连不上服务时**仍会以可写方式**打开本地库（见 §7「当前缺口」）——所以不要让它和
> Windows 服务指向同一个库文件。

## 1. 为什么需要单写者

`internal/store` 的保存是**全表 `DELETE` + 全量 `INSERT`**（`Save`），进程内的 `DB.mu`
只保护自己这一个 `*sql.DB`。两个进程同时以写方式打开同一个库时：

```text
进程 A 读旧快照 ──→ 进程 B 读到 ← 同样旧 ──→ B 全量写 ──→ A 全量写回
                                                        ↑ B 的修改被静默覆盖
```

两个进程谁都不报错，但一方的写入凭空消失——这是审计里的 P1（防静默丢数据）。
进程内互斥解决不了进程间问题，所以必须有**跨进程的写者排他锁**。

> 历史教训（复审 P0）：第一版实现用「读锁文件里的 PID/启动时间 → 判断持有者已死 →
> 删除旧锁文件 → 重新创建」。这不是原子操作：两个并发启动可以同时判定残留锁已死，
> A 删旧→A 建新，B 的删除落在 A 建新之后 → B 再建成功，**两个进程同时持有锁**。
> 所以现在**排他完全交给内核的独占句柄/文件锁**，锁文件内容只当诊断信息。

## 2. 锁文件与排他机制

| 项 | 值 |
|---|---|
| 路径 | `<库路径>.lock`，即默认库 `data/arbiter.db` 对应 `data/arbiter.db.lock` |
| 推导方式 | 由 `-db` 的库路径直接加后缀；不写死任何目录，`-db` 指到哪锁就在哪 |
| 排他来源 | Windows：`CreateFileW(... GENERIC_READ\|GENERIC_WRITE, dwShareMode=FILE_SHARE_READ, OPEN_ALWAYS)`；Unix：`open(O_CREATE\|O_RDWR)` + `flock(LOCK_EX\|LOCK_NB)` |
| 内容 | JSON 诊断元数据 `{"pid":…,"startedAt":"…","version":"…"}`，**不参与锁裁决** |
| 生命周期 | 句柄/文件锁保持到 `Release` 或进程退出；崩溃/强杀由操作系统自动释放 |
| 删除 | **代码从不删除锁文件**；`Release` 只关闭句柄，下一个持有者覆盖元数据 |

### 2.1 为什么一次打开就够

- **Windows**：第二次以写方式 `CreateFile` 会因共享模式不含 `FILE_SHARE_WRITE` 而失败
  （`ERROR_SHARING_VIOLATION`）。共享模式含 `FILE_SHARE_READ` 只是为了「报错时能读出
  持有者 pid」——读的人只拿到只读句柄，抢不走锁。
- **Unix**：`flock(LOCK_EX)` 在同一时刻只能被一个打开描述符持有，`LOCK_NB` 让它立即
  返回而不是阻塞等待。

两种方式都是**一次系统调用内原子完成**，不存在「检查 → 删除 → 重建」这种可以被别的
进程插入的多步窗口。上一版的竞态与「崩溃后锁文件残留」问题一起消失：残留文件没有锁
效应，进程在操作系统层面退出时句柄/锁已经释放了。

### 2.2 锁文件为什么要保留、不删除

删除锁文件本身需要「确认此刻没人持有 + 再删」的判定，那又引入了一个竞态窗口；而在
Unix 上删除还会把排他锁挂在旧 inode 上、新进程新建文件各锁各的 → 直接破坏排他。
保留一个没有锁效应的普通文件没有任何代价：每次获取时用 `OPEN_ALWAYS` / `O_CREATE`
打开同一路径，`Release` 只关句柄；文件里的元数据会被下一个持有者覆盖。

## 3. 平台与文件系统边界

| 场景 | Windows（生产部署） | Unix（兜底） |
|---|---|---|
| 两个写者同时启动 | 内核拒绝第二个写句柄 | `flock` 拒绝第二个 `LOCK_EX` |
| 持有者崩溃/被强杀 | 操作系统自动释放句柄 | 操作系统关闭 fd，flock 自动释放 |
| 非协作进程（不走本实现） | 内核强制：连写句柄都拿不到 | **advisory**：不调 `flock` 的进程可以直接写文件 |
| 持锁期间删除锁文件 | 失败（共享模式不含 `FILE_SHARE_DELETE`） | 可能成功，且会**破坏排他**（新进程新建文件各锁各的） |
| 网络盘 / SMB | 打开语义取决于服务器，不保证排他 | 取决于服务器/实现，不保证排他 |

结论：**锁文件必须放在本地文件系统（NTFS 本地盘）**；Windows 上是内核强制排他，
Unix 上只约束同样使用本实现的进程（v2 的所有写者都走本实现）；不要手工删除锁文件。

## 4. 启动行为（当前已生效）

`arbiter serve` 与 `arbiter service run` 在**打开库之前**先抢 `<db>.lock`：

- 抢到：写一行 `已取得库写锁：<路径>（pid=…）`，正常启动；退出时关闭句柄。
- 抢不到：**拒绝启动**并打印持有者信息，**不会降级成「不带锁继续跑」**。
  例：
  `拒绝启动（单写者保证）：库写锁获取失败：库写锁已被另一个进程持有：data/arbiter.db.lock（持有者 pid=29312，启动于 …，版本 …）…`

崩溃/强杀后的恢复：进程死亡的一刻操作系统就释放了句柄/锁，残留的锁文件不会阻塞下次
启动——**不需要人工删锁，也没有「等待宽限期/判死」的步骤**。SCM 的崩溃重启（1 分钟后）
直接拿到锁。

注意：

- 不同 `-db` 的实例互不影响（各抢各的锁）：并行观察实例（`data/parallel.db`）、
  影子演练（`data/shadow.db`）照常可用。
- 同一个库**只能有一个** `serve`/`service`：以前两个实例各挑一个端口同时写库，
  现在第二个会直接拒绝启动。

## 5. 排障与「僵死锁」

**正常情况不需要任何手工清理**：锁的排他由操作系统句柄保证，进程一退出就释放；锁文件
只是一个记录「最后是谁持有」的普通文件，残留不阻塞启动。

只有下面两种少见情况需要人工介入：

1. **报错说锁被持有、但你认为没有 arbiter 在跑**：看报错里的 pid/启动时间，用系统工具
   确认该进程是什么；确认是残留的服务/实例就把它停掉（而不是删锁文件）。
2. **锁文件路径本身不可写/不可打开**：检查数据目录权限与磁盘空间（报错会带系统错误）。

查看与确认（路径按你的 `-db` 推导；默认部署在 `<工作目录>\data\arbiter.db.lock`）：

```powershell
# 1) 看锁里记的是谁（只是诊断信息）
Get-Content .\data\arbiter.db.lock

# 2) 确认该 PID 是不是 arbiter（服务要先停）
Get-Process -Id <锁里的 pid> -ErrorAction SilentlyContinue
Get-Service TaskArbiterV2
Get-Process arbiter -ErrorAction SilentlyContinue
```

⚠️ 不要为了「能启动」去删**活进程持有**的锁文件：
Windows 上删除会直接失败（内核阻止）；Unix 上删除会破坏排他、制造两个写者。
正确做法是停掉占用锁的进程/服务。

## 6. busy_timeout(5000)

`store.Open` 的 DSN 现在是 `<路径>?_pragma=busy_timeout(5000)`：SQLite 遇到锁冲突时
最多等 5 秒再报 `database is locked`。它是库写锁之外的第二道缓冲——备份、导入、
手工 `sqlite3` 之类的短写撞上主进程的瞬时写事务时，等一会儿就能自动继续，
不会立刻把一次业务写丢掉。

## 7. 覆盖范围（T75-B 已落地）

已覆盖的单写者：

| 写者 | 状态 |
|---|---|
| `arbiter serve`（含 `-shadow`、`-import`） | ✅ 启动前抢锁 |
| `arbiter service run`（Windows 服务） | ✅ 启动前抢锁 |
| 桌面壳本地可写回退（显式 `-allow-local-write`） | ✅ 启动前抢锁；拿不到锁拒绝启动 |
| 桌面壳默认本地回退 | ✅ 只读打开，写操作被明确拒绝 |
| 不同 `-db` 的多个实例 | ✅ 各锁各的，互不影响 |

**仍未覆盖（一次性手工 CLI）**：`arbiter import` / `arbiter verify` 等命令不加库锁。
`import` 是手工迁移命令，服务在跑时不要执行（会与服务并发写）；`verify` 只读，不会写库。

### 7.1 桌面壳本地回退（T75-B 行为）

桌面壳启动时先发现并探活本机服务（顺序见 `docs/DESKTOP.md` §1）：

- **连上服务**：全程走 HTTP，不打开本地库（与以前一致）。
- **连不上 → 默认只读回退**：
  - 用 `store.OpenReadOnly` 打开本地库：不建库、不迁移、不碰 `-wal`/`-shm`；
  - 界面顶部显示「本地只读模式：服务未连接」横幅，运行信息里也标注「只读回退」；
  - 所有写操作在桌面层就被拦下，返回 `403 read_only` + 可行动的 detail
    （「以 -allow-local-write 启动并取得库写锁后才能修改」），**不会静默成功**，
    也不会等 SQLite 报 `readonly database` 再变成笼统的 500；
  - 写型的启动初始化（通知渠道迁移、自动备份、指标采样、CPU 亲和性）全部跳过。
- **显式可写（只有命令行 `-allow-local-write`）**：
  - 启动前先 `store.AcquireLock(<库路径>.lock)`（与 `serve` / `service run` 同一套
    内核排他规则）；**拿到锁之后**才 `store.Open`（创建/迁移）；
  - 拿不到锁 → **拒绝启动**并提示「服务正在使用该库」，**不降级成只读继续跑**；
  - 锁持有到进程退出；可写模式保留原有本地模式的全部初始化与后台任务。
- **本地库不存在时**：只读回退明确报错并建议「先启动服务，或用 `-allow-local-write`
  初始化可写本地库」——只读模式绝不凭空建库，否则「只读」承诺就不成立了。

影响范围：只影响桌面壳的本地回退路径；服务端 `serve` / `service run` 的单写者行为不变。

## 8. 测试

```powershell
# 锁 + busy_timeout（含 32 并发 × 200 轮、8 真实进程 × 200 轮、强杀后立即接管）
go test -count=1 -run 'TestLock|TestAcquire|TestCrash|TestKillHolder|TestConcurrent|TestStaleResidue' ./internal/store

# serve/service 启动门（活持有者必须拒绝）
go test -count=1 -run 'TestAcquireWriteLock' ./cmd/arbiter

# 桌面壳本地回退（T75-B）：默认只读 / -allow-local-write 持锁可写 / 子进程持锁拒绝启动
go test -count=1 -run 'TestParseAllowLocalWrite|TestDecideLocalDBMode|TestOpenLocalStore|TestNewLocalApp|TestLocalWriteRefused|TestReadOnlyAPI' ./cmd/desktop
```

用例清单（`internal/store/lock_test.go`）：

| 用例 | 验证 |
|---|---|
| `TestAcquireAndRelease` | 正常获取/释放，元数据是当前进程，同进程二次获取被拒，释放幂等，文件保留 |
| `TestCrashResidueFileDoesNotBlock` | 旧元数据/损坏/空锁文件没有锁效应，下一次启动立即成功 |
| `TestLockFileCannotBeDeletedWhileHeld` | Windows：持锁期间删锁文件失败（内核阻止） |
| `TestConcurrentGoroutinesExactlyOneWinner` | 32 goroutine × 200 轮，每轮恰好 1 个成功 |
| `TestStaleResidueConcurrentTakeover` | 复审 P0 起点：残留锁文件 + 32 并发 × 200 轮，每轮恰好 1 个成功 |
| `TestConcurrentProcessesExactlyOneWinner` | 8 真实进程 × 200 轮，每轮恰好 1 个成功 |
| `TestKillHolderImmediateTakeover` | 真子进程持锁 → 强杀 → 下一进程立即成功（无需判死/宽限） |
| `TestLockPathDerivesFromDBPath` | 锁路径由库路径推导 |
