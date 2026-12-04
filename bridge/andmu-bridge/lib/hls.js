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
    this.sequence = 0;
    this.startedAt = Date.now() / 1000;
    this.bytes = 0;
    this.frames = 0;
    fs.mkdirSync(this.dir, { recursive: true });
    for (const f of fs.readdirSync(this.dir)) {
      if (f.endsWith('.ts') || f === 'index.m3u8') {
        try { fs.unlinkSync(path.join(this.dir, f)); } catch { /* ignore */ }
      }
    }
  }

  // chunk: { data: Buffer, pts: number, key: boolean }
  push(chunk) {
    this.pending.push(chunk);
    this.frames++;
    const newest = this.pending[this.pending.length - 1]?.pts ?? 0;
    const oldest = this.pending[0]?.pts ?? newest;
    if (newest - oldest >= this.segmentSeconds) this.flush();
  }

  flush() {
    if (!this.pending.length) return;
    const chunks = this.pending;
    this.pending = [];
    const buf = this.muxer.mux(chunks);
    if (!buf.length) return;
    const name = `seg-${String(this.sequence).padStart(6, '0')}.ts`;
    const file = path.join(this.dir, name);
    fs.writeFileSync(file, buf);
    this.bytes += buf.length;
    this.sequence++;
    this.writePlaylist();
    this.gc();
  }

  writePlaylist() {
    const dur = this.segmentSeconds;
    const lines = [
      '#EXTM3U',
      '#EXT-X-VERSION:3',
      `#EXT-X-TARGETDURATION:${Math.ceil(dur) + 1}`,
      `#EXT-X-MEDIA-SEQUENCE:${Math.max(0, this.sequence - this.keepSegments)}`,
      '#EXT-X-ALLOW-CACHE:NO'
    ];
    const start = Math.max(0, this.sequence - this.keepSegments);
    for (let i = start; i < this.sequence; i++) {
      lines.push(`#EXTINF:${dur.toFixed(3)},`);
      lines.push(`seg-${String(i).padStart(6, '0')}.ts`);
    }
    fs.writeFileSync(path.join(this.dir, 'index.m3u8'), lines.join('\n') + '\n');
  }

  gc() {
    const start = Math.max(0, this.sequence - this.keepSegments);
    for (let i = 0; i < start; i++) {
      const f = path.join(this.dir, `seg-${String(i).padStart(6, '0')}.ts`);
      try { fs.unlinkSync(f); } catch { /* ignore */ }
    }
  }

  status() {
    return {
      key: path.basename(this.dir),
      sequence: this.sequence,
      frames: this.frames,
      bytes: this.bytes,
      url: `hls/${path.basename(this.dir)}/index.m3u8`
    };
  }
}

module.exports = { HLSWriter, safeKey };
