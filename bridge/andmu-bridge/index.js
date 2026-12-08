'use strict';

// andmu-bridge：把和目 CMCC-V1 云 P2P 摄像头转成 go2rtc 可读取的 HLS 流。
// 一个账号下的全部设备会被自动发现并逐路采集。

const fs = require('node:fs');
const path = require('node:path');
const http = require('node:http');
const { spawn } = require('node:child_process');
const { CDPClient, createTarget, closeTarget, listTargets, waitDebugPort } = require('./lib/cdp');
const andmu = require('./lib/andmu');
const { HLSWriter, safeKey } = require('./lib/hls');

const HOME_URL = 'https://www.andmu.cn/mine/hubs/monitor';

function loadConfig() {
  const arg = process.argv.find(a => a.startsWith('--config='));
  const env = process.env.ANDMU_BRIDGE_CONFIG;
  const file = arg ? arg.split('=').slice(1).join('=') : env;
  let cfg = {};
  if (file && fs.existsSync(file)) {
    cfg = JSON.parse(fs.readFileSync(file, 'utf8'));
  }
  return {
    listen: cfg.listen || '127.0.0.1:1985',
    edgeBin: cfg.edge_bin || cfg.edgeBin || '',
    userDataDir: cfg.user_data_dir || path.join(process.cwd(), '.edge-bridge'),
    debugPort: Number(cfg.debug_port || 9223),
    hlsDir: cfg.hls_dir || path.join(process.cwd(), 'hls'),
    maxStreams: Number(cfg.max_streams || 8),
    fps: Number(cfg.fps || 12),
    keyframeEvery: Number(cfg.keyframe_every || 24),
    refreshSeconds: Number(cfg.refresh_seconds || 240),
    headless: cfg.headless === true || process.env.ANDMU_BRIDGE_HEADLESS === '1',
    streams: Array.isArray(cfg.streams) ? cfg.streams : [],
    account: cfg.account || '',
    password: cfg.password || '',
    dataDir: cfg.data_dir || process.cwd()
  };
}

const cfg = loadConfig();
fs.mkdirSync(cfg.hlsDir, { recursive: true });

const state = {
  startedAt: Date.now(),
  devices: [],
  streams: new Map(), // key -> { writer, client, targetId, timer, status, cfg }
  edgeProc: null
};

function log(...args) {
  console.log(`[andmu-bridge ${new Date().toISOString()}]`, ...args);
}

function findEdge(explicit) {
  const pkgRoot = path.resolve(__dirname, '..', '..');
  const candidates = [
    explicit,
    process.env.ANDMU_BRIDGE_EDGE_BIN,
    // 随包分发的浏览器：解压即用，不依赖机器上装没装 Edge
    path.join(pkgRoot, 'chromium', 'chrome.exe'),
    path.join(pkgRoot, 'chromium', 'chrome-win64', 'chrome.exe'),
    path.join(pkgRoot, 'chromium', 'msedge.exe'),
    path.join(pkgRoot, 'chromium', 'chrome-linux64', 'chrome'),
    path.join(pkgRoot, 'chromium', 'chrome-linux', 'chrome'),
    'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe',
    'C:/Program Files/Microsoft/Edge/Application/msedge.exe',
    'C:/Program Files/Google/Chrome/Application/chrome.exe',
    'C:/Program Files (x86)/Google/Chrome/Application/chrome.exe',
    '/usr/bin/microsoft-edge', '/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome'
  ].filter(Boolean);
  for (const c of candidates) if (fs.existsSync(c)) return c;
  throw new Error('未找到可用浏览器：发布包内应包含 chromium/ 目录；若使用源码运行请安装 Edge 或 Chrome');
}

