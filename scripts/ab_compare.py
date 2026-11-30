"""A/B 对拍：同一套写操作，分别打 v1（进程内，临时 state）和 v2（临时 DB），比对响应。

为什么这么做：
- 直接对生产 v1 的 8787 发写请求会污染正在服务 13 条计划任务的 state —— 绝不允许。
- v1 的 tests/test_core.py 本来就是「进程内起服务 + 临时 state」，这里沿用同一手法。

用法：
    python scripts/ab_compare.py
退出码：0 = 全部一致；1 = 有差异（打印表格）
"""
import datetime
import importlib.util
import json
import os
import pathlib
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

V1_ROOT = pathlib.Path(r"D:\AI\task-arbiter")
V2_EXE = pathlib.Path(r"E:\task-arbiter-v2\bin\arbiter.exe")


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def call(base, method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + path, data=data, method=method,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            return r.status, json.loads(r.read().decode() or "null")
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {"raw": raw}


def initial_state():
    """两边用同一份初始 state：资源 + 一条不覆盖今天的保留段（让 v1 进入 available）。"""
    tomorrow = datetime.date.today() + datetime.timedelta(days=1)
    return {
        "schemaVersion": 1,
        "settings": {"termStart": "2026-08-24", "defaultBufferBefore": 10, "defaultBufferAfter": 30},
        "resources": {"gpu": {"capacity": 1}, "cpu": {"capacity": 2},
                      "foreground": {"capacity": 1}, "network": {"capacity": 1}},
        "calendar": [],
        "reserved": [{"id": "r-away", "title": "明天", "days": [tomorrow.isoweekday()],
                      "start": "00:00", "end": "24:00", "enabled": True}],
        "signinWindows": [],
        "registry": [], "protected": [], "tasks": [], "leases": [], "debts": [],
    }


def start_v1(tmp: pathlib.Path, port: int):
    spec = importlib.util.spec_from_file_location("v1_server", V1_ROOT / "server.py")
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    m.DATA_DIR = tmp
    m.STATE_FILE = tmp / "state.json"
    m.STATE_FILE.write_text(json.dumps(initial_state(), ensure_ascii=False), encoding="utf-8")
    # 探针固定，避免 GPU 采样影响结果
    m.probe_gpu = lambda: {"ok": True, "totalGB": 24.0, "usedGB": 4.0, "utilPct": 5}
    m.probe_ram = lambda: {"ok": True, "totalGB": 64.0, "freeGB": 48.0, "loadPct": 20}
    m.probe_cpu = lambda: {"ok": True, "utilPct": 10}
    m.probe_foreground = lambda: {"ok": True, "detected": [], "busy": False}
    httpd = m.ThreadingHTTPServer(("127.0.0.1", port), m.Handler)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    return httpd


def start_v2(tmp: pathlib.Path, port: int):
    state_file = tmp / "v2-state.json"
    state_file.write_text(json.dumps(initial_state(), ensure_ascii=False), encoding="utf-8")
    proc = subprocess.Popen(
        [str(V2_EXE), "serve", "-addr", f"127.0.0.1:{port}", "-db", str(tmp / "v2.db"),
         "-import", str(state_file)],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for _ in range(50):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/api/health", timeout=1)
            break
        except Exception:
            time.sleep(0.2)
    return proc


def scenarios():
    """返回 [(名字, 方法, 路径, 请求体)]，按顺序执行。"""
    return [
        ("建后台任务", "POST", "/api/tasks",
         {"title": "后台", "resources": {"cpu": 1}, "durationMin": 5, "kind": "file"}),
        ("非法时长", "POST", "/api/tasks",
         {"title": "x", "resources": {"cpu": 1}, "durationMin": 0}),
        ("课表 24:00", "POST", "/api/calendar",
         {"title": "x", "days": [1], "start": "08:00", "end": "24:00"}),
        ("合法课表", "POST", "/api/calendar",
         {"title": "课", "days": [1], "start": "08:00", "end": "09:00"}),
        ("加保留段（今天）", "POST", "/api/reserved",
         {"title": "现在保留", "days": [datetime.date.today().isoweekday()],
          "start": "00:00", "end": "24:00"}),
        ("保留时段建前台任务", "POST", "/api/tasks",
         {"title": "前台", "resources": {"foreground": 1}, "preapproved": True}),
        ("签到任务", "POST", "/api/tasks",
         {"title": "签到", "kind": "signin", "resources": {"cpu": 1}}),
        ("手动前台任务", "POST", "/api/tasks",
         {"title": "手动", "resources": {"foreground": 1}, "manual": True}),
        ("保护名单", "POST", "/api/protected", {"name": "ToDesk", "match": "ToDesk"}),
        ("默认保护项", "POST", "/api/protected/defaults", None),
        ("让路查询", "GET", "/api/yield?taskId=nope", None),
        ("空闲槽位", "GET", "/api/free-slots", None),
        ("令牌", "POST", "/api/debts", {"resource": {"kind": "vram", "amountGB": 5}}),
        ("总览", "GET", "/api/state", None),
    ]


def summarize(path, body):
    """只取可比较的稳定字段（id/时间戳两边不同，忽略）。"""
    if not isinstance(body, dict):
        return str(body)[:60]
    if path == "/api/tasks":
        t = body.get("task") or {}
        return f'status={t.get("status")} reason={t.get("reason")}'
    if path == "/api/state":
        return (f'mode={body.get("mode")} cal={len(body.get("calendar") or [])} '
                f'resv={len(body.get("reserved") or [])} prot={len(body.get("protected") or [])} '
                f'debts={len(body.get("debts") or [])} vramReserved={float(body.get("ledger",{}).get("vram",{}).get("reservedGB") or 0):.2f}')
    if path == "/api/free-slots":
        return f'mode={body.get("mode")} away={len(body.get("awayWindows") or [])}'
    if path == "/api/yield?taskId=nope":
        return f'yield={body.get("yield")}'
    if path == "/api/protected":
        return f'match={body.get("entry",{}).get("match")}'
    if path == "/api/protected/defaults":
        return f'count={len(body.get("protected") or [])}'
    if path == "/api/debts":
        return f'state={body.get("debt",{}).get("state")}'
    return f'keys={sorted(body)[:3]}'


def main():
    if not V2_EXE.exists():
        print(f"找不到 v2 可执行文件：{V2_EXE}")
        return 1
    tmp = pathlib.Path(tempfile.mkdtemp(prefix="ab-"))
    p1, p2 = free_port(), free_port()
    v1 = start_v1(tmp, p1)
    v2 = start_v2(tmp, p2)
    base1, base2 = f"http://127.0.0.1:{p1}", f"http://127.0.0.1:{p2}"
    rows, diffs = [], 0
    try:
        ids = {}
        for name, method, path, body in scenarios():
            if path == "/api/tasks" and isinstance(body, dict) and "title" in body:
                # 两边各自建自己的任务，用各自的 id
                s1, b1 = call(base1, method, path, body)
                s2, b2 = call(base2, method, path, body)
                if b1 and isinstance(b1, dict) and b1.get("task"):
                    ids.setdefault("v1_" + body["title"], b1["task"]["id"])
                if b2 and isinstance(b2, dict) and b2.get("task"):
                    ids.setdefault("v2_" + body["title"], b2["task"]["id"])
            else:
                s1, b1 = call(base1, method, path, body)
                s2, b2 = call(base2, method, path, body)
            d1, d2 = summarize(path, b1), summarize(path, b2)
            same = (s1 == s2 and d1 == d2)
            if not same:
                diffs += 1
            rows.append((name, s1, s2, d1, d2, "OK" if same else "差异"))

        # 追加：用各自的任务做 acquire
        for title in ("后台", "签到", "手动"):
            tids = {tag: ids.get(f"{tag}_{title}") for tag in ("v1", "v2")}
            s1, b1 = call(base1, "POST", "/api/acquire", {"id": tids["v1"]})
            s2, b2 = call(base2, "POST", "/api/acquire", {"id": tids["v2"]})
            same = s1 == s2 and (b1.get("ok") == b2.get("ok"))
            if not same:
                diffs += 1
            rows.append((f"申请租约·{title}", s1, s2,
                         f'ok={b1.get("ok")} err={b1.get("error")}',
                         f'ok={b2.get("ok")} err={b2.get("error")}',
                         "OK" if same else "差异"))
    finally:
        v2.terminate()
        try:
            v2.wait(timeout=5)
        except Exception:
            v2.kill()
        v1.shutdown()

    w = max(len(r[0]) for r in rows) + 2
    print(f'{"场景":<{w}}{"v1":>5}{"v2":>5}  {"v1 结果":<50}{"v2 结果":<50}判定')
    for r in rows:
        print(f"{r[0]:<{w}}{r[1]:>5}{r[2]:>5}  {r[3]:<50}{r[4]:<50}{r[5]}")
    print(f"\n共 {len(rows)} 项，差异 {diffs} 项")
    return 0 if diffs == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
