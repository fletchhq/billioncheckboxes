import { Camera, regime, zoomLevel, BOXES_AT, CLOSE_Z, TOGGLE_AT, WORLD, MAX_Z } from "./grid/camera.js";
import { key, TileCache } from "./grid/cache.js";
import { Net } from "./grid/net.js";
import { ACK, NOTICE, boxOfWireBit } from "./grid/proto.js";
import { GLRenderer } from "./grid/render-gl.js";
import { Canvas2DRenderer } from "./grid/render-2d.js";
import { Minimap, MINI_RECT } from "./grid/minimap.js";
import { PALETTES } from "./grid/palette.js";
import { Click } from "./grid/audio.js";
import { FX_LIFE, REMOTE, RIPPLE, SPARK } from "./grid/scene.js";
import { bindInput } from "./grid/input.js";
import { Hud, fromJSON, int } from "./grid/hud.js";

const $ = (id) => document.getElementById(id);
const root = $("obc");
const hud = new Hud(root);
const cam = new Camera();
const cache = new TileCache();
const click = new Click();
const params = new URLSearchParams(location.search);
const reducedMQ = matchMedia("(prefers-reduced-motion: reduce)");
const darkMQ = matchMedia("(prefers-color-scheme: dark)");
const reduced = () => reducedMQ.matches;

const sc = { cam, cache, palette: null, dpr: 1, hover: null, press: null, focus: { x: WORLD / 2, y: WORLD / 2 }, focusShown: false, fx: [], now: 0 };
let hotspots = [], hotIndex = -1, sparks = [], hello = null, stats = null, checked = Number(root.dataset.checked) || 0;
const pending = new Map(), pendingBox = new Map();
let cseq = 0, tokens = 20, tokensAt = performance.now();

// --- theme -----------------------------------------------------------------

function theme() {
  return document.documentElement.dataset.theme || (darkMQ.matches ? "dark" : "light");
}

function applyTheme() {
  const t = theme();
  sc.palette = PALETTES[t];
  for (const b of root.querySelectorAll('[data-act="theme"]')) {
    b.setAttribute("aria-pressed", String(t === "dark"));
  }
  for (const m of document.querySelectorAll('meta[name="theme-color"]')) m.content = t === "dark" ? "#0C0E12" : "#FBFAF7";
  redraw();
}

function toggleTheme() {
  const t = theme() === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = t;
  localStorage.setItem("obc.theme", t);
  applyTheme();
  hud.announce(t === "dark" ? "Dark theme" : "Light theme");
}

// --- renderer --------------------------------------------------------------

// glFailed holds why WebGL2 was given up for this page; checkGL asks the
// next frame to read back what the GL renderer drew.
let canvas = $("grid"), renderer = null, losses = 0, glFailed = "", checkGL = false;

function makeRenderer() {
  if (params.get("renderer") !== "2d" && losses < 3 && !glFailed) {
    try {
      const r = new GLRenderer(canvas);
      checkGL = true;
      return r;
    } catch (e) {
      glFailed = e.message || "webgl2 failed";
      // A canvas that ever held a WebGL context cannot give a 2D one.
      if (e.message !== "no webgl2") freshCanvas();
    }
  }
  return new Canvas2DRenderer(canvas);
}

function freshCanvas() {
  const old = canvas;
  canvas = old.cloneNode(false);
  old.replaceWith(canvas);
  return old;
}

function swapTo2D() {
  const focused = document.activeElement === canvas;
  freshCanvas();
  checkGL = false;
  renderer?.gl?.getExtension("WEBGL_lose_context")?.loseContext();
  setup();
  if (focused) canvas.focus({ preventScroll: true });
}

function setup() {
  renderer = makeRenderer();
  root.dataset.renderer = renderer.kind;
  hud.set("t-render", renderer.kind === "webgl2" ? "Drawn by one WebGL2 shader" : "Drawn with Canvas 2D");
  bindInput(canvas, cam, pointer);
  canvas.addEventListener("keydown", onCanvasKey);
  canvas.addEventListener("focus", () => {
    sc.focusShown = canvas.matches(":focus-visible");
    if (sc.focusShown && !inView(sc.focus.x, sc.focus.y)) sc.focus = { x: Math.floor(cam.cx), y: Math.floor(cam.cy) };
    redraw();
  });
  canvas.addEventListener("blur", () => {
    sc.focusShown = false;
    redraw();
  });
  if (renderer.kind === "webgl2") {
    const cv = canvas;
    cv.addEventListener("webglcontextlost", (ev) => {
      if (cv !== canvas) return;
      ev.preventDefault();
      if (++losses >= 3) { glFailed = "webgl2 context lost"; swapTo2D(); }
    });
    cv.addEventListener("webglcontextrestored", () => {
      if (cv !== canvas) return;
      try {
        renderer.restore();
      } catch (e) {
        glFailed = e.message || "webgl2 restore failed";
        swapTo2D();
        return;
      }
      checkGL = true;
      redraw();
    });
  }
  resize();
}

