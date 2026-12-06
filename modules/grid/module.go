// Package grid is the One Billion Checkboxes product: it owns the grid file,
// serves the page, and adds the grid command.
package grid

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/fletchhq/fletch"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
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
}

// Module is the grid slice of the app. It maps the grid file when the app
// starts and flushes and closes it when the app shuts down.
type Module struct {
	opts Options

	mu        sync.Mutex
	store     *engine.Store
	stopAudit context.CancelFunc
	auditDone chan struct{}
}

// New returns the module.
func New(opts Options) *Module { return &Module{opts: opts} }

// Name implements fletch.Module.
func (m *Module) Name() string { return "grid" }

// Register implements fletch.Module.
func (m *Module) Register(a *fletch.App) error {
	a.OnStart(m.open)
	a.OnShutdown(m.close)
	m.routes(a)
	a.Command(m.command())
	return nil
}

var errNotOpen = errors.New("grid: not open")

// Ping reports whether the grid is open, for /readyz.
func (m *Module) Ping(ctx context.Context) error {
	s := m.current()
	if s == nil {
		return errNotOpen
	}
	return s.Ping(ctx)
}

func (m *Module) current() *engine.Store {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store = s
	if m.opts.AuditInterval > 0 {
		actx, cancel := context.WithCancel(context.Background())
		m.stopAudit, m.auditDone = cancel, make(chan struct{})
		go func() {
			defer close(m.auditDone)
			engine.NewAuditor(s.Grid(), slog.Default()).Run(actx, m.opts.AuditInterval)
		}()
	}
	return nil
}

func (m *Module) close(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return nil
	}
	if m.stopAudit != nil {
		m.stopAudit()
		<-m.auditDone
	}
	return m.store.Close()
}
