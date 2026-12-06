package tests

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fletchhq/fletch"
	fconfig "github.com/fletchhq/fletch/config"
	"github.com/fletchhq/fletch/testkit"

	"github.com/fletchhq/billioncheckboxes/bootstrap"
	"github.com/fletchhq/billioncheckboxes/config"
)

func start(t *testing.T, tk *testkit.TK) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, err := tk.App.Start(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
}

// testConfig is a test configuration with an in-memory database and a grid
// file of its own.
func testConfig(t *testing.T) config.Config {
	cfg := config.Config{Env: "test"}
	cfg.Database = config.DatabaseConfig{URL: ":memory:", AutoMigrate: true, MigrationsDir: "../database/migrations"}
	cfg.Grid = config.GridConfig{Path: filepath.Join(t.TempDir(), "grid.obc")}
	return cfg
}

func TestAppServesTheGridPage(t *testing.T) {
	tk := testkit.NewFor(t, func(d testkit.Deps) (*fletch.App, error) {
		return bootstrap.New(testConfig(t), d.Options()...)
	})
	start(t, tk)
	res := tk.Get("/").RequireStatus(200)
	body := res.Text()
	for _, want := range []string{`data-checked="0"`, `id="landing"`, `<meta property="og:title" content="One Billion Checkboxes">`, "0.000%", `<script defer src="https://cloud.umami.is/script.js" data-website-id="af8d8366-f171-48f8-ad09-52986276e321"></script>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("grid page lacks %q:\n%s", want, body)
		}
	}
	csp := res.Header.Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self' 'nonce-", "https://cloud.umami.is", "connect-src 'self' https://gateway.umami.is", "font-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP allows unsafe sources: %q", csp)
	}
	if strings.Contains(body, " style=") {
		t.Error("the page has an inline style attribute")
	}

	deep := tk.Get("/@16384,100,5.9").RequireStatus(200).Text()
	if strings.Contains(deep, `id="landing"`) || !strings.Contains(deep, `data-at="16384,100,5.9"`) || !strings.Contains(deep, "/@16384,100,5.9\">") {
		t.Fatalf("deep link page:\n%s", deep)
	}
	tk.Get("/@32768,0").RequireStatus(404)

	if ready := tk.Get("/readyz").RequireStatus(200).Text(); !strings.Contains(ready, `"grid"`) {
		t.Fatalf("/readyz does not report the grid: %s", ready)
	}
}

func TestSignedStorageRoundTrip(t *testing.T) {
	root := t.TempDir()
	tk := testkit.NewFor(t, func(d testkit.Deps) (*fletch.App, error) {
		cfg := testConfig(t)
		cfg.Storage = config.StorageConfig{Default: "local", Disks: map[string]config.DiskConfig{
			"local": {Driver: "local", Root: root, URL: "/_fletch/storage/local", SigningSecret: fconfig.NewSecret("test-signing-secret")},
		}}
		return bootstrap.New(cfg, d.Options()...)
	})
	start(t, tk)
	disk := tk.App.StorageManager().MustDisk("local")
	if err := disk.Put(context.Background(), "notes/a.txt", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	u, err := disk.SignedURL(context.Background(), "notes/a.txt", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if body := tk.Get(u).RequireStatus(200).Text(); body != "hello" {
		t.Fatalf("signed download = %q", body)
	}
	tk.Get("/_fletch/storage/local/notes/a.txt?exp=1&sig=00").RequireStatus(403)
}
