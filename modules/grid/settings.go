package grid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/fletchhq/fletch/nock"

	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
)

// Settings are the operator's changes to the hub, kept across restarts.
type Settings struct {
	// Limits replaces the configured toggle limits; nil keeps them.
	Limits *hub.Limits `json:"limits,omitempty"`
	// Exempt are the address ranges no toggle limit applies to.
	Exempt []Exemption `json:"exempt,omitempty"`
}

// Exemption is one exempt address range.
type Exemption struct {
	Prefix netip.Prefix `json:"prefix"`
	Note   string       `json:"note,omitempty"`
	Added  time.Time    `json:"added"`
}

// SettingsStore keeps Settings. Load of a store that has none returns the
// zero Settings.
type SettingsStore interface {
	Load(ctx context.Context) (Settings, error)
	Save(ctx context.Context, s Settings) error
}

// MemorySettings is a SettingsStore that forgets on restart.
type MemorySettings struct {
	mu sync.Mutex
	s  Settings
}

// Load implements SettingsStore.
func (m *MemorySettings) Load(context.Context) (Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSettings(m.s), nil
}

// Save implements SettingsStore.
func (m *MemorySettings) Save(_ context.Context, s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.s = cloneSettings(s)
	return nil
}

func cloneSettings(s Settings) Settings {
	if s.Limits != nil {
		l := *s.Limits
		s.Limits = &l
	}
	s.Exempt = slices.Clone(s.Exempt)
	return s
}

// SQLSettings keeps Settings as one JSON row of grid_settings, in SQLite
// or Postgres.
type SQLSettings struct {
	db *nock.Database
}

const settingsKey = "hub"

// NewSQLSettings creates grid_settings when it is missing. It runs at boot
// rather than as a migration, so it works where auto_migrate is off.
func NewSQLSettings(ctx context.Context, db *nock.Database) (*SQLSettings, error) {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS grid_settings (
	name TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TEXT NOT NULL
)`)
	if err != nil {
		return nil, fmt.Errorf("grid: create grid_settings: %w", err)
	}
	return &SQLSettings{db: db}, nil
}

func (s *SQLSettings) bind(q string) string {
	if s.db.Dialect() != nock.Postgres {
		return q
	}
	out, n := make([]byte, 0, len(q)+8), 0
	for i := 0; i < len(q); i++ {
		if q[i] == '?' {
			n++
			out = fmt.Appendf(out, "$%d", n)
			continue
		}
		out = append(out, q[i])
	}
	return string(out)
}

// Load implements SettingsStore.
func (s *SQLSettings) Load(ctx context.Context) (Settings, error) {
	var out Settings
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT value FROM grid_settings WHERE name = ?`), settingsKey)
	if err != nil {
		return out, fmt.Errorf("grid: load settings: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return out, rows.Err()
	}
	var raw string
	if err := rows.Scan(&raw); err != nil {
		return out, fmt.Errorf("grid: load settings: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return Settings{}, fmt.Errorf("grid: settings are not valid JSON: %w", err)
	}
	return out, nil
}

// Save implements SettingsStore.
func (s *SQLSettings) Save(ctx context.Context, set Settings) error {
	raw, err := json.Marshal(set)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.bind(`INSERT INTO grid_settings (name, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT (name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`),
		settingsKey, string(raw), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("grid: save settings: %w", err)
	}
	return nil
}

var _ SettingsStore = (*SQLSettings)(nil)

// loadSettings applies the stored settings to a new hub. A store it
// cannot read leaves the configured limits and an empty exempt list.
func (m *Module) loadSettings(ctx context.Context, h *hub.Hub) {
	m.setMu.Lock()
	defer m.setMu.Unlock()
	set, err := m.settingsStore().Load(ctx)
	if err != nil {
		slog.Error("grid: the saved limits and exempt list could not be read; using the configured limits", "err", err)
		set = Settings{}
	}
	if set.Limits != nil {
		if _, err := h.SetLimits(*set.Limits); err != nil {
			slog.Error("grid: the saved limits are invalid; using the configured limits", "err", err)
			set.Limits = nil
		}
	}
	h.SetExempt(exemptPrefixes(set.Exempt))
	m.settings = set
	if set.Limits != nil || len(set.Exempt) > 0 {
		slog.Info("grid: applied saved limits", "limits", h.Limits(), "exempt", len(set.Exempt))
	}
}

