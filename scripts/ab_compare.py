"""A/B 对拍（全链路版）：同一套操作，v1（进程内，临时 state）vs v2（临时库），比对响应。

安全：绝不碰生产 8787 的 state —— v1 用和它自己 pytest 相同的进程内起法。

用法：python scripts/ab_compare.py
退出码：0 全部一致；1 有差异
"""
import importlib.util
import json
import os
import pathlib
import re
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
import datetime

# ---- T49 多 GPU 按卡分配：契约归一化范围（**只**忽略有意扩展的卡字段）----
#
# v1 没有多卡资源模型：它的 resources/usage 里只有聚合的 "gpu"。v2 在「多卡机器 /
# 只有核显」时会有意扩展出 gpu:1 / gpu:2 … / igpu 卡键，并新增 gpuCards / vramCards
# 字段（详见 docs/GPU-CARDS.md）。所以对拍时**只**把这些卡键和卡字段归一化忽略；
# 其它键照常比较，不得借机放宽契约。单卡机器 / -probe fake（设备层禁用）时 v2 不会
# 新增任何卡键，两个归一化函数等价于恒等变换。
GPU_CARD_KEY_RE = re.compile(r"^(gpu:\d+|igpu(:\d+)?)$")
GPU_CARD_EXTRA_STATE_KEYS = ("gpuCards",)


def norm_resource_keys(mapping):
    """去掉 per-card 资源键（gpu:N / igpu），保留 v1 也有的聚合键。"""
    if not isinstance(mapping, dict):
        return {}
    return {k: v for k, v in mapping.items() if not GPU_CARD_KEY_RE.match(k)}


def norm_usage(mapping):
    """usage 归一化：丢卡键 + 丢 0 值。

    0 值这条不是 T49 引入的：v1 的 usage 会用「全部资源模板」把没占用的资源写成 0
    （gpu: 0、network: 0），v2 只列真正占用的键——这是 v2 迁移以来就存在的表示差异，
    以前 A/B 没比较 usage 所以没暴露。T49 把 usage 纳入比较后，必须把「0 = 没占用」
    与「键不存在」视为同一语义，否则会为了对拍去改 v2 的既有响应形状（超范围）。
    卡键（gpu:N / igpu）的忽略理由同上：v1 没有多卡模型。
    """
    if not isinstance(mapping, dict):
        return {}
    return {k: v for k, v in norm_resource_keys(mapping).items() if v}


def norm_card_field(mapping):
    """去掉 v2 有意新增的卡字段（gpuCards / vramCards），其余字段原样保留。"""
    if not isinstance(mapping, dict):
        return mapping
    return {k: v for k, v in mapping.items() if k not in GPU_CARD_EXTRA_STATE_KEYS}


def canon_numbers(value):
    """把数字统一成 float 再比较。

    为什么需要：v1 是 Python，json.dumps(5.0) 输出 "5.0"；v2 是 Go，
    encoding/json 对 float64(5) 输出 "5"。两边 parse 回来一个是 float、一个是 int，
    Python 里 5 == 5.0 为 True，但 json.dumps 的结果不同——直接比字符串会假红。
    这里把 bool 以外的 int/float 统一成 float（并 round 掉浮点尾差），
    只比较「数值是否相等」，不比较「JSON 里写成整数还是小数」。
    """
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return float(round(value, 6))
    if isinstance(value, dict):
        return {k: canon_numbers(v) for k, v in value.items()}
    if isinstance(value, list):
        return [canon_numbers(v) for v in value]
    return value


def stable_json(value):
    """把归一化后的结构压成稳定字符串（dict 顺序不影响比较）。"""
    return json.dumps(canon_numbers(value), sort_keys=True, ensure_ascii=False)


# ---- T82：恢复令牌端点逐字段对照（审计 P0 加强）----
#
# 原来的 norm 对 /api/debts/due 只比 len(due)、对 /api/state 只比 len(debts)，
# 于是「due 元素丢了 v1 的 id/snapshot」「state.debts 丢了 repayable 三字段」
# 这类契约回退在 46/0 里完全看不见。这里改成：
#   1) v1 契约字段逐字段比对（不再是 len）；
#   2) v2 侧单独断言「v1 字段必须还在 + v2 新字段必须还在」，谁删字段立刻红。
# 无法逐字节比较的只有随机 id 与时间戳：按出现顺序归一成 <id:N> / <time>。

# v1 POST /api/debts 建出来的原始 debt 对象键集（server.py:1538-1558）。
V1_DEBT_KEYS = ("id", "holder", "holderName", "chain", "resource", "snapshot",
                "state", "createdAt", "staleAfterMin", "repayRequested", "tries")
