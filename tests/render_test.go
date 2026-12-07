package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// renderHarness draws with GLRenderer over a synthetic tile cache and reports
// its self-check, read-back pixels, and GL errors for each case.
const renderHarness = `(async () => {
  const { Camera } = await import("/js/grid/camera.js");
  const { GLRenderer } = await import("/js/grid/render-gl.js");
  const { PALETTES } = await import("/js/grid/palette.js");
  const { RIPPLE } = await import("/js/grid/scene.js");
  const W = 240, H = 180, out = { cases: [], black: [] };
  for (const [name, pal] of Object.entries(PALETTES))
    for (const [k, v] of Object.entries(pal)) if (Array.isArray(v) && v.every((c) => c === 0)) out.black.push(name + "." + k);

  const tiles = new Map();
  let slot = 0;
  const cache = { peek(e, tx, ty) {
    const key = e + ":" + tx + ":" + ty;
    if (!tiles.has(key)) {
      const t = { lod: e, tx, ty, ver: 1, slot: slot++ % 1024 };
      if (e === 0) t.words = new Uint32Array(128).fill(0x55555555);
      else t.cells = new Uint8Array(4096).fill(128);
      tiles.set(key, t);
    }
    return tiles.get(key);
  } };
  const make = () => {
    const cv = document.createElement("canvas");
    const r = new GLRenderer(cv);
    r.resize(W, H);
    return r;
  };
  const scene = (pal, z, fx = [], now = 1000) => {
    const cam = new Camera();
    cam.resize(W, H);
    Object.assign(cam, { cx: 16384.3, cy: 16384.6, z });
    return { cam, cache, palette: PALETTES[pal], dpr: 1, now, fx, hover: null, press: null, focus: null, focusShown: false };
  };
  const pixels = (r) => { const px = new Uint8Array(W * H * 4); r.gl.readPixels(0, 0, W, H, r.gl.RGBA, r.gl.UNSIGNED_BYTE, px); return px; };
  const blank = (px) => { let n = 0; for (let i = 0; i < px.length; i += 4) if (px[i + 3] === 0 || (px[i] | px[i + 1] | px[i + 2]) === 0) n++; return n; };

  let r;
  try { r = make(); } catch (e) { return { skip: String(e) }; }
  const views = { orbit: -3, cluster: 0, boxes: 5 };
  for (const pal of ["light", "dark"]) for (const [view, z] of Object.entries(views)) {
    r.render(scene(pal, z));
    const check = r.check(), px = pixels(r), c = ((H >> 1) * W + (W >> 1)) * 4;
    out.cases.push({ name: pal + "/" + view, check, center: [...px.slice(c, c + 4)], blank: blank(px), err: r.gl.getError() });
  }

  const broken = make();
  broken.gl.drawArrays = () => {};
  broken.render(scene("light", 5));
  out.broken = broken.check();

  const proto = WebGL2RenderingContext.prototype, getError = proto.getError;
  proto.getError = function () { return this.INVALID_OPERATION; };
  try {
    r.render(scene("light", 5));
    out.glError = r.check();
  } finally {
    proto.getError = getError;
  }
  while (r.gl.getError() !== r.gl.NO_ERROR);

  const now = 5000, sc = scene("light", 5, [{ x: 16384, y: 16384, kind: RIPPLE, t0: now - 500 }], now);
  const at = sc.cam.toScreen(16384.5, 16384.5);
  r.render(sc);
  const px = pixels(r);
  let warm = 0;
  for (let i = 0; i < px.length; i += 4) if (px[i] - px[i + 2] > 30 && px[i] > 150) warm++;
  out.ripple = { warm, blank: blank(px), err: r.gl.getError(), check: r.check(), at };
  return out;
})()`

// TestGLRendererSelfCheck pins the WebGL2 renderer's startup self-check: a
// real frame passes in both palettes and every zoom regime, while a draw that
// never lands or a GL error is reported, and a late ripple frame draws
// without black pixels or GL errors.
func TestGLRendererSelfCheck(t *testing.T) {
	findChrome(t)
	mux := http.NewServeMux()
	mux.Handle("/js/", http.StripPrefix("/js/", http.FileServer(http.Dir("../resources/js"))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>render</title>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	b := launchBrowser(t, srv.URL+"/")
	b.waitTrue("page", "document.title === 'render'", 10*time.Second)
	var res struct {
		Skip  string
		Black []string
		Cases []struct {
			Name, Check string
			Center      []int
			Blank, Err  int
		}
		Broken, GLError string
		Ripple          struct {
			Warm, Blank, Err int
			Check            string
		}
	}
	raw := b.eval(renderHarness)
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if len(res.Black) > 0 {
		t.Errorf("palette colors are black, which the self-check treats as a failed draw: %v", res.Black)
	}
	if res.Skip != "" {
		t.Skipf("WebGL2 unavailable in this Chrome: %s", res.Skip)
	}
	if len(res.Cases) != 6 {
		t.Fatalf("ran %d cases, want 6: %s", len(res.Cases), raw)
	}
	for _, c := range res.Cases {
		if c.Check != "" {
			t.Errorf("%s: check() = %q, want pass", c.Name, c.Check)
		}
		if len(c.Center) != 4 || c.Center[3] == 0 || c.Center[0]|c.Center[1]|c.Center[2] == 0 {
			t.Errorf("%s: center pixel %v is black or transparent", c.Name, c.Center)
		}
		if c.Blank != 0 || c.Err != 0 {
			t.Errorf("%s: %d black or transparent pixels, GL error 0x%x", c.Name, c.Blank, c.Err)
		}
	}
	if res.Broken == "" {
		t.Error("check() passed a frame whose draw call did nothing")
	} else {
		t.Logf("broken draw: %s", res.Broken)
	}
	if res.GLError != "GL error 0x502" {
		t.Errorf("check() with a pending INVALID_OPERATION = %q, want %q", res.GLError, "GL error 0x502")
	}
	if r := res.Ripple; r.Warm == 0 || r.Blank != 0 || r.Err != 0 || r.Check != "" {
		t.Errorf("ripple at t=500: %d amber pixels, %d black or transparent, GL error 0x%x, check %q", r.Warm, r.Blank, r.Err, r.Check)
	}
}
