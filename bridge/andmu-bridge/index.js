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
    // 主动换票间隔（秒），0 = 按需换票（默认）。
    // 播放器票据 5 分钟过期，但已经起播的页面会继续拉同一路 HLS，实测能跨越票据
    // 有效期很久。定时强制换票是唯一的「必然中断」来源：换票要关旧页、开新页、
    // 等 HLS 起播，缺口 20~60 秒。所以默认不主动换，等真的没帧了由看门狗升级到
    // 整页重建（重建时自然会申请新票据）。
    refreshSeconds: Number(cfg.refresh_seconds || 0),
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
  edgeProc: null,
  server: null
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

// 找出所有正在使用本项目 profile 的浏览器进程（按 /proc 命令行匹配）。
// 只有 Linux 容器能这么做；Windows/macOS 上直接返回空数组，退化为原来的行为。
function chromiumPids() {
  const pids = [];
  try {
    for (const d of fs.readdirSync('/proc')) {
      if (!/^\d+$/.test(d)) continue;
      let cl = '';
      try { cl = fs.readFileSync(`/proc/${d}/cmdline`, 'utf8'); } catch { continue; }
      if (cl.includes(cfg.userDataDir)) pids.push(Number(d));
    }
  } catch { /* 非 Linux，忽略 */ }
  return pids;
}

// 清掉上一次异常退出留下的 profile 单实例锁。
// 容器重建后 hostname（就是容器 ID）变了，锁文件里还记着旧容器的 hostname 与 pid，
// Chromium 认定「profile 被另一台机器上的进程占用」，会直接退出（exit code 21），
// 调试端口永远起不来，表现为「重启容器后再也取不到流」。
// 但前提是确实没有活着的实例：如果有，删锁会放进来第二个 chromium，
// 两个进程抢同一个 profile，播放器页互相抢焦点，帧率直接掉到个位数。
function clearStaleProfileLock() {
  for (const name of ['SingletonLock', 'SingletonCookie', 'SingletonSocket']) {
    try { fs.rmSync(path.join(cfg.userDataDir, name), { force: true }); } catch { /* ignore */ }
  }
}

