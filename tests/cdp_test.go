package tests

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// findChrome returns a Chrome or Chromium binary, from $OBC_CHROME or the
// usual places. Without one the browser tests skip, except under CI.
func findChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("OBC_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium"} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("CI=true but no Chrome or Chromium binary was found")
	}
	t.Skip("no Chrome or Chromium binary found")
	return ""
}

var devtoolsRE = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// browser is a minimal Chrome DevTools Protocol client for one page. It
// records console errors, uncaught exceptions, and log entries.
type browser struct {
	t      *testing.T
	c      *websocket.Conn
	mu     sync.Mutex
	next   int
	waits  map[int]chan cdpReply
	errors []string
}

type cdpReply struct {
	Result json.RawMessage
	Error  *struct{ Message string }
}

// launchBrowser starts headless Chrome on url. SwiftShader stands in for a
// GPU so WebGL2 works without one.
func launchBrowser(t *testing.T, url string) *browser {
	t.Helper()
	bin := findChrome(t)
	// Not t.TempDir: Chrome's helper processes can still write to the
	// profile for a moment after the browser is killed.
	profile, err := os.MkdirTemp("", "obc-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for range 20 {
			if os.RemoveAll(profile) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--no-sandbox", "--no-first-run", "--no-default-browser-check",
		"--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--hide-scrollbars", "--mute-audio",
		"--remote-debugging-port=0", "--user-data-dir="+profile, "--window-size=1440,900", url)
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start %s: %v", bin, err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := devtoolsRE.FindStringSubmatch(sc.Text()); m != nil {
				found <- m[1]
			}
		}
	}()
	var browserWS string
	select {
	case browserWS = <-found:
	case <-time.After(30 * time.Second):
		t.Fatal("headless Chrome did not report its DevTools endpoint")
	}
	host := strings.TrimPrefix(browserWS, "ws://")
	host = host[:strings.Index(host, "/")]
	var pageWS string
	for deadline := time.Now().Add(10 * time.Second); pageWS == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		res, err := http.Get("http://" + host + "/json/list")
		if err != nil {
			continue
		}
		var targets []struct{ Type, WebSocketDebuggerURL string }
		_ = json.NewDecoder(res.Body).Decode(&targets)
		_ = res.Body.Close()
		for _, tg := range targets {
			if tg.Type == "page" {
				pageWS = tg.WebSocketDebuggerURL
			}
		}
	}
	if pageWS == "" {
		t.Fatal("no page target")
	}
	c, _, err := websocket.Dial(context.Background(), pageWS, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(64 << 20)
	b := &browser{t: t, c: c, waits: map[int]chan cdpReply{}}
	t.Cleanup(func() { _ = c.CloseNow() })
	go b.read()
	b.call("Runtime.enable", nil)
	b.call("Log.enable", nil)
	b.call("Page.enable", nil)
	return b
}

func (b *browser) read() {
	for {
		_, data, err := b.c.Read(context.Background())
		if err != nil {
			return
		}
		var m struct {
			ID     int
			Method string
			Params json.RawMessage
			cdpReply
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.ID != 0 {
			b.mu.Lock()
			ch := b.waits[m.ID]
			delete(b.waits, m.ID)
			b.mu.Unlock()
			if ch != nil {
				ch <- m.cdpReply
			}
			continue
		}
		var msg string
		switch m.Method {
		case "Runtime.consoleAPICalled":
			var p struct {
				Type string
				Args []struct {
					Value       any
					Description string
				}
			}
			_ = json.Unmarshal(m.Params, &p)
			if p.Type == "error" || p.Type == "warning" || p.Type == "assert" {
				parts := []string{}
				for _, a := range p.Args {
					parts = append(parts, fmt.Sprint(a.Value, a.Description))
				}
				msg = "console." + p.Type + ": " + strings.Join(parts, " ")
			}
		case "Runtime.exceptionThrown":
			msg = "exception: " + string(m.Params)
		case "Log.entryAdded":
			var p struct {
				Entry struct{ Level, Source, Text, URL string }
			}
			_ = json.Unmarshal(m.Params, &p)
			// SwiftShader reports its own screenshot readbacks as warnings.
			if strings.Contains(p.Entry.Text, "GPU stall due to ReadPixels") {
				break
			}
			if p.Entry.Level == "error" || p.Entry.Level == "warning" {
				msg = "log." + p.Entry.Level + " (" + p.Entry.Source + "): " + p.Entry.Text + " " + p.Entry.URL
			}
		}
		if msg != "" {
			b.mu.Lock()
			b.errors = append(b.errors, msg)
			b.mu.Unlock()
		}
	}
}

func (b *browser) call(method string, params map[string]any) json.RawMessage {
	b.t.Helper()
	b.mu.Lock()
	b.next++
	id := b.next
	ch := make(chan cdpReply, 1)
	b.waits[id] = ch
	b.mu.Unlock()
	msg, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.c.Write(ctx, websocket.MessageText, msg); err != nil {
		b.t.Fatalf("%s: %v", method, err)
	}
	select {
	case r := <-ch:
		if r.Error != nil {
			b.t.Fatalf("%s: %s", method, r.Error.Message)
		}
		return r.Result
	case <-ctx.Done():
		b.t.Fatalf("%s: no reply", method)
	}
	return nil
}

// eval runs expr, awaiting a promise, and returns its value as JSON.
func (b *browser) eval(expr string) json.RawMessage {
	b.t.Helper()
	res := b.call("Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true})
	var r struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	_ = json.Unmarshal(res, &r)
	if r.ExceptionDetails != nil {
		b.t.Fatalf("eval %q: %s %s", expr, r.ExceptionDetails.Text, r.ExceptionDetails.Exception.Description)
	}
	return r.Result.Value
}

// waitTrue polls expr until it is true.
func (b *browser) waitTrue(what, expr string, d time.Duration) {
	b.t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if string(b.eval("!!("+expr+")")) == "true" {
			return
		}
	}
	b.t.Fatalf("timed out waiting for %s (%s); errors: %v", what, expr, b.problems())
}

func (b *browser) problems() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.errors...)
}

