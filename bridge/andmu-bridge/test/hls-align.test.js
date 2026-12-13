'use strict';

// 分片对齐与序号续接：HLS 分片必须从关键帧起始，否则播放端无法独立解码，
// 会黑屏/花屏直到下一个 IDR；重建写入器时序号若归零，HLS 读取器会判定播放列表失效。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { HLSWriter } = require('../lib/hls');

function annexbFrame(isKey, fill) {
  const b = Buffer.alloc(200, fill);
  b[0] = 0; b[1] = 0; b[2] = 0; b[3] = 1;
  b[4] = isKey ? 0x65 : 0x41;   // 0x65=IDR, 0x41=非IDR
  return b;
}

// 取 TS 分片里第一个视频帧的 NAL 类型（5=IDR）
function firstNalType(file) {
  const d = fs.readFileSync(file);
  for (let i = 0; i + 188 <= d.length; i += 188) {
    const pkt = d.subarray(i, i + 188);
    if (pkt[0] !== 0x47) continue;
    const pid = ((pkt[1] & 0x1f) << 8) | pkt[2];
    if (pid !== 0x100 || (pkt[1] & 0x40) === 0) continue;
    const afc = (pkt[3] >> 4) & 0x03;
    const off = (afc === 2 || afc === 3) ? 5 + pkt[4] : 4;
    const pl = pkt.subarray(off);
    if (pl.length < 12) continue;
    const es = pl.subarray(9 + pl[8]);
    const k = es.indexOf(Buffer.from([0, 0, 1]));
    if (k >= 0) return es[k + 3] & 0x1f;
  }
  return null;
}

test('每个分片都从关键帧开始', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'rg-align-'));
  try {
    const w = new HLSWriter(root, 'cam', 1, 4);
    const ts = 1 / 12;
    // 12fps、每 12 帧一个关键帧，等价于 1 秒 GOP + 1 秒分片
    for (let i = 0; i < 60; i++) {
      const key = i % 12 === 0;
      w.push({ data: annexbFrame(key, i & 0xff), pts: i * ts, key });
    }
    const segs = fs.readdirSync(w.dir).filter(f => f.endsWith('.ts')).sort();
    assert.ok(segs.length >= 4, `分片数=${segs.length}`);
    for (const f of segs) {
      assert.equal(firstNalType(path.join(w.dir, f)), 5, `${f} 首帧应为 IDR`);
    }
    const list = fs.readFileSync(path.join(w.dir, 'index.m3u8'), 'utf8');
    const infos = [...list.matchAll(/#EXTINF:([\d.]+)/g)].map(m => Number(m[1]));
    for (const d of infos) assert.ok(Math.abs(d - 1) < 0.1, `EXTINF=${d} 应接近 1 秒`);
    const target = Number(/#EXT-X-TARGETDURATION:(\d+)/.exec(list)[1]);
    assert.ok(target >= Math.max(...infos), 'TARGETDURATION 不能小于最长分片');
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('重建写入器时序号续接而不是归零', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'rg-seq-'));
  try {
    const w1 = new HLSWriter(root, 'cam', 1, 2);
    for (let i = 0; i < 24; i++) {
      const key = i % 12 === 0;
      w1.push({ data: annexbFrame(key, i & 0xff), pts: i / 12, key });
    }
    const before = w1.sequence;
    assert.ok(before > 0);
    const w2 = new HLSWriter(root, 'cam', 1, 2);
    assert.equal(w2.sequence, before, '重建后应从已有序号续接');
    assert.equal(fs.existsSync(path.join(w2.dir, 'index.m3u8')), true, '不应清空已有播放列表');
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
