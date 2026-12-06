// bindInput turns pointer and wheel input on the canvas into camera moves,
// taps, hover, and press. Keyboard input is the app's.
export function bindInput(canvas, cam, h) {
  const pts = new Map();
  let drag = null, pinch = null, samples = [];
  const local = (ev) => {
    const r = canvas.getBoundingClientRect();
    return [ev.clientX - r.left, ev.clientY - r.top];
  };
  const pair = () => {
    const [a, b] = [...pts.values()];
    return { d: Math.hypot(a[0] - b[0], a[1] - b[1]) || 1, m: [(a[0] + b[0]) / 2, (a[1] + b[1]) / 2] };
  };

  canvas.addEventListener("pointerdown", (ev) => {
    if (ev.button > 0) return;
    canvas.setPointerCapture(ev.pointerId);
    const p = local(ev);
    pts.set(ev.pointerId, p);
    cam.stop();
    if (pts.size === 1) {
      drag = { start: p, last: p, t0: performance.now(), moved: false, touch: ev.pointerType !== "mouse" };
      samples = [[performance.now(), ...p]];
      h.press(p);
    } else if (pts.size === 2) {
      drag = null;
      h.press(null);
      const q = pair();
      pinch = { d: q.d, z: cam.z, m: q.m };
    }
    h.changed();
  });

  canvas.addEventListener("pointermove", (ev) => {
    const p = local(ev);
    if (!pts.has(ev.pointerId)) {
      if (ev.pointerType === "mouse") h.hover(p);
      return;
    }
    pts.set(ev.pointerId, p);
    if (pinch && pts.size >= 2) {
      const q = pair();
      cam.zoomAt(q.m[0], q.m[1], pinch.z + Math.log2(q.d / pinch.d));
      cam.panBy(q.m[0] - pinch.m[0], q.m[1] - pinch.m[1]);
      pinch.m = q.m;
      h.changed();
    } else if (drag) {
      const slop = drag.touch ? 8 : 4;
      if (!drag.moved && Math.hypot(p[0] - drag.start[0], p[1] - drag.start[1]) > slop) {
        drag.moved = true;
        h.press(null);
        h.hover(null);
      }
      if (drag.moved) {
        cam.panBy(p[0] - drag.last[0], p[1] - drag.last[1]);
        const now = performance.now();
        samples.push([now, ...p]);
        while (samples.length > 2 && now - samples[0][0] > 100) samples.shift();
        h.changed();
      }
      drag.last = p;
    }
  });

  const end = (ev, cancel) => {
    if (!pts.has(ev.pointerId)) return;
    pts.delete(ev.pointerId);
    if (pinch) {
      if (pts.size < 2) pinch = null;
      drag = null;
      h.changed();
      return;
    }
    if (drag && !cancel) {
      if (!drag.moved && performance.now() - drag.t0 < 700) h.tap(drag.start, drag.touch);
      else if (drag.moved && !h.reduced()) {
        const a = samples[0], b = samples[samples.length - 1], dt = b[0] - a[0];
        if (dt > 0 && performance.now() - b[0] < 60) {
          cam.vx = (b[1] - a[1]) / dt;
          cam.vy = (b[2] - a[2]) / dt;
        }
      }
    }
    drag = null;
    h.press(null);
    h.changed();
  };
  canvas.addEventListener("pointerup", (ev) => end(ev, false));
  canvas.addEventListener("pointercancel", (ev) => end(ev, true));
  canvas.addEventListener("pointerleave", (ev) => ev.pointerType === "mouse" && h.hover(null));

  canvas.addEventListener(
    "wheel",
    (ev) => {
      ev.preventDefault();
      const unit = ev.deltaMode === 1 ? 0.05 : ev.deltaMode === 2 ? 1 : ev.ctrlKey ? 0.012 : 0.0022;
      const [x, y] = local(ev);
      cam.stop();
      cam.zoomAt(x, y, cam.z - Math.max(-1, Math.min(1, ev.deltaY * unit)));
      h.hover([x, y]);
      h.changed();
    },
    { passive: false },
  );
}
