// obc.v1 codec: see docs/protocol.md. Integers are little-endian; a message
// is a batch of `op u8 | flags u8 | len u16 | body` frames.

export const SUBPROTOCOL = "obc.v1";

const CLIENT_OPS = { VIEWPORT: 0x10, TOGGLE: 0x11, PING: 0x12, RESYNC: 0x13 };
const CLIENT_LEN = { VIEWPORT: 10, TOGGLE: 8, PING: 4, RESYNC: 6 };
const SERVER_OPS = {
  0x80: "HELLO", 0x81: "TILE", 0x82: "DELTA", 0x83: "ACK", 0x84: "STATS",
  0x85: "HOTSPOTS", 0x86: "SPARKS", 0x87: "PONG", 0x88: "NOTICE",
};

export const ENC = { ZERO: 0, ONES: 1, RAW: 2, SPARSE: 3, SPARSE_INV: 4 };
export const ACK = { APPLIED: 0, NOOP: 1, RATE_LIMITED: 2, INVALID: 3, READ_ONLY: 4 };
export const NOTICE = { RESTARTING: 1, SHEDDING: 2, SLOW: 3, RATE: 4, VIEWPORT_CAP: 5, READ_ONLY: 6 };

export const TILE_WORDS32 = 128;
export const TILE_CELLS = 4096;

// encodeClient writes client frames ({op: "TOGGLE", x, y, v, cseq}, ...) as
// one message.
export function encodeClient(frames) {
  let size = 0;
  for (const f of frames) size += 4 + CLIENT_LEN[f.op];
  const buf = new Uint8Array(size);
  const dv = new DataView(buf.buffer);
  let o = 0;
  for (const f of frames) {
    dv.setUint8(o, CLIENT_OPS[f.op]);
    dv.setUint16(o + 2, CLIENT_LEN[f.op], true);
    o += 4;
    switch (f.op) {
      case "VIEWPORT":
        dv.setUint8(o, f.slot);
        dv.setUint8(o + 1, f.lod);
        dv.setUint16(o + 2, f.x0, true);
        dv.setUint16(o + 4, f.y0, true);
        dv.setUint16(o + 6, f.x1, true);
        dv.setUint16(o + 8, f.y1, true);
        break;
      case "TOGGLE":
        dv.setUint16(o, f.x, true);
        dv.setUint16(o + 2, f.y, true);
        dv.setUint8(o + 4, f.v ? 1 : 0);
        dv.setUint16(o + 6, f.cseq, true);
        break;
      case "PING":
        dv.setUint32(o, f.t >>> 0, true);
        break;
      case "RESYNC":
        dv.setUint8(o, f.lod);
        dv.setUint16(o + 2, f.tx, true);
        dv.setUint16(o + 4, f.ty, true);
        break;
    }
    o += CLIENT_LEN[f.op];
  }
  return buf;
}

const u64 = (dv, o) => dv.getUint32(o, true) + dv.getUint32(o + 4, true) * 4294967296;

function fail(cls) {
  const e = new Error("obc: " + cls);
  e.code = cls;
  throw e;
}

// decodeServer calls fn with each frame of a server message, skipping ops
// it does not know. It throws on a truncated or malformed frame.
export function decodeServer(data, fn) {
  const buf = data instanceof Uint8Array ? data : new Uint8Array(data);
  const dv = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
  let o = 0;
  while (o < buf.length) {
    if (o + 4 > buf.length) fail("TRUNCATED");
    const opByte = dv.getUint8(o), flags = dv.getUint8(o + 1), len = dv.getUint16(o + 2, true);
    const b = o + 4;
    if (b + len > buf.length) fail("TRUNCATED");
    o = b + len;
    const op = SERVER_OPS[opByte];
    if (!op) continue;
    fn(decodeFrame(op, flags, dv, b, len));
  }
}

const FIXED = { HELLO: 32, ACK: 4, STATS: 68, PONG: 12 };