V1_DEBT_RESOURCE_KEYS = ("kind", "amountGB", "backend", "model", "port", "label")
# v1 GET /api/debts 的 check[id] 键集（注意是 hint，不是 repayHint）。
V1_DEBT_CHECK_KEYS = ("repayable", "hint", "freeRealGB")
# v1 GET /api/debts/due 的元素键集（server.py:1077-1078）。
V1_DUE_KEYS = ("id", "resource", "snapshot", "hint")
# v2 在 due 元素上额外保留的新字段（只增，不替换 v1 字段）。
V2_DUE_KEYS = ("debt", "freeRealGB")
# v1 GET /api/state 的 debts[] 读时计算字段（server.py:900-906）。
V1_STATE_DEBT_KEYS = ("repayable", "repayHint", "freeRealGB")

# v1 ledger 的契约键集（GET /api/debts 的 ledger 与 /api/state 同源）。
# v2 的 ledger 允许有额外键（cpu 的新指标、vramCards 等只增字段），这里只挑 v1 键比。
V1_LEDGER_SECTIONS = {
    "vram": ("totalGB", "usedGB", "reservedGB", "freeNowGB", "freeRealGB",
             "utilPct", "ok", "degraded", "error"),
    "ram": ("totalGB", "usedGB", "reservedGB", "freeNowGB", "freeRealGB",
            "loadPct", "ok", "degraded", "error"),
    "cpu": ("ok", "utilPct"),
    "foreground": ("ok", "detected", "busy"),
}

DYNAMIC_ID_RE = re.compile(r"^[a-z]+-[0-9a-f]{6,12}$")
TIMESTAMP_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?$")


def canon_dynamic(value, ids=None):
    """把随机 id 与时间戳归一化（其余值原样保留）。"""
    if ids is None:
        ids = {}
    if isinstance(value, dict):
        out = {}
        for key, val in value.items():
            nkey = ids.setdefault(key, "<id:%d>" % len(ids)) if (
                isinstance(key, str) and DYNAMIC_ID_RE.match(key)) else key
            out[nkey] = canon_dynamic(val, ids)
        return out
    if isinstance(value, list):
        return [canon_dynamic(item, ids) for item in value]
    if isinstance(value, str):
        if DYNAMIC_ID_RE.match(value):
            return ids.setdefault(value, "<id:%d>" % len(ids))
        if TIMESTAMP_RE.match(value):
            return "<time>"
    return value


def canon_ledger(ledger):
    """按 v1 契约键集挑 ledger 字段（v2 的只增字段不参与比较）。"""
    if not isinstance(ledger, dict):
        return {"<not-dict>": str(ledger)[:40]}
    out = {}
    for section, keys in V1_LEDGER_SECTIONS.items():
        src = ledger.get(section) or {}
        picked = {}
        for key in keys:
            picked[key] = src.get(key, "<missing>")
        out[section] = picked
    out["openDebts"] = ledger.get("openDebts", "<missing>")
    return out


def canon_debt_list(body):
    """GET /api/debts：完整 v1 形状 {debts, ledger, check} 的逐字段规范化。"""
    ids = {}
    debts = [canon_dynamic(d, ids) for d in (body.get("debts") or [])]
    check_src = body.get("check")
    if not isinstance(check_src, dict):
        check = "<missing>"
    else:
        check = {}
        for debt_id, val in check_src.items():
            key = ids.setdefault(debt_id, "<id:%d>" % len(ids)) if (
                isinstance(debt_id, str) and DYNAMIC_ID_RE.match(debt_id)) else debt_id
            entry = {}
            for field in V1_DEBT_CHECK_KEYS:
                entry[field] = (val or {}).get(field, "<missing>") if isinstance(val, dict) else val
            check[key] = entry
    return {"debts": debts, "check": check, "ledger": canon_ledger(body.get("ledger"))}


def canon_due(body):
    """GET /api/debts/due：只比 v1 元素字段（id/resource/snapshot/hint）+ v1 ledger。"""
    ids = {}
    due = []
    for item in (body.get("due") or []):
        picked = {}
        for field in V1_DUE_KEYS:
            val = item.get(field, "<missing>")
            if field in ("id", "snapshot"):
                val = canon_dynamic(val, ids)
            picked[field] = val
        due.append(picked)
    return {"due": due, "ledger": canon_ledger(body.get("ledger"))}


