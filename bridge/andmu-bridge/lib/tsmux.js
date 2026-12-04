'use strict';

// 极简 MPEG-TS muxer：把 WebCodecs 输出的 Annex-B H.264 打包成 TS 段，
// 供 go2rtc 的 hls:// 输入源直接读取。无第三方依赖。

const VIDEO_PID = 0x100;
const PMT_PID = 0x1000;

const CRC_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i;
    for (let j = 0; j < 8; j++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    t[i] = c >>> 0;
  }
  return t;
})();

function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function patPacket() {
  const section = Buffer.alloc(13);
  section[0] = 0x00;                       // table_id
  section[1] = 0xb0;                       // section_syntax_indicator + section_length hi
  section[2] = 0x0d;                       // section_length = 13
  section[3] = 0x00; section[4] = 0x01;    // transport_stream_id
  section[5] = 0xc1;                       // version 0, current_next
  section[6] = 0; section[7] = 0;          // section_number / last_section_number
  section[8] = 0x00; section[9] = 0x01;    // program_number
  section[10] = 0xe0 | (PMT_PID >> 8);     // PMT PID
  section[11] = PMT_PID & 0xff;
  const crc = crc32(section);
  const tail = Buffer.alloc(4);
  tail.writeUInt32BE(crc, 0);
  return tsPacket(0x00, true, Buffer.concat([section, tail]), 0, false);
}

function pmtPacket() {
  const section = Buffer.alloc(17);
  section[0] = 0x02;
  section[1] = 0xb0;
  section[2] = 0x11;                       // section_length = 17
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
  const crc = crc32(section);
  const tail = Buffer.alloc(4);
  tail.writeUInt32BE(crc, 0);
  return tsPacket(PMT_PID, true, Buffer.concat([section, tail]), 0, false);
}

function encodePTS(seconds) {
  const ticks = Math.max(0, Math.round(seconds * 90000)) % (1 << 33);
  const hi = (ticks >> 30) & 0x07;
  const mid = (ticks >> 15) & 0x7fff;
  const lo = ticks & 0x7fff;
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
  const headerLen = 5 + pts.length;
  const payloadLen = headerLen + annexb.length;
  const pes = Buffer.alloc(9 + headerLen);
  pes[0] = 0; pes[1] = 0; pes[2] = 1;
  pes[3] = 0xe0;                           // video stream
  pes[4] = (payloadLen >> 8) & 0xff;
  pes[5] = payloadLen & 0xff;
  pes[6] = 0x80;                           // PTS only
  pes[7] = headerLen;
  pts.copy(pes, 9);
  return Buffer.concat([pes, annexb]);
}

function tsPacket(pid, start, payload, continuity, withPCR) {
  const pkt = Buffer.alloc(188, 0xff);
  pkt[0] = 0x47;
  pkt[1] = (start ? 0x40 : 0) | ((pid >> 8) & 0x1f);
  pkt[2] = pid & 0xff;
  let off = 4;

  if (withPCR) {
    pkt[3] = 0x30 | (continuity & 0x0f);   // adaptation + payload
    pkt[4] = 7;                            // adaptation_field_length
    pkt[5] = 0x10;                         // PCR flag
    const pcr = Math.round(Date.now() / 1000 * 90000) % (1 << 33);
    const base = pcr;
    const ext = 0;
    pkt[6] = (base >> 25) & 0xff;
    pkt[7] = (base >> 17) & 0xff;
    pkt[8] = (base >> 9) & 0xff;
    pkt[9] = (base >> 1) & 0xff;
    pkt[10] = ((base & 1) << 7) | 0x7e | ((ext >> 8) & 1);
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
    const parts = [patPacket(), pmtPacket()];
    let first = true;
    for (const c of chunks) {
      if (!c.data || !c.data.length) continue;
      const pes = pesPacket(c.data, c.pts || 0);
      let off = 0;
      let pesFirst = true;
      while (off < pes.length) {
        const withPCR = first && pesFirst;
        const room = withPCR ? 176 : 184;
        const n = Math.min(room, pes.length - off);
        const slice = pes.subarray(off, off + n);
        parts.push(tsPacket(VIDEO_PID, pesFirst, slice, this.nextCC(VIDEO_PID), withPCR));
        off += n;
        pesFirst = false;
      }
      first = false;
    }
    return Buffer.concat(parts);
  }
}

module.exports = { TSMuxer, crc32, encodePTS };
