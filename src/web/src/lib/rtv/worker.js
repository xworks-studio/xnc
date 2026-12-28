// worker.js — 收包组装 / RS FEC 恢复 / WebCodecs 解码（Worker 内）。
//
// 职责对应 moonlight-common-c 的 RtpVideoQueue.c + VideoDepacketizer.c：
// 按 frameIndex 聚合 shard、块级 FEC 恢复（恢复包过 flags/magic 校验）、
// Annex-B 组帧、丢帧上报（带 IDR 防风暴）、WebCodecs 硬解（optimizeForLatency）。
// 解码出的 VideoFrame 转移给主线程渲染（Pacer 在主线程 rAF）。

import { parseHdr, expectDataFlags, HDR_LEN } from './proto.js';
import { rsRecover } from './rs.js';

const FRAME_GC_MS = 120;
const FRAME_GC_MS_RELIABLE = 500;
const FRAME_STALE_MS = 60;
const MAX_PENDING = 16;
const MAX_TS_META = 128;

let transportReliable = false;
let decoder = null;
let decoderConfigured = false;
let lastCfgKey = '';
let waitingIdr = true;
let lossSentPending = false;
let consecutiveDrops = 0;

// 异步 isConfigSupported 初始化串行化与代数防竞态。
let initGen = 0;
let initPromise = null;
const decodeQueue = [];

// timestamp -> { captureUnixUs, frameIndex, keyframe } 避免 output 闭包捕获旧帧。
const tsMeta = new Map();
let lastDecodedFrameIndex = -1;

const pending = new Map(); // frameIndex -> frame
let gcTimer = null;

class FrameBlk {
  constructor() {
    this.k = 0;
    this.r = 0;
    this.known = false;
    this.shards = new Map(); // shardIndex -> Uint8Array(完整包)
  }
}

class Frame {
  constructor(frameIndex) {
    this.frameIndex = frameIndex;
    this.blocks = new Map();
    this.blockTotal = 0;
    this.keyframe = false;
    this.captureUnixUs = 0;
    this.firstArrivalMs = performance.now();
    this.createdAt = Date.now();
    this.lastAtMs = Date.now();
  }
}

const stats = {
  pkts: 0,
  bytes: 0,
  framesComplete: 0,
  fecRecovered: 0,
  fecFailed: 0,
  lossSent: 0,
  decoded: 0,
  arrivalGaps: [],
  lastFirstArrival: 0,
};

function ensureGcTimer() {
  if (gcTimer !== null || pending.size === 0) return;
  gcTimer = setInterval(() => {
    const now = Date.now();
    const gc = transportReliable ? FRAME_GC_MS_RELIABLE : FRAME_GC_MS;
    for (const f of pending.values()) {
      if (now - f.lastAtMs >= gc) finalize(f);
    }
    if (pending.size === 0) stopGcTimer();
  }, 5);
}

function stopGcTimer() {
  if (gcTimer !== null) {
    clearInterval(gcTimer);
    gcTimer = null;
  }
}

function recordTsMeta(ts, meta) {
  tsMeta.set(ts, meta);
  if (tsMeta.size > MAX_TS_META) {
    const oldest = tsMeta.keys().next().value;
    if (oldest !== undefined) tsMeta.delete(oldest);
  }
}

self.onmessage = (ev) => {
  const m = ev.data;
  switch (m.type) {
    case 'config':
      setupDecoder(m);
      break;
    case 'datagram':
      onDatagram(m.buf);
      break;
    case 'transport':
      transportReliable = m.reliable === true;
      break;
    case 'reset':
      lastCfgKey = '';
      pending.clear();
      stopGcTimer();
      decodeQueue.length = 0;
      tsMeta.clear();
      waitingIdr = true;
      lossSentPending = false;
      consecutiveDrops = 0;
      break;
  }
};

