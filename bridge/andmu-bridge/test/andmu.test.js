'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { signBody, normalizeDevice, decryptStoredPassword } = require('../lib/andmu');
const { TSMuxer, crc32, encodePTS } = require('../lib/tsmux');
const { HLSWriter, safeKey } = require('../lib/hls');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

test('Parameters-Auth 使用字典序 JSON + authKey', () => {
  const a = signBody({ url: '/v3/a', token: 'FROM_SESSION' });
  const expectedOrder = JSON.stringify({
    authKey: 'BBE9248B47D7BDDB10D21E62E52A397D',
    token: 'FROM_SESSION',
    url: '/v3/a'
  });
  const crypto = require('node:crypto');
  assert.equal(a, crypto.createHash('md5').update(expectedOrder).digest('hex'));
  assert.notEqual(signBody({ url: '/v3/b' }), a);
});

test('可解密浏览器保存的 CryptoJS AES192 密码', () => {
  const crypto = require('node:crypto');
  const pass = 'BBE9248B47D7BDDB10D21E62E52A397D';
  let d = Buffer.alloc(0), prev = Buffer.alloc(0);
  while (d.length < 40) {
    prev = crypto.createHash('md5').update(Buffer.concat([prev, Buffer.from(pass)])).digest();
    d = Buffer.concat([d, prev]);
  }
  const enc = crypto.createCipheriv('aes-192-cbc', d.subarray(0, 24), d.subarray(24, 40));
  const hex = enc.update('TestPass123', 'utf8', 'hex') + enc.final('hex');
  assert.equal(decryptStoredPassword(hex), 'TestPass123');
});

test('normalizeDevice 兼容分组接口字段', () => {
  const d = normalizeDevice({ camId: '12345678', mac: 'AABBCCDDEEFF', status: 1, imei: 'x', playtoken: 't' });
  assert.equal(d.mac, 'AABBCCDDEEFF');
  assert.equal(d.deviceId, 'xxxxS_aabbccddeeff');
  assert.equal(d.online, true);
  assert.equal(d.token, 't');
});

test('TS muxer 输出 188 字节对齐的 PAT/PMT/PES', () => {
  const mux = new TSMuxer();
  const nal = Buffer.concat([
    Buffer.from([0, 0, 0, 1, 0x67, 0x42]),
    Buffer.from([0, 0, 0, 1, 0x68, 0xce]),
    Buffer.from([0, 0, 0, 1, 0x65, 0x88, 0x84])
  ]);
  const out = mux.mux([{ data: nal, pts: 1.5, key: true }]);
  assert.ok(out.length >= 188 * 3);
  assert.equal(out.length % 188, 0);
  assert.equal(out[0], 0x47);
  assert.equal(out[1] & 0x1f, 0);
  assert.equal(crc32(Buffer.from('123456789')), 0xcbf43926);
  assert.equal(encodePTS(0)[0], 0x21);
});

test('HLSWriter 生成播放列表并按序列滚动', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'rg-hls-'));
  try {
    const w = new HLSWriter(dir, 'CMCC-V1/测试', 1, 3);
    const data = Buffer.from([0, 0, 0, 1, 0x65, 1, 2, 3]);
    for (let i = 0; i < 9; i++) w.push({ data, pts: i * 2, key: true });
    assert.equal(w.sequence, 4);
    const list = fs.readFileSync(path.join(w.dir, 'index.m3u8'), 'utf8');
    assert.match(list, /#EXT-X-MEDIA-SEQUENCE:1/);
    assert.match(list, /seg-000003\.ts/);
    assert.equal(fs.existsSync(path.join(w.dir, 'seg-000000.ts')), false);
    assert.equal(safeKey('a b/c'), 'a_b_c');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
