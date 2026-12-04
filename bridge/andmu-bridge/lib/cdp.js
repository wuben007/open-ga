'use strict';

// 极简 CDP 客户端：只依赖 Node 22+ 内置 WebSocket，无第三方包。
class CDPClient {
  constructor(wsUrl, label = 'cdp') {
    this.wsUrl = wsUrl;
    this.label = label;
    this.seq = 0;
    this.pending = new Map();
    this.listeners = new Map();
    this.closed = false;
    this.ws = null;
  }

  async connect() {
    if (typeof WebSocket === 'undefined') {
      throw new Error('需要 Node.js 22+（内置 WebSocket）');
    }
    this.ws = new WebSocket(this.wsUrl);
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`CDP 连接超时: ${this.label}`)), 15000);
      this.ws.onopen = () => { clearTimeout(timer); resolve(); };
      this.ws.onerror = (e) => { clearTimeout(timer); reject(new Error(`CDP 连接失败 ${this.label}: ${e.message || e}`)); };
    });
    this.ws.onmessage = (ev) => this._onMessage(ev.data);
    this.ws.onclose = () => {
      this.closed = true;
      for (const [, p] of this.pending) p.reject(new Error(`CDP 已关闭: ${this.label}`));
      this.pending.clear();
    };
    return this;
  }

  _onMessage(raw) {
    let msg;
    try { msg = JSON.parse(typeof raw === 'string' ? raw : raw.toString()); } catch { return; }
    if (msg.id !== undefined) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      clearTimeout(p.timer);
      if (msg.error) p.reject(new Error(`${msg.method}: ${JSON.stringify(msg.error)}`));
      else p.resolve(msg.result || {});
      return;
    }
    if (msg.method) {
      const fns = this.listeners.get(msg.method);
      if (fns) for (const fn of [...fns]) {
        try { fn(msg.params || {}, msg); } catch (e) { this.emit('error', { error: e }); }
      }
    }
  }

  send(method, params = {}, timeoutMs = 30000) {
    if (!this.ws || this.closed) return Promise.reject(new Error('CDP 未连接'));
    const id = ++this.seq;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`CDP 超时: ${method}`));
      }, timeoutMs);
      this.pending.set(id, { resolve, reject, timer });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  on(method, fn) {
    if (!this.listeners.has(method)) this.listeners.set(method, new Set());
    this.listeners.get(method).add(fn);
    return () => this.listeners.get(method)?.delete(fn);
  }

  emit(method, params) {
    const fns = this.listeners.get(method);
    if (fns) for (const fn of [...fns]) {
      try { fn(params); } catch (e) { /* 忽略监听器异常 */ }
    }
  }

  async evaluate(expression, contextId = undefined, awaitPromise = true) {
    const params = { expression, returnByValue: true, awaitPromise, userGesture: true };
    if (contextId !== undefined) params.contextId = contextId;
    const r = await this.send('Runtime.evaluate', params);
    if (r.exceptionDetails) {
      const d = r.exceptionDetails.exception?.description || r.exceptionDetails.text;
      throw new Error(`页面执行失败: ${d}`);
    }
    return r.result?.value;
  }

  close() {
    this.closed = true;
    try { this.ws?.close(); } catch { /* ignore */ }
  }
}

async function httpJSON(url, method = 'GET') {
  const res = await fetch(url, { method });
  if (!res.ok) throw new Error(`HTTP ${res.status} ${url}`);
  return res.json();
}

async function createTarget(debugPort, url) {
  const u = `http://127.0.0.1:${debugPort}/json/new?${encodeURIComponent(url)}`;
  const res = await fetch(u, { method: 'PUT' });
  if (!res.ok) throw new Error(`新建标签页失败 ${res.status}`);
  return res.json();
}

async function closeTarget(debugPort, targetId) {
  try { await httpJSON(`http://127.0.0.1:${debugPort}/json/close/${targetId}`); } catch { /* ignore */ }
}

async function listTargets(debugPort) {
  return httpJSON(`http://127.0.0.1:${debugPort}/json/list`);
}

async function waitDebugPort(debugPort, timeoutMs = 15000) {
  const end = Date.now() + timeoutMs;
  while (Date.now() < end) {
    try { await httpJSON(`http://127.0.0.1:${debugPort}/json/version`); return true; }
    catch { await new Promise(r => setTimeout(r, 300)); }
  }
  return false;
}

module.exports = { CDPClient, createTarget, closeTarget, listTargets, waitDebugPort, httpJSON };