function onDatagram(buf) {
  const h = parseHdr(buf);
  if (!h) return;
  stats.pkts++;
  stats.bytes += buf.byteLength;

  if (!pending.has(h.frameIndex)) {
    noteArrivalGap();
    if (pending.size > MAX_PENDING) pending.clear();
    const f = new Frame(h.frameIndex);
    pending.set(h.frameIndex, f);
    ensureGcTimer();
    const nowMs = Date.now();
    for (const [idx, pf] of pending) {
      if (idx < h.frameIndex && nowMs - pf.lastAtMs >= FRAME_STALE_MS) finalize(pf);
    }
  }
  const f = pending.get(h.frameIndex);
  f.lastAtMs = Date.now();
  f.blockTotal = Math.max(f.blockTotal, h.blockTotal);
  f.keyframe = f.keyframe || h.keyframe;
  if (!f.captureUnixUs) f.captureUnixUs = h.captureUnixUs;
  let blk = f.blocks.get(h.blockIdx);
  if (!blk) {
    blk = new FrameBlk();
    f.blocks.set(h.blockIdx, blk);
  }
  if (!blk.known || h.dataShards > blk.k) {
    blk.k = h.dataShards;
    blk.r = h.parityShards;
    blk.known = true;
  }
  if (!blk.shards.has(h.shardIndex)) {
    blk.shards.set(h.shardIndex, new Uint8Array(buf));
  }
  if (h.shardIndex < h.dataShards && blk.shards.size >= h.dataShards && f.blockTotal > 0) {
    const allDone = [...f.blocks.values()].every((b) => !b.known || b.shards.size >= b.k + b.r);
    if (allDone && f.blocks.size >= f.blockTotal) finalize(f);
  }
}

function noteArrivalGap() {
  const now = performance.now();
  if (stats.lastFirstArrival) {
    stats.arrivalGaps.push(now - stats.lastFirstArrival);
    if (stats.arrivalGaps.length > 2048) stats.arrivalGaps = stats.arrivalGaps.slice(-1024);
  }
  stats.lastFirstArrival = now;
}

function finalize(f) {
  if (!pending.delete(f.frameIndex)) return;
  if (pending.size === 0) stopGcTimer();
  let missing = 0;
  let parityAvail = 0;
  const blocksSorted = [...f.blocks.keys()].sort((a, b) => a - b);
  for (const bi of blocksSorted) {
    const blk = f.blocks.get(bi);
    for (let i = 0; i < blk.k; i++) if (!blk.shards.has(i)) missing++;
    for (let j = blk.k; j < blk.k + blk.r; j++) if (blk.shards.has(j)) parityAvail++;
  }
  if (missing > 0) {
    if (parityAvail >= missing) {
      let recovered = true;
      for (const bi of blocksSorted) {
        const blk = f.blocks.get(bi);
        const need = [];
        for (let i = 0; i < blk.k; i++) if (!blk.shards.has(i)) need.push(i);
        if (!need.length) continue;
        let shardLen = 0;
        for (const [idx, s] of blk.shards) {
          shardLen = Math.max(shardLen, idx < blk.k ? s.length : s.length - HDR_LEN);
        }
        const shards = new Array(blk.k + blk.r).fill(null);
        for (const [idx, s] of blk.shards) {
          const content = idx < blk.k ? s : s.subarray(HDR_LEN);
          const padded = new Uint8Array(Math.max(shardLen, content.length));
          padded.set(content);
          shards[idx] = padded;
        }
        const rec = rsRecover(shards, blk.k);
        if (!rec) { recovered = false; break; }
        for (const i of need) {
          const pkt = rec[i];
          const h2 = parseHdr(pkt);
          const okFlags =
            h2 &&
            h2.frameIndex === f.frameIndex &&
            h2.blockIdx === bi &&
            h2.shardIndex === i &&
            h2.flags === expectDataFlags(bi, i, blk.k, bi === blocksSorted[blocksSorted.length - 1]);
          if (!okFlags) { recovered = false; break; }
          blk.shards.set(i, pkt.slice(0, HDR_LEN + h2.payloadLen));
        }
        if (!recovered) break;
      }
      if (recovered) {
        stats.fecRecovered++;
        emitFrame(f, blocksSorted);
        return;
      }
    }
    stats.fecFailed++;
    reportLoss(f, 'unrecoverable');
    return;
  }
  stats.framesComplete++;
  emitFrame(f, blocksSorted);
}

