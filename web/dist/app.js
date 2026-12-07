const TOKEN_KEY = 'rg_token';
let token = localStorage.getItem(TOKEN_KEY) || '';
let plugins = [];
let streamsCache = [];
let rtspInfo = null;

function $(id) { return document.getElementById(id); }
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }

async function api(path, opts = {}) {
  opts.headers = Object.assign({}, opts.headers, {'X-RG-Token': token});
  if (opts.json !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(opts.json);
    delete opts.json;
  }
  const res = await fetch(path, opts);
  const ct = res.headers.get('content-type') || '';
  const data = ct.includes('json') ? await res.json() : await res.text();
  if (res.status === 401) {
    // 会话只存在内存里，rg 重启后旧 token 就失效了，这里退回登录页而不是弹一堆报错
    lock();
    throw new Error('登录已过期，请重新登录');
  }
  if (!res.ok) throw new Error(data.error || data.message || ('HTTP ' + res.status));
  return data;
}

function showError(el, msg) { el.textContent = msg || ''; }

function login() {
  const u = $('gate-user').value.trim(), p = $('gate-pass').value;
  if (!u || !p) return showError($('gate-error'), '请填写用户名和密码');
  api('/api/login', {method:'POST', json:{username:u, password:p}}).then(d => {
    token = d.token;
    localStorage.setItem(TOKEN_KEY, token);
    enterMain();
  }).catch(e => showError($('gate-error'), e.message));
}

function lock() {
  token = '';
  localStorage.removeItem(TOKEN_KEY);
  $('main').style.display = 'none';
  $('gate').style.display = 'flex';
  $('gate-error').textContent = '';
}

async function enterMain() {
  $('gate').style.display = 'none';
  $('main').style.display = 'block';
  try {
    const ks = await api('/api/key/status');
    // 三种状态：未设置过主密码 / 已设置但本次启动处于锁定 / 已解锁
    if (!ks.initialized) showKeySection('init');
    else if (ks.locked) showKeySection('unlock');
    else $('key-section').style.display = 'none';
  } catch(e) { logoutOnAuthError(e); }
  await loadHealth();
  await loadPlugins();
  await loadStreams();
}

// showKeySection 在登录卡片里展开主密码区域，并切换「设置」与「解锁」两种形态。
function showKeySection(mode) {
  const isInit = mode === 'init';
  $('key-section').style.display = 'block';
  $('btn-key-init').style.display = isInit ? '' : 'none';
  $('btn-key-unlock').style.display = isInit ? 'none' : '';
  $('key-title').textContent = isInit ? '设置凭据主密码' : '解锁凭据库';
  $('key-tip').textContent = isInit
    ? '首次使用需要设置主密码（至少 8 位），用于加密摄像头密码。密码不落盘，丢失后凭据不可恢复。'
    : '服务重启后凭据库会自动上锁，输入之前设置的主密码即可解锁，设备不需要重新导入。';
  const inp = $('key-pass');
  inp.value = '';
  inp.placeholder = isInit ? '设置主密码（至少 8 位）' : '输入主密码';
  $('gate-error').textContent = '';
  $('gate').style.display = 'flex';
  $('gate-sub').textContent = isInit ? '请先设置凭据主密码' : '凭据库已锁定，请输入主密码解锁';
  setTimeout(() => inp.focus(), 50);
}

// keyReady 主密码就绪后收起登录层并刷新数据。
function keyReady() {
  $('key-section').style.display = 'none';
  $('gate').style.display = 'none';
  $('main').style.display = 'block';
  $('gate-sub').textContent = '首次使用请设置管理员账号';
  $('gate-error').textContent = '';
  loadHealth(); loadPlugins(); loadStreams();
  const andmuTab = $('tab-andmu');
  if (andmuTab && andmuTab.classList.contains('active')) loadAndmuStatus();
}

function logoutOnAuthError(e) {
  if (/未登录|401/.test(e.message)) lock();
}

async function loadHealth() {
  try {
    const h = await api('/api/health');
    const el = $('health');
    el.textContent = h.status === 'ok' ? '运行正常' : 'go2rtc 离线';
    el.className = 'health ' + (h.status === 'ok' ? 'ok' : 'bad');
  } catch(e) {}
}

