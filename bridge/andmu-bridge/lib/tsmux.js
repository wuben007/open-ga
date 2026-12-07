'use strict';

// 极简 MPEG-TS muxer：把 WebCodecs 输出的 Annex-B H.264 打包成 TS 段，
// 供 go2rtc 的 hls:// 输入源直接读取。无第三方依赖。

const VIDEO_PID = 0x100;
const PMT_PID = 0x1000;

// MPEG-2 PSI 用的是非反射 CRC-32：poly 0x04C11DB7，初值 0xFFFFFFFF，末尾不做异或。
// 早期误用了 zlib 的反射表（0xEDB88320），算出来的值对不上，播放器会报 Bad CRC_32。
const CRC_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i << 24;
    for (let j = 0; j < 8; j++) c = (c & 0x80000000) ? ((c << 1) ^ 0x04c11db7) : (c << 1);
    t[i] = c >>> 0;
  }
  return t;
})();

function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = ((c << 8) ^ CRC_TABLE[((c >>> 24) ^ b) & 0xff]) >>> 0;
  return c >>> 0;
}

// PSI 包在 payload_unit_start_indicator=1 时，负载首字节必须是 pointer_field
// （指向本包内段起始位置的偏移）。漏掉它会让播放器整体错位一格，
// 表现为 libdvbpsi 的 "PSI section too long"，go2rtc 则直接越界 panic。
function psiPacket(pid, section, continuity) {
  const payload = Buffer.concat([Buffer.from([0x00]), section]);
  return tsPacket(pid, true, payload, continuity, null);
}

// section_length 统计的是「长度字段之后直到 CRC 结尾」的字节数（含 4 字节 CRC），
// 所以这里必须让 缓冲长度 + 4 - 3 与声明值严格一致，否则解复用器会越界读。
function patPacket(continuity) {
  const section = Buffer.alloc(12);        // table_id..program loop，不含 CRC
  section[0] = 0x00;                       // table_id
  section[1] = 0xb0;                       // section_syntax_indicator + section_length hi
  section[2] = 0x0d;                       // section_length = 12 + 4 - 3 = 13
  section[3] = 0x00; section[4] = 0x01;    // transport_stream_id
  section[5] = 0xc1;                       // version 0, current_next
  section[6] = 0; section[7] = 0;          // section_number / last_section_number
  section[8] = 0x00; section[9] = 0x01;    // program_number
  section[10] = 0xe0 | (PMT_PID >> 8);     // PMT PID
  section[11] = PMT_PID & 0xff;
  const tail = Buffer.alloc(4);
  tail.writeUInt32BE(crc32(section), 0);
  return psiPacket(0x00, Buffer.concat([section, tail]), continuity);
}

function pmtPacket(continuity) {
  const section = Buffer.alloc(17);        // 不含 CRC
  section[0] = 0x02;
  section[1] = 0xb0;
  section[2] = 0x12;                       // section_length = 17 + 4 - 3 = 18
  section[3] = 0x00; section[4] = 0x01;    // program_number
  section[5] = 0xc1;
  section[6] = 0; section[7] = 0;
  section[8] = 0xe0 | (VIDEO_PID >> 8);    // PCR_PID
  section[9] = VIDEO_PID & 0xff;
  section[10] = 0xf0; section[11] = 0x00;  // program_info_length
  section[12] = 0x1b;                      // H.264
  section[13] = 0xe0 | (VIDEO_PID >> 8);   // elementary_PID
  section[14] = VIDEO_PID & 0xff;
  section[15] = 0xf0; section[16] = 0x00;  // ES_info_length
  const tail = Buffer.alloc(4);
  tail.writeUInt32BE(crc32(section), 0);
  return psiPacket(PMT_PID, Buffer.concat([section, tail]), continuity);
}

// JS 的位运算是 32 位的：1 << 33 实际等于 2，不是 8589934592。
// 33 位时间戳必须用算术运算拆分，否则取模后只剩 0/1，PTS 全部错乱 → VLC 卡顿。
const PTS_MOD = 8589934592; // 2^33

function encodePTS(seconds) {
  const ticks = Math.max(0, Math.round(seconds * 90000)) % PTS_MOD;
  const hi = Math.floor(ticks / 1073741824) & 0x07;  // bits 32..30 (2^30)
  const mid = Math.floor(ticks / 32768) & 0x7fff;    // bits 29..15 (2^15)
  const lo = ticks % 32768;                          // bits 14..0
  return Buffer.from([
    0x20 | (hi << 1) | 1,
    (mid >> 7) & 0xff,
    ((mid & 0x7f) << 1) | 1,
    (lo >> 7) & 0xff,
    ((lo & 0x7f) << 1) | 1
  ]);
}