def v2_contract_problems(path, method, body):
    """v2 侧的单边契约断言：v1 字段必须还在、v2 新字段必须还在。

    这些不该两边都成立（v1 没有 v2 新字段），所以不放进 norm 的相等比较，
    而是只对 v2 响应跑；返回非空即判差异（谁删字段立刻红）。
    """
    problems = []
    if not isinstance(body, dict):
        return problems
    if path == "/api/debts" and method == "GET":
        if set(body) != {"debts", "ledger", "check"}:
            problems.append("GET /api/debts 顶层键应为 debts/ledger/check，实际 %s" % sorted(body))
        check = body.get("check") or {}
        for i, d in enumerate(body.get("debts") or []):
            if not isinstance(d, dict):
                problems.append("debts[%d] 不是对象" % i)
                continue
            missing = [k for k in V1_DEBT_KEYS if k not in d]
            if missing:
                problems.append("debts[%d] 缺 v1 字段 %s" % (i, missing))
            resource = d.get("resource") or {}
            missing = [k for k in V1_DEBT_RESOURCE_KEYS if k not in resource]
            if missing:
                problems.append("debts[%d].resource 缺 v1 字段 %s" % (i, missing))
            if d.get("id") not in check:
                problems.append("check 里没有 debts[%d].id" % i)
        for debt_id, entry in check.items():
            if not isinstance(entry, dict) or set(entry) != set(V1_DEBT_CHECK_KEYS):
                problems.append("check[%s] 键集应为 %s，实际 %s" % (
                    debt_id, list(V1_DEBT_CHECK_KEYS), sorted(entry or {})))
    elif path == "/api/debts/due":
        for i, item in enumerate(body.get("due") or []):
            if not isinstance(item, dict):
                problems.append("due[%d] 不是对象" % i)
                continue
            missing = [k for k in V1_DUE_KEYS if k not in item]
            if missing:
                problems.append("due[%d] 缺 v1 字段 %s" % (i, missing))
            missing = [k for k in V2_DUE_KEYS if k not in item]
            if missing:
                problems.append("due[%d] 缺 v2 字段 %s" % (i, missing))
            free_real = item.get("freeRealGB")
            if isinstance(free_real, bool) or not isinstance(free_real, (int, float)):
                problems.append("due[%d].freeRealGB 应是数字/null：%r" % (i, free_real))
            debt = item.get("debt") or {}
            if debt.get("id") != item.get("id"):
                problems.append("due[%d].debt.id 与 id 不一致" % i)
    elif path == "/api/state":
        for i, d in enumerate(body.get("debts") or []):
            if not isinstance(d, dict):
                problems.append("state.debts[%d] 不是对象" % i)
                continue
            missing = [k for k in V1_STATE_DEBT_KEYS if k not in d]
            if missing:
                problems.append("state.debts[%d] 缺 v1 计算字段 %s" % (i, missing))
            missing = [k for k in ("id", "snapshot") if k not in d]
            if missing:
                problems.append("state.debts[%d] 缺 v1 原始字段 %s" % (i, missing))
    return problems



def _resolve_v1_root():
    """v1 根目录：ARBITER_V1_DIR 环境变量 > 常见候选（必须含 server.py）> None。"""
    env = os.environ.get("ARBITER_V1_DIR")
    if env:
        return pathlib.Path(env).expanduser()
    candidates = [
        pathlib.Path(r"D:\AI\task-arbiter-v1-archive-20261203"),  # HARDCODE-OK: v1 归档，可用 ARBITER_V1_DIR 覆盖
        pathlib.Path(r"D:\AI\task-arbiter"),  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
        pathlib.Path(r"C:\AI\task-arbiter"),  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
        pathlib.Path(os.path.expanduser("~")) / "task-arbiter",
    ]
    for candidate in candidates:
        if (candidate / "server.py").is_file():
            return candidate
    return None


def _resolve_v2_exe():
    """v2 可执行文件：ARBITER_V2_EXE > 仓库 bin\\arbiter.exe（脚本在 scripts\\ 下）。"""
    env = os.environ.get("ARBITER_V2_EXE")
    if env:
        return pathlib.Path(env).expanduser()
    return pathlib.Path(__file__).resolve().parent.parent / "bin" / "arbiter.exe"