function resize() {
  const r = canvas.getBoundingClientRect(), dpr = Math.min(devicePixelRatio || 1, 2.5);
  sc.dpr = dpr;
  cam.resize(r.width, r.height);
  renderer.resize(Math.round(r.width * dpr), Math.round(r.height * dpr));
  const ru = $("rulers");
  ru.width = Math.round(r.width * dpr);
  ru.height = Math.round(r.height * dpr);
  if (plate) plate.resize();
  redraw();
}

// --- frame loop ------------------------------------------------------------

let raf = 0, last = 0, dirty = true;

function redraw() {
  dirty = true;
  if (!raf) raf = requestAnimationFrame(frame);
}

function frame(now) {
  raf = 0;
  const dt = Math.min(64, now - (last || now));
  last = now;
  sc.now = now;
  const moving = cam.step(now, dt);
  sc.fx = sc.fx.filter((f) => now - f.t0 < FX_LIFE[f.kind]);
  sparks = sparks.filter((f) => now - f.t0 < 1400);
  if (moving || dirty || sc.fx.length) {
    renderer.render(sc);
    if (checkGL) {
      const why = renderer.check();
      if (why !== null) {
        checkGL = false;
        if (why) {
          glFailed = why;
          console.warn("WebGL2 drew a broken first frame (" + why + "); switched to Canvas 2D");
          swapTo2D();
          renderer.render(sc);
        }
      }
    }
    drawRulers();
    if (plate) plate.render();
    dirty = false;
  }
  minimap.draw(sc, hotspots, sparks, reduced());
  subscribe(moving);
  caption();
  if ((moving || sc.fx.length || sparks.length) && !raf) raf = requestAnimationFrame(frame);
  else settle();
}

// --- subscriptions ---------------------------------------------------------

let subKey = "", subTimer = 0, subAt = 0;

function subscribe(moving) {
  const r = cam.subscription(), k = `${r.lod}:${r.x0}:${r.y0}:${r.x1}:${r.y1}`;
  if (k === subKey) return;
  const send = () => {
    subKey = k;
    subAt = performance.now();
    net.viewport(0, r);
    cache.pinned = new Set();
    for (let y = r.y0; y <= r.y1; y++) for (let x = r.x0; x <= r.x1; x++) cache.pinned.add(key(r.lod, x, y));
    for (let y = 0; y < 4; y++) for (let x = 0; x < 4; x++) cache.pinned.add(key(MINI_RECT.lod, x, y));
  };
  clearTimeout(subTimer);
  if (!moving || performance.now() - subAt > 50) send();
  else subTimer = setTimeout(() => redraw(), 50);
}

// --- URL -------------------------------------------------------------------

let urlTimer = 0, lastPath = "";

function viewPath() {
  return `/@${Math.round(cam.cx)},${Math.round(cam.cy)},${cam.z.toFixed(1)}`;
}

function settle() {
  hud.set("coord", `/@${Math.round(cam.cx)},${Math.round(cam.cy)}`);
  if (landing || urlTimer) return;
  urlTimer = setTimeout(() => {
    urlTimer = 0;
    const p = viewPath();
    if (p !== lastPath && !landing) {
      lastPath = p;
      history.replaceState(null, "", p);
    }
  }, 250);
}

// --- caption and rulers ----------------------------------------------------

const capEl = $("caption");
let capText = "";

