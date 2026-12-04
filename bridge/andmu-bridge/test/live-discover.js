'use strict';

// 手工联调脚本：用已登录的浏览器 profile 调用和目设备列表接口，
// 验证账号发现逻辑与一次性播放器地址申请。
//
// 用法: node test/live-discover.js [profileDir] [debugPort]
// profileDir 也可通过 ANDMU_TEST_PROFILE 指定。
const fs = require('node:fs');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { CDPClient, createTarget, listTargets, waitDebugPort } = require('../lib/cdp');
const andmu = require('../lib/andmu');

const profile = process.argv[2] || process.env.ANDMU_TEST_PROFILE
  || path.join(process.cwd(), '.edge-test-profile');
const port = Number(process.argv[3] || 9224);
const HOME = 'https://www.andmu.cn/mine/hubs/monitor';

function findBrowser() {
  const candidates = [
    process.env.ANDMU_TEST_BROWSER,
    'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe',
    'C:/Program Files/Microsoft/Edge/Application/msedge.exe',
    '/usr/bin/microsoft-edge', '/usr/bin/chromium', '/usr/bin/google-chrome'
  ].filter(Boolean);
  for (const c of candidates) if (fs.existsSync(c)) return c;
  throw new Error('未找到 Edge/Chrome，请设置 ANDMU_TEST_BROWSER');
}

function mask(s) {
  return String(s || '').replace(/^(.{3}).+(.{4})$/, '$1****$2');
}

(async () => {
  if (!await waitDebugPort(port, 700)) {
    fs.mkdirSync(profile, { recursive: true });
    spawn(findBrowser(), [
      `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`,
      '--no-first-run', '--no-default-browser-check', '--no-sandbox',
      '--disable-background-timer-throttling', '--disable-renderer-backgrounding',
      '--autoplay-policy=no-user-gesture-required', HOME
    ], { stdio: 'ignore' });
    if (!await waitDebugPort(port, 20000)) throw new Error('调试端口未就绪');
  }
  let t = (await listTargets(port)).find(x => x.type === 'page' && x.url.includes('www.andmu.cn'));
  if (!t) t = await createTarget(port, HOME);
  const c = await new CDPClient(t.webSocketDebuggerUrl, 'discover').connect();
  await c.send('Runtime.enable');
  await new Promise(r => setTimeout(r, 3000));
  let url = await c.evaluate('location.href');
  console.log('URL:', url);
  if (url.includes('login')) {
    const cred = await andmu.getStoredCredentials(c);
    console.log('使用浏览器保存的账号自动登录:', mask(cred.username));
    await andmu.login(c, cred.username, cred.password);
    await c.send('Page.enable').catch(() => {});
    await c.send('Page.navigate', { url: HOME });
    await new Promise(r => setTimeout(r, 5000));
  }
  const devices = await andmu.discoverDevices(c);
  console.log('设备数:', devices.length);
  console.log(JSON.stringify(devices, null, 2));
  if (devices[0]) {
    const playerURL = await andmu.getPlayerURL(c, devices[0]);
    console.log('播放器地址申请成功，长度:', playerURL.length);
  }
  c.close();
  process.exit(0);
})().catch(e => { console.error('失败:', e.message); process.exit(1); });
