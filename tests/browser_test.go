package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// goldenHarness decodes every server golden vector and encodes every client
// one with resources/js/grid/proto.js, and reports each mismatch. Frames are
// compared by meaning, as docs/protocol.md describes them.
const goldenHarness = `(async () => {
  const P = await import("/js/grid/proto.js");
  const hex = (u) => [...u].map((b) => b.toString(16).padStart(2, "0")).join("");
  const unhex = (h) => new Uint8Array((h.match(/../g) || []).map((x) => parseInt(x, 16)));
  const canon = (v) => Array.isArray(v) ? v.map(canon) : v && typeof v === "object" ? Object.fromEntries(Object.keys(v).sort().map((k) => [k, canon(v[k])])) : v;
  const norm = (f) => {
    const o = { ...f };
    delete o.words; delete o.cells; delete o.bits; delete o.qs;
    if (f.op === "TILE" && f.lod === 0) { o.set = []; for (let i = 0; i < 4096; i++) if ((f.words[i >> 5] >>> (i & 31)) & 1) o.set.push(i); }
    if (f.op === "TILE" && f.lod > 0) { o.cells = []; f.cells.forEach((q, i) => q && o.cells.push([i, q])); }
    if (f.op === "DELTA") { delete o.enc; o.entries = f.lod === 0 ? [...f.bits].map((v) => [v & 4095, v >> 15]) : [...f.cells].map((c, i) => [c, f.qs[i]]); }
    return o;
  };
  const out = { checked: 0, fail: [] };
  for (const file of ["client", "control", "tile", "delta"]) {
    const { vectors } = await (await fetch("/proto/" + file + ".json")).json();
    for (const v of vectors) {
      out.checked++;
      if (file === "client") {
        const got = hex(P.encodeClient(v.frames));
        if (got !== v.hex) out.fail.push(file + "/" + v.name + ": encoded " + got);
        continue;
      }
      const frames = [];
      try { P.decodeServer(unhex(v.hex), (f) => frames.push(norm(f))); } catch (e) { out.fail.push(file + "/" + v.name + ": " + e.message); continue; }
      const got = JSON.stringify(canon(frames)), want = JSON.stringify(canon(v.frames));
      if (got !== want) out.fail.push(file + "/" + v.name + ": got " + got.slice(0, 300) + " want " + want.slice(0, 300));
    }
  }
  return out;
})()`

