// Package config loads the app's typed settings and opens its database.
//
// Settings come from config/*.yaml, the config/environments/<env>.yaml
// overlay, encrypted credentials, .env files, and the process environment,
// lowest to highest. Run fletch config show to see every value and where it
// came from; secrets are always masked.
package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	fconfig "github.com/fletchhq/fletch/config"
	"github.com/fletchhq/fletch/nock"
	"github.com/fletchhq/fletch/nock/migrate"
	"github.com/fletchhq/fletch/nock/postgres"
	"github.com/fletchhq/fletch/nock/sqlite"
)

// Config is the app's settings.
type Config struct {
	// Env is the environment name: development, test, or production. It
	// comes from FLETCH_ENV or APP_ENV and selects the environment overlay.
	Env      string         `yaml:"-"`
	App      AppConfig      `yaml:"app"`
	HTTP     HTTPConfig     `yaml:"http"`
	Admin    AdminConfig    `yaml:"admin"`
	Database DatabaseConfig `yaml:"database"`
	Mail     MailConfig     `yaml:"mail"`
	Storage  StorageConfig  `yaml:"storage"`
	Grid     GridConfig     `yaml:"grid"`
}

// AppConfig is the app section.
type AppConfig struct {
	Name string `yaml:"name" env:"APP_NAME" default:"One Billion Checkboxes"`
	URL  string `yaml:"url" env:"APP_URL" default:"http://localhost:3000"`
}

// HTTPConfig is the http section: how the app sits behind a reverse proxy.
type HTTPConfig struct {
	// TrustedProxies are the CIDRs or addresses of the reverse proxy, such
	// as Caddy's Docker network. Only their X-Forwarded-For and
	// X-Forwarded-Proto are believed, so rate limits, the login throttle,
	// and the HTTPS checks see the real client. Empty trusts no header.
	TrustedProxies []string `yaml:"trusted_proxies" env:"TRUSTED_PROXIES"`
}

// AdminConfig is the admin section: the /admin console and its one
// operator account.
type AdminConfig struct {
	// Email is the operator's login name.
	Email string `yaml:"email" env:"ADMIN_EMAIL" default:"admin@obc.wtz.nz"`
	// PasswordHash is an argon2id PHC string from
	// `billioncheckboxes admin hash-password`. It wins over Password.
	PasswordHash fconfig.Secret `yaml:"password_hash" env:"ADMIN_PASSWORD_HASH"`
	// Password is the operator's password in plain text, hashed at boot.
	// Prefer PasswordHash in production.
	Password fconfig.Secret `yaml:"password" env:"ADMIN_PASSWORD"`
	// SessionSecret signs the session and CSRF cookies; at least 32
	// bytes. Required in production; elsewhere an empty one is replaced
	// by a random secret at boot.
	SessionSecret fconfig.Secret `yaml:"session_secret" env:"ADMIN_SESSION_SECRET"`
	// Host serves the console only on this host, such as ops.obc.wtz.nz.
	// Empty serves it at /admin on every host.
	Host string `yaml:"host" env:"ADMIN_HOST"`
}

// DatabaseConfig is the database section.
type DatabaseConfig struct {
	// URL is a postgres:// URL, or a SQLite file. It may hold a password,
	// so it is masked in reports.
	URL string `yaml:"url" env:"DATABASE_URL" default:"storage/app.db" secret:"true"`
	// AutoMigrate applies pending migrations at startup; production.yaml
	// turns it off.
	AutoMigrate bool `yaml:"auto_migrate" env:"DATABASE_AUTO_MIGRATE" default:"true"`
	// MigrationsDir holds the *.sql migrations.
	MigrationsDir string `yaml:"migrations_dir" env:"MIGRATIONS_DIR" default:"database/migrations"`
}