func (b *browser) key(k, code string, keyCode int) {
	for _, typ := range []string{"keyDown", "keyUp"} {
		p := map[string]any{"type": typ, "key": k, "code": code, "windowsVirtualKeyCode": keyCode}
		if typ == "keyDown" && len(k) == 1 {
			p["text"] = k
		}
		b.call("Input.dispatchKeyEvent", p)
	}
}

// mouse sends one real left-button event at (x, y), so hit testing, inert,
// and dialog backdrops apply as they do for a person.
func (b *browser) mouse(typ string, x, y float64) {
	b.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": x, "y": y, "button": "left", "clickCount": 1})
}

func (b *browser) mouseClick(x, y float64) {
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		b.mouse(typ, x, y)
	}
}

// at returns the point dx pixels in from the left of the first element
// matching sel and fy of the way down it.
func (b *browser) at(sel string, dx, fy float64) (float64, float64) {
	b.t.Helper()
	var p []float64
	js, _ := json.Marshal(sel)
	_ = json.Unmarshal(b.eval(fmt.Sprintf("(() => { const r = document.querySelector(%s)?.getBoundingClientRect(); return r ? [r.left + %g, r.top + r.height * %g] : null; })()", js, dx, fy)), &p)
	if len(p) != 2 {
		b.t.Fatalf("no element matches %s", sel)
	}
	return p[0], p[1]
}

func (b *browser) mouseClickOn(sel string) {
	b.t.Helper()
	var w float64
	js, _ := json.Marshal(sel)
	_ = json.Unmarshal(b.eval(fmt.Sprintf("document.querySelector(%s)?.getBoundingClientRect().width ?? 0", js)), &w)
	b.mouseClick(b.at(sel, w/2, 0.5))
}

func (b *browser) mouseClickAt(sel string, dx, fy float64) {
	b.t.Helper()
	b.mouseClick(b.at(sel, dx, fy))
}

// mouseDrag presses on the middle of sel and releases at (x, y).
func (b *browser) mouseDrag(sel string, x, y float64) {
	b.t.Helper()
	var w float64
	js, _ := json.Marshal(sel)
	_ = json.Unmarshal(b.eval(fmt.Sprintf("document.querySelector(%s)?.getBoundingClientRect().width ?? 0", js)), &w)
	sx, sy := b.at(sel, w/2, 0.5)
	b.mouse("mouseMoved", sx, sy)
	b.mouse("mousePressed", sx, sy)
	b.mouse("mouseMoved", x, y)
	b.mouse("mouseReleased", x, y)
}

// screenshot writes a PNG of the page to path.
func (b *browser) screenshot(path string) {
	b.t.Helper()
	var r struct{ Data string }
	_ = json.Unmarshal(b.call("Page.captureScreenshot", map[string]any{"format": "png"}), &r)
	png, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, png, 0o644); err != nil {
		b.t.Fatal(err)
	}
}
