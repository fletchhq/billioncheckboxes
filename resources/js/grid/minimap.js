import { WORLD } from "./camera.js";
import { css } from "./palette.js";

export const MINI_LOD = 7;
export const MINI_RECT = { lod: MINI_LOD, x0: 0, y0: 0, x1: 3, y1: 3 };
const SIZE = 204;

// Minimap draws the world from the 4 × 4 LOD 7 density tiles (256 × 256
// cells), the view's reticle, hotspots, and sparks. Pressing or dragging on
// it moves the camera there.
export class Minimap {
  constructor(canvas, onJump) {
    this.canvas = canvas;
    this.ctx = canvas.getContext("2d");
    this.img = document.createElement("canvas");
    this.img.width = this.img.height = 256;
    this.stamp = "";
    this.dpr = 0;
    const jump = (ev) => {
      const r = canvas.getBoundingClientRect();
      onJump(((ev.clientX - r.left) / r.width) * WORLD, ((ev.clientY - r.top) / r.height) * WORLD);
    };
    canvas.addEventListener("pointerdown", (ev) => {
      canvas.setPointerCapture(ev.pointerId);
      jump(ev);
    });
    canvas.addEventListener("pointermove", (ev) => canvas.hasPointerCapture(ev.pointerId) && jump(ev));
  }

  // rebuild repaints the density image when a minimap tile changed.
  rebuild(cache, pal) {
    let stamp = pal.dark + ":";
    const tiles = [];
    for (let ty = 0; ty < 4; ty++)
      for (let tx = 0; tx < 4; tx++) {
        const e = cache.peek(MINI_LOD, tx, ty);
        tiles.push(e);
        stamp += e ? e.ver + "," : "-,";
      }
    if (stamp === this.stamp) return;
    this.stamp = stamp;
    const x = this.img.getContext("2d"), data = x.createImageData(256, 256), px = data.data;
    tiles.forEach((e, n) => {
      const ox = (n & 3) * 64, oy = (n >> 2) * 64;
      for (let i = 0; i < 4096; i++) {
        const q = e ? e.cells[i] : 0, a = q ? 0.1 + 0.84 * Math.sqrt(q / 255) : 0;
        const p = ((oy + (i >> 6)) * 256 + ox + (i & 63)) * 4;
        for (let j = 0; j < 3; j++) px[p + j] = Math.round((pal.box[j] + (pal.ink[j] - pal.box[j]) * a) * 255);
        px[p + 3] = 255;
      }
    });
    x.putImageData(data, 0, 0);
  }

  draw(sc, hotspots, sparks, reduced) {
    const { ctx, canvas } = this, pal = sc.palette, dpr = sc.dpr;
    if (this.dpr !== dpr) {
      this.dpr = dpr;
      canvas.width = canvas.height = SIZE * dpr;
    }
    this.rebuild(sc.cache, pal);
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.imageSmoothingEnabled = true;
    ctx.drawImage(this.img, 0, 0, SIZE, SIZE);
    ctx.fillStyle = css(pal.grid);
    for (let i = 1; i < 4; i++) {
      ctx.fillRect(i * 51, 0, 1, SIZE);
      ctx.fillRect(0, i * 51, SIZE, 1);
    }
    const s = SIZE / WORLD, pulse = reduced ? 0.5 : 0.5 + 0.5 * Math.sin(sc.now / 320);
    for (const h of hotspots) {
      const x = (h[0] * 64 + 32) * s, y = (h[1] * 64 + 32) * s;
      ctx.fillStyle = css(pal.amber, 0.16 + 0.12 * pulse);
      ctx.beginPath();
      ctx.arc(x, y, 6 + 3 * pulse, 0, 7);
      ctx.fill();
      ctx.fillStyle = css(pal.amber);
      ctx.beginPath();
      ctx.arc(x, y, 2.25, 0, 7);
      ctx.fill();
    }
    for (const f of sparks) {
      const a = Math.max(0, 1 - (sc.now - f.t0) / 1400);
      ctx.fillStyle = css(pal.amber, a);
      ctx.fillRect(f.x * s - 1, f.y * s - 1, 2, 2);
    }
    const v = sc.cam.view();
    let w = Math.max(11, (v.x1 - v.x0) * s), h = Math.max(11, (v.y1 - v.y0) * s);
    const cx = sc.cam.cx * s, cy = sc.cam.cy * s;
    ctx.fillStyle = css(pal.amberText, 0.22);
    ctx.fillRect(0, Math.round(cy), SIZE, 1);
    ctx.fillRect(Math.round(cx), 0, 1, SIZE);
    w = Math.min(w, SIZE);
    h = Math.min(h, SIZE);
    if (w < SIZE * 0.9 || h < SIZE * 0.9) {
      ctx.fillStyle = css(pal.amber, 0.2);
      ctx.fillRect(cx - w / 2, cy - h / 2, w, h);
    }
    ctx.strokeStyle = css(pal.amberText);
    ctx.lineWidth = 1.5;
    ctx.strokeRect(cx - w / 2, cy - h / 2, w, h);
  }
}
