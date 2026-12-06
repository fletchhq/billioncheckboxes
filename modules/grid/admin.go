package grid

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/fletchhq/fletch/audit"
	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/fletch/live"
	"github.com/fletchhq/sight"
	"github.com/fletchhq/sight/ui"

	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
	"github.com/fletchhq/billioncheckboxes/modules/grid/views"
)

// The permissions of the grid's ops console.
const (
	PermView   rbac.Permission = "grid:view"
	PermManage rbac.Permission = "grid:manage"
)

// banFor is how long the console's Ban button bans an address.
const banFor = time.Hour

// AdminPlugin is the grid's part of the Sight console: live dashboard
// numbers and the Grid page, with checkpoint, audit, freeze, kick, and ban.
func (m *Module) AdminPlugin() sight.Plugin { return adminPlugin{m} }

type adminPlugin struct{ m *Module }

func (adminPlugin) PluginID() string { return "grid" }

func (p adminPlugin) Install(in *sight.Installer) error {
	in.Nav(sight.Group("Grid", "box"))
	in.Dashboard(p.m.metrics()...)
	return in.Register(sight.CustomPage("grid", "Grid", func() live.Component { return &OpsPage{m: p.m} },
		sight.InGroup("Grid"), sight.Icon("zap"), sight.NavOrder(1), sight.Can(PermView)))
}

// metrics are the dashboard's live numbers, from the hub's latest sample.
func (m *Module) metrics() []*sight.Metric {
	stat := func(key, label string, pick func(hub.GlobalStats) int64) *sight.Metric {
		return sight.ValueMetric(key, label, func(context.Context, sight.Range) (sight.ValueResult, error) {
			_, h := m.current()
			if h == nil {
				return sight.ValueResult{}, errNotOpen
			}
			return sight.ValueResult{Current: pick(h.Stats())}, nil
		}).Snapshot().Refresh(5 * time.Second).Can(PermView)
	}
	bytes := func(v int64) string { return views.Bytes(uint64(max(v, 0))) }
	return []*sight.Metric{
		stat("grid_checked", "Boxes checked", func(s hub.GlobalStats) int64 { return s.Checked }).Format(sight.FormatCount),
		stat("grid_viewers", "Viewers online", func(s hub.GlobalStats) int64 { return int64(s.Viewers) }).Format(sight.FormatCount),
		stat("grid_toggles", "Toggles a second", func(s hub.GlobalStats) int64 { return int64(s.ClicksPerSec + 0.5) }).Format(sight.FormatCount),
		stat("grid_rss", "Process RSS", func(s hub.GlobalStats) int64 { return int64(s.RSS) }).Format(bytes).
			Help("Includes the grid pages the process has touched."),
		stat("grid_heap", "Go heap in use", func(s hub.GlobalStats) int64 { return int64(s.HeapAlloc) }).Format(bytes).
			Help("The grid is mapped outside the heap."),
	}
}

// GridOp is a button of the Grid page that changes the server.
type GridOp struct {
	Name string
	m    *Module
}

// Authorize needs PermManage; a refusal is audited.
func (in *GridOp) Authorize(ctx context.Context) error {
	return requireManage(ctx, "grid."+in.Name, "grid")
}

// ClientOp kicks or bans one address prefix.
type ClientOp struct {
	Prefix string
	Act    string
	m      *Module
}

// Authorize needs PermManage; a refusal is audited.
func (in *ClientOp) Authorize(ctx context.Context) error {
	return requireManage(ctx, "grid.client."+in.Act, "grid/client/"+in.Prefix)
}

func requireManage(ctx context.Context, action, resource string) error {
	if err := sight.Require(ctx, PermManage); err != nil {
		recordAudit(ctx, audit.Event{Action: action, Resource: resource, Outcome: audit.Denied,
			Metadata: map[string]any{"permission": string(PermManage)}})
		return err
	}
	return nil
}

func recordAudit(ctx context.Context, ev audit.Event) {
	if err := sight.AuditEvent(ctx, ev); err != nil {
		slog.WarnContext(ctx, "grid: audit failed", "action", ev.Action, "err", err)
	}
}

// ClientRow is one address prefix with open connections.
type ClientRow struct {
	Prefix string
	Conns  string
}

// BanRow is one ban in force.
type BanRow struct {
	Prefix string
	Until  string
}

// OpsPage is the Grid page of the console: the server's live numbers, the
// grid's maintenance actions, and the busiest client addresses.
type OpsPage struct {
	m *Module

	Manage  bool
	Open    bool
	Frozen  bool
	Stats   []ui.Stat
	TickHz  string
	Result  string
	Failed  bool
	Clients []ClientRow
	Bans    []BanRow
}

