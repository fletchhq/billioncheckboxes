package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fxHarness draws one activity effect with each renderer at several camera
// positions and zooms, and reports the center of its amber pixels' bounds
// next to where the camera puts the effect's box.
const fxHarness = `(async () => {
  const { Camera } = await import("/js/grid/camera.js");
  const { GLRenderer } = await import("/js/grid/render-gl.js");
  const { Canvas2DRenderer } = await import("/js/grid/render-2d.js");
  const { PALETTES } = await import("/js/grid/palette.js");
  const { REMOTE, SPARK } = await import("/js/grid/scene.js");
  const W = 240, H = 180, out = [];
  const amber = (r, g, b) => r > 180 && b < 140 && r - b > 90 && g > 90 && g < 200;
  for (const kind of ["webgl2", "2d"]) {
    const cv = document.createElement("canvas");
    let r;
    try { r = kind === "webgl2" ? new GLRenderer(cv) : new Canvas2DRenderer(cv); } catch (e) { out.push({ kind, skip: String(e) }); continue; }
    r.resize(W, H);
    const cases = [
      { fx: [4100, 7300, SPARK], cams: [[4000, 7200, -2], [4150, 7210, -2], [4060, 7380, -1.3]] },
      { fx: [20000, 9000, REMOTE], cams: [[20001.2, 9000.7, 5.3], [19998.4, 9001.9, 5.3], [20000.6, 8999.8, 5.8]] },
    ];
    for (const c of cases) for (const [cx, cy, z] of c.cams) {
      const cam = new Camera();
      cam.resize(W, H);
      Object.assign(cam, { cx, cy, z });
      const now = 1000, [fx, fy, k] = c.fx;
      const sc = { cam, cache: { peek: () => null }, palette: PALETTES.light, dpr: 1, now, fx: [{ x: fx, y: fy, kind: k, t0: now - 20 }], hover: null, press: null, focus: null, focusShown: false };
      r.render(sc);
      let px;
      if (kind === "webgl2") { px = new Uint8Array(W * H * 4); r.gl.readPixels(0, 0, W, H, r.gl.RGBA, r.gl.UNSIGNED_BYTE, px); }
      else px = r.ctx.getImageData(0, 0, W, H).data;
      let n = 0, bx0 = 1e9, by0 = 1e9, bx1 = -1, by1 = -1;
      for (let y = 0; y < H; y++) for (let x = 0; x < W; x++) {
        const i = (y * W + x) * 4;
        if (!amber(px[i], px[i + 1], px[i + 2])) continue;
        const yy = kind === "webgl2" ? H - 1 - y : y;
        n++;
        bx0 = Math.min(bx0, x); bx1 = Math.max(bx1, x); by0 = Math.min(by0, yy); by1 = Math.max(by1, yy);
      }
      const [ex, ey] = cam.toScreen(fx + 0.5, fy + 0.5);
      out.push({ kind, fxKind: k, cam: [cx, cy, z], n, box: [bx0, by0, bx1, by1], x: n ? (bx0 + bx1 + 1) / 2 : null, y: n ? (by0 + by1 + 1) / 2 : null, ex, ey });
    }
  }
  return out;
})()`

// TestActivityEffectsStayOnTheirBox renders a spark (zoomed out) and a
// remote toggle's flash (zoomed in) with the WebGL and Canvas2D renderers
// at several camera positions: the effect must stay centered on its box.
func TestActivityEffectsStayOnTheirBox(t *testing.T) {
	findChrome(t)
	mux := http.NewServeMux()
	mux.Handle("/js/", http.StripPrefix("/js/", http.FileServer(http.Dir("../resources/js"))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>fx</title>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	b := launchBrowser(t, srv.URL+"/")
	b.waitTrue("page", "document.title === 'fx'", 10*time.Second)
	var res []struct {
		Kind, Skip string
		FxKind     int
		Cam        []float64
		N          int
		X, Y       *float64
		Ex, Ey     float64
		Box        []int
	}
	raw := b.eval(fxHarness)
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	checked := 0
	for _, r := range res {
		if r.Skip != "" {
			t.Logf("%s renderer unavailable in this Chrome: %s", r.Kind, r.Skip)
			continue
		}
		checked++
		if r.N == 0 || r.X == nil {
			t.Errorf("%s fx %d at camera %v: no effect drawn, want it at (%.1f, %.1f)", r.Kind, r.FxKind, r.Cam, r.Ex, r.Ey)
			continue
		}
		if dx, dy := *r.X-r.Ex, *r.Y-r.Ey; dx*dx+dy*dy > 1.5*1.5 {
			t.Errorf("%s fx %d at camera %v: drawn at (%.1f, %.1f) in %v, want (%.1f, %.1f)", r.Kind, r.FxKind, r.Cam, *r.X, *r.Y, r.Box, r.Ex, r.Ey)
		}
	}
	if checked == 0 {
		t.Fatal("no renderer ran")
	}
}