async function keyInit() {
  const p = $('key-pass').value;
  if (p.length < 8) return showError($('gate-error'), '主密码至少 8 位');
  try {
    await api('/api/key/init', {method:'POST', json:{passphrase:p}});
    keyReady();
  } catch(e) { showError($('gate-error'), e.message); }
}
async function keyUnlock() {
  const p = $('key-pass').value;
  if (!p) return showError($('gate-error'), '请输入主密码');
  try {
    await api('/api/key/unlock', {method:'POST', json:{passphrase:p}});
    keyReady();
  } catch(e) { showError($('gate-error'), e.message); }
}

function switchTab(name) {
  document.querySelectorAll('.tab').forEach(t => t.classList.toggle('active', t.dataset.tab === name));
  document.querySelectorAll('.tab-content').forEach(s => s.classList.toggle('active', s.id === 'tab-' + name));
  if (name === 'events') loadEvents();
  if (name === 'logs') loadLogs();
  if (name === 'settings') loadSettings();
  if (name === 'backup') loadBackupFiles();
  if (name === 'andmu') loadAndmuStatus();
}

async function loadAndmuStatus() {
  const el = $('andmu-status');
  if (!el) return;
  try {
    const s = await api('/api/andmu/status');
    el.textContent = JSON.stringify(s, null, 2);
  } catch (e) { el.textContent = '状态读取失败: ' + e.message; }
}

async function importAndmuDevices() {
  const el = $('andmu-import-result');
  const account = $('andmu-account').value.trim();
  const password = $('andmu-password').value;
  if (!account || !password) { el.className = 'result show'; el.textContent = '请输入账号和密码'; return; }
  el.className = 'result show';
  el.textContent = '正在发现账号下的全部设备，请稍候...';
  try {
    const r = await api('/api/andmu/import', {method:'POST', json:{account, password}});
    el.textContent = '发现 ' + r.found + ' 台，新建 ' + r.created + ' 路，跳过 ' + r.skipped + ' 路。\n' +
      '流名称：' + (r.streams || []).join(', ');
    $('andmu-password').value = '';
    await loadStreams();
    await loadAndmuStatus();
  } catch (e) { el.textContent = '导入失败: ' + e.message; }
}

async function loadPlugins() {
  const d = await api('/api/plugins');
  plugins = d.plugins || [];
  const sel = $('f-plugin');
  sel.innerHTML = plugins.map(p => `<option value="${esc(p.type)}">${esc(p.type)} — ${esc(p.go2rtc_source)}</option>`).join('');
  renderFields();
}

function renderFields() {
  const type = $('f-plugin').value;
  const p = plugins.find(x => x.type === type);
  let fields = [];
  try { fields = JSON.parse(p.required_fields || '[]'); } catch(e) {}
  $('f-fields').innerHTML = fields.map(f => {
    const isPwd = /pass|key|secret|token/i.test(f);
    return `<label>${esc(f)}<input type="${isPwd?'password':'text'}" data-field="${esc(f)}" placeholder="${f==='url'?'rtsp://192.168.1.10/stream1':''}"></label>`;
  }).join('');
}

// RTSP 地址：优先给局域网地址（手机/其他电脑能直接拉），密码在界面打码，
// 复制时用完整地址——不带账号密码时 VLC 会因为 401 直接打不开。
function rtspURL(name) {
  const tpl = (rtspInfo && ((rtspInfo.lan_urls && rtspInfo.lan_urls[0]) || rtspInfo.local_url)) || '';
  const port = (rtspInfo && rtspInfo.port) || 8554;
  const full = tpl ? tpl.replace('{name}', name) : `rtsp://127.0.0.1:${port}/${name}`;
  const shown = full.replace(/\/\/([^:\/@]+):[^@\/]*@/, '//$1:****@');
  return {full, shown};
}

function fallbackCopy(text, done) {
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  try { document.execCommand('copy'); done(); }
  catch (e) { alert('复制失败，请手动复制：' + text); }
  document.body.removeChild(ta);
}

function copyURL(btn) {
  const text = btn.getAttribute('data-copy') || '';
  const done = () => {
    const old = btn.textContent;
    btn.textContent = '已复制';
    setTimeout(() => { btn.textContent = old; }, 1200);
  };
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).then(done).catch(() => fallbackCopy(text, done));
  } else {
    fallbackCopy(text, done);
  }
}

