package tests

import (
	"html"
	"strings"
	"testing"

	"fletch.page"
	"fletch.page/testkit"

	"github.com/fletchhq/billioncheckboxes/bootstrap"
)

func TestPageCarriesTheReviewedCopyAndShareTags(t *testing.T) {
	cfg := testConfig(t)
	cfg.App.URL = "https://obc.example.test"
	tk := testkit.NewFor(t, func(d testkit.Deps) (*fletch.App, error) { return bootstrap.New(cfg, d.Options()...) })
	start(t, tk)
	body := html.UnescapeString(tk.Get("/").RequireStatus(200).Text())
	for _, want := range []string{
		"<title>One Billion Checkboxes · 32,768 × 32,768 Live Grid</title>",
		`<meta name="description" content="1,073,741,824 shared checkboxes in a 32,768 × 32,768 live multiplayer grid. One pure-Go binary, 128 MiB mmap bitset, WebGL2 canvas, built with Fletch.">`,
		`<meta property="og:title" content="One Billion Checkboxes">`,
		`<meta name="twitter:title" content="One Billion Checkboxes">`,
		`<meta property="og:description" content="A 32,768 × 32,768 live multiplayer checkbox grid (1,073,741,824 boxes) served from one pure-Go binary with a 128 MiB mmap bitset and WebGL2 canvas.">`,
		`<meta name="twitter:description" content="1,073,741,824 live multiplayer checkboxes on a single Go VPS. 128 MiB mmap bitset, 20 Hz binary WebSockets, WebGL2 canvas, live server metrics.">`,
		`<meta property="og:image" content="https://obc.example.test/og.png">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		"32,768 × 32,768 LIVE GRID",
		"One billion<br>checkboxes</h1>",
		"1,073,741,824 shared boxes, live for everyone on the page. Pan the whole board, zoom from full orbit down to a single square, and toggle anything in real time.",
		"Start clicking</button>",
		`<span class="cta-2-title">How it works</span>`,
		`<p class="build mono">One pure-Go binary · Built with Fletch</p>`,
		"A 32,768 × 32,768 multiplayer grid (1,073,741,824 boxes) served by one pure-Go binary built with Fletch.",
		"<h3>Memory & Storage</h3>", "<h3>Live Multiplayer</h3>", "<h3>The Canvas</h3>", "<h3>Bots & Rules</h3>",
		"each toggle is a lock-free atomic with zero allocations.",
		"Sight, and Pulse, deployed with Ship. MIT / Apache-2.0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, gone := range []string{"obc.wtz.nz", "v0.3.0", "v0.1.0"} {
		if strings.Contains(body, gone) {
			t.Errorf("the page still shows %q", gone)
		}
	}
	if n := strings.Count(body, "@_watzon"); n != 3 {
		t.Errorf("@_watzon credit appears %d times, want 3: the controls pane, the mobile bar, and the landing footer", n)
	}
	if deep := tk.Get("/@100,200").Text(); !strings.Contains(deep, "<title>One Billion Checkboxes · 100, 200</title>") {
		t.Error("a deep link lost its own title")
	}
}