async function ensureEdge() {
  if (await waitDebugPort(cfg.debugPort, 800)) return;
  const bin = findEdge(cfg.edgeBin);
  fs.mkdirSync(cfg.userDataDir, { recursive: true });
  const args = [
    `--remote-debugging-port=${cfg.debugPort}`,
    `--user-data-dir=${cfg.userDataDir}`,
    // 容器内通常以 root 运行，且 /dev/shm 只有 64MB
    '--no-sandbox', '--disable-dev-shm-usage',
    '--no-first-run', '--no-default-browser-check',
    '--disable-features=CalculateNativeWinOcclusion',
    '--disable-background-timer-throttling',
    '--disable-backgrounding-occluded-windows',
    '--disable-renderer-backgrounding',
    '--autoplay-policy=no-user-gesture-required'
    // 注意：不要加 --mute-audio。该参数会让 AudioContext 的音频图静音，
    // 导致 createMediaElementSource 抓到的 PCM 全 0（实测 peak=0）。
    // 扬声器静音改在页面内用 GainNode(gain=0) 实现，不影响采集。
  ];
  if (cfg.headless) args.push('--headless=new', '--disable-gpu');
  args.push(HOME_URL);
  log('启动浏览器', bin, `debug=${cfg.debugPort}`);
  const proc = spawn(bin, args, { stdio: 'ignore', detached: false });
  proc.on('error', e => log('浏览器启动失败', e.message));
  proc.on('exit', code => log('浏览器进程退出', `code=${code}`));
  state.edgeProc = proc;
  if (!await waitDebugPort(cfg.debugPort, 25000)) {
    // 同一 user-data-dir 已有 Edge 在跑时，新进程会并入旧实例，调试端口不会打开
    throw new Error(
      `浏览器调试端口 ${cfg.debugPort} 未就绪。` +
      `常见原因：已有 Edge 窗口占用同一 profile（${cfg.userDataDir}）。` +
      '请关闭该 Edge 窗口后重试，或删除 profile 目录重新登录。'
    );
  }
}

async function ensureSession(c, force = false, overrides = {}) {
  let url = await c.evaluate('location.href');
  if (!force && url && !url.includes('login')) return;
  let account = overrides.account || cfg.account;
  let password = overrides.password || cfg.password;
  if (!account || !password) {
    const saved = await andmu.getStoredCredentials(c);
    account = account || saved.username;
    password = password || saved.password;
  }
  if (!account || !password) {
    throw new Error('和目未登录，且未提供账号密码或浏览器保存的凭据');
  }
  log('执行和目登录', account.replace(/^(.{3}).+(.{4})$/, '$1****$2'));
  await andmu.login(c, account, password);
  await c.send('Page.navigate', { url: HOME_URL });
  for (let i = 0; i < 30; i++) {
    url = await c.evaluate('location.href');
    if (url && url.includes('hubs')) return;
    await new Promise(r => setTimeout(r, 500));
  }
  throw new Error('登录后未回到监控页，可能需要图形验证码');
}

async function openHomePage(overrides = {}) {
  // 浏览器可能被用户关掉或自己崩溃；每次开页面都先确保调试端口可用，
  // 否则 /discover 会直接抛 "fetch failed"，用户完全看不出原因。
  await ensureEdge();
  let targets;
  try {
    targets = await listTargets(cfg.debugPort);
  } catch (e) {
    throw new Error(`连接浏览器调试端口 ${cfg.debugPort} 失败（${e.message}），请稍后重试`);
  }
  let t = targets.find(x => x.type === 'page' && x.url.includes('www.andmu.cn'));
  if (!t) t = await createTarget(cfg.debugPort, HOME_URL);
  const c = await new CDPClient(t.webSocketDebuggerUrl, 'home').connect();
  await c.send('Runtime.enable');
  await c.send('Page.enable');
  // 新标签页可能还停在 about:blank，此时页面里的相对路径 fetch 无法解析，
  // 会报 "Failed to parse URL from /fe-server/..."。等页面真正落到 andmu 域再继续。
  for (let i = 0; i < 40; i++) {
    let href = '';
    try { href = await c.evaluate('location.href'); } catch { href = ''; }
    if (href && href.includes('andmu.cn')) break;
    if (i === 0) { try { await c.send('Page.navigate', { url: HOME_URL }); } catch { /* ignore */ } }
    await new Promise(r => setTimeout(r, 500));
  }
  await ensureSession(c, false, overrides);
  return c;
}

async function discover() {
  const c = await openHomePage();
  try {
    try {
      state.devices = await andmu.discoverDevices(c);
    } catch (e) {
      if (!/token不能为空|登录/.test(e.message)) throw e;
      await ensureSession(c, true);
      state.devices = await andmu.discoverDevices(c);
    }
    log(`发现 ${state.devices.length} 台设备:`, state.devices.map(d => `${d.name}(${d.mac})`).join(', '));
    return state.devices;
  } finally {
    c.close();
  }
}

function selectDevices() {
  if (!cfg.streams.length) return state.devices.filter(d => d.online);
  const wanted = new Set(cfg.streams.map(s => String(s.mac || s.cam_id || '').toUpperCase()));
  return state.devices.filter(d => d.online && (wanted.has(d.mac) || wanted.has(String(d.camId).toUpperCase())));
}

