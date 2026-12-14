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
  const fps = Number(cfg.fps || 12);
  // 分片长度（秒）。HLS 分片必须从关键帧起始，否则播放端无法独立解码。
  const segmentSeconds = Number(cfg.segment_seconds || 1);
  return {
    listen: cfg.listen || '127.0.0.1:1985',
    edgeBin: cfg.edge_bin || cfg.edgeBin || '',
    userDataDir: cfg.user_data_dir || path.join(process.cwd(), '.edge-bridge'),
    debugPort: Number(cfg.debug_port || 9223),
    hlsDir: cfg.hls_dir || path.join(process.cwd(), 'hls'),
    maxStreams: Number(cfg.max_streams || 8),
    fps,
    segmentSeconds,
    keepSegments: Number(cfg.keep_segments || 4),
    // 清晰度优先：不再按「够用就好」压码率，而是把目标码率开到远高于源画面
    // 实际所需（640x360@12fps 约 8Mbps ≈ 2.9 bit/px），编码器基本按近乎无损
    // 的 QP 出帧，二次编码几乎不损失细节——「抓到的多少就推多少」。
    // 若带宽/CPU 吃紧，可在 andmu-bridge.json 里用 "bitrate" 覆盖。
    bitrate: Number(cfg.bitrate || 8000000),
    // 关键帧间隔必须与分片长度对齐：GOP 帧数 = fps × 分片秒数。
    // 旧默认是固定 24 帧，在 12fps 下等于 2 秒 GOP，而分片只有 1 秒，
    // 结果每个分片都从 P 帧开始，播放端必然黑屏/花屏到下一个 IDR。
    keyframeEvery: Number(cfg.keyframe_every || Math.max(1, Math.round(fps * segmentSeconds))),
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
      bitrate: BITRATE, framerate: fps,
      // 清晰度优先用 quality 模式：编码器为每帧做更充分的率失真优化，
      // 不为了「不掉队」而主动降质。软件编码下 640x360@12fps 开销很小，
      // 不会因此堆积帧；抓帧节流由下面的 rVFC 泵控制，帧率不受影响。
      latencyMode: 'quality',
      avc: { format: 'annexb' }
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
      // headless 容器里通常没有音频输出设备，AudioContext 会停在 suspended，
      // 此时 ScriptProcessor 节点不会被拉取，onaudioprocess 永远不触发，
      // 表现为「注入成功但 audio_frames=0」。这里主动 resume 一次。
      if (ac.state === 'suspended') { try { ac.resume(); } catch (e) {} }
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
      aenc.configure({ codec:'mp4a.40.2', sampleRate:48000, numberOfChannels:2, bitrate:128000 });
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
      audioCfg = { codec:'mp4a.40.2', sampleRate:48000, channels:2, bitrate:128000 };
    } catch(e){ audioErr = String(e); }

    // 抓帧改用 requestVideoFrameCallback：跟着画面真正呈现的帧走。
    // 原来用 setTimeout(1000/fps) 定时采样，与源帧率不对齐，会出现重复帧、
    // 相位漂移，运动画面明显一顿一顿；定时器被抢占时还会成片丢帧。
    // 源帧率一般高于目标帧率，所以按目标间隔节流，只在到点时编码一帧。
    var n=0, running=true, lastEnc=0, nextAt=0, tick=0, prevAt=0;
    var interval = Math.max(10, 1000/fps);
    var useRVFC = typeof v.requestVideoFrameCallback === 'function';
    function pump(){
      if(!running) return;
      var now = performance.now();
      // tick = 源帧间隔。用它做半帧容差，否则「源 25fps 想采 12fps」时
      // 简单比较 now-last>=interval 会被取整成 8.3fps，整整掉一档。
      if(prevAt) tick = Math.min(120, Math.max(8, now - prevAt));
      prevAt = now;
      try{
        if(v.readyState>=2 && !v.paused && now >= nextAt - tick/2){
          // 目标时刻按 interval 累加，长期平均才能贴住目标帧率；
          // 长时间停帧后不要追赶补帧，直接把基准拉回当前时刻。
          if(lastEnc && now - lastEnc > interval*3) nextAt = now;
          lastEnc = now;
          nextAt += interval;
          var frame = new VideoFrame(v, {timestamp: Math.round(now*1000)});
          enc.encode(frame, {keyFrame: (n++ % keyEvery)===0});
          frame.close();
        }
      }catch(e){}
      // 暂停/缓冲时 rVFC 不会再触发，必须退回定时器继续探测，否则永久停摆。
      if(useRVFC && !v.paused) v.requestVideoFrameCallback(function(){ pump(); });
      else setTimeout(pump, 50);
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
      fps: fps, keyEvery: keyEvery,
      audio: audioCfg, audioErr: audioErr, audioState: ac ? ac.state : 'none',
      rvfc: useRVFC});
  }catch(e){ return JSON.stringify({ok:false,err:e.message}); }
})()`;

// 模板占位符替换：按词边界匹配，避免把别的标识符里的同名子串一起替掉。
function fillExpr(expr, values) {
  return expr.replace(/\b(FPS|KEYEVERY|BITRATE)\b/g, k => String(values[k]));
}

async function attachPlayer(device) {
  const key = safeKey(device.mac || device.camId);
  // 同一路重复 attach 会泄漏旧的标签页、CDP 连接、定时器和 HLSWriter：
  // 多个 HLSWriter 写同一目录会互相删掉对方的分片，播放列表指向已删除的文件，
  // 播放端收到 404 后断开重连，表现为「越用越卡、越用越断」。
  if (state.streams.has(key)) await stopStream(key);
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
  const writer = new HLSWriter(cfg.hlsDir, key, cfg.segmentSeconds, cfg.keepSegments);
  const rec = { writer, client, targetId: target.id, device, status: 'starting', error: '',
    timer: null, watchdog: null, audioErr: '', lastFrame: 0, createdAt: Date.now() };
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
        const r = await client.evaluate(fillExpr(INJECT_EXPR, {
          FPS: cfg.fps, KEYEVERY: cfg.keyframeEvery, BITRATE: cfg.bitrate
        }), c.id);
        const info = typeof r === 'string' ? JSON.parse(r) : r;
        if (info?.ok) {
          injected = true;
          rec.audioErr = info.audioErr || '';
          const aud = info.audio ? `${info.audio.codec}/${info.audio.sampleRate}Hz/${info.audio.channels}ch` : '不可用';
          log(`[${key}] 编码注入成功 ${info.w}x${info.h} 视频H264 音频${aud}`
            + `${info.audioErr ? ' (audioErr=' + info.audioErr + ')' : ''}`
            + `${info.audioState && info.audioState !== 'running' ? ' (audioContext=' + info.audioState + ')' : ''}`
            + ` 目标 ${info.fps}fps / 关键帧 ${info.keyEvery} 帧 / ${cfg.segmentSeconds}s 分片`
            + `${info.rvfc ? ' [rVFC]' : ' [timer]'}`);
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
    // 旧的定时器可能还活着（例如流已被替换），必须先确认自己仍是当前那一路，
    // 否则会把新流停掉再建一条，刷新频率越滚越高。
    if (state.streams.get(key) !== rec) return;
    log(`[${key}] 刷新播放器`);
    await stopStream(key);
    try { await attachPlayer(device); } catch (e) { log(`[${key}] 刷新失败`, e.message); }
  }, cfg.refreshSeconds * 1000);
  rec.timer.unref?.();

  // 看门狗：URL 可能提前失效、页面可能卡死，只等 240 秒定时器会让画面长时间黑屏。
  // 以「最近一帧的到达时间」为准，超过 8 秒没有新帧就重建采集。
  rec.watchdog = setInterval(async () => {
    if (state.streams.get(key) !== rec) return;
    let reason = '';
    if (rec.status === 'live') {
      const age = rec.lastFrame ? Date.now() - rec.lastFrame : -1;
      if (age > 8000) reason = `${Math.round(age / 1000)}s 未收到新帧`;
    } else if (Date.now() - rec.createdAt > 90000) {
      reason = `状态 ${rec.status} 持续超过 90s${rec.error ? `(${rec.error})` : ''}`;
    }
    if (!reason) return;
    log(`[${key}] ${reason}，重建采集`);
    await stopStream(key);
    try { await attachPlayer(device); } catch (e) { log(`[${key}] 重建失败`, e.message); }
  }, 5000);
  rec.watchdog.unref?.();
}

async function stopStream(key) {
  const rec = state.streams.get(key);
  if (!rec) return;
  if (rec.timer) clearInterval(rec.timer);
  if (rec.watchdog) clearInterval(rec.watchdog);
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
    const key = safeKey(d.mac || d.camId);
    const cur = state.streams.get(key);
    // 已经在稳定采集的流不要去动它：重复 attach 会打断播放，也白白多占一份编码资源。
    if (cur && cur.status === 'live' && cur.lastFrame && Date.now() - cur.lastFrame < 5000) {
      log(`[${key}] 已在采集，跳过`);
      continue;
    }
    try { await attachPlayer(d); }
    catch (e) { log(`[${key}] 启动失败`, e.message); }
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
        audio_error: s.audioErr || '',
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