// GridConfig is the grid section: the memory-mapped grid file.
type GridConfig struct {
	// Path is the grid file. In production it must be on a persistent
	// volume, and only one process may have it open.
	Path string `yaml:"path" env:"GRID_PATH" default:"storage/grid.obc"`
	// SyncInterval is how often the grid is flushed to disk: the most a
	// host crash can lose. A process crash loses nothing.
	SyncInterval fconfig.Duration `yaml:"sync_interval" env:"GRID_SYNC_INTERVAL" default:"5s"`
	// LockTimeout is how long start waits for the previous process to
	// release the grid file during a deploy.
	LockTimeout fconfig.Duration `yaml:"lock_timeout" env:"GRID_LOCK_TIMEOUT" default:"30s"`
	// AuditInterval is how often the counters are checked against the bits.
	AuditInterval fconfig.Duration `yaml:"audit_interval" env:"GRID_AUDIT_INTERVAL" default:"1m"`

	// TicketSecret signs the /ws join tickets; at least 32 bytes. Required
	// in production; elsewhere an empty one is replaced by a random
	// secret at boot.
	TicketSecret fconfig.Secret `yaml:"ticket_secret" env:"GRID_TICKET_SECRET"`
	// TicketTTL is how long a join ticket works.
	TicketTTL fconfig.Duration `yaml:"ticket_ttl" env:"GRID_TICKET_TTL" default:"10m"`
	// Origins are the browser origins allowed to open /ws besides the
	// page's own host, as host patterns such as obc.wtz.nz.
	Origins []string `yaml:"origins" env:"GRID_ORIGINS"`
	// UpgradesPerMinute limits /ws and /ws-ticket requests per IPv4
	// address or IPv6 /64.
	UpgradesPerMinute int `yaml:"upgrades_per_minute" env:"GRID_UPGRADES_PER_MINUTE" default:"30"`
	// TickHz is the fanout rate of changed tiles.
	TickHz int `yaml:"tick_hz" env:"GRID_TICK_HZ" default:"20"`
	// MaxConns and MaxConnsPerIP cap open connections, server-wide and per
	// address.
	MaxConns      int `yaml:"max_conns" env:"GRID_MAX_CONNS" default:"15000"`
	MaxConnsPerIP int `yaml:"max_conns_per_ip" env:"GRID_MAX_CONNS_PER_IP" default:"8"`
	// SoftConns is the connection count above which the governor holds
	// the tick at 10 Hz or less.
	SoftConns int `yaml:"soft_conns" env:"GRID_SOFT_CONNS" default:"8000"`
	// Toggle limits per second, with bursts, per connection, per address,
	// and server-wide. They are the defaults: the /admin Grid page changes
	// them live and saves the change in the database, and its Reset to
	// defaults goes back to these. A global burst of 0 is one second's rate.
	ToggleRate        int `yaml:"toggle_rate" env:"GRID_TOGGLE_RATE" default:"10"`
	ToggleBurst       int `yaml:"toggle_burst" env:"GRID_TOGGLE_BURST" default:"20"`
	IPToggleRate      int `yaml:"ip_toggle_rate" env:"GRID_IP_TOGGLE_RATE" default:"20"`
	IPToggleBurst     int `yaml:"ip_toggle_burst" env:"GRID_IP_TOGGLE_BURST" default:"40"`
	GlobalToggleRate  int `yaml:"global_toggle_rate" env:"GRID_GLOBAL_TOGGLE_RATE" default:"20000"`
	GlobalToggleBurst int `yaml:"global_toggle_burst" env:"GRID_GLOBAL_TOGGLE_BURST" default:"20000"`
}

// MailConfig is the mail section.
type MailConfig struct {
	From     string         `yaml:"from" default:"hello@localhost"`
	Host     string         `yaml:"host" env:"MAIL_HOST"`
	Password fconfig.Secret `yaml:"password" env:"MAIL_PASSWORD"`
}

// StorageConfig is the storage section: named disks and the default one.
type StorageConfig struct {
	Default string                `yaml:"default" default:"local"`
	Disks   map[string]DiskConfig `yaml:"disks"`
}

// DiskConfig is one storage disk. Driver is local or memory here; see
// bootstrap/storage.go to add s3, r2, minio, or spaces.
type DiskConfig struct {
	Driver string `yaml:"driver"`
	// Root is the directory of a local disk.
	Root string `yaml:"root"`
	// URL is where the app serves the local disk's signed URLs, a path such
	// as /_fletch/storage/local.
	URL string `yaml:"url"`
	// SigningSecret keys the HMAC of the local disk's signed URLs. A disk
	// without one cannot sign.
	SigningSecret fconfig.Secret `yaml:"signing_secret"`
}

// Load reads the configuration. The report says where every value came
// from, with secrets masked; pass it to fletch.WithConfigReport. On an
// error the report still lists what was loaded.
func Load() (Config, *fconfig.Report, error) {
	cfg, report, err := fconfig.LoadWithReport[Config]()
	if report != nil {
		cfg.Env = report.Env
	}
	return cfg, report, err
}

// Production reports whether the app runs in production.
func (c Config) Production() bool { return c.Env == "production" }

// DB is the app's nock database.
type DB struct {
	*nock.Database
	// Postgres is true for a postgres:// URL, false for SQLite.
	Postgres bool
	closeFn  func() error
}

// Close closes the database.
func (d *DB) Close() error { return d.closeFn() }

// OpenDB opens Postgres for a postgres:// URL and SQLite for anything else,
// creating the SQLite file's directory when it is missing.
func OpenDB(ctx context.Context, c Config) (*DB, error) {
	url := c.Database.URL
	if url == "" {
		url = "storage/app.db"
	}
	if strings.HasPrefix(url, "postgres://") || strings.HasPrefix(url, "postgresql://") {
		db, err := postgres.Open(ctx, url)
		if err != nil {
			return nil, err
		}
		return &DB{Database: db.Database, Postgres: true, closeFn: db.Close}, nil
	}
	for _, p := range []string{"sqlite3://", "sqlite://", "sqlite:"} {
		url = strings.TrimPrefix(url, p)
	}
	if url != "" && url != ":memory:" && !strings.HasPrefix(url, "file:") {
		if err := os.MkdirAll(filepath.Dir(url), 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sqlite.Open(url)
	if err != nil {
		return nil, err
	}
	return &DB{Database: db.Database, closeFn: db.Close}, nil
}

// Migrate applies the pending migrations in dir.
func Migrate(ctx context.Context, db *DB, dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	_, err := migrate.New(db.Database, os.DirFS(dir)).Up(ctx)
	return err
}