// TestGoldenVectorsInBrowser runs the browser client's codec in headless
// Chrome against testdata/proto, the vectors the Go codec is pinned to.
func TestGoldenVectorsInBrowser(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/js/", http.StripPrefix("/js/", http.FileServer(http.Dir("../resources/js"))))
	mux.Handle("/proto/", http.StripPrefix("/proto/", http.FileServer(http.Dir("../testdata/proto"))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>golden</title>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	b := launchBrowser(t, srv.URL+"/")
	b.waitTrue("page", "document.title === 'golden'", 10*time.Second)
	var res struct {
		Checked int
		Fail    []string
	}
	if err := json.Unmarshal(b.eval(goldenHarness), &res); err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Fail {
		t.Error(f)
	}
	want := 0
	for _, f := range []string{"client", "control", "tile", "delta"} {
		data, err := os.ReadFile(filepath.Join("../testdata/proto", f+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var v struct{ Vectors []json.RawMessage }
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		want += len(v.Vectors)
	}
	if res.Checked != want || want == 0 {
		t.Fatalf("checked %d vectors, want all %d in testdata/proto", res.Checked, want)
	}
	t.Logf("%d golden vectors match in Chrome", res.Checked)
}

// TestBrowserClient runs the built app and drives the real page in headless
// Chrome with each renderer: it connects with a join ticket, loads tiles,
// checks two boxes from the keyboard, follows the server's ACKs, and does all
// of that with zero CSP violations, console errors, or exceptions. With
// $OBC_SHOTS set it saves desktop and phone screenshots there.
func TestBrowserClient(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the app binary and Chrome")
	}
	findChrome(t)
	bin := buildApp(t)
	srv, _ := startApp(t, bin, t.TempDir(), "GRID_MAX_CONNS_PER_IP=64", "GRID_UPGRADES_PER_MINUTE=1000")
	base := "http://" + srv.addr
	shots := os.Getenv("OBC_SHOTS")

	open := func(t *testing.T, url string, mobile bool, scripts ...string) *browser {
		b := launchBrowser(t, "about:blank")
		b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `window.__csp = []; addEventListener("securitypolicyviolation", (e) => __csp.push(e.violatedDirective + " " + e.blockedURI));`})
		for _, src := range scripts {
			b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": src})
		}
		if mobile {
			b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true})
			b.call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true})
		} else {
			b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1440, "height": 900, "deviceScaleFactor": 1, "mobile": false})
		}
		b.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": "light"}}})
		b.call("Page.navigate", map[string]any{"url": url})
		return b
	}
	clean := func(t *testing.T, b *browser) {
		t.Helper()
		var csp []string
		_ = json.Unmarshal(b.eval("window.__csp"), &csp)
		if len(csp) > 0 {
			t.Errorf("CSP violations: %v", csp)
		}
		if p := b.problems(); len(p) > 0 {
			t.Errorf("console errors or exceptions: %v", p)
		}
		if o := b.eval("document.documentElement.scrollWidth > innerWidth"); string(o) != "false" {
			t.Error("the page overflows horizontally")
		}
	}
	shot := func(b *browser, name string) {
		if shots != "" {
			b.eval("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))")
			b.screenshot(filepath.Join(shots, name+".png"))
		}
	}

	for _, tc := range []struct {
		renderer, query string
		x               uint16
	}{{"webgl2", "", 16384}, {"2d", "?renderer=2d", 16400}} {
		t.Run(tc.renderer, func(t *testing.T) {
			b := open(t, base+"/@"+itoa(tc.x)+",16384,5.9"+tc.query, false)
			b.waitTrue("a connection and the tile under the focus", "window.obc && window.obc.net && obc.net.state === 'open' && obc.cache.bit("+itoa(tc.x)+", 16384) === 0 && obc.cache.peek(7, 0, 0)", 20*time.Second)
			got := strings.Trim(string(b.eval("obc.renderer")), `"`)
			if tc.renderer == "webgl2" && string(b.eval("!!document.createElement('canvas').getContext('webgl2')")) != "true" {
				t.Log("this Chrome has no WebGL2; the page fell back to", got)
			} else if got != tc.renderer {
				t.Fatalf("renderer = %s, want %s", got, tc.renderer)
			}
			if landing := b.eval("!!document.getElementById('landing')"); string(landing) != "false" {
				t.Fatal("a deep link showed the landing hero")
			}
			shot(b, "desktop-closeup-"+tc.renderer)

			b.eval("document.getElementById('grid').focus()")
			b.key(" ", "Space", 32)
			b.key("ArrowRight", "ArrowRight", 39)
			b.key("Enter", "Enter", 13)
			x := itoa(tc.x)
			b.waitTrue("both toggles applied", "obc.cache.bit("+x+", 16384) === 1 && obc.cache.bit("+x+" + 1, 16384) === 1", 5*time.Second)
			b.waitTrue("the ACKs to clear the pending overlay", "document.getElementById('live').textContent.includes('checked')", 5*time.Second)
			b.waitTrue("the URL to follow the camera", "location.pathname.startsWith('/@')", 5*time.Second)
			deadline := time.Now().Add(5 * time.Second)
			for {
				var st struct{ Checked int }
				resp, err := http.Get(base + "/v1/stats")
				if err == nil {
					_ = json.NewDecoder(resp.Body).Decode(&st)
					_ = resp.Body.Close()
				}
				if st.Checked >= 2 || time.Now().After(deadline) {
					if st.Checked < 2 {
						t.Fatalf("server counted %d checked boxes, want at least 2", st.Checked)
					}
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			remoteToggle(t, srv.addr, tc.x+3, 16384)
			b.waitTrue("another viewer's toggle", "obc.cache.bit("+x+" + 3, 16384) === 1", 5*time.Second)
			shot(b, "desktop-toggled-"+tc.renderer)
			b.key("t", "KeyT", 84)
			b.waitTrue("the dark theme", "document.documentElement.dataset.theme === 'dark'", 2*time.Second)
			b.eval("document.querySelector('.tele-pill').click()")
			shot(b, "desktop-dark-glass-"+tc.renderer)
			b.eval("document.querySelector('.tele-pill').click()")
			b.key("t", "KeyT", 84)
			b.eval("document.getElementById('grid').focus()")

			b.key("0", "Digit0", 48)
			b.waitTrue("fit all", "obc.cam.pitch < 0.05 && !obc.cam.moving", 5*time.Second)
			shot(b, "desktop-orbit-"+tc.renderer)
			clean(t, b)
		})
	}

	t.Run("webgl2 broken falls back", func(t *testing.T) {
		if string(launchBrowser(t, "about:blank").eval("!!document.createElement('canvas').getContext('webgl2')")) != "true" {
			t.Skip("this Chrome has no WebGL2")
		}
		const x = 16440
		b := open(t, base+"/@"+itoa(x)+",16384,5.9", false, `WebGL2RenderingContext.prototype.drawArrays = () => {};`)
		b.waitTrue("a connection and the tile under the focus", "window.obc && window.obc.net && obc.net.state === 'open' && obc.cache.bit("+itoa(x)+", 16384) === 0", 20*time.Second)
		b.waitTrue("the switch to Canvas 2D", "obc.renderer === '2d'", 5*time.Second)
		if got := string(b.eval("document.getElementById('obc').dataset.renderer")); got != `"2d"` {
			t.Errorf("#obc data-renderer = %s, want 2d", got)
		}
		if got := string(b.eval("[...document.querySelectorAll('[data-bind=t-render]')].map((e) => e.textContent).join('|')")); got != `"Drawn with Canvas 2D|Drawn with Canvas 2D"` {
			t.Errorf("t-render badges = %s, want Drawn with Canvas 2D in both", got)
		}
		if got := string(b.eval("obc.fallback")); got == `""` || got == "" {
			t.Error("obc.fallback is empty after the fallback")
		}
		if got := string(b.eval("document.querySelectorAll('canvas#grid').length")); got != "1" {
			t.Errorf("%s #grid canvases in the page, want 1", got)
		}

		b.eval("document.getElementById('grid').focus()")
		b.key(" ", "Space", 32)
		b.waitTrue("the Space toggle", "obc.cache.bit("+itoa(x)+", 16384) === 1", 5*time.Second)
		var at []float64
		_ = json.Unmarshal(b.eval("(() => { const r = document.getElementById('grid').getBoundingClientRect(), [sx, sy] = obc.cam.toScreen("+itoa(x+2)+" + 0.5, 16384.5); return [r.left + sx, r.top + sy]; })()"), &at)
		if len(at) != 2 {
			t.Fatal("no screen position for the box to click")
		}
		for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
			b.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": at[0], "y": at[1], "button": "left", "clickCount": 1})
		}
		b.waitTrue("the click toggle", "obc.cache.bit("+itoa(x+2)+", 16384) === 1", 5*time.Second)
		b.waitTrue("the ACKs", "document.getElementById('live').textContent.includes('checked')", 5*time.Second)

		warned := 0
		for _, p := range b.problems() {
			if strings.HasPrefix(p, "console.warning: WebGL2 drew a broken first frame (") {
				warned++
			} else {
				t.Errorf("unexpected console error, warning, or exception: %s", p)
			}
		}
		if warned != 1 {
			t.Errorf("%d fallback warnings, want exactly 1", warned)
		}
	})

	t.Run("landing", func(t *testing.T) {
		b := open(t, base+"/", false)
		b.waitTrue("the landing hero", "window.obc && window.obc.net && document.getElementById('landing') && obc.net.state === 'open'", 20*time.Second)
		shot(b, "desktop-landing")
		b.key("Escape", "Escape", 27)
		b.waitTrue("the canvas after Escape", "!document.getElementById('landing') && document.activeElement.id === 'grid'", 5*time.Second)
		clean(t, b)
	})

	t.Run("dialogs close", func(t *testing.T) {
		b := open(t, base+"/", false)
		b.waitTrue("the landing hero", "window.obc && window.obc.net && document.getElementById('landing') && obc.net.state === 'open'", 20*time.Second)
		closes := func(t *testing.T, id, opener string, openKey []any) {
			t.Helper()
			show := func() {
				t.Helper()
				if openKey != nil {
					b.key(openKey[0].(string), openKey[1].(string), openKey[2].(int))
				} else {
					b.mouseClickOn(opener)
				}
				b.waitTrue("#"+id+" to open", "document.getElementById('"+id+"').open", 2*time.Second)
			}
			shut := func(how string) {
				t.Helper()
				b.waitTrue("#"+id+" to close by "+how, "!document.getElementById('"+id+"').open", 2*time.Second)
			}
			show()
			b.mouseClickOn("#" + id + " [data-act=close]")
			shut("the close button")

			show()
			b.mouseClickOn("#" + id + " .sheet-head h2")
			b.mouseClickAt("#"+id, 2, 0.5)
			b.mouseDrag("#"+id+" .sheet-head h2", 8, 8)
			time.Sleep(150 * time.Millisecond)
			if string(b.eval("document.getElementById('"+id+"').open")) != "true" {
				t.Fatalf("a click or drag that started inside #%s closed it", id)
			}
			b.mouseClick(8, 8)
			shut("a backdrop click")

			show()
			b.key("Escape", "Escape", 27)
			shut("Escape")
		}

		b.mouseClickOn("#landing [data-act=about]")
		b.waitTrue("#about to open", "document.getElementById('about').open", 2*time.Second)
		if w, _ := strconv.Atoi(string(b.eval("Math.round(document.getElementById('about').getBoundingClientRect().width)"))); w < 720 || w > 760 {
			t.Errorf("#about is %dpx wide on a 1440px screen, want 720 to 760", w)
		}
		if cols := string(b.eval("getComputedStyle(document.querySelector('#about .callouts')).gridTemplateColumns.split(' ').length")); cols != "2" {
			t.Errorf("#about callouts lay out in %s columns, want 2", cols)
		}
		shot(b, "desktop-about")
		b.key("Escape", "Escape", 27)
		b.waitTrue("#about to close", "!document.getElementById('about').open", 2*time.Second)

		closes(t, "about", "#landing [data-act=about]", nil)
		if string(b.eval("!!document.getElementById('landing')")) != "true" {
			t.Fatal("closing How it works left the landing page")
		}
		b.key("Escape", "Escape", 27)
		b.waitTrue("the canvas after Escape", "!document.getElementById('landing') && document.activeElement.id === 'grid'", 5*time.Second)

		closes(t, "about", "#pane [data-act=about]", nil)
		closes(t, "about", "", []any{"?", "Slash", 191})
		closes(t, "goto", "#pane [data-act=goto]", nil)
		b.waitTrue("the canvas focus back", "document.activeElement.id === 'grid'", 2*time.Second)
		clean(t, b)
	})

	t.Run("mobile", func(t *testing.T) {
		b := open(t, base+"/", true)
		b.waitTrue("the landing hero", "window.obc && window.obc.net && document.getElementById('landing') && obc.net.state === 'open'", 20*time.Second)
		shot(b, "mobile-landing")
		b.eval("document.querySelector('[data-act=enter]').click()")
		b.waitTrue("the canvas", "!document.getElementById('landing')", 5*time.Second)
		b.waitTrue("tiles", "obc.cache.peek(0, 256, 256)", 10*time.Second)
		shot(b, "mobile-canvas")
		b.eval("document.querySelector('.m-bar [data-act=about]').click()")
		b.waitTrue("#about to open", "document.getElementById('about').open", 2*time.Second)
		shot(b, "mobile-about")
		b.eval("document.querySelector('#about [data-act=close]').click()")
		b.waitTrue("#about to close", "!document.getElementById('about').open", 2*time.Second)
		clean(t, b)
	})

	t.Run("ops login icon", func(t *testing.T) {
		b := open(t, base+"/admin", false)
		b.waitTrue("the login form", "location.pathname === '/ops/login' && document.readyState === 'complete'", 10*time.Second)
		icon := strings.Trim(string(b.eval("document.querySelector('link[rel=icon]')?.getAttribute('href') ?? ''")), `"`)
		if !strings.HasPrefix(icon, "/assets/") {
			t.Fatalf("the login page links icon %q", icon)
		}
		res, err := http.Get(base + "/favicon.ico")
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Request.URL.Path != icon || !strings.HasPrefix(res.Header.Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("/favicon.ico ended at %d %s %q, want 200 %s image/svg+xml", res.StatusCode, res.Request.URL.Path, res.Header.Get("Content-Type"), icon)
		}
		clean(t, b)
	})
}

// remoteToggle checks box (x, y) from a second, plain WebSocket viewer.
func remoteToggle(t *testing.T, addr string, x, y uint16) {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/ws-ticket")
	if err != nil {
		t.Fatal(err)
	}
	var ticket struct{ URL string }
	_ = json.NewDecoder(resp.Body).Decode(&ticket)
	_ = resp.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+ticket.URL, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	awaitOp(t, ws, proto.OpHello)
	msg := proto.AppendClient(nil, proto.ClientFrame{Op: proto.OpToggle, Toggle: proto.Toggle{X: x, Y: y, V: true, CSeq: 1}})
	if err := ws.Write(ctx, websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	if ack := awaitOp(t, ws, proto.OpAck); ack.Ack.Status != proto.AckApplied {
		t.Fatalf("remote toggle: ACK %+v", ack.Ack)
	}
}

func itoa[T ~int | ~uint16](n T) string { return strconv.Itoa(int(n)) }