function pesPacket(annexb, ptsSeconds) {
  const pts = encodePTS(ptsSeconds);
  // PES 头：00 00 01 | stream_id | packet_length(2) | flags1 | flags2 | header_data_length | PTS(5)
  // header_data_length 只统计 PTS 本身（5 字节），不含 flags 三兄弟。
  const headerLen = 3 + pts.length;                 // flags1 + flags2 + header_data_length + PTS = 8
  const pes = Buffer.alloc(9 + pts.length);         // 14 字节定长头
  pes[0] = 0; pes[1] = 0; pes[2] = 1;
  pes[3] = 0xe0;                                   // video stream
  const len = headerLen + annexb.length;           // 长度字段之后到结尾的字节数
  if (len > 0xffff) {                              // 视频允许 0 表示不定长
    pes[4] = 0; pes[5] = 0;
  } else {
    pes[4] = (len >> 8) & 0xff;
    pes[5] = len & 0xff;
  }
  // PES 头两个标志字节：byte6 高 2 位必须是 marker '10'；
  // PTS_DTS_flags 在 byte7 的 bit7..6（01=DTS only, 10=PTS only, 11=both）。
  // 曾把 0x80 误写到 byte6、byte7 留 0，导致 PTS 标志位=0，
  // go2rtc demuxer 读到 ptsi=0 把 PTS 当 0 → RTP 时间戳全 0 → VLC 卡顿。
  pes[6] = 0x80;                                   // marker bits '10'
  pes[7] = 0x80;                                   // PTS_DTS_flags = '10' (PTS only)
  pes[8] = pts.length;                             // header_data_length = 5
  pts.copy(pes, 9);
  return Buffer.concat([pes, annexb]);
}

// pcrSeconds 为 null 表示该包不带 PCR。PCR 必须与 PTS 同一时基，
// 早期版本用 Date.now() 导致时间轴错乱。
function tsPacket(pid, start, payload, continuity, pcrSeconds) {
  const pkt = Buffer.alloc(188, 0xff);
  pkt[0] = 0x47;
  pkt[1] = (start ? 0x40 : 0) | ((pid >> 8) & 0x1f);
  pkt[2] = pid & 0xff;
  let off = 4;

  if (pcrSeconds !== null && pcrSeconds !== undefined) {
    pkt[3] = 0x30 | (continuity & 0x0f);   // adaptation + payload
    pkt[4] = 7;                            // adaptation_field_length
    pkt[5] = 0x10;                         // PCR flag
    const base = Math.max(0, Math.round(pcrSeconds * 90000)) % PTS_MOD;
    const ext = 0;
    // 同样避免 32 位右移截断 33 位 base
    pkt[6] = Math.floor(base / 33554432) & 0xff;  // bits 32..25
    pkt[7] = Math.floor(base / 131072) & 0xff;    // bits 24..17
    pkt[8] = Math.floor(base / 512) & 0xff;       // bits 16..9
    pkt[9] = Math.floor(base / 2) & 0xff;         // bits 8..1
    pkt[10] = ((base % 2) << 7) | 0x7e | ((ext >> 8) & 1);
    pkt[11] = ext & 0xff;
    off = 12;
  } else {
    pkt[3] = 0x10 | (continuity & 0x0f);   // payload only
  }

  let i = 0;
  while (i < payload.length && off < 188) {
    const n = Math.min(188 - off, payload.length - i);
    payload.copy(pkt, off, i, i + n);
    i += n;
    off += n;
  }
  return pkt;
}

class TSMuxer {
  constructor() { this.continuity = new Map(); }

  nextCC(pid) {
    const v = ((this.continuity.get(pid) || 0) + 1) & 0x0f;
    this.continuity.set(pid, v);
    return v;
  }

  // chunks: [{ data: Buffer(annexb), pts: seconds, key: boolean }]
  mux(chunks) {
    if (!chunks.length) return Buffer.alloc(0);
    // 每个分片都要自带 PAT/PMT，HLS 播放器可能从任意分片开始播
    const parts = [patPacket(this.nextCC(0x00)), pmtPacket(this.nextCC(PMT_PID))];
    let first = true;
    for (const c of chunks) {
      if (!c.data || !c.data.length) continue;
      const pts = c.pts || 0;
      const pes = pesPacket(c.data, pts);
      let off = 0;
      let pesFirst = true;
      while (off < pes.length) {
        // 每个分片的第一帧带 PCR，且与 PTS 同时基
        const pcr = first && pesFirst ? pts : null;
        const room = pcr !== null ? 176 : 184;
        const n = Math.min(room, pes.length - off);
        const slice = pes.subarray(off, off + n);
        parts.push(tsPacket(VIDEO_PID, pesFirst, slice, this.nextCC(VIDEO_PID), pcr));
        off += n;
        pesFirst = false;
      }
      first = false;
    }
    return Buffer.concat(parts);
  }
}

module.exports = { TSMuxer, crc32, encodePTS };
