-- v1 旧库样本（T69 迁移演练/单测夹具）
--
-- 用途：internal/store/migrations_test.go 与 scripts/schema-migration-drill.ps1 用它构造
-- 「当前 schemaVersion 的前一个版本」的库，验证 v1 → v2 升级、数据保留、降级与幂等。
--
-- 这个文件刻意是**文本 SQL 而不是二进制 .db**：
--   1) 仓库 .gitignore 忽略了 *.db/*.db-wal/*.db-shm，二进制样本无法随代码交付；
--   2) 文本能 review、能 diff，schema 变化一目了然。
-- 测试/脚本把它执行到一个临时空库上，就得到一份 v1 库（meta.schemaVersion=1）。
--
-- 注意：events 表刻意用 T51 之前的形状（没有 prev_hash/event_hash 两列），
-- 用来同时验证 Open 时 migrateAuditChain 的 ALTER + 补链逻辑仍然工作。

CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
  id   INTEGER PRIMARY KEY CHECK (id = 1),
  data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS resources (
  name TEXT PRIMARY KEY,
  data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS blocks (
  id     TEXT PRIMARY KEY,
  policy TEXT NOT NULL,
  source TEXT,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS registry (
  name    TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS protected (
  id      TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS windows (
  kind TEXT NOT NULL,
  id   TEXT NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (kind, id)
);

CREATE TABLE IF NOT EXISTS tasks (
  id     TEXT PRIMARY KEY,
  status TEXT NOT NULL,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS leases (
  id         TEXT PRIMARY KEY,
  task_id    TEXT,
  expires_at TEXT,
  data       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS debts (
  id     TEXT PRIMARY KEY,
  holder TEXT,
  state  TEXT NOT NULL,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS signin_log (
  date      TEXT NOT NULL,
  window_id TEXT NOT NULL,
  ok        INTEGER NOT NULL,
  data      TEXT NOT NULL,
  PRIMARY KEY (date, window_id)
);

CREATE TABLE IF NOT EXISTS rules (
  id      TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

-- T51 之前的 events：没有哈希两列。
CREATE TABLE IF NOT EXISTS events (
  id   INTEGER PRIMARY KEY AUTOINCREMENT,
  at   TEXT,
  kind TEXT,
  data TEXT
);

-- ---------- 样本数据（升级后必须一条不少） ----------
INSERT INTO meta(key, value) VALUES
  ('schemaVersion', '1'),
  ('timetable.defaultPolicy', 'free'),
  ('timetable.termStart', '2026-08-24');

INSERT INTO settings(id, data) VALUES (1,
  '{"termStart":"2026-08-24","defaultBufferBefore":10,"defaultBufferAfter":30}');

INSERT INTO resources(name, data) VALUES
  ('gpu', '{"capacity":1,"label":"GPU"}'),
  ('cpu', '{"capacity":2,"label":"CPU"}');

INSERT INTO blocks(id, policy, source, data) VALUES
  ('b-1', 'free', 'semester', '{"id":"b-1","title":"高数","days":[1],"start":"08:00","end":"09:40","weeks":"1-16","policy":"free","source":"semester"}');

INSERT INTO tasks(id, status, data) VALUES
  ('task-1', 'approved', '{"id":"task-1","title":"旧任务","kind":"file","priority":"P2","resources":{"cpu":1},"durationMin":5,"status":"approved"}');

INSERT INTO leases(id, task_id, expires_at, data) VALUES
  ('lease-1', 'task-1', '2026-12-02T12:00:00', '{"id":"lease-1","taskId":"task-1","title":"旧任务","resources":{"cpu":1},"expiresAt":"2026-12-02T12:00:00"}');

INSERT INTO debts(id, holder, state, data) VALUES
  ('debt-1', 'arbiter', 'open', '{"id":"debt-1","holder":"arbiter","resource":{"kind":"cpu","amount":1},"state":"open"}');

INSERT INTO registry(name, enabled, data) VALUES
  ('Daily-All', 1, '{"name":"Daily-All","title":"日常","enabled":true}');

INSERT INTO protected(id, enabled, data) VALUES
  ('p-1', 1, '{"id":"p-1","name":"ToDesk","match":"todesk","enabled":true}');

INSERT INTO windows(kind, id, data) VALUES
  ('reserved', 'r-1', '{"id":"r-1","title":"保留","days":[1,2,3,4,5,6,7],"start":"09:00","end":"24:00","enabled":true}'),
  ('signin', 's-1', '{"id":"s-1","title":"早签到","days":[1,2,3,4,5],"start":"07:20","end":"07:50","enabled":true}');

INSERT INTO signin_log(date, window_id, ok, data) VALUES
  ('2026-12-01', 's-1', 1, '{"date":"2026-12-01","windowId":"s-1","ok":true}');

INSERT INTO rules(id, enabled, data) VALUES
  ('rule-1', 1, '{"id":"rule-1","name":"旧规则","enabled":true}');

INSERT INTO events(at, kind, data) VALUES
  ('2026-12-01T10:00:00', 'task_created', '{"id":"task-1"}'),
  ('2026-12-01T10:05:00', 'lease_acquired', '{"id":"lease-1"}'),
  ('2026-12-01T10:10:00', 'task_done', '{"id":"task-1"}');