V1_ROOT = _resolve_v1_root()
# 默认取仓库 bin\arbiter.exe，允许用 ARBITER_V2_EXE 指向**刚构建**的二进制——
# 否则 build 过期的 bin\arbiter.exe 会让 AB 只验证旧代码（2026-12-01 发现）。
V2_EXE = _resolve_v2_exe()


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def call(base, method, path, body=None, headers=None):
    data = json.dumps(body).encode() if body is not None else None
    request_headers = {"Content-Type": "application/json"}
    if headers:
        request_headers.update(headers)
    req = urllib.request.Request(base + path, data=data, method=method,
                                 headers=request_headers)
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
    tomorrow = datetime.date.today() + datetime.timedelta(days=1)
    return {
        "schemaVersion": 1,
        "settings": {"termStart": "2026-08-24", "defaultBufferBefore": 10, "defaultBufferAfter": 30},
        "resources": {"gpu": {"capacity": 1}, "cpu": {"capacity": 2},
                      "foreground": {"capacity": 1}, "network": {"capacity": 1}},
        "calendar": [],
        "reserved": [{"id": "r-away", "title": "明天", "days": [tomorrow.isoweekday()],
                      "start": "00:00", "end": "24:00", "enabled": True}],
        "signinWindows": [], "registry": [], "protected": [],
        "tasks": [], "leases": [], "debts": [],
    }


def start_v1(tmp, port):
    spec = importlib.util.spec_from_file_location("v1_server", V1_ROOT / "server.py")
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    m.DATA_DIR = tmp
    m.STATE_FILE = tmp / "state.json"
    m.STATE_FILE.write_text(json.dumps(initial_state(), ensure_ascii=False), encoding="utf-8")
    m.probe_gpu = lambda: {"ok": True, "totalGB": 24.0, "usedGB": 4.0, "utilPct": 5}
    m.probe_ram = lambda: {"ok": True, "totalGB": 64.0, "freeGB": 48.0, "loadPct": 20}
    m.probe_cpu = lambda: {"ok": True, "utilPct": 10}
    m.probe_foreground = lambda: {"ok": True, "detected": [], "busy": False}
    httpd = m.ThreadingHTTPServer(("127.0.0.1", port), m.Handler)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    return httpd


def _read_desktop_cap(local_appdata, timeout_s=5.0):
    """读 v2 写出的桌面 capability（T22 加固：敏感操作要带 X-Arbiter-Desktop-Cap）。

    start_v2 里 PROGRAMDATA 被清空、LOCALAPPDATA 指到临时目录，所以 capability
    落在 <local_appdata>\\arbiter\\desktop-cap.txt。服务启动时生成，健康检查通过后
    通常已就绪；这里留几秒重试吸收文件落盘延迟。
    """
    path = local_appdata / "arbiter" / "desktop-cap.txt"
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        try:
            value = path.read_text(encoding="utf-8").strip()
            if value:
                return value
        except OSError:
            pass
        time.sleep(0.1)
    return ""