// Mount loads the page.
func (v *OpsPage) Mount(c *live.Ctx) error {
	v.Manage = sight.Require(c, PermManage) == nil
	v.load()
	return nil
}

func (v *OpsPage) load() {
	s, h := v.m.current()
	v.Open = h != nil
	v.Stats, v.Clients, v.Bans = nil, nil, nil
	if !v.Open {
		return
	}
	st := h.Stats()
	v.Frozen = s.Grid().Frozen()
	v.TickHz = fmt.Sprintf("%d Hz", st.TickHz)
	if st.TickHz < v.m.opts.Hub.TickHz {
		v.TickHz += " (shedding)"
	}
	v.Stats = []ui.Stat{
		{Label: "Boxes checked", Value: sight.FormatCount(st.Checked)},
		{Label: "Viewers online", Value: sight.FormatCount(int64(st.Viewers))},
		{Label: "Toggles a second", Value: sight.FormatCount(int64(st.ClicksPerSec + 0.5))},
		{Label: "Process RSS", Value: views.Bytes(st.RSS)},
		{Label: "Go heap in use", Value: views.Bytes(st.HeapAlloc)},
		{Label: "Fanout tick", Value: v.TickHz},
		{Label: "Tick p99", Value: views.Millis(st.TickP99)},
		{Label: "Drift repairs", Value: sight.FormatCount(int64(v.m.repairs()))},
	}
	for _, c := range h.Clients(20) {
		v.Clients = append(v.Clients, ClientRow{Prefix: c.Prefix.String(), Conns: sight.FormatCount(int64(c.Conns))})
	}
	for _, b := range h.Bans() {
		v.Bans = append(v.Bans, BanRow{Prefix: b.Prefix.String(), Until: b.Until.UTC().Format("Jan 2 15:04 MST")})
	}
}

// Refresh reloads the page.
func (v *OpsPage) Refresh(context.Context) error {
	v.load()
	return nil
}

// Run runs one of the grid's maintenance actions.
func (v *OpsPage) Run(ctx context.Context, in *GridOp) error {
	var msg string
	var err error
	meta := map[string]any{}
	switch in.Name {
	case "checkpoint":
		var path string
		if path, err = v.m.Checkpoint(); err == nil {
			msg, meta["path"] = "Checkpoint written to "+path+".", path
		}
	case "audit":
		var r AuditResult
		if r, err = v.m.AuditPyramid(); err == nil {
			msg, meta["drifts"] = r.String(), r.Drifts
		}
	case "freeze", "unfreeze":
		if err = v.m.SetFrozen(in.Name == "freeze"); err == nil {
			msg = "The grid is writable again."
			if in.Name == "freeze" {
				msg = "The grid is read-only: toggles answer READ_ONLY until you unfreeze it."
			}
		}
	default:
		err = fmt.Errorf("unknown action %q", in.Name)
	}
	v.finish(ctx, "grid."+in.Name, "grid", meta, msg, err)
	return nil
}

// Client kicks or bans an address prefix, or lifts its ban.
func (v *OpsPage) Client(ctx context.Context, in *ClientOp) error {
	var msg string
	p, err := hub.ParsePrefix(in.Prefix)
	_, h := v.m.current()
	if err == nil && h == nil {
		err = errNotOpen
	}
	if err == nil {
		switch in.Act {
		case "kick":
			msg = fmt.Sprintf("Disconnected %d connections from %s.", h.Kick(p), p)
		case "ban":
			msg = fmt.Sprintf("Banned %s for %v and disconnected %d connections.", p, banFor, h.Ban(p, banFor))
		case "unban":
			h.Unban(p)
			msg = "Lifted the ban on " + p.String() + "."
		default:
			err = fmt.Errorf("unknown action %q", in.Act)
		}
	}
	v.finish(ctx, "grid.client."+in.Act, "grid/client/"+in.Prefix, nil, msg, err)
	return nil
}

func (v *OpsPage) finish(ctx context.Context, action, resource string, meta map[string]any, msg string, err error) {
	ev := audit.Event{Action: action, Resource: resource, Outcome: audit.Success, Metadata: meta}
	tone := sight.Success
	v.Failed = err != nil
	if err != nil {
		ev.Outcome, ev.Metadata = audit.Failure, map[string]any{"error": err.Error()}
		tone, msg = sight.Danger, "Failed: "+err.Error()
		if errors.Is(err, errNotOpen) {
			msg = "The grid is not open."
		}
	}
	recordAudit(ctx, ev)
	v.Result = msg
	if c, ok := ctx.(*live.Ctx); ok {
		if err := sight.Notify(c, tone, msg); err != nil {
			slog.WarnContext(ctx, "grid: toast failed", "err", err)
		}
	}
	v.load()
}
