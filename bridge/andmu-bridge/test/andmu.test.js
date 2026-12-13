'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { signBody, normalizeDevice, decryptStoredPassword } = require('../lib/andmu');
const { TSMuxer, crc32, encodePTS, parseASC, adtsHeader, VIDEO_PID, AUDIO_PID, PMT_PID } = require('../lib/tsmux');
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
  // CRC-32/MPEG-2（非反射，poly 0x04C11DB7），不是 zlib 的 0xCBF43926
  assert.equal(crc32(Buffer.from('123456789')), 0x0376e6e7);
  assert.equal(encodePTS(0)[0], 0x21);
});

test('PSI 包带 pointer_field，且 section_length 与实际长度一致', () => {
  const out = new TSMuxer().mux([{ data: Buffer.from([0, 0, 0, 1, 0x65, 1]), pts: 0, key: true }]);

  const pat = out.subarray(0, 188);
  assert.equal(pat[4], 0x00, 'PAT 负载首字节必须是 pointer_field');
  assert.equal(pat[5], 0x00, 'table_id 应为 0x00');
  assert.equal(((pat[6] & 0x0f) << 8) | pat[7], 13, 'PAT section_length');
  // 段尾 CRC 必须自洽：把 CRC 一起再算一遍结果为 0
  const patSection = pat.subarray(5, 5 + 3 + 13);
  assert.equal(crc32(patSection), 0, 'PAT CRC 应自洽');

  const pmt = out.subarray(188, 376);
  assert.equal(pmt[4], 0x00, 'PMT 负载首字节必须是 pointer_field');
  assert.equal(pmt[5], 0x02, 'table_id 应为 0x02');
  assert.equal(((pmt[6] & 0x0f) << 8) | pmt[7], 23, 'PMT section_length（含音视频两路 ES）');
  const pmtSection = pmt.subarray(5, 5 + 3 + 23);
  assert.equal(crc32(pmtSection), 0, 'PMT CRC 应自洽');
});

test('PES 头 header_data_length 只计 PTS，不夹带填充字节', () => {
  const out = new TSMuxer().mux([{ data: Buffer.from([0, 0, 0, 1, 0x65, 1, 2, 3]), pts: 2, key: true }]);
  // 跳过 PAT/PMT 两个包，找第一个带 PUSI 的视频包
  let off = 188 * 2;
  while (off < out.length && !(out[off + 1] & 0x40)) off += 188;
  const p = out.subarray(off, off + 188);
  // 该包带 PCR，负载从第 12 字节开始
  const pes = p.subarray(12);
  assert.equal(pes[0], 0x00);
  assert.equal(pes[1], 0x00);
  assert.equal(pes[2], 0x01);
  assert.equal(pes[3], 0xe0);
  assert.equal(pes[6] & 0xc0, 0x80, "PES flags 应为 '10'");
  assert.equal(pes[8], 5, 'header_data_length 应为 5（仅 PTS）');
  // 紧接着就是 Annex-B 起始码
  assert.equal(pes[14], 0x00);
  assert.equal(pes[17], 0x01);
});