function emitFrame(f, blocksSorted) {
  consecutiveDrops = 0;
  lossSentPending = false;
  if (f.keyframe) waitingIdr = false;
  if (waitingIdr && !f.keyframe) return;

  const parts = [];
  for (const bi of blocksSorted) {
    const blk = f.blocks.get(bi);
    for (let i = 0; i < blk.k; i++) {
      const s = blk.shards.get(i);
      if (s) parts.push(s.subarray(HDR_LEN));
    }
  }
  const total = parts.reduce((n, p) => n + p.length, 0);
  const data = new Uint8Array(total);
  let off = 0;
  for (const p of parts) {
    data.set(p, off);
    off += p.length;
  }
  decodeFrame(f, data);
}

function setupDecoder(cfg) {
  const cfgKey = cfg ? `${cfg.width}x${cfg.height}:${cfg.encoder}` : '';
  // 同分辨率同编码器热路径（如桌面切换/host 重启后重发 config）：复用已配置解码器，
  // 避免 close+isConfigSupported+重建导致的帧停顿。
  if (cfg && decoder && decoder.state === 'configured' && cfgKey === lastCfgKey) {
    pending.clear();
    stopGcTimer();
    tsMeta.clear();
    waitingIdr = true;
    lossSentPending = false;
    consecutiveDrops = 0;
    lastDecodedFrameIndex = -1;
    self.postMessage({
      type: 'status',
      msg: `config: ${cfg.width}x${cfg.height}@${cfg.fps} enc=${cfg.encoder}${cfg.encoderHw ? '(hw)' : ''} fec=${cfg.fecPercentage}% (reused)`,
    });
    return;
  }
  lastCfgKey = cfgKey;
  initGen++;
  initPromise = null;
  decodeQueue.length = 0;
  tsMeta.clear();
  pending.clear();
  stopGcTimer();
  waitingIdr = true;
  lossSentPending = false;
  consecutiveDrops = 0;
  lastDecodedFrameIndex = -1;
  if (decoder) {
    try { decoder.close(); } catch {}
  }
  decoder = null;
  decoderConfigured = !!cfg;
  if (!cfg) return;
  self.postMessage({
    type: 'status',
    msg: `config: ${cfg.width}x${cfg.height}@${cfg.fps} enc=${cfg.encoder}${cfg.encoderHw ? '(hw)' : ''} fec=${cfg.fecPercentage}%`,
  });
}

function decodeFrame(f, data) {
  if (!decoderConfigured) return;
  if (!decoder) {
    if (initPromise) {
      // 解码器正在异步协商中:排队等待当前初始化完成(有界丢弃旧帧防积压)。
      if (decodeQueue.length < MAX_PENDING) decodeQueue.push({ f, data });
      return;
    }
    if (!f.keyframe) return;
    const codec = codecStringFromSps(data);
    if (!codec) return;
    const gen = initGen;
    decodeQueue.length = 0;
    decodeQueue.push({ f, data });
    initPromise = initDecoder(codec, gen, f).finally(() => {
      if (gen === initGen) initPromise = null;
    });
    return;
  }
  feedDecoder(f, data);
}