function decodeFrame(op, flags, dv, b, len) {
  if (FIXED[op] !== undefined && len !== FIXED[op]) fail("LENGTH");
  const f = { op, flags };
  switch (op) {
    case "HELLO":
      f.proto = dv.getUint8(b);
      f.helloFlags = dv.getUint8(b + 1);
      f.tileBits = dv.getUint8(b + 2);
      f.worldBits = dv.getUint8(b + 3);
      f.maxLod = dv.getUint8(b + 4);
      f.tickHz = dv.getUint8(b + 5);
      f.statsHz = dv.getUint8(b + 6);
      f.connId = dv.getUint32(b + 8, true);
      f.toggleRate = dv.getUint16(b + 12, true);
      f.toggleBurst = dv.getUint16(b + 14, true);
      f.maxTilesMain = dv.getUint16(b + 16, true);
      f.maxTilesMini = dv.getUint16(b + 18, true);
      f.serverUnixMs = u64(dv, b + 20);
      f.buildId = dv.getUint32(b + 28, true);
      break;
    case "TILE":
      decodeTile(f, dv, b, len);
      break;
    case "DELTA":
      decodeDelta(f, dv, b, len);
      break;
    case "ACK":
      f.cseq = dv.getUint16(b, true);
      f.status = dv.getUint8(b + 2);
      f.cur = dv.getUint8(b + 3);
      break;
    case "STATS": {
      const n = (i) => dv.getUint32(b + i, true);
      f.checked = n(0);
      f.clicksPerSec = n(4);
      f.viewers = n(8);
      f.peakViewers = n(12);
      f.heapAlloc = u64(dv, b + 16);
      f.memTotal = u64(dv, b + 24);
      f.rss = u64(dv, b + 32);
      f.gcPauseP99Us = n(40);
      f.numGC = n(44);
      f.goroutines = n(48);
      f.uptimeS = n(52);
      f.tickP99Us = n(56);
      f.egressBps = n(60);
      f.cpuPermille = dv.getUint16(b + 64, true);
      f.evictions = dv.getUint16(b + 66, true);
      break;
    }
    case "HOTSPOTS":
    case "SPARKS": {
      if (len < 4) fail("LENGTH");
      const n = dv.getUint8(b), size = op === "HOTSPOTS" ? 8 : 4;
      if (len !== 4 + n * size) fail("LENGTH");
      const list = [];
      for (let i = 0, p = b + 4; i < n; i++, p += size) {
        const e = [dv.getUint16(p, true), dv.getUint16(p + 2, true)];
        if (size === 8) e.push(dv.getUint16(p + 4, true), dv.getUint16(p + 6, true));
        list.push(e);
      }
      f[op === "HOTSPOTS" ? "spots" : "sparks"] = list;
      break;
    }
    case "PONG":
      f.t = dv.getUint32(b, true);
      f.serverUnixMs = u64(dv, b + 4);
      break;
    case "NOTICE": {
      if (len < 7 || len !== 7 + dv.getUint8(b + 6)) fail("LENGTH");
      f.code = dv.getUint16(b, true);
      f.retryAfterMs = dv.getUint32(b + 2, true);
      f.msg = new TextDecoder().decode(new Uint8Array(dv.buffer, dv.byteOffset + b + 7, len - 7));
      break;
    }
  }
  return f;
}

