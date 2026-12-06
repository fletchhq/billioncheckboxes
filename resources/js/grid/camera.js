// Camera maps CSS pixels to boxes. (cx, cy) is the box coordinate at the
// center of the view and z is log2 of CSS pixels per box.

export const WORLD = 32768;
export const MAX_Z = 7;
export const MAX_TILES = 192;

// Zoom regimes, by CSS pixels per box (Bloom's zoom ladder).
export const CLUSTER_AT = 0.75;
export const BOXES_AT = 3;
export const TOGGLE_AT = 6;
export const CLOSE_Z = Math.log2(60);

const ease = (t) => 1 - Math.pow(1 - t, 3);

export class Camera {
  constructor() {
    this.w = 1;
    this.h = 1;
    this.cx = WORLD / 2;
    this.cy = WORLD / 2;
    this.z = 0;
    this.vx = 0;
    this.vy = 0;
    this.anim = null;
  }

  resize(w, h) {
    this.w = Math.max(1, w);
    this.h = Math.max(1, h);
    this.clamp();
  }

  get pitch() {
    return Math.pow(2, this.z);
  }

  // fitZ shows the whole world with a margin.
  fitZ() {
    return Math.log2((Math.min(this.w, this.h) * 0.84) / WORLD);
  }

  minZ() {
    return Math.min(this.fitZ(), -1) - 0.6;
  }

  clamp() {
    this.z = Math.min(MAX_Z, Math.max(this.minZ(), this.z));
    this.cx = Math.min(WORLD, Math.max(0, this.cx));
    this.cy = Math.min(WORLD, Math.max(0, this.cy));
  }

  toWorld(sx, sy) {
    const p = this.pitch;
    return [this.cx + (sx - this.w / 2) / p, this.cy + (sy - this.h / 2) / p];
  }

  toScreen(wx, wy) {
    const p = this.pitch;
    return [(wx - this.cx) * p + this.w / 2, (wy - this.cy) * p + this.h / 2];
  }

  // zoomAt sets the zoom and keeps the box under (sx, sy) where it is.
  zoomAt(sx, sy, z) {
    const [wx, wy] = this.toWorld(sx, sy);
    this.z = Math.min(MAX_Z, Math.max(this.minZ(), z));
    const p = this.pitch;
    this.cx = wx - (sx - this.w / 2) / p;
    this.cy = wy - (sy - this.h / 2) / p;
    this.clamp();
  }

  panBy(dx, dy) {
    const p = this.pitch;
    this.cx -= dx / p;
    this.cy -= dy / p;
    this.clamp();
  }

  animateTo(cx, cy, z, ms = 520) {
    this.vx = this.vy = 0;
    if (ms <= 0) {
      Object.assign(this, { cx, cy, z, anim: null });
      this.clamp();
      return;
    }
    this.anim = { from: [this.cx, this.cy, this.z], to: [cx, cy, z], t0: performance.now(), ms };
  }

  stop() {
    this.anim = null;
    this.vx = this.vy = 0;
  }

  // step advances animation and momentum by dt ms and reports whether the
  // camera is still moving.
  step(now, dt) {
    if (this.anim) {
      const a = this.anim, t = Math.min(1, (now - a.t0) / a.ms), k = ease(t);
      // Zoom out and back in on long trips, like a map flight.
      const dist = Math.hypot(a.to[0] - a.from[0], a.to[1] - a.from[1]);
      const lift = Math.max(0, Math.log2(dist / 2000)) * Math.sin(Math.PI * k) * 0.9;
      this.cx = a.from[0] + (a.to[0] - a.from[0]) * k;
      this.cy = a.from[1] + (a.to[1] - a.from[1]) * k;
      this.z = a.from[2] + (a.to[2] - a.from[2]) * k - lift;
      this.clamp();
      if (t >= 1) this.anim = null;
      return true;
    }
    if (this.vx || this.vy) {
      this.panBy(this.vx * dt, this.vy * dt);
      const f = Math.pow(0.9945, dt);
      this.vx *= f;
      this.vy *= f;
      if (Math.hypot(this.vx, this.vy) < 0.01) this.vx = this.vy = 0;
      return true;
    }
    return false;
  }

  get moving() {
    return !!(this.anim || this.vx || this.vy);
  }

  // view is the visible rectangle in boxes.
  view() {
    const p = this.pitch;
    return { x0: this.cx - this.w / 2 / p, y0: this.cy - this.h / 2 / p, x1: this.cx + this.w / 2 / p, y1: this.cy + this.h / 2 / p };
  }

  // tileRect is the rectangle of LOD lod tiles that covers the view, grown
  // by ring tiles on each side, clipped to the world.
  tileRect(lod, ring = 0) {
    const v = this.view(), side = 64 << lod, n = 512 >> lod;
    const c = (a) => Math.min(n - 1, Math.max(0, a));
    return {
      lod,
      x0: c(Math.floor(v.x0 / side) - ring),
      y0: c(Math.floor(v.y0 / side) - ring),
      x1: c(Math.floor((v.x1 - 1e-6) / side) + ring),
      y1: c(Math.floor((v.y1 - 1e-6) / side) + ring),
    };
  }

  // dataLod picks the LOD the main view subscribes to: boxes where they are
  // drawn, LOD 3 for 8 × 8 blocks, and below that the finest density LOD
  // whose cells cover at least half a pixel and whose tiles fit the cap.
  dataLod() {
    const p = this.pitch;
    let k = p >= BOXES_AT ? 0 : p >= CLUSTER_AT ? 3 : Math.min(9, Math.max(1, Math.ceil(Math.log2(0.5 / p))));
    while (k < 9 && count(this.tileRect(k)) > MAX_TILES) k++;
    return k;
  }

  // subscription is dataLod's rectangle with a prefetch ring when it fits.
  subscription() {
    const k = this.dataLod(), r = this.tileRect(k, 1);
    return count(r) <= MAX_TILES ? r : this.tileRect(k);
  }
}

export const count = (r) => (r.x1 - r.x0 + 1) * (r.y1 - r.y0 + 1);

export const regime = (p) => (p >= BOXES_AT ? "boxes" : p >= CLUSTER_AT ? "cluster" : "orbit");

// zoomLevel is Bloom's "zoom N of 8" scale.
export function zoomLevel(p, fitP) {
  const steps = [0.75, 1.5, 3, 10, 28, 72, 128];
  if (p <= fitP * 1.05) return 0;
  let n = 1;
  for (const s of steps) if (p >= s) n++;
  return Math.min(8, n);
}
