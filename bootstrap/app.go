// Package bootstrap builds the app: it loads the configuration, opens the
// database and job queue, and mounts each module and the ops console.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/quiver"
	qsqlite "github.com/fletchhq/fletch/quiver/sqlite"
	"github.com/fletchhq/fletch/router"
	pulsequiver "github.com/fletchhq/pulse/quiver"

	"github.com/fletchhq/billioncheckboxes/commands"
	"github.com/fletchhq/billioncheckboxes/config"
	"github.com/fletchhq/billioncheckboxes/modules/grid"
	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
	"github.com/fletchhq/billioncheckboxes/modules/ops"
)

// App builds the app from the environment, or exits when it cannot.
func App() *fletch.App {
	cfg, report, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "billioncheckboxes:", err)
		os.Exit(1)
	}
	app, err := New(cfg, fletch.WithConfigReport(report))
	if err != nil {
		fmt.Fprintln(os.Stderr, "billioncheckboxes:", err)
		os.Exit(1)
	}
	return app
}

// New builds the app for cfg. Options come after the app's own, so a test
// can replace a provider.
func New(cfg config.Config, opts ...fletch.Option) (*fletch.App, error) {
	ctx := context.Background()
	db, err := config.OpenDB(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	disks, err := newDisks(cfg)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	gc := cfg.Grid
	if cfg.Production() && gc.TicketSecret.IsEmpty() {
		return nil, errors.New("grid.ticket_secret is required in production (set it in encrypted credentials or GRID_TICKET_SECRET)")
	}
	proxies := cfg.HTTP.TrustedProxies
	if err := checkProxies(proxies); err != nil {
		return nil, err
	}
	tel, err := newTelemetry(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("pulse: %w", err)
	}
	settings, err := grid.NewSQLSettings(ctx, db.Database)
	if err != nil {
		return nil, err
	}
	gridMod := grid.New(grid.Options{
		Path:              gc.Path,
		SyncInterval:      gc.SyncInterval.Duration(),
		LockTimeout:       gc.LockTimeout.Duration(),
		AuditInterval:     gc.AuditInterval.Duration(),
		TicketSecret:      []byte(gc.TicketSecret.Expose()),
		TicketTTL:         gc.TicketTTL.Duration(),
		UpgradesPerMinute: gc.UpgradesPerMinute,
		BaseURL:           cfg.App.URL,
		Settings:          settings,
		Hub: hub.Config{
			TickHz:            gc.TickHz,
			MaxConns:          gc.MaxConns,
			SoftConns:         gc.SoftConns,
			Governor:          true,
			MaxConnsPerIP:     gc.MaxConnsPerIP,
			ToggleRate:        gc.ToggleRate,
			ToggleBurst:       gc.ToggleBurst,
			IPToggleRate:      gc.IPToggleRate,
			IPToggleBurst:     gc.IPToggleBurst,
			GlobalToggleRate:  gc.GlobalToggleRate,
			GlobalToggleBurst: gc.GlobalToggleBurst,
			OriginPatterns:    gc.Origins,
		},
	})
	base := []fletch.Option{
		fletch.WithNock(db),
		fletch.WithPinger("grid", gridMod),
		fletch.WithCommands(append(commands.All(), ops.Command())...),
	}
	if !db.Postgres {
		base = append(base, fletch.WithQuiver(qsqlite.New(db.StdDB(), quiver.Use(pulsequiver.Middleware(tel.rec)))))
	}
	if len(proxies) > 0 {
		base = append(base, fletch.WithRouterOptions(router.WithForwarded(proxies, router.WithForwardedProto())))
	}
	if disks != nil {
		base = append(base, fletch.WithStorageManager(disks.Manager))
	}
	if r := assetResolver(); r != nil {
		base = append(base, fletch.WithAssets(r))
	}
	app := fletch.New(append(base, opts...)...)
	if len(proxies) > 0 {
		app.Use(router.TrustedProxies(proxies...))
	}
	tel.wire(app)
	if cfg.Database.AutoMigrate {
		app.OnStart(func(ctx context.Context) error {
			if err := config.Migrate(ctx, db, cfg.Database.MigrationsDir); err != nil {
				return fmt.Errorf("migrate: %w", err)
			}
			return nil
		})
	}
	disks.mount(app)
	if err := app.Mount(gridMod); err != nil {
		return nil, fmt.Errorf("mount modules: %w", err)
	}
	if err := mountAdmin(app, cfg, gridMod, tel); err != nil {
		return nil, fmt.Errorf("admin: %w", err)
	}
	return app, nil
}

// checkProxies refuses a trusted proxy that is neither a CIDR nor an IP.
func checkProxies(cidrs []string) error {
	for _, c := range cidrs {
		if _, err := netip.ParsePrefix(c); err != nil {
			if _, err := netip.ParseAddr(c); err != nil {
				return fmt.Errorf("http.trusted_proxies: %q is not a CIDR or IP address", c)
			}
		}
	}
	return nil
}
