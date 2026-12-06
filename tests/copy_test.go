package tests

import (
	"html"
	"strings"
	"testing"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/testkit"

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
		"obc.wtz.nz · One pure-Go binary · Built with Fletch",
		"One Billion Checkboxes is a 32,768 × 32,768 multiplayer grid (1,073,741,824 boxes) served from a single pure-Go binary (CGO_ENABLED=0) on one Vultr VPS.",
		"<h3>Memory & Storage</h3>", "<h3>Live Multiplayer</h3>", "<h3>The Canvas</h3>", "<h3>Bots & Rules</h3>",
		"every toggle is lock-free and zero-allocation via atomic.Uint64.Or and .And.",
		"Sight v0.3.0, and Pulse v0.1.0, deployed with Ship. Source code is dual-licensed MIT / Apache-2.0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if deep := tk.Get("/@100,200").Text(); !strings.Contains(deep, "<title>One Billion Checkboxes · 100, 200</title>") {
		t.Error("a deep link lost its own title")
	}
}
