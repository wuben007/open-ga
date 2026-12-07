'use strict';

// 极简 MPEG-TS muxer：把 WebCodecs 输出的 Annex-B H.264 + raw AAC 打包成 TS 段，
// 供 go2rtc 的 HLS 读取器直接读取。无第三方依赖。

const VIDEO_PID = 0x100;
const AUDIO_PID = 0x101;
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

// PMT 现在包含两路 ES：H.264 视频（0x1b, PID 0x100）+ AAC ADTS 音频（0x0f, PID 0x101）。
// section 共 22 字节：3(固定头) + 7(program/version/PCR/prog_info) + 5(视频ES) + 5(音频ES)。
// section_length 从 byte3 算到末尾含 4 字节 CRC = (22-3)+4 = 23。
function pmtPacket(continuity) {
  const section = Buffer.alloc(22);        // 不含 CRC
  section[0] = 0x02;
  section[1] = 0xb0;
  section[2] = 0x17;                       // section_length = (22 - 3) + 4 = 23
  section[3] = 0x00; section[4] = 0x01;    // program_number
  section[5] = 0xc1;
  section[6] = 0; section[7] = 0;
  section[8] = 0xe0 | (VIDEO_PID >> 8);    // PCR_PID = video
  section[9] = VIDEO_PID & 0xff;
  section[10] = 0xf0; section[11] = 0x00;  // program_info_length
  // ES1: H.264 视频
  section[12] = 0x1b;
  section[13] = 0xe0 | (VIDEO_PID >> 8);
  section[14] = VIDEO_PID & 0xff;
  section[15] = 0xf0; section[16] = 0x00;  // ES_info_length
  // ES2: AAC ADTS 音频
  section[17] = 0x0f;
  section[18] = 0xe0 | (AUDIO_PID >> 8);
  section[19] = AUDIO_PID & 0xff;
  section[20] = 0xf0; section[21] = 0x00;  // ES_info_length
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

// PES 头：视频 stream_id=0xe0，音频 stream_id=0xc0。flags2=0x80 表示 PTS only。
function pesPacket(payload, ptsSeconds, streamId) {
  const pts = encodePTS(ptsSeconds);
  const headerLen = 3 + pts.length;                 // flags1 + flags2 + header_data_length + PTS = 8
  const pes = Buffer.alloc(9 + pts.length);         // 14 字节定长头
  pes[0] = 0; pes[1] = 0; pes[2] = 1;
  pes[3] = streamId;
  const len = headerLen + payload.length;           // 长度字段之后到结尾的字节数
  if (len > 0xffff) {
    pes[4] = 0; pes[5] = 0;
  } else {
    pes[4] = (len >> 8) & 0xff;
    pes[5] = len & 0xff;
  }
  // byte6 高 2 位必须是 marker '10'；PTS_DTS_flags 在 byte7 的 bit7..6（10=PTS only）
  pes[6] = 0x80;
  pes[7] = 0x80;
  pes[8] = pts.length;                              // header_data_length = 5
  pts.copy(pes, 9);
  return Buffer.concat([pes, payload]);
}

// 从 AudioSpecificConfig 解析 ADTS 头所需参数。
// 实测 0x11 0x90 = AAC LC(profile=1) / 48kHz(index=3) / 2ch。
// ASC 位布局：5bit audioObjectType | 4bit samplingFrequencyIndex | 4bit channelConfiguration | ...
function parseASC(desc) {
  if (!desc || desc.length < 2) return { profile: 1, srIndex: 3, channels: 2 };
  const b0 = desc[0], b1 = desc[1];
  const aot = (b0 >> 3) & 0x1f;                     // audioObjectType
  const srIndex = ((b0 & 0x07) << 1) | (b1 >> 7);  // samplingFrequencyIndex
  const channels = (b1 >> 3) & 0x0f;                // channelConfiguration
  // ADTS profile = audioObjectType - 1（AAC LC aot=2 → profile=1）
  const profile = aot > 0 ? aot - 1 : 1;
  return {
    profile: Math.min(3, profile),
    srIndex: srIndex < 12 ? srIndex : 3,
    channels: channels >= 1 && channels <= 6 ? channels : 2
  };
}

// WebCodecs 输出的是 raw AAC（无 ADTS 头），TS 里 stream_type=0x0f 要求每帧带
// 7 字节 ADTS 头。frameLength 含头本身，13 位。
function adtsHeader(frameLength, asc) {
  const h = Buffer.alloc(7);
  h[0] = 0xff;                                       // syncword 高 8 位
  h[1] = 0xf1;                                       // syncword 低 4 位 + MPEG-4/Layer0/protection absent
  h[2] = ((asc.profile & 0x03) << 6) | ((asc.srIndex & 0x0f) << 2) | ((asc.channels >> 2) & 0x01);
  h[3] = ((asc.channels & 0x03) << 6) | ((frameLength >> 11) & 0x03);
  h[4] = (frameLength >> 3) & 0xff;
  h[5] = ((frameLength & 0x07) << 5) | 0x1f;         // buffer fullness 高 5 位
  h[6] = 0xfc;                                       // buffer fullness 低 6 位 + 1 raw block
  return h;
}

// pcrSeconds 为 null 表示该包不带 PCR。PCR 必须与 PTS 同一时基。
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
  constructor() { this.continuity = new Map(); this.asc = null; }

  nextCC(pid) {
    const v = ((this.continuity.get(pid) || 0) + 1) & 0x0f;
    this.continuity.set(pid, v);
    return v;
  }

  // chunks: [
  //   { data: Buffer(annexb), pts: seconds, key: boolean },             // 视频
  //   { type:'a', data: Buffer(raw AAC), pts: seconds, dur: seconds,
  //     desc: Buffer(AudioSpecificConfig) }                              // 音频
  // ]
  // 音视频按 PTS 交错输出；PCR 挂在第一个视频包上。
  mux(chunks) {
    if (!chunks.length) return Buffer.alloc(0);
    // 记录首个音频 ASC（后续帧 desc 为空时复用）
    for (const c of chunks) {
      if (c.type === 'a' && c.desc && c.desc.length >= 2) this.asc = c.desc;
    }
    // 每个分片都要自带 PAT/PMT，HLS 播放器可能从任意分片开始播
    const parts = [patPacket(this.nextCC(0x00)), pmtPacket(this.nextCC(PMT_PID))];
    const asc = parseASC(this.asc);

    // 按 PTS 排序，保证音视频交错；稳定排序保留同 PTS 时的原始顺序
    const sorted = chunks.map((c, i) => ({ c, i }))
      .sort((a, b) => (a.c.pts - b.c.pts) || (a.i - b.i))
      .map(x => x.c);

    let firstVideo = true;
    for (const c of sorted) {
      if (!c.data || !c.data.length) continue;
      const pts = c.pts || 0;
      const isAudio = c.type === 'a';
      let payload;
      let pid;
      if (isAudio) {
        // raw AAC + ADTS 头
        const adts = adtsHeader(7 + c.data.length, asc);
        payload = pesPacket(Buffer.concat([adts, c.data]), pts, 0xc0);
        pid = AUDIO_PID;
      } else {
        payload = pesPacket(c.data, pts, 0xe0);
        pid = VIDEO_PID;
      }
      let off = 0;
      let pesFirst = true;
      while (off < payload.length) {
        // 首帧视频带 PCR，且与 PTS 同时基；音频不带 PCR
        const pcr = (!isAudio && firstVideo && pesFirst) ? pts : null;
        const room = pcr !== null ? 176 : 184;
        const n = Math.min(room, payload.length - off);
        const slice = payload.subarray(off, off + n);
        parts.push(tsPacket(pid, pesFirst, slice, this.nextCC(pid), pcr));
        off += n;
        pesFirst = false;
      }
      if (!isAudio) firstVideo = false;
    }
    return Buffer.concat(parts);
  }
}

module.exports = { TSMuxer, crc32, encodePTS, parseASC, adtsHeader, VIDEO_PID, AUDIO_PID, PMT_PID };