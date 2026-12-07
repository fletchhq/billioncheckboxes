import { BOXES_AT, CLUSTER_AT, TOGGLE_AT, WORLD } from "./camera.js";
import { fullCell } from "./proto.js";
import { popcount32 } from "./cache.js";
import { css } from "./palette.js";
import { resolveTile, RIPPLE, REMOTE } from "./scene.js";

const STEPS = [0.035, 0.1, 0.24, 0.46, 0.7, 0.94];
const shade = (v) => (v <= 0 ? 0 : 0.06 + 0.88 * Math.sqrt(v));
const smooth = (a, b, x) => {
  const t = Math.min(1, Math.max(0, (x - a) / (b - a)));
  return t * t * (3 - 2 * t);
};
const mix = (a, b, t) => a + (b - a) * t;

// boxGeom is the box inside a cell of pitch P (CSS px): its size, corner
// radius, border, and Bloom's design unit (1/42 of a close-up box).
export function boxGeom(P) {
  const tac = smooth(20, 32, P);
  const size = P * mix(mix(0.92, 0.75, smooth(3, 8, P)), 0.7, tac);
  return { size, r: mix(Math.min(2, size * 0.2), (size * 6) / 42, tac), bw: mix(1, 1.5, tac) * smooth(3.5, 7, P), u: size / 42, markA: smooth(11, 20, P) };
}

// drawBox paints one checkbox centered at (x, y) in the given state.
export function drawBox(ctx, x, y, g, pal, on, st = {}) {
  const s = g.size, h = s / 2, u = g.u;
  if (st.focus) {
    ctx.lineWidth = Math.max(2.5 * u, 1.5);
    ctx.strokeStyle = css(pal.ink);
    path(ctx, x, y, h + 3.75 * u, 9 * u);
    ctx.stroke();
  } else if (st.hover) {
    ctx.lineWidth = Math.max(1.5 * u, 1);
    ctx.strokeStyle = css(pal.ink, pal.ringA);
    path(ctx, x, y, h + 4.25 * u, 10 * u);
    ctx.stroke();
  }
  ctx.fillStyle = css(st.press ? pal.press : on ? pal.ink : st.hover ? pal.boxHover : pal.box);
  path(ctx, x, y, h, g.r);
  ctx.fill();
  if ((st.press || !on) && g.bw > 0.05) {
    ctx.lineWidth = g.bw;
    ctx.strokeStyle = css(st.press ? pal.ink : st.hover ? pal.edgeHover : pal.edge);
    path(ctx, x, y, h - g.bw / 2, Math.max(0, g.r - g.bw / 2));
    ctx.stroke();
  }
  const markA = g.markA * (st.press ? (on ? 0.9 : 0.32) : on ? 1 : 0);
  if (markA > 0) {
    ctx.lineWidth = 3.2 * u;
    ctx.lineCap = "square";
    ctx.lineJoin = "miter";
    ctx.strokeStyle = css(st.press ? pal.ink : pal.mark, markA);
    ctx.beginPath();
    ctx.moveTo(x - 7.2 * u, y + 0.4 * u);
    ctx.lineTo(x - 2.4 * u, y + 5.2 * u);
    ctx.lineTo(x + 7.2 * u, y - 5.6 * u);
    ctx.stroke();
  }
}

function path(ctx, x, y, h, r) {
  ctx.beginPath();
  ctx.roundRect(x - h, y - h, h * 2, h * 2, Math.min(r, h));
}

// Canvas2DRenderer draws what GLRenderer draws, with the same regimes and
// states, from cached tile images and per-cell sprites.
export class Canvas2DRenderer {
  constructor(canvas) {
    const ctx = canvas.getContext("2d", { alpha: false });
    if (!ctx) throw new Error("no 2d context");
    this.canvas = canvas;
    this.ctx = ctx;
    this.kind = "2d";
    this.imgs = new WeakMap();
    this.sprites = null;
  }

  resize(w, h) {
    this.canvas.width = w;
    this.canvas.height = h;
  }

