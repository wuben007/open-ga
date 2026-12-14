'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { TSMuxer } = require('./tsmux');

function safeKey(s) {
  return String(s || '').replace(/[^A-Za-z0-9_-]/g, '_').slice(0, 80);
}

class HLSWriter {
  constructor(rootDir, key, segmentSeconds = 1, keepSegments = 6) {
    this.dir = path.join(rootDir, safeKey(key));
    this.segmentSeconds = segmentSeconds;
    this.keepSegments = keepSegments;
    this.muxer = new TSMuxer();
    this.pending = [];
    this.startedAt = Date.now() / 1000;
    this.bytes = 0;
    this.frames = 0;        // 视频帧数
    this.audioFrames = 0;   // 音频帧数
    this.maxPts = 0;        // 已见过最大 PTS（音视频共享同一时基）
    this.segmentStart = null;
    this.durations = new Map();  // 分片序号 -> 实际时长（秒）
    this.gcUntil = 0;
    fs.mkdirSync(this.dir, { recursive: true });
    // 续接已有分片序号，而不是清空目录。旧实现每次重建都从 0 开始并删掉全部
    // 分片，HLS 读取器看到 MEDIA-SEQUENCE 倒退会判定播放列表失效，直接断流重连。
    let next = 0;
    for (const f of fs.readdirSync(this.dir)) {
      const m = /^seg-(\d+)\.ts$/.exec(f);
      if (m) next = Math.max(next, Number(m[1]) + 1);
    }
    this.sequence = next;
    // 清理游标同样要从当前序号起，不能从 0 开始。
    // 长时间运行后序号能到几千（每秒一片），重建时新对象若从 0 扫起，
    // 第一次 flush 会白跑几千次 unlink —— 实测阻塞事件循环 6~8 秒，
    // 父进程 3 秒健康检查直接超时，判定插件死了就 SIGTERM + 退避 2 分钟，
    // 表现为「每 4 分钟刷新后整条流消失」。从 next 起扫只有 0~1 次系统调用。
    this.gcUntil = next;
  }

  _push(chunk, isAudio) {
    const isKeyVideo = !isAudio && chunk.key === true;
    // 关键帧是分片的起点：先收尾上一片，再把这帧放进新片。
    // 反过来（先放进去再切）会让新的分片从 P 帧开始，播放端无法独立解码。
    const span = this.segmentStart === null ? 0 : ((chunk.pts || 0) - this.segmentStart);
    if (isKeyVideo && this.pending.length && span >= this.segmentSeconds * 0.5) this.flush();
    this.pending.push(chunk);
    if (isAudio) this.audioFrames++; else this.frames++;
    const pts = chunk.pts || 0;
    if (pts > this.maxPts) this.maxPts = pts;
    if (this.segmentStart === null) this.segmentStart = pts;
    // 兜底：编码器长时间不出关键帧时按时间强切，避免分片永远不落盘、播放列表停更。
    if (this.maxPts - this.segmentStart >= this.segmentSeconds * 3) this.flush();
  }

  // 视频帧：{ data: Buffer(annexb), pts: seconds, key: boolean }
  push(chunk) {
    this._push(chunk, false);
  }

  // 音频帧：{ data: Buffer(raw AAC), pts: seconds, dur: seconds, desc: Buffer(ASC) }
  pushAudio(chunk) {
    this._push({ ...chunk, type: 'a' }, true);
  }

  flush() {
    if (!this.pending.length) return;
    const chunks = this.pending;
    const start = this.segmentStart;
    this.pending = [];
    this.segmentStart = null;
    const buf = this.muxer.mux(chunks);
    if (!buf.length) return;
    const name = `seg-${String(this.sequence).padStart(6, '0')}.ts`;
    const file = path.join(this.dir, name);
    fs.writeFileSync(file, buf);
    this.bytes += buf.length;
    // 记录真实时长。原来 EXTINF 一律写 1.000，与实际（12fps×13 帧 ≈ 1.083s）
    // 不符，播放端按固定时长算缓冲，越播越偏。
    // 首尾 PTS 差只覆盖 n-1 个帧间隔，用 n/(n-1) 还原成整片时长。
    let dur = this.segmentSeconds;
    if (start !== null) {
      let end = start, cnt = 0;
      for (const c of chunks) {
        const p = c.pts || 0;
        if (p > end) end = p;
        if (p >= start) cnt++;
      }
      const span = end - start;
      if (span > 0 && span < 60 && cnt > 1) dur = span * cnt / (cnt - 1);
    }
    this.durations.set(this.sequence, dur);
    this.sequence++;
    this.writePlaylist();
    this.gc();
  }

  writePlaylist() {
    const start = Math.max(0, this.sequence - this.keepSegments);
    let maxDur = this.segmentSeconds;
    const body = [];
    for (let i = start; i < this.sequence; i++) {
      const d = this.durations.get(i) || this.segmentSeconds;
      if (d > maxDur) maxDur = d;
      body.push(`#EXTINF:${d.toFixed(3)},`);
      body.push(`seg-${String(i).padStart(6, '0')}.ts`);
    }
    // TARGETDURATION 必须 >= 实际最长的分片，否则播放端可能判定播放列表非法。
    const lines = [
      '#EXTM3U',
      '#EXT-X-VERSION:3',
      `#EXT-X-TARGETDURATION:${Math.ceil(maxDur)}`,
      `#EXT-X-MEDIA-SEQUENCE:${start}`,
      '#EXT-X-ALLOW-CACHE:NO',
      ...body
    ];
    fs.writeFileSync(path.join(this.dir, 'index.m3u8'), lines.join('\n') + '\n');
  }

  gc() {
    const start = Math.max(0, this.sequence - this.keepSegments);
    // 从上次清理位置往后扫，避免长时间运行后每秒都从头遍历上千个序号。
    for (let i = this.gcUntil; i < start; i++) {
      const f = path.join(this.dir, `seg-${String(i).padStart(6, '0')}.ts`);
      try { fs.unlinkSync(f); } catch { /* ignore */ }
      this.durations.delete(i);
    }
    if (start > this.gcUntil) this.gcUntil = start;
  }

  status() {
    return {
      key: path.basename(this.dir),
      sequence: this.sequence,
      frames: this.frames,
      audioFrames: this.audioFrames,
      bytes: this.bytes,
      url: `hls/${path.basename(this.dir)}/index.m3u8`
    };
  }
}

module.exports = { HLSWriter, safeKey };