async function ensureEdge() {
  if (await waitDebugPort(cfg.debugPort, 800)) return;
  const bin = findEdge(cfg.edgeBin);
  fs.mkdirSync(cfg.userDataDir, { recursive: true });
  // 调试端口没在监听，但仍有 chromium 挂在这个 profile 上：那是上一次异常退出
  // 留下的孤儿（或者被 supervisor 杀掉了父进程但没连带子进程）。
  // 先清掉它们再删锁，否则新建的实例会和孤儿抢同一个 profile，帧率掉到个位数。
  const strays = chromiumPids();
  if (strays.length) {
    log(`清理残留浏览器进程 ${strays.length} 个（调试端口未就绪）`);
    for (const pid of strays) { try { process.kill(pid, 'SIGKILL'); } catch { /* ignore */ } }
    await new Promise(r => setTimeout(r, 800));
  }
  clearStaleProfileLock();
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
  // stderr 不能丢：Chromium 崩溃/被杀只会写 stderr，丢掉就只剩「进程退出」无从定位。
  const proc = spawn(bin, args, { stdio: ['ignore', 'ignore', 'pipe'], detached: false });
  try {
    proc.stderr.on('data', d => {
      const s = String(d).trim();
      if (s) log('chromium:', s.split('\n').slice(-2).join(' | ').slice(0, 300));
    });
  } catch { /* ignore */ }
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
    if (window.__rgStreamer) { try { window.__rgStreamer.stop(); } catch(e){} }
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

    // ---------- 回传：聚批发送 ----------
    // 原来每帧一次 binding 调用，每秒十几到上百条 CDP 报文，每条都要过
    // JSON.stringify + btoa，渲染进程主线程被拖住后 rVFC 直接停摆。
    // 改成按大小/条数/时间聚批：正常码率下约每 50ms 一条报文。
    var queue = [], qBytes = 0, flushT = 0, sentBatches = 0, sentItems = 0;
    function flush(){
      flushT = 0;
      if(!queue.length) return;
      var items = queue; queue = []; qBytes = 0;
      sentBatches++; sentItems += items.length;
      try { if(window.__rgPush) window.__rgPush(JSON.stringify({b: items})); } catch(e){}
    }
    function enqueue(item, size){
      queue.push(item); qBytes += size;
      if(qBytes >= 196608 || queue.length >= 48){ flush(); return; }
      if(!flushT) flushT = setTimeout(flush, 50);
    }

    // ---------- 视频：VideoFrame -> H.264 annexb ----------
    var enc = new VideoEncoder({
      output: function(chunk, meta){
        var buf = new Uint8Array(chunk.byteLength);
        chunk.copyTo(buf);
        enqueue([0, toB64(buf), chunk.timestamp/1000000, chunk.type==='key'?1:0], buf.length);
        chunk.close();
      },
      error: function(e){ if(window.__rgPush) window.__rgPush(JSON.stringify({error:String(e)})); }
    });
    enc.configure({
      codec: 'avc1.42001f', width: v.videoWidth||1280, height: v.videoHeight||720,
      bitrate: BITRATE, framerate: fps,
      // 容器里是 headless + --disable-gpu，只能软件编码。这里用 realtime：
      // quality 模式会为率失真优化攒帧，一旦输入超过实时吞吐就越来越慢直至卡死。
      // 源码率本来就只有 300kbps 量级，两种模式的画面肉眼无差，稳定性优先。
      // 抓帧节流由下面的 rVFC 泵 + encodeQueueSize 背压控制。
      latencyMode: 'realtime',
      avc: { format: 'annexb' }
    });

    // ---------- 音频：MediaElementSource -> PCM -> Node 端 ffmpeg 编 AAC ----------
    // Linux 版 Chromium/Chrome 都不带 WebCodecs 的 AAC 编码器（实测 isConfigSupported
    // 返回 false，MediaRecorder(audio/mp4) 里装的其实是 Opus），所以改走 PCM 路线：
    // 浏览器只负责从 video 元素抓原始 PCM，降采样到 16kHz 单声道后经 CDP 推给 Node，
    // 由 Node 端的 ffmpeg 编码成 AAC 再封装进 TS。
    // 关键：浏览器启动参数绝不能带 --mute-audio，否则音频图静音、抓到全 0 PCM。
    // 必须用 gain=0 静音扬声器（不影响采集）。
    // 音频图本身必须保留：createMediaElementSource 会把元素声音接管到音频图里，
    // 一旦不接管，声音涌向容器里那个假声卡（无时钟），媒体管线被拖住，video 停帧。
    var ac=null, amp=null, asrc=null, gain=null, audioErr='', audioCfg=null;
    var audioHits=0, audioPushed=0;
    try {
      ac = new AudioContext({ sampleRate: 48000 });
      if (ac.state === 'suspended') { try { ac.resume(); } catch (e) {} }
      asrc = ac.createMediaElementSource(v);
      amp = ac.createScriptProcessor(4096, 2, 2);
      gain = ac.createGain(); gain.gain.value = 0;
      // 48kHz 立体声 -> 16kHz 单声道：每 3 个采样取 1 个并做简单平均（抗混叠）。
      // 16kHz 单声道 f32le = 32KB/s，base64 后约 43KB/s，CDP 通道压力可控。
      amp.onaudioprocess = function(e){
        audioHits++;
        try {
          if(e.inputBuffer.numberOfChannels < 1) return;
          var L = e.inputBuffer.getChannelData(0);
          var R = e.inputBuffer.numberOfChannels > 1 ? e.inputBuffer.getChannelData(1) : L;
          var n = Math.floor(L.length/3);
          if(n < 1) return;
          var pcm = new Uint8Array(n*4);
          var dv = new DataView(pcm.buffer);
          for(var i=0;i<n;i++){
            var s = (L[i*3] + L[i*3+1] + L[i*3+2] + R[i*3] + R[i*3+1] + R[i*3+2]) / 6;
            dv.setFloat32(i*4, s, true);   // little-endian f32
          }
          // type=2: PCM 帧；ts 用 performance.now()/1000（秒），与视频同基准
          if(window.__rgPush) enqueue([2, toB64(pcm), performance.now()/1000], pcm.length);
          audioPushed++;
        }catch(err){ audioErr = String(err); }
      };
      asrc.connect(amp); amp.connect(gain); gain.connect(ac.destination);
      audioCfg = { codec:'aac', sampleRate:16000, channels:1, via:'ffmpeg-pcm', bitrate:32000 };
    } catch(e){ audioErr = String(e); }
    // 音频可能因为源「没有音轨/暂时静音」而一直不出帧，把 ac 拉起来再试一次
    if (ac && ac.state === 'suspended') { try { ac.resume(); } catch (e) {} }

    // 抓帧改用 requestVideoFrameCallback：跟着画面真正呈现的帧走。
    // 原来用 setTimeout(1000/fps) 定时采样，与源帧率不对齐，会出现重复帧、
    // 相位漂移，运动画面明显一顿一顿；定时器被抢占时还会成片丢帧。
    //
    // 【关键修复】旧实现是「pump() 里无条件再 arm 一次 rVFC」，而心跳兜底也会
    // 直接调 pump()，于是每触发一次兜底就多出一条 rVFC 续链，链数指数增长。
    // 实测 1 秒内调用了 153 次 encode（目标只有 12 次），瞬间把 CDP 通道打满：
    // 渲染主线程忙着 JSON.stringify/btoa 上百条报文 -> rVFC 停摆 -> 看门狗重建
    // -> 又一轮暴涨，这就是「视频流老是断、越重建越糟」的根因。
    // 现在用 chain 令牌保证任意时刻只有一条存活链，过期回调一律丢弃。
    var n=0, running=true, lastEnc=0, nextAt=0, tick=1000/fps, prevAt=0, skipped=0;
    var lastPlayTry = 0;
    var interval = Math.max(10, 1000/fps);
    var useRVFC = typeof v.requestVideoFrameCallback === 'function';
    var chain = 0, fbT = 0;

    // 播放器 SDK 在断流重连时会重建 video / 重建播放器 iframe，
    // 注入持有的旧元素随即失效（isConnected=false、readyState=0），
    // 而本地 document 里也找不到新元素 —— 泵还在跑却永远 encode 不出帧，
    // 表现为「注入成功、推十几帧后彻底没有新帧」。这里跨同源 frame 重新绑定。
    function findVideo(){
      try{
        var el = document.querySelector('video');
        if(el && el.isConnected) return el;
      }catch(e){}
      try{
        var w = window;
        for(var i=0; i<4 && w.parent && w.parent !== w; i++) w = w.parent;
        var topDoc = w.document;
        var found = topDoc.querySelector('video');
        if(found) return found;
        var ifs = topDoc.querySelectorAll('iframe');
        for(var j=0; j<ifs.length; j++){
          try{
            var fd = ifs[j].contentDocument;
            if(!fd) continue;
            var vv = fd.querySelector('video');
            if(vv) return vv;
          }catch(e){}
        }
      }catch(e){}
      return null;
    }

    function step(tok){
      if(!running || tok !== chain) return;   // 过期链：直接丢弃，绝不再续链
      clearTimeout(fbT); fbT = 0;
      var now = performance.now();
      // 元素失效就重新绑定，否则页面重连后永久停帧
      if(!v || !v.isConnected || (v.readyState === 0 && v.currentTime === 0)){
        var nv = findVideo();
        if(nv && nv !== v && nv.isConnected) v = nv;
      }
      // tick = 源帧间隔。用它做半帧容差，否则「源 25fps 想采 12fps」时
      // 简单比较 now-last>=interval 会被取整成 8.3fps，整整掉一档。
      if(prevAt) tick = Math.min(200, Math.max(4, now - prevAt));
      prevAt = now;
      try{
        if(v.readyState>=2 && !v.paused){
          if(!nextAt) nextAt = now;
          // 目标时刻按 interval 累加，长期平均才能贴住目标帧率；
          // 长时间停帧后不要追赶补帧，直接把基准拉回当前时刻。
          if(now - nextAt > interval*3) nextAt = now;
          if(now >= nextAt - tick/2){
            nextAt += interval;
            // 编码器积压时丢帧，不排队。software OpenH264 的 encodeQueueSize
            // 一旦涨起来就再也追不上，最后表现为「帧到了但久不出分片」。
            if(enc.encodeQueueSize <= 2){
              lastEnc = now;
              var frame = new VideoFrame(v, {timestamp: Math.round(now*1000)});
              enc.encode(frame, {keyFrame: (n++ % keyEvery)===0});
              frame.close();
            } else skipped++;
          }
        } else if(v.paused && now - lastPlayTry > 2000){
          // 播放器会自己暂停（缓冲耗尽、切源、HLS 窗口滚动），不主动拉一把就一直黑屏。
          // 每 2 秒试一次 play()，仍然不行就交给看门狗软重启/整页重建。
          lastPlayTry = now;
          try { v.play(); } catch(e){}
        }
      }catch(e){}
      arm();
    }

    function arm(){
      if(!running) return;
      var tok = ++chain;
      if(useRVFC && !v.paused) v.requestVideoFrameCallback(function(){ step(tok); });
      else setTimeout(function(){ step(tok); }, 50);
      // 兜底：标签页被压到后台时 rVFC 会成段停摆（实测 1.5s 只回调 1 次），
      // 只靠回调续链会让泵永久停摆，表现为「注入成功但只出十几帧」。
      // 注意这里只是让当前这条链提前走一步，不会新增链。
      fbT = setTimeout(function(){ if(tok === chain) step(tok); }, 700);
    }
    arm();

    window.__rgStreamer = {
      stop: function(){
        running=false; chain++;
        try{clearTimeout(fbT);}catch(e){}
        try{clearTimeout(flushT);}catch(e){}
        try{flush();}catch(e){}
        try{enc.close();}catch(e){}
        try{if(amp){amp.onaudioprocess=null;amp.disconnect();}}catch(e){}
        try{if(gain)gain.disconnect();}catch(e){}
        try{if(asrc)asrc.disconnect();}catch(e){}
        try{if(ac)ac.close();}catch(e){}
      },
      // 诊断用：外部可以读数确认「泵是否还在正常节奏上」
      stat: function(){
        return { running: running, chains: chain, frames: n, skipped: skipped,
          queueSize: enc.encodeQueueSize, batches: sentBatches, items: sentItems,
          queued: queue.length, rs: v.readyState, paused: v.paused,
          ct: Math.round(v.currentTime*100)/100,
          audioHits: audioHits, audioPushed: audioPushed,
          audioErr: audioErr, audioState: ac ? ac.state : 'none',
          muted: v.muted, volume: v.volume };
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
  return expr.replace(/\b(FPS|KEYEVERY|BITRATE|AUDIO)\b/g, k => String(values[k]));
}

// 探测当前浏览器能否用 WebCodecs 编 AAC。开源 Chromium 不带 AAC 编码器，
// 这个探测结果是 0，音频链路直接跳过，省得每帧都报 closed codec。
let aacSupported = null;
async function probeAac(client, contextId) {
  if (aacSupported !== null) return aacSupported;
  try {
    const r = await client.evaluate(`AudioEncoder.isConfigSupported(
      {codec:'mp4a.40.2', sampleRate:48000, numberOfChannels:2, bitrate:128000}
    ).then(x => !!x.supported).catch(() => false)`, contextId);
    aacSupported = r === true;
  } catch {
    aacSupported = false;
  }
  if (!aacSupported) log('提示：当前 Chromium 不支持 AAC 编码，本次采集只推视频（无音频）');
  return aacSupported;
}

// 关闭历史遗留的播放器标签页：headless 下同一浏览器只有「前台」标签页能出帧，
// 旧页面既不出帧（VideoFrame 报 Invalid source state）又占 CPU，还会让新页面被压住。
async function closeStalePlayerTabs(keepId) {
  try {
    const targets = await listTargets(cfg.debugPort);
    for (const t of targets) {
      if (t.type !== 'page' || t.id === keepId) continue;
      if (!(t.url || '').includes('/websdk/player/')) continue;
      await closeTarget(cfg.debugPort, t.id);
    }
  } catch { /* ignore */ }
}

// 16kHz 单声道 AAC-LC 的 AudioSpecificConfig：aot=2(LC) srIdx=8(16k) ch=1
// （tsmux.parseASC 解析 0x14 0x10 -> profile=1, srIndex=8, channels=1）
// 16kHz 单声道 AAC-LC 的 AudioSpecificConfig：AOT=2(5bit) | srIdx=8(4bit,16000) | ch=1(4bit)
// 位串 00010 1000 0001 -> 0x14 0x08。（0x14 0x10 是 16k 双声道，和 ffmpeg -ac 1 的实际帧不匹配，
// 会让解码器报 channel element not allocated / 采样率乱掉。）
const ASC_16K_MONO = Buffer.from([0x14, 0x08]);
const AAC_FRAME_DUR = 1024 / 16000;   // AAC-LC 每帧 1024 采样 @16k = 0.064s

// 为一路流创建常驻 ffmpeg：stdin 收 f32le 16k mono PCM，stdout 出 ADTS AAC。
// stdout 边读边拆 ADTS 帧（同步字 0xFFF1），剥掉 7 字节头后送入 TSMuxer。
// pts 用「首帧输出时刻 + 帧序号×帧时长」推算，避免依赖 ffmpeg 输出时间戳。
function createPcmEncoder(rec) {
  let ff;
  try {
    ff = spawn('ffmpeg', [
      '-y', '-loglevel', 'error',
      '-f', 'f32le', '-ar', '16000', '-ac', '1', '-i', 'pipe:0',
      '-c:a', 'aac', '-b:a', '32k', '-ar', '16000', '-ac', '1',
      '-f', 'adts', 'pipe:1'
    ], { stdio: ['pipe', 'pipe', 'pipe'] });
  } catch (e) {
    log('ffmpeg 启动失败', e.message);
    return null;
  }
  let basePts = null;      // 首个 AAC 帧的 pts（秒，与视频同基准）
  let frames = 0;
  let acc = Buffer.alloc(0);
  let alive = true;
  // 时基对齐：视频 pts 来自浏览器 performance.now()（页面加载起算的相对秒），
  // 音频原来用 Node 的 Date.now()/1000（Unix 纪元秒），两条时间轴差十几个数量级。
  // TSMuxer 按 pts 排序后音频全被排到视频后面，HLSWriter 用 pts 差判断关键帧
  // 切分也全乱（3s 强制切片 / 单帧碎片），go2rtc 从段首取 SPS 时还常拿到 P 帧。
  // 这里用浏览器随 PCM 帧送来的页面时钟 ts 与本地墙钟做一次映射，把音频拉回页面时基。
  let clockShift = null;   // 页面时钟秒 - 本机墙钟秒

  ff.stdout.on('data', chunk => {
    acc = Buffer.concat([acc, chunk]);
    // 逐帧解析 ADTS：同步字 0xFF 0xF1(L)，frameLength 在头第 3~5 字节
    while (acc.length >= 7) {
      if (acc[0] !== 0xff || (acc[1] & 0xf0) !== 0xf0) {
        // 丢弃到下一个同步字
        let skip = 1;
        while (skip < acc.length - 1 && !(acc[skip] === 0xff && (acc[skip + 1] & 0xf0) === 0xf0)) skip++;
        acc = acc.subarray(skip);
        continue;
      }
      const flen = ((acc[3] & 0x03) << 11) | (acc[4] << 3) | ((acc[5] & 0xe0) >> 5);
      if (flen < 7 || flen > 8192) { acc = acc.subarray(2); continue; }
      if (acc.length < flen) break;   // 半帧，等下次
      const raw = Buffer.from(acc.subarray(7, flen));
      if (basePts === null) {
        // 页面当前时间 ≈ 本机墙钟 + clockShift；减去编码缓冲延迟
        basePts = Date.now() / 1000 + (clockShift === null ? 0 : clockShift) - 0.2;
      }
      const pts = basePts + frames * AAC_FRAME_DUR;
      try { rec.writer.pushAudio({ data: raw, pts, dur: AAC_FRAME_DUR, desc: ASC_16K_MONO }); } catch (e) {}
      frames++;
      rec.audioFrames = frames;
      acc = acc.subarray(flen);
    }
  });
  let errTail = '';
  ff.stderr.on('data', d => { errTail = (errTail + d.toString()).slice(-2000); rec.audioErr = errTail; });
  ff.on('error', e => { alive = false; rec.audioErr = 'ffmpeg: ' + e.message; });
  ff.on('exit', code => { alive = false; if (code !== 0 && code !== null) rec.audioErr = 'ffmpeg exit=' + code + ' ' + errTail; });

  return {
    write(pcm, pts) {
      if (clockShift === null && Number.isFinite(pts) && pts > 0 && pts < 1e7) {
        clockShift = pts - Date.now() / 1000;
      }
      if (alive && ff.stdin.writable) { try { ff.stdin.write(pcm); } catch (e) {} }
    },
    stop() {
      alive = false;
      try { ff.stdin.end(); } catch (e) {}
      try { ff.kill('SIGTERM'); } catch (e) {}
    }
  };
}

// 把一条帧记录写进 HLS 写入器。数组格式见 INJECT_EXPR 里的 enqueue()：
//   视频 [0, b64, ts, key?1:0]   音频PCM [2, b64, ts]   旧AAC [1, b64, ts, dur, desc]
function pushItem(rec, it) {
  if (!Array.isArray(it) || !it[1]) return;
  const buf = Buffer.from(it[1], 'base64');
  const pts = Number(it[2]) || Date.now() / 1000;
  if (it[0] === 2) {
    // PCM 帧：交给该流的常驻 ffmpeg 编成 AAC（输出在 stdout 回调里入 writer）。
    // 注意这里要把浏览器页面时钟的 ts 一起传进去校准时基，不能用默认的 Date.now()。
    if (rec.pcmEnc) rec.pcmEnc.write(buf, Number(it[2]));
  } else if (it[0] === 1) {
    // 兼容旧 WebCodecs AAC 帧：desc 是 AudioSpecificConfig
    rec.writer.pushAudio({
      data: buf, pts, dur: Number(it[3]) || 0.021333,
      desc: it[4] ? Buffer.from(it[4], 'base64') : null
    });
  } else {
    rec.writer.push({ data: buf, pts, key: it[3] === 1 || it[3] === true });
  }
}

// 在播放器页的各个执行上下文里寻找 video 并注入编码器。
async function injectEncoder(client, contexts, tries = 90) {
  for (let i = 0; i < tries; i++) {
    const cands = contexts.filter(c => (c.origin || '').includes('andmu') && c.auxData?.isDefault);
    for (const c of cands) {
      try {
        // PCM 路线不依赖浏览器 AAC 编码器，无需 probeAac，直接注入。
        const r = await client.evaluate(fillExpr(INJECT_EXPR, {
          FPS: cfg.fps, KEYEVERY: cfg.keyframeEvery, BITRATE: cfg.bitrate,
          AUDIO: 1
        }), c.id);
        const info = typeof r === 'string' ? JSON.parse(r) : r;
        if (info?.ok) return { ok: true, info };
      } catch { /* 上下文可能已销毁，继续轮询 */ }
    }
    if (i < tries - 1) await new Promise(r => setTimeout(r, 1000));
  }
  return { ok: false };
}

// 抓帧泵挂在播放器 iframe 的执行上下文里，主上下文取不到。
// 逐个上下文试，返回第一个非空结果（诊断读数、泵状态都靠它）。
async function evalInStreamer(rec, expr) {
  if (!rec.client || rec.client.closed) return null;
  for (const c of rec.contexts || []) {
    try {
      const r = await rec.client.evaluate(expr, c.id);
      if (r !== null && r !== undefined && r !== 'null') return r;
    } catch { /* 上下文可能已销毁 */ }
  }
  return null;
}

// 软重启：不重新申请票据、不新建标签页，只在现有播放器页里重新注入编码器。
// 绝大多数「没帧」是标签页被判到后台、抓帧泵停摆导致的，页面和播放器本身还活着；
// 这时直接重建整页要去 videoteam 重新申请播放器票据（该接口有 000001 限频），
// 越重建越申请不到，形成「重建风暴」。软重启把这条路径切断。
async function softRestart(key) {
  const rec = state.streams.get(key);
  if (!rec || !rec.client || rec.client.closed) return false;
  const c = rec.client;
  try { await c.send('Page.bringToFront'); } catch { /* ignore */ }
  // 停掉旧泵（如果有），再重新注入
  try { await c.evaluate('window.__rgStreamer && window.__rgStreamer.stop()'); } catch { /* ignore */ }
  // 页面里 video 暂停了就点一下播放，恢复解码
  try {
    await c.evaluate(`(function(){var v=document.querySelector('video');
      if(!v) return 'no';
      if(v.paused){ try{ v.play(); }catch(e){} }
      return JSON.stringify({rs:v.readyState, paused:v.paused});})()`);
  } catch { /* ignore */ }
  const before = rec.lastFrame;
  const r = await injectEncoder(c, rec.contexts || [], 4);
  if (!r.ok) return false;
  // 给 2.5 秒看是否真的有帧回来，没有就算失败
  for (let i = 0; i < 5; i++) {
    await new Promise(res => setTimeout(res, 500));
    if (rec.lastFrame > before) return true;
  }
  return false;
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
  await closeStalePlayerTabs(target.id);
  const client = await new CDPClient(target.webSocketDebuggerUrl, key).connect();
  const contexts = [];
  client.on('Runtime.executionContextCreated', p => contexts.push(p.context));

  await client.send('Runtime.enable');
  await client.send('Page.enable');
  // headless 下只有「前台」标签页能收到 BeginFrame：被首页等标签页压住时
  // requestVideoFrameCallback / requestAnimationFrame 会直接停摆（实测 1.5s 仅 1 次），
  // 抓帧泵的续链随之断掉——表现为注入成功却只出十几帧就再无新帧。
  try { await client.send('Page.bringToFront'); } catch { /* ignore */ }
  await client.send('Runtime.addBinding', { name: '__rgPush' });

  // go2rtc 的 HLS 读取器是从播放列表里最旧的分片开始顺序读的，
  // 保留窗口越大延迟越高。1 秒分片 + 保留 4 个 ≈ 2~3 秒延迟，
  // 同时留够余量，避免播放器偶尔落后一拍就撞上已删除的分片。
  const writer = new HLSWriter(cfg.hlsDir, key, cfg.segmentSeconds, cfg.keepSegments);
  const rec = { writer, client, targetId: target.id, device, status: 'starting', error: '',
    timer: null, watchdog: null, audioErr: '', lastFrame: 0, createdAt: Date.now(),
    contexts, restarts: 0, lastRestartAt: 0, recovering: false, audioFrames: 0, pcmEnc: null };
  // PCM -> AAC 编码器：一路流一个常驻 ffmpeg 子进程
  rec.pcmEnc = createPcmEncoder(rec);
  state.streams.set(key, rec);

  client.on('Runtime.bindingCalled', p => {
    if (p.name !== '__rgPush') return;
    let m;
    try { m = JSON.parse(p.payload); } catch (e) { rec.error = e.message; return; }
    if (m.error) { rec.error = m.error; return; }
    try {
      // 新格式：{b:[[0|1, b64, ts, key?, dur?, desc?], ...]}，一条报文带一批帧
      if (Array.isArray(m.b)) {
        for (const it of m.b) pushItem(rec, it);
        if (m.b.length) { rec.lastFrame = Date.now(); rec.status = 'live'; }
        return;
      }
      // 兼容旧格式（单帧）
      if (m.b64) {
        pushItem(rec, m.type === 'a'
          ? [1, m.b64, m.ts, m.dur, m.desc]
          : [0, m.b64, m.ts, m.key ? 1 : 0]);
        rec.lastFrame = Date.now();
        rec.status = 'live';
      }
    } catch (e) { rec.error = e.message; }
  });

  // 等待 iframe 内 video 就绪并注入编码器
  const r0 = await injectEncoder(client, contexts, 90);
  const injected = r0.ok;
  if (injected) {
    const info = r0.info;
    rec.audioErr = info.audioErr || '';
    const aud = info.audio ? `${info.audio.codec}/${info.audio.sampleRate}Hz/${info.audio.channels}ch` : '不可用';
    log(`[${key}] 编码注入成功 ${info.w}x${info.h} 视频H264 音频${aud}`
      + `${info.audioErr ? ' (audioErr=' + info.audioErr + ')' : ''}`
      + `${info.audioState && info.audioState !== 'running' ? ' (audioContext=' + info.audioState + ')' : ''}`
      + ` 目标 ${info.fps}fps / 关键帧 ${info.keyEvery} 帧 / ${cfg.segmentSeconds}s 分片`
      + `${info.rvfc ? ' [rVFC]' : ' [timer]'}`);
  } else {
    rec.status = 'error';
    rec.error = '未能在播放器 iframe 中定位可用 video';
    log(`[${key}]`, rec.error);
  }

  // 申请 URL、新建标签页过程中焦点可能被其它页面抢走，注入后再置前一次。
  try { await client.send('Page.bringToFront'); } catch { /* ignore */ }

  // 播放器票据 5 分钟过期。默认按需换票（refreshSeconds=0）：只要画面还在出帧，
  // 就不去动它——定时换票本身必然产生 20~60 秒黑屏，比「票据过期」更伤。
  // 需要定时换票的场景，在配置里写 refresh_seconds: 240 即可恢复。
  if (cfg.refreshSeconds > 0) {
    rec.timer = setInterval(async () => {
      // 旧的定时器可能还活着（例如流已被替换），必须先确认自己仍是当前那一路，
      // 否则会把新流停掉再建一条，刷新频率越滚越高。
      if (state.streams.get(key) !== rec) return;
      log(`[${key}] 定时换票（每 ${cfg.refreshSeconds}s）`);
      await stopStream(key);
      try { await attachPlayer(device); } catch (e) { log(`[${key}] 刷新失败`, e.message); }
    }, cfg.refreshSeconds * 1000);
    rec.timer.unref?.();
  }

  // 看门狗：URL 可能提前失效、页面可能卡死，只等 240 秒定时器会让画面长时间黑屏。
  // 策略改成三级：软重启 -> 退避 -> 整页重建，避免「重建风暴」。
  rec.watchdog = setInterval(async () => {
    if (state.streams.get(key) !== rec) return;
    if (rec.recovering) return;   // 上一轮恢复还没跑完，别叠加重建
    const now = Date.now();
    // 新建的流有预热期：申请票据 + 开播放器页 + 等 HLS 起播，实测 15~25 秒。
    // 这段时间没帧是正常的，按「断流」处理会在页面还没起播时就把自己打断，
    // 结果每次 4 分钟刷新都变成「软重启->整页重建」两轮空转，缺口反而更大。
    if (now - rec.createdAt < 45000) return;
    let reason = '';
    if (rec.status === 'live') {
      // 阈值 15s：编码+聚批+分片落盘本身有 1~3s 抖动，8s 太敏感，
      // 会把「只是慢了一拍」误判成断流，于是自激重建。
      const age = rec.lastFrame ? now - rec.lastFrame : -1;
      if (age > 15000) reason = `${Math.round(age / 1000)}s 未收到新帧`;
    } else if (now - rec.createdAt > 90000) {
      reason = `状态 ${rec.status} 持续超过 90s${rec.error ? `(${rec.error})` : ''}`;
    }
    if (!reason) return;

    // 连续重建说明多半是上游限频（videoteam 返回 000001）或网络抖动，
    // 猛烈重建只会把限频打得更死。第 4 次起按 10s/20s/40s/80s… 指数退避。
    const gap = rec.restarts <= 3 ? 0 : Math.min(180000, 10000 * Math.pow(2, rec.restarts - 4));
    if (gap && now - rec.lastRestartAt < gap) {
      log(`[${key}] ${reason}，重建退避中（${Math.round((now - rec.lastRestartAt) / 1000)}s/${Math.round(gap / 1000)}s）`);
      return;
    }
    rec.recovering = true;
    try {
      log(`[${key}] ${reason}，先尝试软重启（不重申请票据）`);
      if (await softRestart(key)) {
        rec.status = 'live';
        rec.error = '';
        log(`[${key}] 软重启恢复出帧`);
        return;
      }
      rec.restarts++;
      rec.lastRestartAt = Date.now();
      log(`[${key}] 软重启无效，整页重建（第 ${rec.restarts} 次）`);
      await stopStream(key);
      try { await attachPlayer(device); } catch (e) { log(`[${key}] 重建失败`, e.message); }
    } finally {
      rec.recovering = false;
    }
  }, 5000);
  rec.watchdog.unref?.();

  // 焦点可能被首页标签页或用户操作抢走，被压住的标签页会立刻停止出帧。
  // 每 5 秒把播放器页置前一次，成本极低，能挡住绝大多数「跑到一半没帧」。
  rec.frontTimer = setInterval(() => {
    if (state.streams.get(key) !== rec) return;
    // 顺手把泵的计数记下来，出问题时能一眼看出是「泵停了」还是「泵在跑但没数据」
    evalInStreamer(rec, 'JSON.stringify(window.__rgStreamer && window.__rgStreamer.stat ? window.__rgStreamer.stat() : null)')
      .then(s => { if (s) { try { rec.pumpStat = JSON.parse(s); } catch { rec.pumpStat = s; } } })
      .catch(() => {});
    client.send('Page.bringToFront').catch(() => {});
  }, 5000);
  rec.frontTimer.unref?.();
}

async function stopStream(key) {
  const rec = state.streams.get(key);
  if (!rec) return;
  if (rec.timer) clearInterval(rec.timer);
  if (rec.watchdog) clearInterval(rec.watchdog);
  if (rec.frontTimer) clearInterval(rec.frontTimer);
  try { await rec.client.evaluate('window.__rgStreamer && window.__rgStreamer.stop()'); } catch { /* ignore */ }
  rec.client.close();
  await closeTarget(cfg.debugPort, rec.targetId);
  try { rec.pcmEnc && rec.pcmEnc.stop(); } catch { /* ignore */ }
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
        restarts: s.restarts,
        segments: s.writer.sequence,
        pump: s.pumpStat || null,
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
  state.server = startHTTP();
  try {
    await startAll();
  } catch (e) {
    // 首次启动常常还没登录、也还没导入设备，采集失败属正常；
    // 这里只记日志，保持 HTTP 常驻，等用户在网页里导入后再由 /refresh 触发。
    log('启动采集失败（服务继续运行）', e.message);
  }
}

// 退出时尽快让出 1985 端口。父进程（rg）杀掉插件后 3 秒内发现端口还被占用，
// 就会判定「端口被占用」并退避 2 分钟才重试——一次普通重启被放大成两分钟空档。
// 这里收到信号就立刻停流、关监听、退出；最坏 2.5 秒强制退出兜底。
let shuttingDown = false;
async function shutdown(sig) {
  if (shuttingDown) return;
  shuttingDown = true;
  log(`收到 ${sig}，正在退出`);
  const hard = setTimeout(() => process.exit(0), 2500);
  hard.unref?.();
  try {
    for (const key of [...state.streams.keys()]) await stopStream(key);
  } catch { /* ignore */ }
  try { state.server?.close(); } catch { /* ignore */ }
  // 浏览器是我们起的子进程，跟着一起收掉，避免留下占着 profile 的孤儿
  try { state.edgeProc?.kill('SIGKILL'); } catch { /* ignore */ }
  process.exit(0);
}

process.on('SIGINT', () => shutdown('SIGINT'));
process.on('SIGTERM', () => shutdown('SIGTERM'));

main();