function caption() {
  const p = cam.pitch, z = zoomLevel(p, Math.pow(2, cam.fitZ())), reg = regime(p);
  let label, detail;
  if (reg === "boxes") {
    label = p >= 28 ? "Close-up" : "Miniature";
    detail = `${int(cam.cx)} · ${int(cam.cy)}`;
  } else {
    label = z === 0 ? "Fit all" : reg === "cluster" ? "8 × 8 blocks" : "Orbit";
    detail = `32,768 × 32,768 · 1 px = ${int(1 / p)} boxes`;
  }
  const text = `${label}|${detail}|zoom ${z} of 8`;
  if (text === capText) return;
  capText = text;
  const parts = text.split("|").map((t, i) => Object.assign(document.createElement("span"), { textContent: t, className: i === 0 ? "caps" : "" }));
  capEl.replaceChildren(...parts);
}

function drawRulers() {
  const ru = $("rulers"), x = ru.getContext("2d"), pal = sc.palette, dpr = sc.dpr;
  x.setTransform(1, 0, 0, 1, 0, 0);
  x.clearRect(0, 0, ru.width, ru.height);
  if (regime(cam.pitch) !== "orbit") return;
  x.setTransform(dpr, 0, 0, dpr, 0, 0);
  const step = cam.pitch * 8192 < 90 ? 16384 : cam.pitch * 4096 < 90 ? 8192 : 4096;
  x.font = "9.5px 'IBM Plex Mono', ui-monospace, monospace";
  x.fillStyle = `rgb(${pal.dark ? "123,129,141" : "110,115,124"})`;
  x.strokeStyle = `rgb(${pal.dark ? "57,64,77" : "198,192,176"})`;
  x.lineWidth = 1;
  for (let v = 0; v <= WORLD; v += step) {
    const [sx, sy] = cam.toScreen(v, v), label = int(v), major = v % (step * 2) === 0;
    x.beginPath();
    x.moveTo(Math.round(sx) + 0.5, 58);
    x.lineTo(Math.round(sx) + 0.5, major ? 66 : 64);
    x.moveTo(70, Math.round(sy) + 0.5);
    x.lineTo(major ? 78 : 76, Math.round(sy) + 0.5);
    x.stroke();
    x.textAlign = "center";
    x.fillText(label, sx, 52);
    x.textAlign = "right";
    x.fillText(label, 64, sy + 3);
  }
}

// --- network ---------------------------------------------------------------

const net = new Net(onFrame, (state, wait) => {
  hud.status(state, wait);
  if (state === "connecting") {
    pending.clear();
    pendingBox.clear();
    cache.staleAll();
  }
});

function onFrame(f) {
  switch (f.op) {
    case "HELLO":
      hello = f;
      tokens = f.toggleBurst;
      net.viewport(1, MINI_RECT);
      subKey = "";
      redraw();
      break;
    case "TILE":
      onTile(f);
      break;
    case "DELTA": {
      const e = cache.applyDelta(f, f.lod === 0 ? remoteChange : null);
      if (e) reapplyPending(e);
      redraw();
      break;
    }
    case "ACK":
      onAck(f);
      break;
    case "STATS":
      stats = f;
      checked = f.checked;
      hud.stats(f, net.rtt);
      hud.status(net.state);
      break;
    case "HOTSPOTS":
      hotspots = f.spots;
      if (landing && !plateMoved) plateTarget();
      break;
    case "SPARKS":
      if (landing && f.sparks.length && performance.now() - plateMoved > 4000) {
        plateMoved = performance.now();
        plateTarget(f.sparks[f.sparks.length - 1]);
      }
      for (const [x, y] of f.sparks) {
        sparks.push({ x, y, t0: performance.now() });
        if (regime(cam.pitch) !== "boxes" && inView(x, y)) addFx(x, y, SPARK);
      }
      redraw();
      break;
    case "NOTICE":
      notice(f);
      break;
  }
}

function onTile(f) {
  const old = f.lod === 0 ? cache.peek(0, f.tx, f.ty) : null;
  const before = old && old.fresh ? old.words.slice() : null;
  const e = cache.applyTile(f);
  if (!e) return;
  if (before) {
    let n = 0;
    for (let i = 0; i < 128 && n < 32; i++) {
      let d = before[i] ^ e.words[i];
      while (d && n < 32) {
        const b = 31 - Math.clz32(d);
        d &= ~(1 << b);
        remoteChange(e, i * 32 + b, (e.words[i] >>> b) & 1);
        n++;
      }
    }
  }
  reapplyPending(e);
  redraw();
}