// A LOD 0 tile is `words`: 64 u64 as 128 u32, box wireBit i at bit i&31 of
// words[i>>5]. A density tile is `cells`: 4096 bytes, row-major.
function decodeTile(f, dv, b, len) {
  if (len < 12) fail("LENGTH");
  f.lod = dv.getUint8(b);
  f.enc = dv.getUint8(b + 1);
  f.tx = dv.getUint16(b + 2, true);
  f.ty = dv.getUint16(b + 4, true);
  f.seq = dv.getUint32(b + 8, true);
  const p = b + 12, plen = len - 12;
  if (f.lod === 0) {
    const w = (f.words = new Uint32Array(TILE_WORDS32));
    switch (f.enc) {
      case ENC.ZERO:
        if (plen) fail("BAD_PAYLOAD");
        break;
      case ENC.ONES:
        if (plen) fail("BAD_PAYLOAD");
        w.fill(0xffffffff);
        break;
      case ENC.RAW:
        if (plen !== 512) fail("BAD_PAYLOAD");
        for (let i = 0; i < TILE_WORDS32; i++) w[i] = dv.getUint32(p + i * 4, true);
        break;
      case ENC.SPARSE:
      case ENC.SPARSE_INV: {
        const n = sparseCount(dv, p, plen, 2);
        if (f.enc === ENC.SPARSE_INV) w.fill(0xffffffff);
        for (let i = 0; i < n; i++) {
          const bit = dv.getUint16(p + 2 + i * 2, true);
          if (bit >= TILE_CELLS) fail("BAD_PAYLOAD");
          if (f.enc === ENC.SPARSE) w[bit >> 5] |= 1 << (bit & 31);
          else w[bit >> 5] &= ~(1 << (bit & 31));
        }
        break;
      }
      default:
        fail("BAD_PAYLOAD");
    }
    return;
  }
  const c = (f.cells = new Uint8Array(TILE_CELLS));
  switch (f.enc) {
    case ENC.ZERO:
      if (plen) fail("BAD_PAYLOAD");
      break;
    case ENC.ONES:
      if (plen) fail("BAD_PAYLOAD");
      c.fill(fullCell(f.lod));
      break;
    case ENC.RAW:
      if (plen !== TILE_CELLS) fail("BAD_PAYLOAD");
      c.set(new Uint8Array(dv.buffer, dv.byteOffset + p, TILE_CELLS));
      break;
    case ENC.SPARSE: {
      const n = sparseCount(dv, p, plen, 3);
      for (let i = 0; i < n; i++) {
        const at = p + 2 + i * 3, cell = dv.getUint16(at, true);
        if (cell >= TILE_CELLS) fail("BAD_PAYLOAD");
        c[cell] = dv.getUint8(at + 2);
      }
      break;
    }
    default:
      fail("BAD_PAYLOAD");
  }
}

function sparseCount(dv, p, plen, size) {
  if (plen < 2) fail("BAD_PAYLOAD");
  const n = dv.getUint16(p, true);
  if (plen !== 2 + n * size) fail("BAD_PAYLOAD");
  return n;
}

// A LOD 0 delta is `bits`: wireBit | value << 15 per entry. A density delta
// is `cells` and `qs`.
function decodeDelta(f, dv, b, len) {
  if (len < 12) fail("LENGTH");
  f.lod = dv.getUint8(b);
  f.enc = dv.getUint8(b + 1);
  f.tx = dv.getUint16(b + 2, true);
  f.ty = dv.getUint16(b + 4, true);
  const n = dv.getUint16(b + 6, true);
  f.seq = dv.getUint32(b + 8, true);
  const p = b + 12;
  if (f.lod === 0) {
    if (len !== 12 + n * 2) fail("LENGTH");
    f.bits = new Uint16Array(n);
    for (let i = 0; i < n; i++) f.bits[i] = dv.getUint16(p + i * 2, true);
  } else {
    if (len !== 12 + n * 3) fail("LENGTH");
    f.cells = new Uint16Array(n);
    f.qs = new Uint8Array(n);
    for (let i = 0; i < n; i++) {
      f.cells[i] = dv.getUint16(p + i * 3, true);
      f.qs[i] = dv.getUint8(p + i * 3 + 2);
    }
  }
}

// fullCell is a density cell's value when every box under it is checked.
export const fullCell = (lod) => (lod <= 3 ? 1 << (2 * lod) : 255);

// wireBitOf is box (x, y)'s index in its tile.
export function wireBitOf(x, y) {
  const lx = x & 63, ly = y & 63;
  return ((((ly >> 3) << 3) | (lx >> 3)) << 6) | ((ly & 7) << 3) | (lx & 7);
}

// boxOfWireBit is the inverse of wireBitOf inside tile (tx, ty).
export function boxOfWireBit(tx, ty, i) {
  const w = i >> 6, b = i & 63;
  return [(tx << 6) | ((w & 7) << 3) | (b & 7), (ty << 6) | ((w >> 3) << 3) | (b >> 3)];
}
