import { fullCell, TILE_CELLS, TILE_WORDS32, wireBitOf as wireBit } from "./proto.js";

// SLOTS is the number of tiles of each kind the cache holds; each has a
// slot in the renderer's atlas of that kind.
export const SLOTS = 1024;

export const key = (lod, tx, ty) => lod * 262144 + ty * 512 + tx;

// Entry is one cached tile. LOD 0 tiles hold `words`, density tiles `cells`.
// `ver` grows on every change so renderers re-upload; `fresh` is false until
// the server has sent the tile on the current connection.
class Entry {
  constructor(lod, tx, ty, slot) {
    this.lod = lod;
    this.tx = tx;
    this.ty = ty;
    this.slot = slot;
    this.ver = 1;
    this.fresh = false;
    if (lod === 0) this.words = new Uint32Array(TILE_WORDS32);
    else this.cells = new Uint8Array(TILE_CELLS);
  }
}

class Pool {
  constructor() {
    this.map = new Map();
    this.free = [];
    for (let i = SLOTS - 1; i >= 0; i--) this.free.push(i);
  }
  get(k) {
    const e = this.map.get(k);
    if (e) {
      this.map.delete(k);
      this.map.set(k, e);
    }
    return e;
  }
  add(k, lod, tx, ty, pinned) {
    if (!this.free.length) {
      for (const [ok, old] of this.map) {
        if (pinned(old)) continue;
        this.map.delete(ok);
        this.free.push(old.slot);
        break;
      }
      if (!this.free.length) return null;
    }
    const e = new Entry(lod, tx, ty, this.free.pop());
    this.map.set(k, e);
    return e;
  }
}

// TileCache is an LRU of LOD 0 and density tiles. Tiles that leave the
// subscription stay drawable until evicted; pinned tiles are never evicted.
export class TileCache {
  constructor() {
    this.bits = new Pool();
    this.dens = new Pool();
    this.version = 0;
    this.pinned = new Set();
  }

  pool(lod) {
    return lod === 0 ? this.bits : this.dens;
  }

  peek(lod, tx, ty) {
    return this.pool(lod).map.get(key(lod, tx, ty));
  }

  ensure(lod, tx, ty) {
    const k = key(lod, tx, ty);
    return this.pool(lod).get(k) || this.pool(lod).add(k, lod, tx, ty, (e) => this.pinned.has(key(e.lod, e.tx, e.ty)));
  }

  touch(e) {
    e.ver++;
    this.version++;
  }

  // staleAll marks every tile as not yet confirmed by the server, after a
  // reconnect.
  staleAll() {
    for (const p of [this.bits, this.dens]) for (const e of p.map.values()) e.fresh = false;
  }

  applyTile(f) {
    const e = this.ensure(f.lod, f.tx, f.ty);
    if (!e) return null;
    if (f.lod === 0) e.words.set(f.words);
    else e.cells.set(f.cells);
    e.fresh = true;
    this.touch(e);
    return e;
  }

  // applyDelta sets the absolute values a DELTA carries, and calls changed
  // with each LOD 0 box whose value it changed.
  applyDelta(f, changed) {
    const e = this.peek(f.lod, f.tx, f.ty);
    if (!e) return null;
    if (f.lod === 0) {
      const w = e.words;
      for (const v of f.bits) {
        const i = v & 4095, m = 1 << (i & 31), on = v >> 15;
        const was = (w[i >> 5] & m) !== 0;
        if (was === !!on) continue;
        if (on) w[i >> 5] |= m;
        else w[i >> 5] &= ~m;
        if (changed) changed(e, i, on);
      }
    } else {
      for (let i = 0; i < f.cells.length; i++) e.cells[f.cells[i]] = f.qs[i];
    }
    this.touch(e);
    return e;
  }

  // bit is box (x, y)'s value, or -1 when its tile is not cached.
  bit(x, y) {
    const e = this.peek(0, x >> 6, y >> 6);
    if (!e) return -1;
    const i = wireBit(x, y);
    return (e.words[i >> 5] >>> (i & 31)) & 1;
  }

  setBit(x, y, on) {
    const e = this.peek(0, x >> 6, y >> 6);
    if (!e) return false;
    const i = wireBit(x, y), m = 1 << (i & 31);
    if (on) e.words[i >> 5] |= m;
    else e.words[i >> 5] &= ~m;
    this.touch(e);
    return true;
  }

  // density is the share of checked boxes under density cell (cx, cy) of
  // LOD lod, 0 to 1, or -1 when not cached.
  density(lod, cx, cy) {
    const e = this.peek(lod, cx >> 6, cy >> 6);
    if (!e) return -1;
    return e.cells[((cy & 63) << 6) | (cx & 63)] / fullCell(lod);
  }
}

// popcount32 counts the set bits of a 32-bit integer.
export function popcount32(v) {
  v = v - ((v >>> 1) & 0x55555555);
  v = (v & 0x33333333) + ((v >>> 2) & 0x33333333);
  return (((v + (v >>> 4)) & 0x0f0f0f0f) * 0x01010101) >>> 24;
}
