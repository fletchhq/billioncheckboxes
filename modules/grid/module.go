// Package grid is the One Billion Checkboxes product: it owns the grid file,
// serves the page and the obc.v1 WebSocket, and adds the grid command.
package grid

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/auth/signedurl"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
)

var _ fletch.Module = (*Module)(nil)

// Options configures the module.
type Options struct {
	// Path is the grid file, such as storage/grid.obc.
	Path string
	// SyncInterval is how often the grid is flushed to disk.
	SyncInterval time.Duration
	// LockTimeout is how long start waits for another process to release
	// the grid file, such as the old container during a deploy.
	LockTimeout time.Duration
	// AuditInterval is how often the auditor sweeps the counters; zero
	// turns it off.
	AuditInterval time.Duration

	// Hub sets the WebSocket fanout's rates and limits.
	Hub hub.Config
	// TicketSecret signs /ws join tickets. Empty means a random secret,
	// so tickets do not survive a restart.
	TicketSecret []byte
	// TicketTTL is how long a join ticket works. Default 10 minutes.
	TicketTTL time.Duration
	// UpgradesPerMinute limits /ws and /ws-ticket per client address.
	// Default 30.
	UpgradesPerMinute int
	// Settings keeps the operator's toggle limits and exempt list across
	// restarts. Nil keeps them in memory only.
	Settings SettingsStore
	// BaseURL is the public origin, such as https://obc.wtz.nz, for the
	// page's canonical and Open Graph URLs.
	BaseURL string
}

// Module is the grid slice of the app. It maps the grid file and starts
// the hub when the app starts, and stops both when the app shuts down.
type Module struct {
	opts    Options
	tickets *signedurl.Signer

	mu        sync.Mutex
	store     *engine.Store
	hub       *hub.Hub
	auditor   *engine.Auditor
	stopAudit context.CancelFunc
	auditDone chan struct{}

	setMu    sync.Mutex
	settings Settings
}

// New returns the module.
func New(opts Options) *Module { return &Module{opts: opts} }

// Name implements fletch.Module.
func (m *Module) Name() string { return "grid" }

// Register implements fletch.Module.
func (m *Module) Register(a *fletch.App) error {
	secret := m.opts.TicketSecret
	if len(secret) == 0 {
		secret = make([]byte, 32)
		rand.Read(secret)
	}
	var err error
	if m.tickets, err = signedurl.New(secret); err != nil {
		return fmt.Errorf("grid: ticket secret: %w", err)
	}
	if m.opts.TicketTTL <= 0 {
		m.opts.TicketTTL = 10 * time.Minute
	}
	if m.opts.UpgradesPerMinute <= 0 {
		m.opts.UpgradesPerMinute = 30
	}
	if m.opts.Hub.BuildID == 0 {
		m.opts.Hub.BuildID = buildID()
	}
	a.OnStart(m.open)
	a.OnShutdown(m.close)
	m.routes(a)
	a.Command(m.command())
	if err := m.jobs(a.Quiver()); err != nil {
		return err
	}
	a.OnStart(enqueueOG(a.Quiver()))
	return nil
}

// buildID is a checksum of the binary's VCS revision, for HELLO.
func buildID() uint32 {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return 0
	}
	var b strings.Builder
	b.WriteString(info.Main.Version)
	for _, s := range info.Settings {
		if strings.HasPrefix(s.Key, "vcs.") {
			b.WriteString(s.Value)
		}
	}
	return crc32.ChecksumIEEE([]byte(b.String()))
}

var errNotOpen = errors.New("grid: not open")

// Ping reports whether the grid is open, for /readyz.
func (m *Module) Ping(ctx context.Context) error {
	s, _ := m.current()
	if s == nil {
		return errNotOpen
	}
	return s.Ping(ctx)
}

func (m *Module) current() (*engine.Store, *hub.Hub) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store, m.hub
}

func (m *Module) open(ctx context.Context) error {
	s, err := engine.Open(m.opts.Path,
		engine.WithLockTimeout(m.opts.LockTimeout),
		engine.WithSyncInterval(m.opts.SyncInterval))
	if err != nil {
		return err
	}
	info := s.Info()
	slog.Info("grid opened", "path", m.opts.Path, "created", info.Created, "was_clean", info.WasClean,
		"rebuilt", info.Rebuilt, "rebuild_ms", info.RebuildTime.Milliseconds(),
		"open_ms", info.OpenTime.Milliseconds(), "checked", s.Grid().Count())
	h := hub.New(s.Grid(), m.opts.Hub)
	m.loadSettings(ctx, h)
	h.Start()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store, m.hub = s, h
	if m.opts.AuditInterval > 0 {
		actx, cancel := context.WithCancel(context.Background())
		m.auditor = engine.NewAuditor(s.Grid(), slog.Default())
		m.stopAudit, m.auditDone = cancel, make(chan struct{})
		go func(a *engine.Auditor) {
			defer close(m.auditDone)
			a.Run(actx, m.opts.AuditInterval)
		}(m.auditor)
	}
	return nil
}

// close freezes the grid so toggles answer READ_ONLY, closes every viewer
// with RESTARTING and 1001, and then flushes and unmaps the grid.
func (m *Module) close(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return nil
	}
	m.store.Grid().Freeze()
	if err := m.hub.Shutdown(ctx); err != nil {
		slog.Warn("grid: viewers did not all close before the deadline", "err", err)
	}
	if m.stopAudit != nil {
		m.stopAudit()
		<-m.auditDone
	}
	s := m.store
	m.store, m.hub = nil, nil
	return s.Close()
}