func (m *Module) settingsStore() SettingsStore {
	if m.opts.Settings == nil {
		m.opts.Settings = &MemorySettings{}
	}
	return m.opts.Settings
}

func exemptPrefixes(ex []Exemption) []netip.Prefix {
	out := make([]netip.Prefix, len(ex))
	for i, e := range ex {
		out[i] = e.Prefix
	}
	return out
}

// LimitsState is the toggle limits in force, the configured defaults, and
// whether an operator's change replaces them.
type LimitsState struct {
	Current, Defaults hub.Limits
	Overridden        bool
}

// Limits returns the toggle limits in force.
func (m *Module) Limits() (LimitsState, error) {
	_, h := m.current()
	if h == nil {
		return LimitsState{}, errNotOpen
	}
	m.setMu.Lock()
	defer m.setMu.Unlock()
	return LimitsState{Current: h.Limits(), Defaults: h.DefaultLimits(), Overridden: m.settings.Limits != nil}, nil
}

// SetLimits saves l and applies it to every connection, open or new.
func (m *Module) SetLimits(ctx context.Context, l hub.Limits) (hub.Limits, error) {
	_, h := m.current()
	if h == nil {
		return l, errNotOpen
	}
	l, err := l.Normalize()
	if err != nil {
		return l, err
	}
	m.setMu.Lock()
	defer m.setMu.Unlock()
	next := cloneSettings(m.settings)
	next.Limits = &l
	if err := m.settingsStore().Save(ctx, next); err != nil {
		return l, err
	}
	m.settings = next
	_, err = h.SetLimits(l)
	slog.Warn("grid: toggle limits changed by an operator", "limits", l)
	return l, err
}

// ResetLimits drops the saved limits and restores the configured ones.
func (m *Module) ResetLimits(ctx context.Context) (hub.Limits, error) {
	_, h := m.current()
	if h == nil {
		return hub.Limits{}, errNotOpen
	}
	m.setMu.Lock()
	defer m.setMu.Unlock()
	next := cloneSettings(m.settings)
	next.Limits = nil
	if err := m.settingsStore().Save(ctx, next); err != nil {
		return hub.Limits{}, err
	}
	m.settings = next
	l := h.ResetLimits()
	slog.Warn("grid: toggle limits reset to the configured defaults by an operator", "limits", l)
	return l, nil
}

// Exemptions returns the exempt address ranges, in address order.
func (m *Module) Exemptions() []Exemption {
	m.setMu.Lock()
	defer m.setMu.Unlock()
	return slices.Clone(m.settings.Exempt)
}

var errAlreadyExempt = errors.New("already exempt")

// AddExempt exempts p from every toggle limit, saves it, and applies it to
// the open connections.
func (m *Module) AddExempt(ctx context.Context, p netip.Prefix, note string) error {
	return m.changeExempt(ctx, func(ex []Exemption) ([]Exemption, error) {
		if slices.ContainsFunc(ex, func(e Exemption) bool { return e.Prefix == p }) {
			return nil, fmt.Errorf("%s is %w", p, errAlreadyExempt)
		}
		ex = append(ex, Exemption{Prefix: p, Note: note, Added: time.Now().UTC()})
		slices.SortFunc(ex, func(a, b Exemption) int { return a.Prefix.Addr().Compare(b.Prefix.Addr()) })
		return ex, nil
	})
}

// RemoveExempt puts p back under the toggle limits.
func (m *Module) RemoveExempt(ctx context.Context, p netip.Prefix) error {
	return m.changeExempt(ctx, func(ex []Exemption) ([]Exemption, error) {
		i := slices.IndexFunc(ex, func(e Exemption) bool { return e.Prefix == p })
		if i < 0 {
			return nil, fmt.Errorf("%s is not exempt", p)
		}
		return slices.Delete(ex, i, i+1), nil
	})
}

func (m *Module) changeExempt(ctx context.Context, change func([]Exemption) ([]Exemption, error)) error {
	_, h := m.current()
	if h == nil {
		return errNotOpen
	}
	m.setMu.Lock()
	defer m.setMu.Unlock()
	next := cloneSettings(m.settings)
	ex, err := change(next.Exempt)
	if err != nil {
		return err
	}
	next.Exempt = ex
	if err := m.settingsStore().Save(ctx, next); err != nil {
		return err
	}
	m.settings = next
	h.SetExempt(exemptPrefixes(ex))
	slog.Warn("grid: exempt list changed by an operator", "exempt", exemptPrefixes(ex))
	return nil
}