async function loadStreams() {
  try {
    const d = await api('/api/streams');
    streamsCache = d.streams || [];
    rtspInfo = d.rtsp || null;
    const statuses = d.statuses || {};
    const body = $('streams-body');
    $('streams-empty').style.display = streamsCache.length ? 'none' : 'block';
    renderRTSPNotice();
    body.innerHTML = streamsCache.map(s => {
      const st = statuses[s.name] || {};
      let badge = '<span class="badge">未知</span>';
      if (st.online) badge = '<span class="badge online">在线</span>';
      else if (st.last_error) badge = '<span class="badge offline">错误</span>';
      else if (Object.keys(statuses).length) badge = '<span class="badge offline">离线</span>';
      const u = rtspURL(s.name);
      const rate = st.rate ? (st.rate/1024).toFixed(1)+' KB/s' : (st.bytes_recv||0)+' B';
      return `<tr>
        <td><strong>${esc(s.name)}</strong>${s.group_id?`<br><span class="muted small">${esc(s.group_id)}</span>`:''}</td>
        <td><code>${esc(s.plugin_type)}</code></td>
        <td>${badge}</td>
        <td><code title="${esc(u.full)}">${esc(u.shown)}</code><br>
            <button class="btn" data-copy="${esc(u.full)}" onclick="copyURL(this)">复制地址</button></td>
        <td>${rate}</td>
        <td>${st.consumers||0}</td>
        <td>
          <button class="btn" onclick="testStream('${esc(s.name)}')">诊断</button>
          <button class="btn" onclick="openPush('${esc(s.name)}')">推流</button>
          <button class="btn" onclick="toggleStream('${esc(s.name)}',${s.enabled})">${s.enabled?'停用':'启用'}</button>
          <button class="btn danger" onclick="deleteStream('${esc(s.name)}')">删除</button>
        </td>
      </tr>`;
    }).join('');
  } catch(e) { logoutOnAuthError(e); }
}

function renderRTSPNotice() {
  const el = $('rtsp-warn');
  if (!el) return;
  const tcp = `<br><strong>播放器必须用 TCP 传输：</strong>go2rtc 的 RTSP 服务不支持 UDP，
    默认设置下 VLC 会先用 UDP 协商并收到 <code>461 Unsupported transport</code>，随后才回退到 TCP。
    如果播放器不会自动回退，请在 VLC 里勾选「输入/编解码器 → RTP over RTSP (TCP)」，
    或用命令行 <code>vlc --rtsp-tcp "地址"</code>。`;
  if (!rtspInfo) { el.style.display = 'none'; return; }
  el.style.display = 'block';
  if (rtspInfo.loopback_only) {
    el.innerHTML = `<strong>RTSP 目前只监听本机（${esc(rtspInfo.bind)}:${esc(rtspInfo.port)}）：</strong>
      同一台电脑上的 VLC 可以用 127.0.0.1 拉流，手机或其他电脑连不上。
      需要局域网/外网订阅时，把 <code>config.json</code> 里的 <code>rtsp_bind</code> 改成
      <code>0.0.0.0</code> 并重启 rg（地址里的账号密码会自动带进「复制地址」的结果）。` + tcp;
  } else {
    el.innerHTML = `<strong>RTSP 监听在 ${esc(rtspInfo.bind)}:${esc(rtspInfo.port)}</strong>，
      局域网内用「复制地址」得到的完整地址即可拉流。` + tcp;
  }
}

function showAddStream() { $('modal').style.display = 'flex'; showError($('modal-error'),''); }
function closeModal() { $('modal').style.display = 'none'; }

async function submitStream() {
  const name = $('f-name').value.trim();
  const plugin = $('f-plugin').value;
  const fields = {};
  document.querySelectorAll('#f-fields [data-field]').forEach(i => fields[i.dataset.field] = i.value);
  const body = {name, plugin_type:plugin, fields, group_id:$('f-group').value.trim(), transcode:$('f-transcode').checked};
  try {
    await api('/api/streams', {method:'POST', json:body});
    closeModal();
    $('f-name').value = '';
    await loadStreams();
  } catch(e) { showError($('modal-error'), e.message); }
}