def start_v2(tmp, port):
    state_file = tmp / "v2-state.json"
    state_file.write_text(json.dumps(initial_state(), ensure_ascii=False), encoding="utf-8")
    # 隔离落点：v2 的公布文件优先写 %PROGRAMDATA%\arbiter，跑对拍不该污染机器级目录
    # （收紧 ACL 后普通用户还删不掉）。LOCALAPPDATA 也指到临时目录。
    local_appdata = tmp / "localappdata"
    local_appdata.mkdir(exist_ok=True)
    child_env = dict(os.environ)
    child_env["PROGRAMDATA"] = ""
    child_env["LOCALAPPDATA"] = str(local_appdata)
    # T22 身份层（P1）：A/B 的 v2 子进程由本脚本直接发 HTTP，不是桌面端 exe，
    # 「调用方进程路径+哈希」身份校验必然不通过（敏感步骤会被 403）。这是**仅测试
    # 环境**用的逃生开关：服务启动时读它，只跳过进程身份、cap 仍然必须正确。
    # 生产服务绝不设置这个环境变量（docs/API-v1.md 有说明）。
    child_env["ARBITER_ALLOW_UNVERIFIED_DESKTOP"] = "1"
    # 事故防线：对拍实例绝不真发通知（notify-channels.json 若存在生产渠道会被读到）。
    child_env["ARBITER_NOTIFY_DISABLED"] = "1"
    proc = subprocess.Popen(
        [str(V2_EXE), "serve", "-addr", f"127.0.0.1:{port}", "-db", str(tmp / "v2.db"),
         "-import", str(state_file), "-probe", "fake"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=child_env, cwd=str(tmp))
    for _ in range(60):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/api/health", timeout=1)
            break
        except Exception:
            time.sleep(0.2)
    # 默认 AI 访问模式已改成 readonly（安全默认，2026-12-01）：本对拍比的是 v1 业务契约，
    # 不是访问控制差异，所以先用桌面端标记把 v2 置成 readwrite（v1 没有这个开关，不受影响）。
    # T22 加固：settings 写是敏感操作，伪造 X-Arbiter-Client: desktop 不再够用，
    # 还要带服务启动时生成的 capability（桌面端/脚本从 ProgramData 或 LOCALAPPDATA 读）。
    cap = _read_desktop_cap(local_appdata)
    if not cap:
        print("警告：读不到 v2 desktop-cap.txt，settings 初始化可能被 403 拦（对拍会偏）")
    headers = {"Content-Type": "application/json", "X-Arbiter-Client": "desktop"}
    if cap:
        headers["X-Arbiter-Desktop-Cap"] = cap
    req = urllib.request.Request(
        f"http://127.0.0.1:{port}/api/settings",
        data=json.dumps({"aiAccessMode": "readwrite"}).encode(),
        method="POST",
        headers=headers,
    )
    resp = urllib.request.urlopen(req, timeout=5).read()
    if b'"ok":true' not in resp:
        print(f"警告：v2 settings 初始化返回 {resp[:200]!r}（对拍会偏）")
    # A/B 的 v2 侧必须带同一套桌面身份头；否则 v2 的 S1 安全规则会忽略
    # manual:true（v1 无身份层，不会忽略），造成“预期红”。测试实例已设置
    # ARBITER_ALLOW_UNVERIFIED_DESKTOP=1，cap 仍是真实值。
    v2_headers = {"X-Arbiter-Client": "desktop"}
    if cap:
        v2_headers["X-Arbiter-Desktop-Cap"] = cap
    return proc, v2_headers


def steps():
    """每步：(名字, 方法, 路径模板, body 构造器/None)。
    路径和 body 里的 {x} 会用各自侧的 id 字典替换。"""
    def task(title, **kw):
        d = {"title": title, "durationMin": 5}
        d.update(kw)
        return d

    return [
        ("建后台A", "POST", "/api/tasks", lambda ids: task("A", resources={"cpu": 1})),
        ("建前台F", "POST", "/api/tasks", lambda ids: task("F", resources={"foreground": 1}, manual=True)),
        ("建游戏G", "POST", "/api/tasks", lambda ids: task("G", kind="game", resources={"gpu": 1}, durationMin=30)),
        ("建签到S", "POST", "/api/tasks", lambda ids: task("S", kind="signin", resources={"cpu": 1})),
        ("申请A", "POST", "/api/acquire", lambda ids: {"id": ids["A"], "ttlMin": 5}),
        ("重复申请A", "POST", "/api/acquire", lambda ids: {"id": ids["A"]}),
        ("续租A", "POST", "/api/renew", lambda ids: {"id": ids["A"], "ttlMin": 30}),
        ("释放A", "POST", "/api/release", lambda ids: {"id": ids["A"]}),
        ("重复释放A", "POST", "/api/release", lambda ids: {"id": ids["A"]}),
        ("申请G(占gpu)", "POST", "/api/acquire", lambda ids: {"id": ids["G"]}),
        ("申请S(签到不拦)", "POST", "/api/acquire", lambda ids: {"id": ids["S"]}),
        ("加保留段(现在)", "POST", "/api/reserved",
         lambda ids: {"title": "现在保留", "days": [datetime.date.today().isoweekday()],
                      "start": "00:00", "end": "24:00"}),
        ("保留时段申请F(手动放行)", "POST", "/api/acquire", lambda ids: {"id": ids["F"]}),
        ("建后台B", "POST", "/api/tasks", lambda ids: task("B", resources={"cpu": 1})),
        ("保留时段申请B(应拦)", "POST", "/api/acquire", lambda ids: {"id": ids["B"]}),
        ("加签到窗口(现在)", "POST", "/api/signin",
         lambda ids: {"title": "窗口", "days": [datetime.date.today().isoweekday()],
                      "start": "00:00", "end": "24:00"}),
        ("建前台F2", "POST", "/api/tasks", lambda ids: task("F2", resources={"foreground": 1}, manual=True)),
        ("签到窗口申请F2(应拦)", "POST", "/api/acquire", lambda ids: {"id": ids["F2"]}),
        ("建大令牌", "POST", "/api/debts",
         lambda ids: {"resource": {"kind": "vram", "amountGB": 30}}),
        ("建gpu任务X", "POST", "/api/tasks", lambda ids: task("X", resources={"gpu": 1})),
        ("释放G", "POST", "/api/release", lambda ids: {"id": ids["G"]}),
        ("申请X(显存被令牌吃掉)", "POST", "/api/acquire", lambda ids: {"id": ids["X"]}),
        ("令牌销账", "POST", "/api/debts/done", lambda ids: {"id": ids["debt"], "ok": True}),
        # 签到完成标记
        ("标记签到完成", "POST", "/api/signin/done", lambda ids: {}),
        ("完成后再申请F2", "POST", "/api/acquire", lambda ids: {"id": ids["F2"]}),
        ("重置签到", "POST", "/api/signin/reset", lambda ids: {}),
        ("重置后申请F2", "POST", "/api/acquire", lambda ids: {"id": ids["F2"]}),
        # 令牌还原
        ("建5GB令牌", "POST", "/api/debts",
         lambda ids: {"resource": {"kind": "vram", "amountGB": 5}}),
        # 令牌转手：arbiter 代持 → 任务接手
        ("令牌转手", "POST", "/api/debts/take",
         lambda ids: {"taskId": "task-ab", "taskName": "AB任务"}),
        ("试还", "POST", "/api/debts/repay-start", lambda ids: {"id": ids["debt"]}),
        ("重复试还(幂等)", "POST", "/api/debts/repay-start", lambda ids: {"id": ids["debt"]}),
        ("可还列表", "GET", "/api/debts/due", None),
        ("还原完成", "POST", "/api/debts/done", lambda ids: {"id": ids["debt"], "ok": True}),
        # T82：v1 消费方 _debt.ps1 建令牌时会带 snapshot（后台 executor 自动恢复显存的
        # 唯一依据）；GET /api/debts 必须返回 {debts,ledger,check}。这条令牌留到最后一条
        # /api/state，一并验证 state.debts 的 repayable/repayHint/freeRealGB 三字段。
        ("建快照令牌", "POST", "/api/debts",
         lambda ids: {"holderName": "vram-prep",
                      "resource": {"kind": "vram", "amountGB": 5, "backend": "chat",
                                   "model": "strata:iq3_s", "port": 18081, "label": "聊天"},
                      "snapshot": {"backends": [{"kind": "chat", "model": "strata:iq3_s"}]}}),
        ("令牌列表(GET)", "GET", "/api/debts", None),
        ("可还列表(快照)", "GET", "/api/debts/due", None),
        # 登记表：同名再提交一次（v1 语义是覆盖并追加到末尾）
        ("登记同名更新", "POST", "/api/registry",
         lambda ids: {"name": "Daily-X", "title": "每日X改", "resources": ["cpu"],
                      "durationMin": 15, "priority": "P1"}),
        # 保护名单：match 大小写应原样保留（v1 不转小写）
        ("保护名单大小写", "POST", "/api/protected",
         lambda ids: {"id": "prot-ab-1", "name": "ToDesk2", "match": "ToDesk2"}),
        ("删保护名单2", "POST", "/api/protected/delete", lambda ids: {"id": "prot-ab-1"}),
        # 固定 id 的课表：验证"同 id 更新"两边行为一致（v1 会保留传入的 id）
        ("建固定id课表", "POST", "/api/calendar",
         lambda ids: {"id": "cal-ab-1", "title": "AB课", "days": [2],
                      "start": "09:00", "end": "10:00"}),
        ("同id改时间", "POST", "/api/calendar",
         lambda ids: {"id": "cal-ab-1", "title": "AB课改", "days": [2],
                      "start": "11:00", "end": "12:00"}),
        # 固定 id 的保留段：先建再停用
        ("建固定id保留", "POST", "/api/reserved",
         lambda ids: {"id": "resv-ab-1", "title": "AB保留", "days": [3],
                      "start": "13:00", "end": "14:00"}),
        ("停用该保留段", "POST", "/api/reserved",
         lambda ids: {"id": "resv-ab-1", "title": "AB保留", "days": [3],
                      "start": "13:00", "end": "14:00", "enabled": False}),
        ("可还列表", "GET", "/api/debts/due", None),
        # 课表（不传 weeks，验证两边对"空 weeks"的处理是否一致）
        ("加课表(无weeks)", "POST", "/api/calendar",
         lambda ids: {"title": "课", "days": [datetime.date.today().isoweekday()],
                      "start": "08:00", "end": "09:00"}),
        # 登记表
        ("登记项", "POST", "/api/registry",
         lambda ids: {"name": "Daily-X", "title": "每日X", "resources": ["bogus"],
                      "durationMin": 20, "preapproved": True}),
        ("删除登记", "POST", "/api/registry/delete", lambda ids: {"name": "Daily-X"}),
        ("总览", "GET", "/api/state", None),
        ("空闲槽位", "GET", "/api/free-slots", None),
    ]


def norm(path, body, method=""):
    """只取稳定、可比的字段。"""
    if not isinstance(body, dict):
        return str(body)[:40]
    if "error" in body:
        return "error=" + str(body.get("error"))
    if path == "/api/tasks":
        t = body.get("task") or {}
        return f'status={t.get("status")} reason={t.get("reason")}'
    if path == "/api/acquire":
        return "ok=" + str(body.get("ok"))
    if path == "/api/renew":
        return "renews=" + str((body.get("lease") or {}).get("renews"))
    if path == "/api/release":
        return "ok=" + str(body.get("ok"))
    if path == "/api/debts":
        if method == "GET":
            # T82：GET /api/debts 是 v1 的 {debts,ledger,check}，逐字段比（不再只看 presence）。
            return stable_json(canon_debt_list(body))
        return "state=" + str((body.get("debt") or {}).get("state"))
    if path == "/api/debts/done":
        return "ok=" + str(body.get("ok"))
    if path == "/api/state":
        # ledger.vram 聚合字段（v1 兼容）照常比；ledger.vramCards（T49 只增字段）先归一化掉。
        led = (norm_card_field(body.get("ledger") or {})).get("vram") or {}
        away = body.get("currentAway") or {}
        resv = body.get("currentReserved") or {}
        # T49：resources/usage 里 v2 有意扩展的卡键归一化忽略，其它资源键逐项比较。
        res = norm_resource_keys(body.get("resources"))
        use = norm_usage(body.get("usage"))
        # T82：debts[] 逐字段比（v1 是「原始令牌对象 + repayable/repayHint/freeRealGB」；
        # 只比 len 会掩盖字段丢失）。
        debts_canon = stable_json([canon_dynamic(d) for d in (body.get("debts") or [])])
        return (f'mode={body.get("mode")} tasks={len(body.get("tasks") or [])} '
                f'leases={len(body.get("leases") or [])} debts={debts_canon} '
                f'resv={float(led.get("reservedGB") or 0):.1f} '
                f'away={away.get("title")} resvTitle={resv.get("title")} '
                f'signin={bool(body.get("currentSignin"))} week={body.get("currentWeek")} '
                f'away={len(body.get("awayWindows") or [])} '
                f'pending={len(body.get("pending") or [])} '
                f'expired={len(body.get("expiredLeases") or [])} '
                f'res={stable_json(res)} usage={stable_json(use)}')
    if path == "/api/free-slots":
        return f'mode={body.get("mode")} away={len(body.get("awayWindows") or [])}'
    if path == "/api/signin/done":
        e = body.get("entry") or {}
        return f'ok={e.get("ok")}'
    if path == "/api/signin/reset":
        return "removed=" + str(body.get("removed"))
    if path == "/api/debts/repay-start":
        return f'reused={body.get("reused")} hasLease={bool(body.get("lease"))}'
    if path == "/api/debts/due":
        # T82：逐字段比 v1 元素字段（id/resource/snapshot/hint）与 v1 ledger；
        # 原来只比 len(due)，掩盖了「元素丢了 id/snapshot」的回退。
        return stable_json(canon_due(body))
    if path == "/api/registry":
        e = body.get("entry") or {}
        return "title=%s res=%s prio=%s enabled=%s" % (
            e.get("title"), e.get("resources"), e.get("priority"), e.get("enabled"))
    if path == "/api/protected":
        e = body.get("entry") or {}
        return "id=%s match=%s enabled=%s" % (e.get("id"), e.get("match"), e.get("enabled"))
    if path == "/api/protected/delete":
        return "removed_ok=" + str(body.get("ok"))
    if path == "/api/registry/delete":
        return "removed=" + str(body.get("removed"))
    if path in ("/api/calendar", "/api/reserved"):
        e = body.get("event") or {}
        eid = e.get("id") or ""
        # 随机生成的 id 两边必然不同 → 归一化；固定 id（*-ab-*）仍参与比较
        idpart = eid if "-ab-" in eid else "<generated>"
        return "id=%s title=%s start=%s enabled=%s" % (
            idpart, e.get("title"), e.get("start"), e.get("enabled"))
    if path == "/api/debts/take":
        # v2 额外返回 taken 列表（契约允许只增），比较时只看两边都有的 ok
        return "ok=" + str(body.get("ok"))
    if path == "/api/reserved":
        return "ok=" + str(body.get("ok"))
    if path == "/api/signin":
        return "ok=" + str(body.get("ok"))
    return "ok=" + str(body.get("ok"))


def remember(step_name, body, ids, side):
    """把新建任务的 id、令牌 id 记到该侧字典。"""
    if not isinstance(body, dict):
        return
    t = body.get("task")
    if isinstance(t, dict) and t.get("id"):
        title = t.get("title")
        ids[title] = t["id"]
    d = body.get("debt")
    if isinstance(d, dict) and d.get("id"):
        ids["debt"] = d["id"]


def main():
    if V1_ROOT is None or not (V1_ROOT / "server.py").is_file():
        print("找不到 v1 仓库（需要 server.py）：请设置环境变量 ARBITER_V1_DIR 指向 v1 目录")
        return 1
    if not V2_EXE.exists():
        print(f"缺 v2 可执行文件：{V2_EXE}（先 go build -o bin/arbiter.exe ./cmd/arbiter）")
        return 1
    tmp = pathlib.Path(tempfile.mkdtemp(prefix="ab-"))
    p1, p2 = free_port(), free_port()
    v1 = start_v1(tmp, p1)
    v2, v2_headers = start_v2(tmp, p2)
    bases = {"v1": f"http://127.0.0.1:{p1}", "v2": f"http://127.0.0.1:{p2}"}
    ids = {"v1": {}, "v2": {}}
    rows, diffs = [], 0
    try:
        for name, method, path, make in steps():
            res = {}
            bodies = {}
            for side, base in bases.items():
                body = make(ids[side]) if make else None
                s, b = call(base, method, path, body, v2_headers if side == "v2" else None)
                remember(name, b, ids[side], side)
                bodies[side] = b
                res[side] = (s, norm(path, b, method))
            # T82：v2 侧单边契约断言（v1 字段必须还在 + v2 新字段必须还在），
            # 与 v1/v2 相等比较互补——只比相等的话，「两边一起少了字段」也照样绿。
            v2_problems = v2_contract_problems(path, method, bodies["v2"])
            same = res["v1"] == res["v2"] and not v2_problems
            if not same:
                diffs += 1
            note = "OK" if same else "差异"
            if v2_problems:
                note = "差异(v2 契约: " + "; ".join(v2_problems) + ")"
            rows.append((name, res["v1"][0], res["v2"][0], res["v1"][1], res["v2"][1],
                         note))
    finally:
        v2.terminate()
        try:
            v2.wait(timeout=5)
        except Exception:
            v2.kill()
        v1.shutdown()

    w = max(len(r[0]) for r in rows) + 2
    print(f'{"场景":<{w}}{"v1":>4}{"v2":>4}  {"v1 结果":<44}{"v2 结果":<44}判定')
    for r in rows:
        print(f"{r[0]:<{w}}{r[1]:>4}{r[2]:>4}  {r[3]:<44}{r[4]:<44}{r[5]}")
    print(f"\n共 {len(rows)} 项，差异 {diffs} 项")

    # 写一行汇总，供 build-overnight-report 读取（手动运行也要留痕）
    # 注意：生产 data/logs 已被 ACL 收紧（普通用户只读），此时退回系统临时目录，
    # 不让「统计写不进去」干扰对拍结论。
    try:
        stamp = time.strftime("%Y-%m-%d %H:%M:%S")
        line = f"{stamp} steps={len(rows)} diffs={diffs} result={'OK' if diffs == 0 else 'DIFF'}\n"
        logs = pathlib.Path(__file__).resolve().parent.parent / "logs"
        try:
            logs.mkdir(exist_ok=True)
            with open(logs / "ab-summary.log", "a", encoding="utf-8") as fh:
                fh.write(line)
        except OSError:
            # 项目 logs 只读时优先写用户可写目录，避免汇总散落到 %TEMP%。
            fallback = pathlib.Path(os.environ.get("LOCALAPPDATA", "")) / "arbiter" / "logs" / "ab-summary.log"
            try:
                fallback.parent.mkdir(parents=True, exist_ok=True)
                with open(fallback, "a", encoding="utf-8") as fh:
                    fh.write(line)
                print(f"（logs 目录不可写，汇总写入 {fallback}）")
            except OSError:
                fallback = pathlib.Path(tempfile.gettempdir()) / "arbiter-ab-summary.log"
                with open(fallback, "a", encoding="utf-8") as fh:
                    fh.write(line)
                print(f"（logs 目录不可写，汇总写入 {fallback}）")
    except Exception as exc:  # 统计写不进去不影响对拍结论
        print(f"（汇总写入失败：{exc}）")
    return 0 if diffs == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