  // image is a tile drawn one pixel per box (LOD 0) or per cell (density).
  image(e, mode, pal) {
    let c = this.imgs.get(e);
    if (c && c.ver === e.ver && c.mode === mode && c.pal === pal) return c.cv;
    const side = mode === "blocks" ? 8 : 64;
    const cv = c?.cv && c.cv.width === side ? c.cv : Object.assign(document.createElement("canvas"), { width: side, height: side });
    const x = cv.getContext("2d"), img = x.createImageData(side, side), px = img.data;
    const put = (i, col, a) => {
      const bg = pal.canvas;
      for (let j = 0; j < 3; j++) px[i * 4 + j] = Math.round((bg[j] + (col[j] - bg[j]) * a) * 255);
      px[i * 4 + 3] = 255;
    };
    if (e.lod === 0 && mode === "bits") {
      for (let ly = 0; ly < 64; ly++)
        for (let lx = 0; lx < 64; lx++) {
          const i = ((((ly >> 3) << 3) | (lx >> 3)) << 6) | ((ly & 7) << 3) | (lx & 7);
          const on = (e.words[i >> 5] >>> (i & 31)) & 1;
          put(ly * 64 + lx, on ? pal.ink : pal.box, 1);
        }
    } else if (e.lod === 0) {
      for (let w = 0; w < 64; w++) {
        const v = (popcount32(e.words[w * 2]) + popcount32(e.words[w * 2 + 1])) / 64;
        put(w, pal.ink, STEPS[v <= 0 ? 0 : Math.ceil(v * 5)]);
      }
    } else {
      const full = fullCell(e.lod);
      for (let i = 0; i < 4096; i++) {
        const v = Math.min(1, e.cells[i] / full);
        put(i, pal.ink, mode === "steps" ? STEPS[v <= 0 ? 0 : Math.ceil(v * 5)] : shade(v));
      }
    }
    x.putImageData(img, 0, 0);
    this.imgs.set(e, { ver: e.ver, mode, pal, cv });
    return cv;
  }

  render(sc) {
    const { ctx, canvas } = this, cam = sc.cam, pal = sc.palette, P = cam.pitch, dpr = sc.dpr;
    const W = canvas.width / dpr, H = canvas.height / dpr;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.imageSmoothingEnabled = false;
    ctx.fillStyle = css(pal.mat);
    ctx.fillRect(0, 0, W, H);
    const [wx0, wy0] = cam.toScreen(0, 0), [wx1, wy1] = cam.toScreen(WORLD, WORLD);
    ctx.fillStyle = css(pal.canvas);
    ctx.fillRect(wx0, wy0, wx1 - wx0, wy1 - wy0);
    ctx.save();
    ctx.beginPath();
    ctx.rect(wx0, wy0, wx1 - wx0, wy1 - wy0);
    ctx.clip();
    if (P >= 8) this.cells(sc);
    else this.tiles(sc);
    ctx.restore();
    ctx.strokeStyle = css(pal.frame);
    ctx.lineWidth = 1;
    ctx.strokeRect(wx0 - 0.5, wy0 - 0.5, wx1 - wx0 + 1, wy1 - wy0 + 1);
    this.effects(sc);
  }

  tiles(sc) {
    const ctx = this.ctx, cam = sc.cam, pal = sc.palette, P = cam.pitch, k = cam.dataLod(), r = cam.tileRect(k);
    const mode = P >= BOXES_AT ? "bits" : P >= CLUSTER_AT ? "steps" : "dens";
    const side = 64 << k;
    for (let ty = r.y0; ty <= r.y1; ty++)
      for (let tx = r.x0; tx <= r.x1; tx++) {
        const [sx, sy] = cam.toScreen(tx * side, ty * side), sz = side * P;
        const e = resolveTile(sc.cache, k, tx, ty);
        if (!e) {
          ctx.fillStyle = css(pal.mat);
          ctx.fillRect(sx, sy, sz, sz);
          continue;
        }
        const m = e.lod === 0 ? (mode === "bits" ? "bits" : "blocks") : mode;
        const img = this.image(e, m, pal);
        const sub = 1 << (e.lod - k), n = img.width / sub;
        ctx.drawImage(img, (tx % sub) * n, (ty % sub) * n, n, n, sx, sy, sz, sz);
      }
    const v = cam.view();
    if (P >= BOXES_AT) {
      const gap = P * (1 - mix(0.92, 0.75, smooth(3, 8, P)));
      if (gap >= 0.4) this.lines(cam, v, 1, gap, css(pal.canvas));
      this.lines(cam, v, 8, 1, css(pal.rule, smooth(3, 8, P)));
    } else if (P >= CLUSTER_AT) {
      this.lines(cam, v, 8, 1, css(pal.canvas));
    } else {
      this.lines(cam, v, 4096, 1, css(pal.grid));
    }
  }

  // lines rules the view every `every` boxes with lines `w` CSS px wide.
  lines(cam, v, every, w, style) {
    const ctx = this.ctx;
    ctx.fillStyle = style;
    for (let x = Math.ceil(v.x0 / every) * every; x <= v.x1; x += every) ctx.fillRect(cam.toScreen(x, 0)[0] - w / 2, 0, w, cam.h);
    for (let y = Math.ceil(v.y0 / every) * every; y <= v.y1; y += every) ctx.fillRect(0, cam.toScreen(0, y)[1] - w / 2, cam.w, w);
  }

