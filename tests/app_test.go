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
	body := tk.Get("/").RequireStatus(200).Text()
	if !strings.Contains(body, "<strong>0</strong> of 1,073,741,824 boxes checked") {
		t.Fatalf("grid page = %q", body)
	}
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