function remoteChange(e, bit, on) {
  const [x, y] = boxOfWireBit(e.tx, e.ty, bit);
  if (pendingBox.has(x * WORLD + y) || !inView(x, y)) return;
  if (cam.pitch >= BOXES_AT) {
    addFx(x, y, REMOTE);
    if (on) addFx(x, y, RIPPLE);
  } else addFx(x, y, SPARK);
}

function addFx(x, y, kind) {
  if (reduced() && kind !== SPARK) return;
  sc.fx.push({ x, y, kind, t0: performance.now() });
  if (sc.fx.length > 48) sc.fx.splice(0, sc.fx.length - 48);
}

function reapplyPending(e) {
  if (e.lod !== 0) return;
  for (const [k, p] of pendingBox) if (p.x >> 6 === e.tx && p.y >> 6 === e.ty) cache.setBit(p.x, p.y, p.v);
}

function onAck(f) {
  const p = pending.get(f.cseq);
  if (!p) return;
  pending.delete(f.cseq);
  const k = p.x * WORLD + p.y;
  if (pendingBox.get(k) === p) {
    pendingBox.delete(k);
    cache.setBit(p.x, p.y, f.cur);
  }
  if (f.status === ACK.APPLIED) {
    checked += f.cur ? 1 : -1;
    hud.checked(checked);
  } else if (f.status !== ACK.NOOP) {
    const why = { [ACK.RATE_LIMITED]: "Too fast: the server takes about " + (hello?.toggleRate || 10) + " changes a second from you", [ACK.INVALID]: "The server refused that box", [ACK.READ_ONLY]: "The grid is read-only while the server restarts" }[f.status];
    hud.toast(why);
    hud.announce(why);
  }
  redraw();
}

function notice(f) {
  const msg = {
    [NOTICE.RESTARTING]: "The server is restarting. Reconnecting…",
    [NOTICE.SHEDDING]: "The server is busy. Reconnecting shortly…",
    [NOTICE.SLOW]: "Your connection fell behind. Reconnecting…",
    [NOTICE.RATE]: "Slow down a little: some changes were not applied",
    [NOTICE.READ_ONLY]: "The grid is read-only for a moment",
  }[f.code];
  if (msg) hud.toast(msg);
}

setInterval(() => {
  const now = performance.now();
  for (const [s, p] of pending) {
    if (now - p.t < 2000) continue;
    pending.delete(s);
    if (pendingBox.get(p.x * WORLD + p.y) === p) pendingBox.delete(p.x * WORLD + p.y);
    net.send({ op: "RESYNC", lod: 0, tx: p.x >> 6, ty: p.y >> 6 });
  }
}, 1000);

// --- toggling --------------------------------------------------------------

function inView(x, y) {
  const v = cam.view();
  return x >= v.x0 - 1 && x <= v.x1 && y >= v.y0 - 1 && y <= v.y1;
}

function neighbors(x, y) {
  let n = 0;
  for (let dy = -1; dy <= 1; dy++) for (let dx = -1; dx <= 1; dx++) if ((dx || dy) && cache.bit(x + dx, y + dy) === 1) n++;
  return n;
}

function describe(x, y) {
  const b = cache.bit(x, y);
  if (b < 0) return `${int(x)}, ${int(y)}: not loaded yet`;
  return `${int(x)}, ${int(y)}: ${b ? "checked" : "unchecked"}; ${neighbors(x, y)} of 8 neighbors checked`;
}

function toggle(x, y) {
  if (cam.pitch < TOGGLE_AT) {
    flyTo(x + 0.5, y + 0.5, CLOSE_Z);
    return;
  }
  const cur = cache.bit(x, y);
  if (cur < 0) return hud.toast("This part of the grid is still loading");
  if (!net.open) return hud.toast(net.state === "polling" ? "The server is busy, so the grid is read-only for a moment" : "Offline: reconnecting before you can check boxes");
  const now = performance.now();
  // HELLO's toggleRate 0 means the server sets no limit on this connection.
  const paced = !hello || hello.toggleRate > 0;
  if (paced && hello) tokens = Math.min(hello.toggleBurst, tokens + ((now - tokensAt) / 1000) * hello.toggleRate);
  tokensAt = now;
  if (paced && tokens < 1) return hud.toast("Too fast: give it a second");
  if (paced) tokens--;
  const v = cur ^ 1, p = { x, y, v, t: now };
  cseq = (cseq + 1) & 0xffff;
  pending.set(cseq, p);
  pendingBox.set(x * WORLD + y, p);
  cache.setBit(x, y, v);
  net.send({ op: "TOGGLE", x, y, v, cseq });
  click.play(v);
  hud.announce(`${int(x)}, ${int(y)}: ${v ? "checked" : "unchecked"}`);
  redraw();
}

