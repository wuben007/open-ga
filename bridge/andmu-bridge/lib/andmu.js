'use strict';

const crypto = require('node:crypto');

const AUTH_KEY = 'BBE9248B47D7BDDB10D21E62E52A397D';
const APP_NAME = 'andmu-fe-mine';
const APP_VERSION = '0.1.0';
const DEFAULT_PRIVS = [
  'camera_common_event', 'camera_common_cloudcontrol', 'camera_common_playback',
  'camera_settings_', 'camera_settings_addCam', 'camera_common_',
  'camera_settings_microphone', 'camera_settings_nightVision', 'camera_settings_HDVideo',
  'camera_common_voice', 'camera_settings_changeName', 'camera_settings_modWIFI',
  'camera_settings_screenshot', 'camera_settings_alerts', 'camera_common_relay',
  'camera_settings_rotate', 'camera_settings_mute', 'camera_settings_removeCam',
  'camera_', 'camera_settings_deleteVideo', 'camera_settings_closeCam',
  'camera_settings_showStatus', 'camera_settings_sensitivity',
  'camera_common_warninginfo', 'camera_settings_light', 'camera_no_offline_video',
  'camera_common_fullscreen', 'camera_common_timeline', 'camera_common_timeline_range',
  'camera_common_volume', 'camera_common_scala', 'camera_common_toggle_playback',
  'camera_common_playbutton', 'camera_common_playtime'
].join('#');

function md5(s) { return crypto.createHash('md5').update(s).digest('hex'); }

// CryptoJS createCipher/createDecipher('aes192', passphrase) 的 OpenSSL KDF。
function evpBytesToKey(passphrase, keyLen, ivLen) {
  let d = Buffer.alloc(0);
  let prev = Buffer.alloc(0);
  const pw = Buffer.from(passphrase, 'utf8');
  while (d.length < keyLen + ivLen) {
    prev = crypto.createHash('md5').update(Buffer.concat([prev, pw])).digest();
    d = Buffer.concat([d, prev]);
  }
  return { key: d.subarray(0, keyLen), iv: d.subarray(keyLen, keyLen + ivLen) };
}

// 浏览器 localStorage 中 custom_pwd 是 CryptoJS AES192(authKey) 加密后的十六进制串。
function decryptStoredPassword(hex) {
  if (!hex) return '';
  const { key, iv } = evpBytesToKey(AUTH_KEY, 24, 16);
  const d = crypto.createDecipheriv('aes-192-cbc', key, iv);
  let out = d.update(String(hex), 'hex', 'utf8');
  out += d.final('utf8');
  return out;
}

async function getStoredCredentials(client) {
  const raw = await client.evaluate(`JSON.stringify({
    username: localStorage.getItem('custom_username') || '',
    pwd: localStorage.getItem('custom_pwd') || ''
  })`);
  const o = typeof raw === 'string' ? JSON.parse(raw) : raw;
  return { username: o.username || '', password: decryptStoredPassword(o.pwd) };
}

// 用用户名+密码登录。password 可为明文；登录接口与前端一致传 md5。
async function login(client, account, password) {
  if (!account || !password) throw new Error('缺少和目账号或密码');
  const env = await browserEnv(client);
  const body = enrich({
    parameters: {
      account: String(account),
      type: '0',
      password: /^[0-9a-f]{32}$/i.test(password) ? password.toLowerCase() : md5(password)
    }
  }, env);
  // 登录接口的 serverName 由 SDK 默认值覆盖：显式传完整 endpoint
  const payload = JSON.stringify(body);
  const headers = JSON.stringify(buildHeaders(body));
  const expr = `(async function(){
    const body=${payload}, headers=${headers};
    const r=await fetch('/fe-server/api/app/andmu-web/user/login',{
      method:'POST',credentials:'same-origin',headers,body:JSON.stringify(body)
    });
    const text=await r.text();
    if(r.status!==200) return {__http_error:r.status,text};
    try{return JSON.parse(text);}catch(e){return {__json_error:e.message,text};}
  })()`;
  const out = await client.evaluate(expr);
  if (!out || out.__http_error || out.__json_error || out.resultCode !== '000000') {
    throw new Error(`和目登录失败: ${JSON.stringify(out)}`);
  }
  return out;
}

// 复刻和目前端 SDK 的 Parameters-Auth：按 key 字典序排列请求体，追加 authKey，
// 再对 JSON.stringify 结果取 md5。
function signBody(body) {
  const all = { ...body, authKey: AUTH_KEY };
  const sorted = {};
  for (const k of Object.keys(all).sort()) sorted[k] = all[k];
  return md5(JSON.stringify(sorted));
}

function buildHeaders(body) {
  return {
    Accept: 'application/json',
    'Content-Type': 'application/json;charset=utf-8',
    'Parameters-Auth': signBody(body),
    'APP-Name': APP_NAME,
    'APP-Version': APP_VERSION
  };
}