test('HLSWriter 生成播放列表并按序列滚动', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'rg-hls-'));
  try {
    // 分片跟随关键帧切分：每个 chunk 都是关键帧、间隔 2s，于是一片一帧。
    const w = new HLSWriter(dir, 'CMCC-V1/测试', 1, 3);
    const data = Buffer.from([0, 0, 0, 1, 0x65, 1, 2, 3]);
    for (let i = 0; i < 9; i++) w.push({ data, pts: i * 2, key: true });
    assert.equal(w.sequence, 8);
    const list = fs.readFileSync(path.join(w.dir, 'index.m3u8'), 'utf8');
    assert.match(list, /#EXT-X-MEDIA-SEQUENCE:5/);
    assert.match(list, /seg-000007\.ts/);
    assert.equal(fs.existsSync(path.join(w.dir, 'seg-000000.ts')), false);
    assert.equal(safeKey('a b/c'), 'a_b_c');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// 33 位 PTS/PCR：JS 里 1<<33 === 2，曾导致时间戳只剩 0/1，
// 浏览器直接播 HLS 无感，但 VLC 走 RTSP 时 go2rtc 依赖 PTS 转 RTP，画面卡顿。
function decodePTS(b) {
  const hi = (b[0] >> 1) & 0x07;
  const mid = ((b[1] << 7) | (b[2] >> 1)) & 0x7fff;
  const lo = ((b[3] << 7) | (b[4] >> 1)) & 0x7fff;
  return hi * 1073741824 + mid * 32768 + lo;
}

test('PTS 正确编码 33 位时间戳（不是被 1<<33 截断的 0/1）', () => {
  for (const sec of [0, 0.5, 1.5, 10, 100, 3600]) {
    const want = Math.round(sec * 90000);
    assert.equal(decodePTS(encodePTS(sec)), want, `pts ${sec}s`);
  }
  // 回归用例：这两个值在旧实现下都编码成 0
  assert.notEqual(decodePTS(encodePTS(100)), decodePTS(encodePTS(101)));
  assert.equal(decodePTS(encodePTS(100)), 9000000);
});

test('PCR 与 PTS 同时基且数值一致', () => {
  const out = new TSMuxer().mux([
    { data: Buffer.from([0, 0, 0, 1, 0x65, 1]), pts: 123.5, key: true }
  ]);
  // 第 3 个 188 包是首帧 PES，adaptation field 带 PCR
  const pkt = out.subarray(376, 564);
  assert.equal(pkt[3] & 0x30, 0x30, '应有 adaptation + payload');
  assert.equal(pkt[4], 7);
  assert.equal(pkt[5] & 0x10, 0x10, 'PCR flag 应置位');
  const pcr = pkt[6] * 33554432 + pkt[7] * 131072 + pkt[8] * 512 + pkt[9] * 2 + (pkt[10] >> 7);
  assert.equal(pcr, Math.round(123.5 * 90000));
  // PES PTS 应与 PCR 一致
  const ptsAt = pkt.indexOf(Buffer.from([0, 0, 1, 0xe0]));
  assert.ok(ptsAt > 0, '应找到 PES 头');
  assert.equal(decodePTS(pkt.subarray(ptsAt + 9, ptsAt + 14)), pcr);
});

// PES PTS_DTS_flags 必须在 byte7（flags2）的 bit7 = 1。
// 曾误把 0x80 写到 byte6、byte7 留 0，PTS 数据虽在但标志位=0，
// go2rtc demuxer 读到 ptsi=0 → PTS 全 0 → RTP 时间戳全 0 → VLC 卡顿。
test('PES 头 PTS 标志位置位（byte7 bit7），demuxer 才能读到 PTS', () => {
  const out = new TSMuxer().mux([
    { data: Buffer.from([0, 0, 0, 1, 0x65, 0xaa, 0xbb]), pts: 12.5, key: true }
  ]);
  let found = false;
  for (let o = 0; o < out.length; o += 188) {
    const pkt = out.subarray(o, o + 188);
    if (pkt[1] & 0x40) {
      let pos = 4;
      if (pkt[3] & 0x20) pos = 5 + pkt[4];
      if (pos + 14 <= 188 && pkt[pos] === 0 && pkt[pos + 1] === 0 &&
          pkt[pos + 2] === 1 && pkt[pos + 3] === 0xe0) {
        const flags1 = pkt[pos + 6], flags2 = pkt[pos + 7];
        assert.equal(flags1 & 0xc0, 0x80, 'byte6 高 2 位应为 marker 10');
        assert.equal((flags2 >> 6) & 0x03, 0x02, 'PTS_DTS_flags 应为 10 (PTS only)');
        assert.equal(pkt[pos + 8], 5, 'header_data_length 应为 5');
        assert.equal(decodePTS(pkt.subarray(pos + 9, pos + 14)), Math.round(12.5 * 90000));
        found = true;
        break;
      }
    }
  }
  assert.ok(found, '应找到视频 PES 包');
});

// ============ 音频（AAC）相关回归 ============

test('parseASC 正确解析 0x11 0x90 = AAC LC / 48kHz / 2ch', () => {
  const asc = parseASC(Buffer.from([0x11, 0x90]));
  assert.equal(asc.profile, 1, 'AAC LC profile = 1');
  assert.equal(asc.srIndex, 3, '48000Hz 对应 index 3');
  assert.equal(asc.channels, 2, '立体声');
  // 缺失 desc 时用默认值，不应崩
  assert.deepEqual(parseASC(null), { profile: 1, srIndex: 3, channels: 2 });
});

test('ADTS 头同步字与 frameLength 正确', () => {
  const asc = parseASC(Buffer.from([0x11, 0x90]));
  const aacLen = 200;
  const h = adtsHeader(7 + aacLen, asc);
  assert.equal(h.length, 7);
  assert.equal(h[0], 0xff, 'syncword 高字节');
  assert.equal(h[1] & 0xf0, 0xf0, 'syncword 低 4 位');
  // frameLength 含 7 字节头，共 207
  const frameLen = ((h[3] & 0x03) << 11) | (h[4] << 3) | ((h[5] >> 5) & 0x07);
  assert.equal(frameLen, 207);
  assert.equal((h[2] >> 2) & 0x0f, 3, 'sampling freq index');
});

test('PMT 同时声明 H.264 视频与 AAC 音频两路 ES', () => {
  const out = new TSMuxer().mux([
    { data: Buffer.from([0, 0, 0, 1, 0x65, 1]), pts: 0, key: true, type: 'v' },
    { data: Buffer.from([0xde, 0xad, 0xbe, 0xef]), pts: 0.02, type: 'a',
      desc: Buffer.from([0x11, 0x90]) }
  ]);
  const pmt = out.subarray(188, 376);
  assert.equal(pmt[4], 0x00, 'pointer_field');
  assert.equal(pmt[5], 0x02, 'table_id');
  assert.equal(((pmt[6] & 0x0f) << 8) | pmt[7], 23, 'PMT section_length = 22 + 4 - 3');
  // 段尾 CRC 自洽
  assert.equal(crc32(pmt.subarray(5, 5 + 3 + 23)), 0, 'PMT CRC 应自洽');
  // 两路 ES：TS 包前 5 字节是头+pointer_field，section 从 pmt[5] 起。
  // 视频 ES 在 section[12..16] → pmt[17..21]；音频 ES 在 section[17..21] → pmt[22..26]
  assert.equal(pmt[17], 0x1b, '视频 stream_type');
  assert.equal(((pmt[18] & 0x1f) << 8) | pmt[19], VIDEO_PID);
  assert.equal(pmt[22], 0x0f, '音频 stream_type');
  assert.equal(((pmt[23] & 0x1f) << 8) | pmt[24], AUDIO_PID);
});

test('音视频按 PTS 交错输出，音频 PES 带 ADTS 头', () => {
  const asc = Buffer.from([0x11, 0x90]);
  const out = new TSMuxer().mux([
    { data: Buffer.from([0, 0, 0, 1, 0x65, 1]), pts: 1.0, key: true, type: 'v' },
    { data: Buffer.from([0xaa, 0xbb]), pts: 0.98, type: 'a', desc: asc },
    { data: Buffer.from([0, 0, 0, 1, 0x65, 2]), pts: 1.08, key: false, type: 'v' },
    { data: Buffer.from([0xcc, 0xdd]), pts: 1.05, type: 'a' }
  ]);
  assert.equal(out.length % 188, 0, 'TS 包 188 对齐');
  // 收集各 PID 包及其中的 PUSI（PES 起始）
  const pids = [];
  for (let o = 0; o < out.length; o += 188) {
    const pid = ((out[o + 1] & 0x1f) << 8) | out[o + 2];
    pids.push(pid);
  }
  assert.ok(pids.includes(PMT_PID));
  assert.ok(pids.includes(VIDEO_PID), '应有视频包');
  assert.ok(pids.includes(AUDIO_PID), '应有音频包');
  // 第一个音频 PUSI 包里应能找到 ADTS syncword (FF F1)
  let foundAdts = false;
  for (let o = 0; o < out.length; o += 188) {
    const pid = ((out[o + 1] & 0x1f) << 8) | out[o + 2];
    if (pid !== AUDIO_PID || !(out[o + 1] & 0x40)) continue;
    const idx = out.indexOf(Buffer.from([0xff, 0xf1]), o);
    if (idx > o && idx < o + 188) { foundAdts = true; break; }
  }
  assert.ok(foundAdts, '音频 PES 内应带 ADTS 同步字');
});

test('HLSWriter pushAudio 与视频混写，计数与分片正常', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'rg-hls-audio-'));
  try {
    const w = new HLSWriter(dir, 'cam-audio', 1, 3);
    const vid = Buffer.from([0, 0, 0, 1, 0x65, 1, 2, 3]);
    const aud = Buffer.from([0xaa, 0xbb, 0xcc]);
    const desc = Buffer.from([0x11, 0x90]);
    for (let i = 0; i < 14; i++) {
      w.push({ data: vid, pts: i * 0.083, key: i % 3 === 0 });
      for (let k = 0; k < 4; k++) {
        w.pushAudio({ data: aud, pts: i * 0.083 + k * 0.021, dur: 0.021, desc: k === 0 ? desc : null });
      }
    }
    assert.equal(w.audioFrames, 56, '音频帧计数');
    assert.ok(w.sequence >= 1, '至少产生一个分片');
    const seg = fs.readFileSync(path.join(w.dir, 'seg-000000.ts'));
    assert.equal(seg.length % 188, 0);
    // 分片内同时有视频 PID 与音频 PID
    let hasV = false, hasA = false;
    for (let o = 0; o < seg.length; o += 188) {
      const pid = ((seg[o + 1] & 0x1f) << 8) | seg[o + 2];
      if (pid === VIDEO_PID) hasV = true;
      if (pid === AUDIO_PID) hasA = true;
    }
    assert.ok(hasV, '分片含视频');
    assert.ok(hasA, '分片含音频');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