// --- pointer ---------------------------------------------------------------

const tip = $("tip");

const pointer = {
  reduced,
  changed: redraw,
  press(p) {
    sc.press = p && cam.pitch >= TOGGLE_AT ? cell(p) : null;
    redraw();
  },
  hover(p) {
    const c = p && cam.pitch >= TOGGLE_AT && !cam.moving ? cell(p) : null;
    if (c?.x !== sc.hover?.x || c?.y !== sc.hover?.y) {
      sc.hover = c;
      redraw();
    }
    showTip(c);
  },
  tap(p, touch) {
    const c = cell(p);
    if (c.x < 0 || c.y < 0 || c.x >= WORLD || c.y >= WORLD) return;
    sc.focus = c;
    if (cam.pitch < TOGGLE_AT) {
      const [wx, wy] = cam.toWorld(...p);
      flyTo(wx, wy, Math.min(CLOSE_Z, cam.z + 3));
      return;
    }
    toggle(c.x, c.y);
    if (touch) showTip(null);
  },
};

function cell(p) {
  const [x, y] = cam.toWorld(p[0], p[1]);
  return { x: Math.floor(x), y: Math.floor(y) };
}

function showTip(c) {
  if (!c || c.x < 0 || c.y < 0 || c.x >= WORLD || c.y >= WORLD) {
    tip.hidden = true;
    return;
  }
  const [sx, sy] = cam.toScreen(c.x + 0.5, c.y);
  const b = cache.bit(c.x, c.y);
  $("tip-pos").textContent = `${int(c.x)} · ${int(c.y)}`;
  $("tip-state").textContent = b < 0 ? "Loading" : b ? "Checked" : "Unchecked";
  tip.style.setProperty("--x", sx + "px");
  tip.style.setProperty("--y", sy - cam.pitch * 0.15 + "px");
  tip.hidden = false;
}

// --- camera commands ------------------------------------------------------

function flyTo(x, y, z) {
  cam.animateTo(x, y, z, reduced() ? 0 : 620);
  showTip(null);
  redraw();
}

function zoomBy(dz) {
  const f = sc.focusShown && inView(sc.focus.x, sc.focus.y) ? cam.toScreen(sc.focus.x + 0.5, sc.focus.y + 0.5) : [cam.w / 2, cam.h / 2];
  const [wx, wy] = cam.toWorld(...f), z = Math.min(MAX_Z, Math.max(cam.minZ(), cam.z + dz));
  const p = Math.pow(2, z);
  flyTo(wx - (f[0] - cam.w / 2) / p, wy - (f[1] - cam.h / 2) / p, z);
}

function fit() {
  flyTo(WORLD / 2, WORLD / 2, cam.fitZ());
  hud.announce("Showing the whole grid");
}

function nextHotspot() {
  if (!hotspots.length) return hud.toast("No hotspots right now: nobody has checked a box in the last few seconds");
  hotIndex = (hotIndex + 1) % hotspots.length;
  const [tx, ty, heat, viewers] = hotspots[hotIndex];
  sc.focus = { x: tx * 64 + 32, y: ty * 64 + 32 };
  flyTo(tx * 64 + 32, ty * 64 + 32, CLOSE_Z);
  hud.announce(`Hotspot ${hotIndex + 1} of ${hotspots.length} at ${int(tx * 64 + 32)}, ${int(ty * 64 + 32)}: about ${Math.round(heat / 16)} changes a second, ${viewers} watching`);
}

// --- keyboard --------------------------------------------------------------

let announceTimer = 0;

function onCanvasKey(ev) {
  const arrows = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
  if (arrows[ev.key]) {
    ev.preventDefault();
    const [dx, dy] = arrows[ev.key];
    if (cam.pitch < BOXES_AT) {
      cam.stop();
      cam.panBy(-dx * cam.w * 0.15, -dy * cam.h * 0.15);
      redraw();
      return;
    }
    const n = ev.shiftKey ? 8 : ev.altKey ? 64 : 1;
    sc.focus = { x: clampW(sc.focus.x + dx * n), y: clampW(sc.focus.y + dy * n) };
    sc.focusShown = true;
    keepInView(sc.focus);
    clearTimeout(announceTimer);
    announceTimer = setTimeout(() => hud.announce(describe(sc.focus.x, sc.focus.y)), 160);
    redraw();
  } else if (ev.key === " " || ev.key === "Enter") {
    ev.preventDefault();
    sc.focusShown = true;
    toggle(sc.focus.x, sc.focus.y);
  }
}