// 在 www.andmu.cn 页面上下文中调用 /fe-server/api/<serverName>。
// 使用页面 fetch 以携带同源会话上下文。
async function apiPost(client, serverName, body) {
  const payload = JSON.stringify(body);
  const headers = JSON.stringify(buildHeaders(body));
  const expr = `(async function(){
    const body = ${payload};
    const headers = ${headers};
    const r = await fetch('/fe-server/api/${serverName}', {
      method:'POST', credentials:'same-origin', headers, body: JSON.stringify(body)
    });
    const text = await r.text();
    if (r.status !== 200) return {__http_error:r.status, text};
    try { return JSON.parse(text); } catch(e) { return {__json_error:e.message, text}; }
  })()`;
  const out = await client.evaluate(expr);
  if (!out || out.__http_error || out.__json_error) {
    throw new Error(`和目 API ${serverName} 失败: ${JSON.stringify(out)}`);
  }
  if (out.resultCode !== '000000') {
    throw new Error(`和目 API ${serverName} 返回 ${out.resultCode}: ${out.resultMsg}`);
  }
  return out;
}

function enrich(body, env) {
  return {
    ...body,
    phoneModel: env.phoneModel || 'chrome',
    os: env.os || 'Win32',
    osVersion: env.osVersion || '10.0',
    netType: 'none',
    imei: 'fake-' + crypto.randomUUID(),
    phoneName: env.phoneName || 'Google Inc.'
  };
}

async function getEnv(client) {
  const out = await apiPost(client, 'get-env', enrich({}, await browserEnv(client)));
  return out.data || 'pro';
}

async function browserEnv(client) {
  const expr = `(function(){
    var ua=navigator.userAgent.toLowerCase();
    var m=ua.match(/(msie|firefox|chrome|opera|version).*?([\\d.]+)/);
    return {phoneModel:m?m[1]:'chrome', os:navigator.platform, osVersion:m?m[2]:'10.0', phoneName:navigator.vendor};
  })()`;
  return (await client.evaluate(expr)) || {};
}

// 查询账号下全部摄像头（自动分页，覆盖一个账号多台设备的情况）。
async function discoverDevices(client, pageSize = 100) {
  const env = await browserEnv(client);
  const all = [];
  let page = 1;
  let total = 0;
  for (let guard = 0; guard < 50; guard++) {
    const body = enrich({
      token: 'FROM_SESSION',
      url: '/v3/dhap/cms/queryUserCameraList',
      parameters: { page, pageSize }
    }, env);
    const out = await apiPost(client, 'videoteam', body);
    const list = Array.isArray(out.data) ? out.data : (out.data?.cameraList || []);
    total = out.total ?? list.length;
    for (const d of list) all.push(normalizeDevice(d));
    if (all.length >= total || list.length < pageSize) break;
    page++;
  }
  return all;
}

function normalizeDevice(d) {
  const mac = String(d.camMac || d.mac || '').toUpperCase();
  return {
    camId: String(d.camId || ''),
    mac,
    deviceId: 'xxxxS_' + mac.toLowerCase(),
    name: d.camName || d.name || mac,
    model: d.camModelName || d.model || '',
    online: Number(d.online ?? d.camState ?? d.status ?? 0) > 0,
    token: d.token || d.playtoken || '',
    shareInfo: d.shareInfo || '',
    splitScreenMode: Number(d.splitScreenMode || 0),
    abilityPlatform: Number(d.abilityPlatform || 0),
    thumbnailUrl: d.thumbnailUrl || ''
  };
}

// 申请一次性播放器 URL（5 分钟有效，不能缓存）。
async function getPlayerURL(client, device) {
  const env = await browserEnv(client);
  const platform = device.abilityPlatform || 10;
  const expandParams = platform === 10 || platform === 11
    ? JSON.stringify({ env: await getEnv(client), videoPrivs: DEFAULT_PRIVS, parentOrigin: 'www.andmu.cn' })
    : JSON.stringify({ platform: 'onenet', videoPrivs: DEFAULT_PRIVS, parentOrigin: 'www.andmu.cn' });
  const body = enrich({
    token: 'FROM_SESSION',
    url: '/v3/dhap/websdk/player',
    parameters: {
      token: device.token,
      deviceId: device.deviceId,
      expandParams
    }
  }, env);
  const out = await apiPost(client, 'videoteam', body);
  if (!out.data?.url) throw new Error('播放器接口未返回 URL');
  return out.data.url;
}

module.exports = {
  signBody, buildHeaders, discoverDevices, normalizeDevice, getPlayerURL, apiPost,
  login, getStoredCredentials, decryptStoredPassword, DEFAULT_PRIVS
};