const INJECT_EXPR = `(function(){
  try{
    if (window.__rgStreamer) return JSON.stringify({ok:true,msg:'already running'});
    var v = document.querySelector('video');
    if(!v) return JSON.stringify({ok:false,err:'no video'});
    if(v.readyState < 2) return JSON.stringify({ok:false,err:'video not ready rs='+v.readyState});
    var fps = FPS;
    var keyEvery = KEYEVERY;

    function toB64(buf){
      var s='';
      for(var i=0;i<buf.length;i+=8192) s += String.fromCharCode.apply(null, buf.subarray(i,i+8192));
      return btoa(s);
    }

    // ---------- 视频：VideoFrame -> H.264 annexb ----------
    var enc = new VideoEncoder({
      output: function(chunk, meta){
        var buf = new Uint8Array(chunk.byteLength);
        chunk.copyTo(buf);
        if(window.__rgPush) window.__rgPush(JSON.stringify({
          type: 'v', b64: toB64(buf), ts: chunk.timestamp/1000000, key: chunk.type==='key'
        }));
        chunk.close();
      },
      error: function(e){ if(window.__rgPush) window.__rgPush(JSON.stringify({error:String(e)})); }
    });
    enc.configure({
      codec: 'avc1.42001f', width: v.videoWidth||1280, height: v.videoHeight||720,
      bitrate: 1500000, framerate: fps, avc: { format: 'annexb' }
    });

    // ---------- 音频：MediaElementSource -> AAC ----------
    // 必须从 HTMLMediaElement 直接取（createMediaElementSource）。
    // 关键：浏览器启动参数绝不能带 --mute-audio，否则音频图静音、抓到全 0 PCM。
    // 扬声器外放用下面的 GainNode(gain=0) 静音，不影响采集。
    // WebCodecs 输出 raw AAC（无 ADTS 头），desc 是 AudioSpecificConfig，
    // Node 端会据此补 ADTS 头再封装进 TS。
    var aenc=null, ac=null, amp=null, asrc=null, gain=null, audioErr='', audioCfg=null;
    try {
      ac = new AudioContext({ sampleRate: 48000 });
      asrc = ac.createMediaElementSource(v);
      amp = ac.createScriptProcessor(4096, 2, 2);
      // 用 gain=0 静音扬声器：AudioContext 音频图仍正常渲染（采集有信号），
      // 但输出到设备前被衰减为 0，不会外放声音。替代 --mute-audio。
      gain = ac.createGain(); gain.gain.value = 0;
      aenc = new AudioEncoder({
        output: function(chunk, meta){
          var buf = new Uint8Array(chunk.byteLength);
          chunk.copyTo(buf);
          var desc='';
          if(meta.decoderConfig && meta.decoderConfig.description){
            var dd=new Uint8Array(meta.decoderConfig.description);
            var ds=''; for(var j=0;j<dd.length;j++) ds+=String.fromCharCode(dd[j]);
            desc=btoa(ds);
          }
          if(window.__rgPush) window.__rgPush(JSON.stringify({
            type: 'a', b64: toB64(buf), ts: chunk.timestamp/1000000,
            dur: (chunk.duration||0)/1000000, desc: desc
          }));
          chunk.close();
        },
        error: function(e){ audioErr = String(e); }
      });
      aenc.configure({ codec:'mp4a.40.2', sampleRate:48000, numberOfChannels:2, bitrate:96000 });
      amp.onaudioprocess = function(e){
        if(e.inputBuffer.numberOfChannels < 1) return;
        var L = e.inputBuffer.getChannelData(0);
        var R = e.inputBuffer.numberOfChannels > 1 ? e.inputBuffer.getChannelData(1) : L;
        var planar = new Float32Array(L.length*2);
        planar.set(L, 0); planar.set(R, L.length);
        try {
          var ad = new AudioData({
            format:'f32-planar', sampleRate:48000, numberOfFrames:L.length,
            numberOfChannels:2, timestamp: Math.round(performance.now()*1000), data:planar
          });
          aenc.encode(ad); ad.close();
        }catch(err){ audioErr = String(err); }
      };
      asrc.connect(amp); amp.connect(gain); gain.connect(ac.destination);
      audioCfg = { codec:'mp4a.40.2', sampleRate:48000, channels:2, bitrate:96000 };
    } catch(e){ audioErr = String(e); }

    var n=0, running=true;
    function pump(){
      if(!running) return;
      try{
        if(v.readyState>=2 && !v.paused){
          var frame = new VideoFrame(v, {timestamp: Math.round(performance.now()*1000)});
          enc.encode(frame, {keyFrame: (n++ % keyEvery)===0});
          frame.close();
        }
      }catch(e){}
      setTimeout(pump, Math.max(10, Math.round(1000/fps)));
    }
    pump();
    window.__rgStreamer = {
      stop: function(){
        running=false;
        try{enc.close();}catch(e){}
        try{if(amp){amp.onaudioprocess=null;amp.disconnect();}}catch(e){}
        try{if(gain)gain.disconnect();}catch(e){}
        try{if(asrc)asrc.disconnect();}catch(e){}
        try{if(aenc)aenc.close();}catch(e){}
        try{if(ac)ac.close();}catch(e){}
      }
    };
    return JSON.stringify({ok:true, w:v.videoWidth, h:v.videoHeight, codec:enc.codec,
      audio: audioCfg, audioErr: audioErr});
  }catch(e){ return JSON.stringify({ok:false,err:e.message}); }
})()`;

