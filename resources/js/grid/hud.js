// HUD text is set with textContent only, and sizes through CSS custom
// properties on the CSSOM, so the page needs no inline styles.

export const BOXES = 1073741824;

export const int = (n) => Math.round(n).toLocaleString("en-US");

export function bytes(n) {
  const units = ["B", "KiB", "MiB", "GiB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) (n /= 1024), i++;
  return (i === 0 ? n : n < 10 ? n.toFixed(2) : n < 100 ? n.toFixed(1) : n.toFixed(0)) + " " + units[i];
}

export const ms = (us) => (us < 10000 ? (us / 1000).toFixed(2) : (us / 1000).toFixed(0)) + " ms";

export function duration(s) {
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  return d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : m ? `${m}m ${Math.floor(s % 60)}s` : `${Math.floor(s)}s`;
}

const rate = (b) => (b < 1e6 ? (b / 1e3).toFixed(1) + " kB/s" : (b / 1e6).toFixed(2) + " MB/s");

// fromJSON reads /v1/stats into the shape STATS frames decode to.
export const fromJSON = (j) => ({
  checked: j.checked, clicksPerSec: j.clicksPerSec, viewers: j.viewers, peakViewers: j.peakViewers,
  heapAlloc: j.heapAlloc, memTotal: j.memTotal, rss: j.rss, gcPauseP99Us: j.gcPauseP99Ns / 1e3, numGC: j.numGC,
  goroutines: j.goroutines, uptimeS: j.uptimeNs / 1e9, tickP99Us: j.tickP99Ns / 1e3, egressBps: j.egressBps, cpuPermille: j.cpu * 1000,
});

export class Hud {
  constructor(root) {
    this.root = root;
    this.cache = new Map();
    this.live = document.getElementById("live");
    this.toastEl = document.getElementById("toast");
    this.toastTimer = 0;
  }

  els(name) {
    let l = this.cache.get(name);
    if (!l) this.cache.set(name, (l = [...this.root.querySelectorAll(`[data-bind="${name}"]`)]));
    return l;
  }

  set(name, text) {
    for (const el of this.els(name)) if (el.textContent !== text) el.textContent = text;
  }

  checked(n) {
    this.set("count", int(n));
    this.set("pct", ((n * 100) / BOXES).toFixed(3) + "%");
    for (const el of this.els("fill")) el.style.setProperty("--p", String(n / BOXES));
  }

  stats(s, rtt) {
    this.checked(s.checked);
    const mem = s.rss ? s.rss : s.memTotal;
    this.set("viewers", int(s.viewers));
    this.set("cps", int(s.clicksPerSec));
    this.set("mem", bytes(mem));
    this.set("gc", ms(s.gcPauseP99Us));
    this.set("t-viewers", int(s.viewers));
    this.set("t-peak", int(s.peakViewers));
    this.set("t-cps", int(s.clicksPerSec));
    this.set("t-heap", bytes(s.heapAlloc));
    this.set("t-mem", bytes(s.memTotal));
    this.set("t-rss", s.rss ? bytes(s.rss) : "not reported here");
    this.set("t-gc", ms(s.gcPauseP99Us));
    this.set("t-numgc", int(s.numGC));
    this.set("t-gor", int(s.goroutines));
    this.set("t-tick", ms(s.tickP99Us));
    this.set("t-egress", rate(s.egressBps));
    this.set("t-cpu", (s.cpuPermille / 10).toFixed(1) + "%");
    this.set("t-up", duration(s.uptimeS));
    if (rtt) this.set("t-rtt", rtt + " ms");
    this.last = s;
  }

  // status is the telemetry pill: live numbers when connected, otherwise
  // what the connection is doing.
  status(state, wait) {
    const s = this.last, open = state === "open";
    for (const el of this.els("live-dot")) el.classList.toggle("off", !open);
    if (open && s) this.set("summary", `live · ${int(s.viewers)} here · ${int(s.clicksPerSec)} clicks/sec`);
    else if (state === "waiting") this.set("summary", `offline · retrying in ${Math.ceil(wait / 1000)} s`);
    else if (state === "polling") this.set("summary", "server busy · read-only, updating every 3 s");
    else if (!open) this.set("summary", "connecting…");
  }

  announce(msg) {
    this.live.textContent = "";
    requestAnimationFrame(() => (this.live.textContent = msg));
  }

  toast(msg) {
    const t = this.toastEl;
    t.textContent = msg;
    t.hidden = false;
    clearTimeout(this.toastTimer);
    this.toastTimer = setTimeout(() => (t.hidden = true), 3200);
  }
}
