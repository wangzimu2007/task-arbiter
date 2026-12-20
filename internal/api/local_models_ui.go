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
  <div class="card"><h3>GPU 进程显存（WDDM best-effort；按 Local 实际驻留排序）</h3><pre id="gpu">点击上方按钮读取</pre>
  <div class="muted">注意：Local = 实际驻留（主口径）；Dedicated commit = WDDM 预约量，可能超过整卡，不是实占；Shared = 共享系统内存。不是 nvidia-smi 账本；不能强制关闭 sysmem fallback。</div></div>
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
      const rows = Array.isArray(j.processes) ? j.processes.slice() : [];
      rows.sort((a, b) => (Number(b.localMiB) || 0) - (Number(a.localMiB) || 0)
        || (Number(b.dedicatedCommittedMiB ?? b.dedicatedMiB) || 0) - (Number(a.dedicatedCommittedMiB ?? a.dedicatedMiB) || 0));
      const lines = [];
      if (j.note) lines.push(j.note);
      if (j.commitWarning) lines.push('警告：' + j.commitWarning);
      if (!rows.length) lines.push('没有返回进程记录。');
      rows.forEach(p => {
        const commit = p.dedicatedCommittedMiB ?? p.dedicatedMiB ?? '?';
        lines.push((p.process || '?') + ' (pid ' + p.pid + ')  Local ' + (p.localMiB ?? '?') + ' MiB  |  Dedicated commit ' + commit + ' MiB  |  Shared ' + (p.sharedMiB ?? '?') + ' MiB');
      });
      document.getElementById('gpu').textContent = lines.join('\n');
    } catch(e) { document.getElementById('gpu').textContent = String(e); }
  }
loadModels(); loadHolders();
</script></body></html>`