async function initDecoder(codec, gen, triggerFrame) {
  const base = {
    codec,
    optimizeForLatency: true,
    hardwareAcceleration: 'no-preference',
  };
  let support = await VideoDecoder.isConfigSupported(base);
  if (gen !== initGen || !decoderConfigured) return;
  if (!support.supported || !support.config?.hardwareAcceleration) {
    support = await VideoDecoder.isConfigSupported({ codec, optimizeForLatency: true });
    if (gen !== initGen || !decoderConfigured) return;
  }
  decoder = new VideoDecoder({
    output: (frame) => {
      stats.decoded++;
      const meta = tsMeta.get(frame.timestamp);
      if (meta) {
        tsMeta.delete(frame.timestamp);
        lastDecodedFrameIndex = meta.frameIndex;
      }
      self.postMessage(
        {
          type: 'decoded',
          frame,
          captureUnixUs: meta ? meta.captureUnixUs : frame.timestamp,
          frameIndex: meta ? meta.frameIndex : lastDecodedFrameIndex,
          keyframe: meta ? meta.keyframe : false,
        },
        [frame],
      );
    },
    error: (e) => {
      self.postMessage({ type: 'decoderError', error: String(e) });
      try { decoder?.close(); } catch {}
      decoder = null;
      lastCfgKey = '';
      tsMeta.clear();
      waitingIdr = true;
      reportLoss({ frameIndex: lastDecodedFrameIndex >= 0 ? lastDecodedFrameIndex : triggerFrame.frameIndex }, 'decoder');
    },
  });
  decoder.configure(support.config ?? base);

  while (decodeQueue.length > 0 && decoder && gen === initGen) {
    const item = decodeQueue.shift();
    feedDecoder(item.f, item.data);
  }
}

function feedDecoder(f, data) {
  if (!decoder) return;
  recordTsMeta(f.captureUnixUs, {
    captureUnixUs: f.captureUnixUs,
    frameIndex: f.frameIndex,
    keyframe: f.keyframe,
  });
  const chunk = new EncodedVideoChunk({
    type: f.keyframe ? 'key' : 'delta',
    timestamp: f.captureUnixUs,
    duration: 0,
    data,
  });
  try {
    decoder.decode(chunk);
  } catch (e) {
    self.postMessage({ type: 'decoderError', error: String(e) });
    try { decoder?.close(); } catch {}
    decoder = null;
    lastCfgKey = '';
    tsMeta.clear();
    waitingIdr = true;
    reportLoss(f, 'decoder');
  }
}

/** 从 Annex-B 里找 SPS，构造 avc1.PPCCLL（profile, constraints, level）。 */
export function codecStringFromSps(data) {
  for (let i = 0; i + 4 < data.length && i < 64; i++) {
    if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 1 && (data[i + 3] & 0x1f) === 7) {
      const p = data[i + 4], c = data[i + 5], l = data[i + 6];
      const hex = (n) => n.toString(16).padStart(2, '0');
      return `avc1.${hex(p)}${hex(c)}${hex(l)}`;
    }
    if (
      i + 5 < data.length &&
      data[i] === 0 &&
      data[i + 1] === 0 &&
      data[i + 2] === 0 &&
      data[i + 3] === 1 &&
      (data[i + 4] & 0x1f) === 7
    ) {
      const p = data[i + 5], c = data[i + 6], l = data[i + 7];
      const hex = (n) => n.toString(16).padStart(2, '0');
      return `avc1.${hex(p)}${hex(c)}${hex(l)}`;
    }
  }
  return null;
}

function reportLoss(f, reason) {
  if (transportReliable) return;
  consecutiveDrops++;
  if (lossSentPending && consecutiveDrops < 120) return;
  lossSentPending = true;
  stats.lossSent++;
  self.postMessage({ type: 'frameLoss', frameIndex: f.frameIndex, reason });
}

setInterval(() => {
  const gaps = stats.arrivalGaps.slice().sort((a, b) => a - b);
  const p95 = gaps.length ? gaps[Math.floor(gaps.length * 0.95)] : 0;
  self.postMessage({
    type: 'stats',
    pkts: stats.pkts,
    bytes: stats.bytes,
    framesComplete: stats.framesComplete,
    fecRecovered: stats.fecRecovered,
    fecFailed: stats.fecFailed,
    lossSent: stats.lossSent,
    decoded: stats.decoded,
    decodeQueue: decoder ? decoder.decodeQueueSize : 0,
    arrivalGapP95Ms: Math.round(p95 * 10) / 10,
  });
}, 1000);