async function testStream(name) {
  try {
    const d = await api(`/api/streams/${encodeURIComponent(name)}/test`, {method:'POST'});
    alert(`流：${d.stream}\n注册：${d.registered}\n在线：${d.online}\n状态：${d.state||'-'}\n编码：${d.codec||'-'}\n错误：${d.error||'无'}`);
  } catch(e) { alert('诊断失败：' + e.message); }
}
async function toggleStream(name, enabled) {
  try {
    await api(`/api/streams/${encodeURIComponent(name)}`, {method:'PUT', json:{enabled:!enabled}});
    await loadStreams();
  } catch(e) { alert(e.message); }
}
async function deleteStream(name) {
  if (!confirm(`确定删除流 ${name}？此操作不可撤销。`)) return;
  try {
    await api(`/api/streams/${encodeURIComponent(name)}`, {method:'DELETE'});
    await loadStreams();
  } catch(e) { alert(e.message); }
}

// ---- 推流到其他平台（RTMP/RTMPS） ----
let pushStream = '';
let pushTimer = null;
const PUSH_STATE = {
  pushing:    ['已推流', 'online'],
  connecting: ['连接中', 'warn'],
  retrying:   ['重连中', 'warn'],
  error:      ['失败', 'offline'],
  stopped:    ['已停止', '']
};

// 推流地址尾部通常是推流码，列表里打码，避免截图外泄；悬停可看全量
function maskPush(u) {
  const i = u.lastIndexOf('/');
  const scheme = u.indexOf('://');
  if (scheme < 0 || i <= scheme + 2) return u;
  return u.slice(0, i + 1) + '****';
}

async function openPush(name) {
  pushStream = name;
  $('push-stream-name').textContent = '流：' + name;
  $('push-url').value = '';
  showError($('push-error'), '');
  $('push-modal').style.display = 'flex';
  await loadPush();
  clearInterval(pushTimer);
  // 推流状态由后台 goroutine 维护，弹窗开着时轮询刷新
  pushTimer = setInterval(loadPush, 3000);
}

function closePushModal() {
  $('push-modal').style.display = 'none';
  clearInterval(pushTimer);
  pushTimer = null;
  pushStream = '';
}

async function loadPush() {
  if (!pushStream) return;
  try {
    const d = await api(`/api/streams/${encodeURIComponent(pushStream)}/push`);
    renderPush(d.targets || []);
  } catch (e) { showError($('push-error'), e.message); }
}

function renderPush(list) {
  $('push-empty').style.display = list.length ? 'none' : 'block';
  $('push-body').innerHTML = list.map(t => {
    const st = PUSH_STATE[t.state] || [t.state || '未知', ''];
    const err = t.last_error ? `<br><span class="muted small">${esc(t.last_error)}</span>` : '';
    return `<tr>
      <td><code title="${esc(t.url)}">${esc(maskPush(t.url))}</code></td>
      <td><span class="badge ${st[1]}">${st[0]}</span>${err}</td>
      <td>
        <button class="btn" onclick="togglePush(${t.id},${t.enabled})">${t.enabled ? '停止' : '启用'}</button>
        <button class="btn danger" onclick="deletePush(${t.id})">删除</button>
      </td>
    </tr>`;
  }).join('');
}

async function addPush() {
  const url = $('push-url').value.trim();
  if (!url) return showError($('push-error'), '请填写推流地址');
  try {
    await api(`/api/streams/${encodeURIComponent(pushStream)}/push`, {method:'POST', json:{url}});
    $('push-url').value = '';
    showError($('push-error'), '');
    await loadPush();
  } catch (e) { showError($('push-error'), e.message); }
}

async function togglePush(id, enabled) {
  try {
    await api(`/api/push/${id}`, {method:'PUT', json:{enabled:!enabled}});
    await loadPush();
  } catch (e) { showError($('push-error'), e.message); }
}

async function deletePush(id) {
  if (!confirm('删除该推流目标？正在推的流会立即断开。')) return;
  try {
    await api(`/api/push/${id}`, {method:'DELETE'});
    await loadPush();
  } catch (e) { showError($('push-error'), e.message); }
}