async function attachPlayer(device) {
  const key = safeKey(device.mac || device.camId);
  let playerURL;
  const home = await openHomePage();
  try {
    playerURL = await andmu.getPlayerURL(home, device);
  } finally {
    home.close(); // 申请票据只需要一次请求，及时释放 CDP 连接，避免多路时句柄泄漏
  }
  log(`[${key}] 播放器 URL 已申请`);
  const target = await createTarget(cfg.debugPort, playerURL);
  const client = await new CDPClient(target.webSocketDebuggerUrl, key).connect();
  const contexts = [];
  client.on('Runtime.executionContextCreated', p => contexts.push(p.context));

  await client.send('Runtime.enable');
  await client.send('Page.enable');
  await client.send('Runtime.addBinding', { name: '__rgPush' });

  // go2rtc 的 HLS 读取器是从播放列表里最旧的分片开始顺序读的，
  // 保留窗口越大延迟越高。1 秒分片 + 保留 4 个 ≈ 2~3 秒延迟，
  // 同时留够余量，避免播放器偶尔落后一拍就撞上已删除的分片。
  const writer = new HLSWriter(cfg.hlsDir, key, 1, 4);
  const rec = { writer, client, targetId: target.id, device, status: 'starting', error: '', timer: null, lastFrame: 0 };
  state.streams.set(key, rec);

  client.on('Runtime.bindingCalled', p => {
    if (p.name !== '__rgPush') return;
    try {
      const m = JSON.parse(p.payload);
      if (m.error) { rec.error = m.error; return; }
      rec.lastFrame = Date.now();
      const buf = Buffer.from(m.b64, 'base64');
      if (m.type === 'a') {
        // AAC 音频帧：desc 是首个 chunk 携带的 AudioSpecificConfig
        writer.pushAudio({
          data: buf, pts: m.ts || Date.now() / 1000,
          dur: m.dur || 0.021333,
          desc: m.desc ? Buffer.from(m.desc, 'base64') : null
        });
      } else {
        // H.264 视频帧（缺省 type 兼容旧版插件）
        writer.push({ data: buf, pts: m.ts || Date.now() / 1000, key: !!m.key });
      }
      rec.status = 'live';
    } catch (e) { rec.error = e.message; }
  });

  // 等待 iframe 内 video 就绪并注入编码器
  let injected = false;
  for (let i = 0; i < 90; i++) {
    const cands = contexts.filter(c => (c.origin || '').includes('andmu') && c.auxData?.isDefault);
    for (const c of cands) {
      try {
        const r = await client.evaluate(INJECT_EXPR
          .replace('FPS', String(cfg.fps)).replace('KEYEVERY', String(cfg.keyframeEvery)), c.id);
        const info = typeof r === 'string' ? JSON.parse(r) : r;
        if (info?.ok) {
          injected = true;
          const aud = info.audio ? `${info.audio.codec}/${info.audio.sampleRate}Hz/${info.audio.channels}ch` : '不可用';
          log(`[${key}] 编码注入成功 ${info.w}x${info.h} 视频H264 音频${aud}${info.audioErr ? ' (audioErr=' + info.audioErr + ')' : ''}`);
          break;
        }
      } catch { /* 继续轮询 */ }
    }
    if (injected) break;
    await new Promise(r => setTimeout(r, 1000));
  }
  if (!injected) {
    rec.status = 'error';
    rec.error = '未能在播放器 iframe 中定位可用 video';
    log(`[${key}]`, rec.error);
  }

  // 播放器 URL 5 分钟过期，定期重建
  rec.timer = setInterval(async () => {
    log(`[${key}] 刷新播放器`);
    await stopStream(key);
    try { await attachPlayer(device); } catch (e) { log(`[${key}] 刷新失败`, e.message); }
  }, cfg.refreshSeconds * 1000);
  rec.timer.unref?.();
}

