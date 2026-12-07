// 用插件自带的 TS 封装器把 test.h264 打成真实 HLS，用来验证修正后的 go2rtc 源地址。
const fs = require('node:fs');
const path = require('node:path');
const { HLSWriter } = require('../bridge/andmu-bridge/lib/hls.js');

const root = path.join(__dirname, 'hlsroot');
const src = fs.readFileSync(path.join(__dirname, 'test.h264'));

// 按 Annex-B 起始码切 NAL，再把「SPS/PPS/AUD + 一个 VCL NAL」组成一个访问单元
const nals = [];
let i = src.indexOf(Buffer.from([0, 0, 0, 1]));
while (i >= 0) {
  const next = src.indexOf(Buffer.from([0, 0, 0, 1]), i + 4);
  const end = next < 0 ? src.length : next;
  if (end > i + 4) nals.push(src.subarray(i, end));
  i = next;
}

const aus = [];
let cur = [];
for (const nal of nals) {
  const type = nal[4] & 0x1f;
  const isVCL = type === 1 || type === 5;
  if (isVCL && cur.some((n) => (n[4] & 0x1f) === 1 || (n[4] & 0x1f) === 5)) {
    aus.push(Buffer.concat(cur));
    cur = [];
  }
  cur.push(nal);
}
if (cur.length) aus.push(Buffer.concat(cur));

const writer = new HLSWriter(root, 'AA', 1, 1000);
let pts = 0;
const fps = 25;
for (let round = 0; round < 3; round++) {
  for (const au of aus) {
    const key = (au[4] & 0x1f) === 5 || au.includes(Buffer.from([0, 0, 0, 1, 0x65]));
    writer.push({ data: au, pts, key });
    pts += 1 / fps;
  }
}
writer.flush();
console.log('aus', aus.length, 'segments', writer.sequence, 'bytes', writer.bytes);
console.log('playlist', path.join(writer.dir, 'index.m3u8'));