const clampW = (v) => Math.max(0, Math.min(WORLD - 1, v));

function keepInView(c) {
  const [sx, sy] = cam.toScreen(c.x + 0.5, c.y + 0.5), m = Math.min(120, cam.w / 4);
  let dx = 0, dy = 0;
  if (sx < m) dx = m - sx;
  else if (sx > cam.w - m) dx = cam.w - m - sx;
  if (sy < m) dy = m - sy;
  else if (sy > cam.h - m) dy = cam.h - m - sy;
  if (dx || dy) cam.panBy(dx, dy);
}

document.addEventListener("keydown", (ev) => {
  if (ev.metaKey || ev.ctrlKey || ev.target.closest?.("input, textarea, select") || document.querySelector("dialog[open]")) return;
  if (landing) {
    if (ev.key === "Escape" || (ev.key === "Enter" && ev.target === document.body)) enter();
    return;
  }
  const k = ev.key;
  const acts = { "+": () => zoomBy(1), "=": () => zoomBy(1), "-": () => zoomBy(-1), _: () => zoomBy(-1), "0": fit, h: nextHotspot, H: nextHotspot, g: openGoto, G: openGoto, s: copyLink, S: copyLink, t: toggleTheme, T: toggleTheme, "?": () => $("about").showModal() };
  if (acts[k]) {
    ev.preventDefault();
    acts[k]();
  }
});

// --- HUD actions -----------------------------------------------------------

function shareURL() {
  return location.origin + viewPath();
}

async function copyLink() {
  const u = shareURL();
  try {
    await navigator.clipboard.writeText(u);
    hud.toast("Link copied: " + u.replace(location.origin, ""));
  } catch {
    hud.toast(u);
  }
}

function openGoto() {
  $("goto-x").value = Math.round(cam.cx);
  $("goto-y").value = Math.round(cam.cy);
  $("share-url").value = shareURL();
  $("goto").showModal();
  $("goto-x").select();
}

function setGlass(open) {
  $("glass").hidden = !open;
  for (const b of root.querySelectorAll('[data-act="glass"]')) b.setAttribute("aria-expanded", String(open));
}

function setSound(on) {
  click.set(on);
  for (const b of root.querySelectorAll('[data-act="sound"]')) b.setAttribute("aria-pressed", String(on));
  hud.announce(on ? "Click sound on" : "Click sound off");
}

function setCollapsed(c) {
  $("pane").hidden = c;
  $("pill").hidden = !c;
  (c ? $("pill") : root.querySelector('[data-act="collapse"]')).focus();
}

const actions = {
  "zoom-in": () => zoomBy(1),
  "zoom-out": () => zoomBy(-1),
  fit,
  hotspot: nextHotspot,
  goto: openGoto,
  copy: copyLink,
  sound: () => setSound(!click.on),
  theme: toggleTheme,
  about: () => $("about").showModal(),
  glass: () => setGlass($("glass").hidden),
  collapse: () => setCollapsed(true),
  expand: () => setCollapsed(false),
  minimap: (b) => b.setAttribute("aria-pressed", String(root.classList.toggle("show-mini"))),
  close: (b) => b.closest("dialog").close(),
  enter: () => enter(),
  "native-share": () => navigator.share({ title: document.title, url: shareURL() }).catch(() => {}),
};

root.addEventListener("click", (ev) => {
  const b = ev.target.closest("[data-act]");
  if (b && actions[b.dataset.act]) actions[b.dataset.act](b);
});

// The panel's own edge and scrollbar also target the dialog, so test the
// point; a drag from inside the panel out to the backdrop must not close it.
function outside(d, ev) {
  const r = d.getBoundingClientRect();
  return ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom;
}

for (const d of root.querySelectorAll("dialog")) {
  let downOutside = false;
  d.addEventListener("pointerdown", (ev) => (downOutside = ev.target === d && outside(d, ev)));
  d.addEventListener("click", (ev) => {
    if (downOutside && ev.target === d && outside(d, ev)) d.close();
    downOutside = false;
  });
  d.addEventListener("close", () => !landing && canvas.focus({ preventScroll: true }));
}

