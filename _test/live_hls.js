// 模拟插件的实时推流：按 25fps 的节奏循环喂帧，每秒切一个分片，
// 生成持续增长的直播型 HLS，用来验证 go2rtc -> RTSP 的完整链路。
const fs = require('node:fs');
const path = require('node:path');
const { HLSWriter } = require('../bridge/andmu-bridge/lib/hls.js');

const root = path.join(__dirname, 'hlslive');
const src = fs.readFileSync(path.join(__dirname, 'test.h264'));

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

fs.rmSync(root, { recursive: true, force: true });
const writer = new HLSWriter(root, 'AA', 1, 4);

const fps = 25;
let pts = 0;
let idx = 0;
const started = Date.now();

setInterval(() => {
  const target = (Date.now() - started) / 1000;
  // 按墙钟补齐帧，避免定时器抖动导致时间戳漂移
  while (pts < target) {
    const au = aus[idx % aus.length];
    const key = (au[4] & 0x1f) === 5;
    writer.push({ data: au, pts, key });
    pts += 1 / fps;
    idx++;
  }
}, 40);

process.on('SIGINT', () => process.exit(0));
process.on('SIGTERM', () => process.exit(0));
console.log('live hls ->', writer.dir);