async function stopStream(key) {
  const rec = state.streams.get(key);
  if (!rec) return;
  if (rec.timer) clearInterval(rec.timer);
  try { await rec.client.evaluate('window.__rgStreamer && window.__rgStreamer.stop()'); } catch { /* ignore */ }
  rec.client.close();
  await closeTarget(cfg.debugPort, rec.targetId);
  try { rec.writer.flush(); } catch { /* ignore */ }
  state.streams.delete(key);
}

let starting = null;
async function startAll() {
  // 主流程与 /refresh 可能同时触发，合并成一次启动，避免同一路被重复采集
  if (starting) return starting;
  starting = startAllInner().finally(() => { starting = null; });
  return starting;
}

async function startAllInner() {
  await ensureEdge();
  await discover();
  const devices = selectDevices();
  if (!devices.length) throw new Error('没有在线设备可采集');
  const limit = cfg.maxStreams;
  for (const d of devices.slice(0, limit)) {
    try { await attachPlayer(d); }
    catch (e) { log(`[${safeKey(d.mac)}] 启动失败`, e.message); }
  }
  if (devices.length > limit) log(`设备数 ${devices.length} 超过上限 ${limit}，仅采集前 ${limit} 路`);
}

async function discoverWithCredentials(account, password) {
  const overrides = { account, password };
  const c = await openHomePage(overrides);
  try {
    await ensureSession(c, true, overrides);
    return await andmu.discoverDevices(c);
  } finally {
    c.close();
  }
}

function readJSONBody(req) {
  return new Promise((resolve, reject) => {
    let raw = '';
    req.on('data', c => { raw += c; if (raw.length > 1 << 20) req.destroy(); });
    req.on('end', () => {
      try { resolve(raw ? JSON.parse(raw) : {}); } catch (e) { reject(e); }
    });
    req.on('error', reject);
  });
}

function serveFile(res, file, type) {
  fs.readFile(file, (err, data) => {
    if (err) { res.writeHead(404); res.end('not found'); return; }
    res.writeHead(200, { 'Content-Type': type, 'Cache-Control': 'no-store', 'Access-Control-Allow-Origin': '*' });
    res.end(data);
  });
}

function startHTTP() {
  const [host, port] = cfg.listen.split(':');
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://localhost');
    if (u.pathname === '/health') {
      const now = Date.now();
      const streams = [...state.streams.values()].map(s => ({
        key: safeKey(s.device.mac || s.device.camId),
        name: s.device.name,
        status: s.status,
        error: s.error,
        frames: s.writer.frames,
        audio_frames: s.writer.audioFrames,
        last_frame_age: s.lastFrame ? Math.round((now - s.lastFrame) / 1000) : -1
      }));
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({
        ok: true,
        uptime: Math.round((now - state.startedAt) / 1000),
        headless: cfg.headless,
        devices: state.devices.length,
        live: streams.filter(s => s.status === 'live').length,
        streams
      }));
      return;
    }
    if (u.pathname === '/devices') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(state.devices));
      return;
    }
    if (u.pathname === '/discover' && req.method === 'POST') {
      readJSONBody(req).then(async body => {
        const devices = await discoverWithCredentials(body.account, body.password);
        state.devices = devices;
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(devices));
      }).catch(e => {
        res.writeHead(400, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: e.message }));
      });
      return;
    }
    if (u.pathname === '/refresh') {
      startAll().then(() => { res.writeHead(200); res.end('ok'); })
        .catch(e => { res.writeHead(500); res.end(e.message); });
      return;
    }
    if (u.pathname.startsWith('/hls/')) {
      const rel = u.pathname.slice('/hls/'.length);
      const file = path.join(cfg.hlsDir, rel);
      if (!file.startsWith(cfg.hlsDir)) { res.writeHead(403); res.end(); return; }
      const type = file.endsWith('.m3u8') ? 'application/vnd.apple.mpegurl' : 'video/mp2t';
      serveFile(res, file, type);
      return;
    }
    res.writeHead(404); res.end('not found');
  });
  server.listen(Number(port), host, () => log(`HTTP 已就绪 http://${cfg.listen}`));
  return server;
}

async function main() {
  startHTTP();
  try {
    await startAll();
  } catch (e) {
    // 首次启动常常还没登录、也还没导入设备，采集失败属正常；
    // 这里只记日志，保持 HTTP 常驻，等用户在网页里导入后再由 /refresh 触发。
    log('启动采集失败（服务继续运行）', e.message);
  }
}

process.on('SIGINT', async () => {
  for (const key of [...state.streams.keys()]) await stopStream(key);
  process.exit(0);
});

main();