$("goto-form").addEventListener("submit", () => {
  const x = clampW(parseInt($("goto-x").value, 10) || 0), y = clampW(parseInt($("goto-y").value, 10) || 0);
  sc.focus = { x, y };
  flyTo(x + 0.5, y + 0.5, CLOSE_Z);
  hud.announce(`Going to ${int(x)}, ${int(y)}`);
});
if (navigator.share) root.querySelector('[data-act="native-share"]').hidden = false;

// --- landing ---------------------------------------------------------------

let landing = $("landing"), plate = null, plateMoved = 0;

// plateTarget centers the landing plate on the latest spark, else the
// hottest tile, else the middle of the grid.
function plateTarget(spark) {
  const h = hotspots[0];
  const [x, y] = spark || (h ? [h[0] * 64 + 32, h[1] * 64 + 32] : [WORLD / 2, WORLD / 2]);
  hud.set("plate-what", spark || h ? "Someone is drawing at" : "The middle of the grid");
  hud.set("plate-at", `${int(x)} · ${int(y)}`);
  plate.cam.cx = x + 0.5;
  plate.cam.cy = y + 0.5;
  if (Math.abs(cam.cx - x) > 1 || Math.abs(cam.cy - y) > 1) cam.animateTo(x + 0.5, y + 0.5, CLOSE_Z, 0);
  redraw();
}

function setupLanding() {
  // An inert dialog takes no clicks or focus even after showModal.
  for (const el of root.children) if (el !== landing && el.localName !== "dialog") el.inert = true;
  const pc = $("plate"), pcam = new Camera(), r2 = new Canvas2DRenderer(pc);
  plate = {
    cam: pcam,
    resize() {
      const r = pc.getBoundingClientRect();
      r2.resize(Math.round(r.width * sc.dpr), Math.round(r.height * sc.dpr));
      pcam.resize(r.width, r.height);
      pcam.z = Math.log2(r.width / 10);
    },
    render() {
      r2.render({ ...sc, cam: pcam, hover: null, press: null, focusShown: false });
    },
  };
  plate.resize();
  plateTarget();
  landing.querySelector('[data-act="enter"]').focus();
}

function enter() {
  if (!landing) return;
  landing.remove();
  landing = plate = null;
  for (const el of root.children) el.inert = false;
  canvas.focus({ preventScroll: true });
  settle();
  redraw();
}

// --- boot ------------------------------------------------------------------

const minimap = new Minimap($("minimap"), (x, y) => {
  cam.stop();
  cam.cx = x;
  cam.cy = y;
  cam.clamp();
  redraw();
});

reducedMQ.addEventListener("change", redraw);
darkMQ.addEventListener("change", applyTheme);
new ResizeObserver(() => resize()).observe(document.documentElement);
document.addEventListener("visibilitychange", () => !document.hidden && redraw());

applyTheme();
setup();
for (const b of root.querySelectorAll('[data-act="sound"]')) b.setAttribute("aria-pressed", String(click.on));

const at = (root.dataset.at || "").split(",").map(Number);
if (at.length >= 2 && at.every(Number.isFinite)) {
  cam.cx = at[0] + 0.5;
  cam.cy = at[1] + 0.5;
  cam.z = at.length > 2 ? at[2] : CLOSE_Z;
  sc.focus = { x: at[0], y: at[1] };
  cam.clamp();
  lastPath = location.pathname;
} else {
  cam.z = CLOSE_Z;
}
if (landing) setupLanding();
else if (!root.dataset.at) cam.z = cam.fitZ();
hud.checked(checked);

fetch("/v1/stats", { cache: "no-store" })
  .then((r) => (r.ok ? r.json() : null))
  .then((j) => {
    if (!j) return;
    const s = fromJSON(j);
    if (!stats) {
      hud.stats(s);
      checked = s.checked;
    }
    if (!hotspots.length && j.hotspots?.length) {
      hotspots = j.hotspots.map((h) => [h.tx, h.ty, Math.round(h.rate * 16), h.viewers]);
      if (landing) plateTarget();
    }
  })
  .catch(() => {});

net.viewport(1, MINI_RECT);
net.connect();
redraw();
window.obc = { cam, cache, net, sc, get renderer() { return renderer.kind; }, get fallback() { return glFailed; } };
