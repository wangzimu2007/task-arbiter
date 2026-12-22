package api

import (
	"net/http"
)

// ServeLocalModelsUI 提供本地模型管理 Web UI（只读页面 + 调本机 API）。
// 桌面端可把该 URL 放进内嵌浏览器/快捷入口；它不是 Wails 主界面的一部分。
func (s *Server) ServeLocalModelsUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(localModelsUIHTML))
}

const localModelsUIHTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>本地模型管理</title>
<style>
body{font-family:system-ui,"Microsoft YaHei",sans-serif;background:#f6f7f9;color:#1f2937;margin:0;padding:18px}
h1{font-size:20px;margin:0 0 12px}.card{background:#fff;border:1px solid #e5e7eb;border-radius:10px;padding:14px;margin-bottom:12px}
table{width:100%;border-collapse:collapse;font-size:13px}th,td{text-align:left;padding:6px;border-bottom:1px solid #eee}
th{color:#6b7280;font-weight:600}button{border:1px solid #d1d5db;background:#fff;border-radius:6px;padding:5px 10px;cursor:pointer;margin:2px}
button.primary{background:#2563eb;color:#fff;border-color:#2563eb}button.danger{color:#b91c1c;border-color:#fca5a5}
input,select{padding:5px 8px;border:1px solid #d1d5db;border-radius:6px;margin:2px}
  pre{background:#111827;color:#d1fae5;padding:10px;border-radius:8px;overflow:auto;font-size:12px;max-height:220px}
  #gpu{white-space:pre-wrap;overflow-wrap:anywhere}
.muted{color:#6b7280;font-size:12px}.row{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
</style></head><body>
<h1>本地模型管理</h1>
<div class="card"><div class="row">
<button onclick="loadModels()">刷新清单</button>
<button onclick="loadHolders()">刷新持有者</button>
<button onclick="loadGPU()">GPU 进程显存（best-effort）</button>
</div><div class="muted" id="status">就绪</div></div>
<div class="card"><table><thead><tr><th>模型</th><th>档位</th><th>独占</th><th>VRAM</th><th>上下文</th><th>操作</th></tr></thead><tbody id="models"></tbody></table></div>
<div class="card"><h3>预检 / 收养 / 启动</h3><div class="row">
<select id="model"></select>
<input id="ctx" placeholder="上下文（如 262k）">
<input id="grant" placeholder="grant id（启动必填）" style="min-width:240px">
<button class="primary" onclick="preflight()">预检</button>
<button onclick="adopt()">收养</button>
<button onclick="startModel()">grant 启动</button>
<button class="danger" onclick="stopModel()">停止/释放</button>
</div><pre id="out">等待操作</pre></div>
<div class="card"><h3>持有者</h3><pre id="holders">无</pre></div>
<div class="card"><h3>GPU 进程显存（WDDM best-effort；Local Usage 优先）</h3><pre id="gpu">点击上方按钮读取</pre>
<div class="muted">Local Usage = 本地段进程计数，优先参考（不保证所有驱动下精确等于物理驻留）；Dedicated Usage = WDDM 每进程预约/记账原值，可能虚高且不可相加，不能当物理占用或可释放显存；Shared Usage = 系统内存共享/原计数，不是 dedicated VRAM。整卡实际用量看 nvidia-smi memory.used，可申请余量看 memory.free。缺项显示未知，真实 0 保留；仅用于进程归因，不是 nvidia-smi 账本，也不能强制关闭 sysmem fallback。</div></div>
<script>
const API = location.origin;
async function call(path, opt) {
  const r = await fetch(API + path, opt || {});
  const text = await r.text();
  let j; try { j = JSON.parse(text); } catch { j = { raw: text }; }
  if (!r.ok) throw new Error(JSON.stringify(j));
  return j;
}
function setOut(v) { document.getElementById('out').textContent = typeof v === 'string' ? v : JSON.stringify(v, null, 2); }
function setStatus(s) { document.getElementById('status').textContent = s; }
async function loadModels() {
  setStatus('加载清单…');
  const j = await call('/api/local-models');
  const sel = document.getElementById('model'); sel.innerHTML = '';
  const tb = document.getElementById('models'); tb.innerHTML = '';
  (j.models || []).forEach(m => {
    const o = document.createElement('option'); o.value = m.id; o.textContent = m.id + '（' + m.displayName + '）'; sel.appendChild(o);
    const tr = document.createElement('tr');
    tr.innerHTML = '<td>' + m.id + '</td><td>' + m.class + '</td><td>' + (m.exclusiveGpu ? '是' : '否') + '</td><td>' + m.vramPeakGB + ' GB</td><td>' + (m.contexts || []).map(c => c.name).join(' / ') + '</td><td></td>';
    const b = document.createElement('button'); b.textContent = '预检'; b.onclick = () => { sel.value = m.id; preflight(); }; tr.lastElementChild.appendChild(b); tb.appendChild(tr);
  });
  setStatus('清单 ' + (j.models || []).length + ' 条');
}
function selected() { return document.getElementById('model').value; }
async function preflight() {
  try { setOut(await call('/api/local-models/preflight', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({model:selected(), context:document.getElementById('ctx').value})})); setStatus('预检完成'); } catch(e) { setOut(String(e)); setStatus('预检失败'); }
}
async function adopt() {
  try { setOut(await call('/api/local-models/adopt', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({model:selected(), context:document.getElementById('ctx').value})})); setStatus('已收养'); loadHolders(); } catch(e) { setOut(String(e)); setStatus('收养失败'); }
}
async function startModel() {
  try { setOut(await call('/api/local-models/start', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({model:selected(), context:document.getElementById('ctx').value, grantId:document.getElementById('grant').value})})); setStatus('已发起启动'); loadHolders(); } catch(e) { setOut(String(e)); setStatus('启动失败'); }
}
async function stopModel() {
  try { setOut(await call('/api/local-models/stop', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({model:selected(), stopProcess:true})})); setStatus('已停止/释放'); loadHolders(); } catch(e) { setOut(String(e)); setStatus('停止失败'); }
}
async function loadHolders() {
  try {
    const st = await call('/api/state');
    const tasks = {}; (st.tasks || []).forEach(t => tasks[t.id] = t);
    const rows = (st.leases || []).filter(l => { const t=tasks[l.taskId]; return t && t.batchId && t.batchId.startsWith('local-model:'); }).map(l => { const t=tasks[l.taskId]; return {model:t.batchId.replace('local-model:',''), taskId:t.id, leaseId:l.id, status:t.status, expiresAt:l.expiresAt}; });
    document.getElementById('holders').textContent = rows.length ? JSON.stringify(rows, null, 2) : '无';
  } catch(e) { document.getElementById('holders').textContent = String(e); }
}
    async function loadGPU() {
      try {
        const j = await call('/api/local-models/gpu-processes');
        if (!j || j.ok !== true || !Array.isArray(j.processes)) {
          document.getElementById('gpu').textContent = '采样失败：接口返回结构无效，未显示样本。';
          return;
        }
        const num = v => (typeof v === 'number' && Number.isFinite(v) && v >= 0) ? v : null;
        const rows = j.processes.map((p, idx) => ({
          p, idx, local: num(p.localMiB),
          ded: num(p.dedicatedUsageMiB ?? p.dedicatedMiB ?? p.dedicatedCommittedMiB)
        }));
        rows.sort((a, b) => {
          const al = a.local !== null ? 1 : 0, bl = b.local !== null ? 1 : 0;
          if (al !== bl) return bl - al;
          if (a.local !== null && b.local !== null && a.local !== b.local) return b.local - a.local;
          const ad = a.ded !== null ? 1 : 0, bd = b.ded !== null ? 1 : 0;
          if (ad !== bd) return bd - ad;
          if (a.ded !== null && b.ded !== null && a.ded !== b.ded) return b.ded - a.ded;
          const ap = Number(a.p.pid), bp = Number(b.p.pid);
          if (Number.isFinite(ap) && Number.isFinite(bp) && ap !== bp) return ap - bp;
          return a.idx - b.idx;
        });
        const lines = [];
        if (j.note) lines.push(j.note);
        if (j.partial) lines.push('部分计数器不可用、样本无效或实例不全：缺项显示“未知”，不完整指标旁标“部分”（可用小计，不是完整值）。');
          if (rows.length && rows.every(r => r.local === null)) lines.push('Local 不可用：当前按 Dedicated Usage 记账原值（可能虚高）排序，不能当实际占用或可释放显存。');
        if (j.commitWarning) lines.push('警告：' + j.commitWarning);
        if (!rows.length) {
          lines.push('空列表：本次成功采样未返回 GPU 进程记录（不代表零占用）。');
        }
        rows.forEach(r => {
          const p = r.p;
          const local = r.local === null ? '未知' : r.local + ' MiB';
          const ded = r.ded === null ? '未知' : r.ded + ' MiB';
          const shared = num(p.sharedMiB) === null ? '未知' : p.sharedMiB + ' MiB';
          const mark = s => s === 'partial' ? '（部分）' : '';
            lines.push((p.process || '?') + ' (pid ' + p.pid + ')  Local（本地段实际驻留参考） ' + local + mark(p.localStatus) +
              '  |  Dedicated Usage（WDDM 记账原值，可能虚高，不计入合计） ' + ded + mark(p.dedicatedUsageStatus) +
            '  |  Shared ' + shared + mark(p.sharedStatus));
        });
        document.getElementById('gpu').textContent = lines.join('\n');
      } catch(e) { document.getElementById('gpu').textContent = '采样失败：' + String(e); }
    }
loadModels(); loadHolders();
</script></body></html>`
