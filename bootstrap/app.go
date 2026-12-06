// Package bootstrap builds the app: it loads the configuration, opens the
// database, and mounts each module.
package bootstrap

import (
	"context"
	"fmt"
	"os"

	"github.com/fletchhq/fletch"

	"github.com/fletchhq/billioncheckboxes/commands"
	"github.com/fletchhq/billioncheckboxes/config"
	"github.com/fletchhq/billioncheckboxes/modules/grid"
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
	gridMod := grid.New(grid.Options{
		Path:          cfg.Grid.Path,
		SyncInterval:  cfg.Grid.SyncInterval.Duration(),
		LockTimeout:   cfg.Grid.LockTimeout.Duration(),
		AuditInterval: cfg.Grid.AuditInterval.Duration(),
	})
	base := []fletch.Option{
		fletch.WithDB(db.StdDB()),
		fletch.WithPinger("grid", gridMod),
		fletch.WithCommands(commands.All()...),
	}
	if disks != nil {
		base = append(base, fletch.WithStorageManager(disks.Manager))
	}
	if r := assetResolver(); r != nil {
		base = append(base, fletch.WithAssets(r))
	}
	app := fletch.New(append(base, opts...)...)
	if cfg.Database.AutoMigrate {
		app.OnStart(func(ctx context.Context) error {
			if err := config.Migrate(ctx, db, cfg.Database.MigrationsDir); err != nil {
				return fmt.Errorf("migrate: %w", err)
			}
			return nil
		})
	}
	disks.mount(app)
	if err := app.Mount(
		gridMod,
	); err != nil {
		return nil, fmt.Errorf("mount modules: %w", err)
	}
	return app, nil
}
