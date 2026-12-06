import { decodeServer, encodeClient, SUBPROTOCOL } from "./proto.js";

const MAX_MSG = 256;
const MAX_FRAMES = 16;
const FRAME_SIZE = { VIEWPORT: 14, TOGGLE: 12, PING: 8, RESYNC: 10 };

// Net keeps one obc.v1 connection open: a join ticket from /ws-ticket, then
// the socket, reconnecting with jittered exponential backoff (0.5 s to
// 15 s, or the server's retryAfterMs) and resending both viewports.
export class Net {
  constructor(onFrame, onState) {
    this.onFrame = onFrame;
    this.onState = onState;
    this.ws = null;
    this.attempt = 0;
    this.retryHint = 0;
    this.queue = [];
    this.viewports = [null, null];
    this.open = false;
    this.rtt = 0;
    this.timer = 0;
    addEventListener("online", () => this.state === "waiting" && this.connect());
    setInterval(() => this.open && this.send({ op: "PING", t: performance.now() >>> 0 }), 15000);
  }

  setState(s, extra) {
    this.state = s;
    this.onState(s, extra);
  }

  async connect() {
    clearTimeout(this.timer);
    this.setState("connecting");
    let url;
    try {
      const r = await fetch("/ws-ticket", { cache: "no-store" });
      if (!r.ok) throw new Error("ticket " + r.status);
      url = new URL((await r.json()).url, location.href);
    } catch {
      return this.retry();
    }
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(url, SUBPROTOCOL);
    ws.binaryType = "arraybuffer";
    this.ws = ws;
    ws.onopen = () => {
      this.open = true;
      for (const vp of this.viewports) if (vp) this.queue.push(vp);
      this.queue.push({ op: "PING", t: performance.now() >>> 0 });
      this.flush();
    };
    ws.onmessage = (ev) => {
      try {
        decodeServer(ev.data, (f) => this.frame(f));
      } catch {
        ws.close(4000, "bad server message");
      }
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.open = false;
      this.ws = null;
      this.retry();
    };
  }

  frame(f) {
    if (f.op === "HELLO") {
      this.attempt = 0;
      this.setState("open");
    } else if (f.op === "PONG") {
      this.rtt = ((performance.now() >>> 0) - f.t) >>> 0;
    } else if (f.op === "NOTICE" && f.retryAfterMs) {
      this.retryHint = f.retryAfterMs;
    }
    this.onFrame(f);
  }

  retry() {
    const backoff = Math.min(15000, 500 * 2 ** this.attempt++) * (0.5 + Math.random() * 0.5);
    const wait = Math.max(500, this.retryHint, backoff);
    this.retryHint = 0;
    this.setState("waiting", wait);
    this.timer = setTimeout(() => this.connect(), wait);
  }

  // viewport sets slot 0 (main) or 1 (minimap) to a tile rectangle, or
  // clears it with null. Both are resent on reconnect.
  viewport(slot, r) {
    const f = r ? { op: "VIEWPORT", slot, lod: r.lod, x0: r.x0, y0: r.y0, x1: r.x1, y1: r.y1 } : { op: "VIEWPORT", slot, lod: 0, x0: 1, y0: 0, x1: 0, y1: 0 };
    this.viewports[slot] = f;
    this.send(f);
  }

  send(f) {
    if (!this.open) return false;
    this.queue.push(f);
    if (this.queue.length === 1) queueMicrotask(() => this.flush());
    return true;
  }

  flush() {
    const ws = this.ws;
    while (this.queue.length && ws && ws.readyState === 1) {
      let bytes = 0, n = 0;
      while (n < this.queue.length && n < MAX_FRAMES && bytes + FRAME_SIZE[this.queue[n].op] <= MAX_MSG) bytes += FRAME_SIZE[this.queue[n++].op];
      ws.send(encodeClient(this.queue.splice(0, n)));
    }
  }
}