  cells(sc) {
    const ctx = this.ctx, cam = sc.cam, pal = sc.palette, P = cam.pitch, g = boxGeom(P), v = cam.view();
    this.lines(cam, v, 8, 1, css(pal.rule));
    const spr = this.spritesFor(P, sc.dpr, pal, g);
    const x0 = Math.max(0, Math.floor(v.x0)), y0 = Math.max(0, Math.floor(v.y0));
    const x1 = Math.min(WORLD - 1, Math.floor(v.x1)), y1 = Math.min(WORLD - 1, Math.floor(v.y1));
    const at = (s, x, y) => s && s.x === x && s.y === y;
    const special = [];
    for (let y = y0; y <= y1; y++)
      for (let x = x0; x <= x1; x++) {
        const [sx, sy] = cam.toScreen(x + 0.5, y + 0.5);
        if ((P >= TOGGLE_AT && (at(sc.hover, x, y) || at(sc.press, x, y))) || (sc.focusShown && at(sc.focus, x, y))) {
          special.push([x, y, sx, sy]);
          continue;
        }
        const e = sc.cache.peek(0, x >> 6, y >> 6);
        let img;
        if (e) img = spr[sc.cache.bit(x, y)];
        else {
          const d = resolveTile(sc.cache, 0, x >> 6, y >> 6);
          if (d) {
            ctx.fillStyle = mixCss(pal.box, pal.ink, shade(sc.cache.density(d.lod, x >> d.lod, y >> d.lod)));
            path(ctx, sx, sy, g.size / 2, g.r);
            ctx.fill();
            continue;
          }
          img = spr[2];
        }
        ctx.drawImage(img, sx - spr.half, sy - spr.half, spr.side, spr.side);
      }
    for (const [x, y, sx, sy] of special) {
      const on = sc.cache.bit(x, y) === 1;
      drawBox(ctx, sx, sy, g, pal, on, { hover: at(sc.hover, x, y), press: at(sc.press, x, y), focus: sc.focusShown && at(sc.focus, x, y) });
    }
  }

  // spritesFor caches the unchecked, checked, and not-loaded boxes at this
  // pitch: [0], [1], and [2].
  spritesFor(P, dpr, pal, g) {
    const s = this.sprites;
    if (s && s.P === P && s.dpr === dpr && s.pal === pal) return s;
    const side = Math.ceil(P), make = (fn) => {
      const cv = document.createElement("canvas");
      cv.width = cv.height = Math.ceil(side * dpr);
      const x = cv.getContext("2d");
      x.scale(dpr, dpr);
      fn(x);
      return cv;
    };
    const out = [0, 1].map((on) => make((x) => drawBox(x, side / 2, side / 2, g, pal, on === 1)));
    out.push(make((x) => {
      x.fillStyle = css(pal.mat);
      path(x, side / 2, side / 2, g.size / 2, g.r);
      x.fill();
    }));
    return (this.sprites = Object.assign(out, { P, dpr, pal, side, half: side / 2 }));
  }

  effects(sc) {
    const ctx = this.ctx, cam = sc.cam, pal = sc.palette, P = cam.pitch, u = (P * 0.7) / 42;
    for (const f of sc.fx) {
      const t = Math.max(sc.now - f.t0, 0), [x, y] = cam.toScreen(f.x + 0.5, f.y + 0.5);
      if (f.kind === RIPPLE) {
        const k = Math.min(1, t / 400), al = t < 400 ? mix(1, pal.rippleA, k) : pal.rippleA * Math.max(0, 1 - (t - 400) / 260);
        ctx.strokeStyle = css(pal.amber, al);
        ctx.lineWidth = mix(2, 1.5, k);
        ctx.beginPath();
        ctx.arc(x, y, mix(28, 42, 1 - Math.pow(1 - k, 3)) * u, 0, 7);
        ctx.stroke();
      } else if (f.kind === REMOTE) {
        const al = t < 180 ? 1 : Math.max(0, 1 - (t - 180) / 240);
        ctx.strokeStyle = css(pal.amber, al);
        ctx.lineWidth = 2;
        path(ctx, x, y, 23 * u, 9 * u);
        ctx.stroke();
      } else {
        const al = Math.max(0, 1 - t / 1400);
        ctx.fillStyle = css(pal.amber, al * 0.22);
        ctx.beginPath();
        ctx.arc(x, y, 10, 0, 7);
        ctx.fill();
        ctx.fillStyle = css(pal.amber, al);
        ctx.beginPath();
        ctx.arc(x, y, 3, 0, 7);
        ctx.fill();
      }
    }
  }
}

function mixCss(a, b, t) {
  return css(a.map((v, i) => v + (b[i] - v) * t));
}