async function doExport() {
  const pass = $('export-pass').value;
  const el = $('export-result');
  if (pass.length < 8) { el.className='result show'; el.textContent='归档密码至少 8 位'; return; }
  const q = new URLSearchParams({password:pass,
    include_credentials:$('exp-creds').checked,
    include_events:$('exp-events').checked,
    include_logs:$('exp-logs').checked});
  try {
    const res = await fetch('/api/backup/export?'+q, {headers:{'X-RG-Token':token}});
    if (!res.ok) { const d = await res.json(); throw new Error(d.error||'导出失败'); }
    const blob = await res.blob();
    const cd = res.headers.get('content-disposition')||'';
    const name = (cd.match(/filename="([^"]+)"/)||[])[1] || 'rg-backup.rgbak';
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob); a.download = name; a.click();
    setTimeout(()=>URL.revokeObjectURL(a.href), 5000);
    el.className='result show';
    el.textContent='导出成功：'+name+'（'+(blob.size/1024).toFixed(1)+' KB）。文件已同时保存到服务器数据目录。';
    loadBackupFiles();
  } catch(e) { el.className='result show'; el.textContent='导出失败：'+e.message; }
}

async function doImport(dryRun) {
  const file = $('import-file').files[0];
  const el = $('import-result');
  if (!file) { el.className='result show'; el.textContent='请先选择归档文件'; return; }
  const fd = new FormData();
  fd.append('file', file);
  fd.append('password', $('import-pass').value);
  fd.append('conflict', $('import-conflict').value);
  fd.append('restore_credentials', $('import-creds').checked);
  fd.append('dry_run', dryRun ? 'true' : 'false');
  try {
    const res = await fetch('/api/backup/import', {method:'POST', headers:{'X-RG-Token':token}, body:fd});
    const d = await res.json();
    if (!res.ok) throw new Error(d.error||'导入失败');
    el.className='result show';
    el.textContent = (dryRun?'预览结果（未写入）：\n':'导入完成：\n') +
      `新增流 ${d.streams_added} 条\n跳过流 ${d.streams_skipped} 条\n恢复凭据 ${d.credentials_restored} 条\n` +
      (d.warnings&&d.warnings.length ? '警告：'+d.warnings.join('; ') : '');
    if (!dryRun) loadStreams();
  } catch(e) { el.className='result show'; el.textContent='导入失败：'+e.message; }
}

async function loadBackupFiles() {
  try {
    const d = await api('/api/backup/files');
    const files = d.files||[];
    $('backup-files').innerHTML = files.length
      ? files.map(f=>`<div><code>${esc(f.name)}</code> — ${(f.size/1024).toFixed(1)} KB — ${esc(f.at)}</div>`).join('')
      : '暂无归档文件。';
  } catch(e) {}
}

async function loadEvents() {
  try {
    const d = await api('/api/events');
    $('events-body').innerHTML = (d.events||[]).map(e=>`<tr>
      <td>${esc(e.triggered_at)}</td><td>${esc(e.stream)}</td><td><code>${esc(e.rule)}</code></td>
      <td><span class="badge ${e.state==='triggered'?'offline':'online'}">${e.state==='triggered'?'触发':'恢复'}</span></td>
      <td>${esc(e.message)}</td></tr>`).join('') || '<tr><td colspan="5" class="muted">暂无告警事件</td></tr>';
  } catch(e) {}
}

async function loadLogs() {
  try {
    const d = await api('/api/logs');
    $('logs-body').innerHTML = (d.logs||[]).map(l=>`<tr>
      <td>${esc(l.at)}</td><td>${esc(l.actor)}</td><td>${esc(l.action)}</td>
      <td>${esc(l.target)}</td><td>${esc(l.detail)}</td></tr>`).join('') || '<tr><td colspan="5" class="muted">暂无操作日志</td></tr>';
  } catch(e) {}
}

async function loadSettings() {
  try {
    const d = await api('/api/settings');
    const settings = d.settings||[];
    $('settings-card').innerHTML = settings.length
      ? '<h3>系统设置</h3><pre>'+esc(JSON.stringify(Object.fromEntries(settings.map(s=>[s.key, JSON.parse(s.value)])) ,null,2))+'</pre>'
      : '<p class="muted">尚无设置项。</p>';
  } catch(e) { $('settings-card').innerHTML = '<p class="error">加载失败：'+esc(e.message)+'</p>'; }
}

// 启动时：若有 token 直接进入主界面，否则显示登录
if (token) enterMain().catch(()=>lock());
else $('gate').style.display = 'flex';
