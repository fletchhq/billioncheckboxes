//go:build unix

package grid

import (
	"context"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fletchhq/fletch/nock/sqlite"

	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
)

// sqlSettings opens grid_settings in a SQLite file, as the app does.
func sqlSettings(t *testing.T, path string) *SQLSettings {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := NewSQLSettings(context.Background(), db.Database)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// openWith opens a grid module on grid with settings, as a restart does.
func openWith(t *testing.T, grid string, settings SettingsStore) *Module {
	t.Helper()
	m := New(Options{Path: grid, Settings: settings, Hub: hub.Config{TickHz: 20}})
	if err := m.open(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLimitsAndExemptionsSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	grid, db := filepath.Join(dir, "grid.obc"), filepath.Join(dir, "app.db")

	m := openWith(t, grid, sqlSettings(t, db))
	def := m.hub.DefaultLimits()
	if st, _ := m.Limits(); st.Overridden || st.Current != def {
		t.Fatalf("a fresh database: %+v", st)
	}
	want := hub.Limits{ConnRate: 0, IPRate: 500, IPBurst: 900, GlobalRate: 75000, GlobalBurst: 75000, GlobalOff: true}
	if _, err := m.SetLimits(ctx, want); err != nil {
		t.Fatal(err)
	}
	me := netip.MustParsePrefix("203.0.113.7/32")
	if err := m.AddExempt(ctx, me, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddExempt(ctx, netip.MustParsePrefix("2001:db8::/64"), ""); err != nil {
		t.Fatal(err)
	}
	if err := m.AddExempt(ctx, me, ""); err == nil {
		t.Fatal("the same prefix was exempted twice")
	}
	_ = m.close(ctx)

	m = openWith(t, grid, sqlSettings(t, db))
	st, _ := m.Limits()
	if st.Current != want || !st.Overridden || m.hub.Limits() != want {
		t.Fatalf("after a restart: %+v, hub %+v; want %+v", st, m.hub.Limits(), want)
	}
	if ex := m.hub.Exempt(); len(ex) != 2 || !m.hub.IsExempt(me) {
		t.Fatalf("exempt after a restart: %v", ex)
	}
	if e := m.Exemptions(); len(e) != 2 || e[0].Note != "operator" || e[0].Added.IsZero() {
		t.Fatalf("exemptions after a restart: %+v", e)
	}

	if l, err := m.ResetLimits(ctx); err != nil || l != def {
		t.Fatalf("reset: %+v %v", l, err)
	}
	if err := m.RemoveExempt(ctx, netip.MustParsePrefix("2001:db8::/64")); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveExempt(ctx, netip.MustParsePrefix("198.51.100.1/32")); err == nil {
		t.Fatal("removed an address that was not exempt")
	}
	_ = m.close(ctx)

	m = openWith(t, grid, sqlSettings(t, db))
	t.Cleanup(func() { _ = m.close(ctx) })
	if st, _ := m.Limits(); st.Overridden || st.Current != def {
		t.Fatalf("after reset and restart: %+v", st)
	}
	if ex := m.hub.Exempt(); len(ex) != 1 || ex[0] != me {
		t.Fatalf("exempt after removal and restart: %v", ex)
	}
}

func TestUnreadableSettingsFallBackToTheDefaults(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := sqlSettings(t, filepath.Join(dir, "app.db"))
	if _, err := store.db.ExecContext(ctx, `INSERT INTO grid_settings (name, value, updated_at) VALUES ('hub', '{not json', 'x')`); err != nil {
		t.Fatal(err)
	}
	m := openWith(t, filepath.Join(dir, "grid.obc"), store)
	t.Cleanup(func() { _ = m.close(ctx) })
	if m.hub.Limits() != m.hub.DefaultLimits() || len(m.hub.Exempt()) != 0 {
		t.Fatalf("corrupt settings applied: %+v %v", m.hub.Limits(), m.hub.Exempt())
	}

	bad := &MemorySettings{}
	_ = bad.Save(ctx, Settings{Limits: &hub.Limits{ConnRate: -5}})
	m2 := openWith(t, filepath.Join(dir, "grid2.obc"), bad)
	t.Cleanup(func() { _ = m2.close(ctx) })
	if m2.hub.Limits() != m2.hub.DefaultLimits() {
		t.Fatalf("invalid saved limits applied: %+v", m2.hub.Limits())
	}
}

// submit returns the Live submit handler of the form with data-op op.
func submit(t *testing.T, html, op string) string {
	t.Helper()
	m := regexp.MustCompile(`data-op="` + regexp.QuoteMeta(op) + `"[^>]*data-f-submit="([^"]+)"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no %s form in:\n%s", op, html)
	}
	return m[1]
}

func TestOpsPageLimitsAndGodMode(t *testing.T) {
	m := openModule(t)
	c, _ := opsPanel(t, m)
	def := m.hub.DefaultLimits()

	page := c.As("olga").Get("/admin/pages/grid")
	for _, want := range []string{"Toggle limits", "Configured defaults", "10/s, burst 20", "God mode", "Your address", "127.0.0.1/32", "Exempt my address"} {
		if !strings.Contains(page.Body, want) {
			t.Errorf("the Grid page lacks %q", want)
		}
	}
	ours := page.Body[strings.Index(page.Body, `<section class="page grid-ops">`):]
	ours = ours[:strings.Index(ours, "</main>")]
	ours = regexp.MustCompile(`<script [^>]*nonce="[^"]+"[^>]*></script>`).ReplaceAllString(ours, "")
	if bad := regexp.MustCompile(`<script|<style|\sstyle=|\son[a-z]+=`).FindString(ours); bad != "" {
		i := strings.Index(ours, bad)
		t.Errorf("the Grid page has inline code the strict CSP would block: %q", ours[i:min(len(ours), i+200)])
	}

	l := c.As("olga").Live("/admin/pages/grid")
	f := l.Submit(submit(t, l.HTML, "save-limits"), map[string]string{
		"conn_rate": "0", "conn_burst": "0", "ip_rate": "250", "ip_burst": "", "global_rate": "90000", "global_burst": "120000", "global_on": "false",
	})
	if f.Err != nil {
		t.Fatalf("save limits: %v", f.Err)
	}
	want := hub.Limits{IPRate: 250, IPBurst: 250, GlobalRate: 90000, GlobalBurst: 120000, GlobalOff: true}
	if got := m.hub.Limits(); got != want {
		t.Fatalf("saved %+v, want %+v", got, want)
	}
	l = c.As("olga").Live("/admin/pages/grid")
	for _, s := range []string{"Changed from the defaults", "Unlimited", "250/s, burst 250", "Off"} {
		if !strings.Contains(l.HTML, s) {
			t.Errorf("after saving, the page lacks %q", s)
		}
	}
	if f := l.Submit(submit(t, l.HTML, "save-limits"), map[string]string{"conn_rate": "2000000", "global_on": "true"}); f.Err != nil {
		t.Fatalf("an out-of-range rate errored the action itself: %v", f.Err)
	}
	if got := m.hub.Limits(); got != want {
		t.Fatalf("an out-of-range rate changed the limits to %+v", got)
	}

	if f := l.Click(click(t, l.HTML, "reset-limits")); f.Err != nil {
		t.Fatalf("reset: %v", f.Err)
	}
	if got := m.hub.Limits(); got != def {
		t.Fatalf("reset left %+v", got)
	}

	l = c.As("olga").Live("/admin/pages/grid")
	if f := l.Click(click(t, l.HTML, "exempt-me")); f.Err != nil || !strings.Contains(string(f.Events["admin:toast"]), "127.0.0.1/32") {
		t.Fatalf("exempt my address: %v %s", f.Err, f.Events["admin:toast"])
	}
	if !m.hub.IsExempt(netip.MustParsePrefix("127.0.0.1/32")) {
		t.Fatal("Exempt my address did not exempt the operator's address")
	}
	if f := l.Submit(submit(t, l.HTML, "add-exempt"), map[string]string{"prefix": " 2001:db8::5 ", "note": " load test "}); f.Err != nil {
		t.Fatalf("add exempt: %v", f.Err)
	}
	if f := l.Submit(submit(t, l.HTML, "add-exempt"), map[string]string{"prefix": "2001:db8::5/128"}); f.Err != nil {
		t.Fatalf("a /128 errored the action itself: %v", f.Err)
	}
	ex := m.Exemptions()
	if len(ex) != 2 || ex[1].Prefix.String() != "2001:db8::/64" || ex[1].Note != "load test" {
		t.Fatalf("exemptions %+v", ex)
	}
	l = c.As("olga").Live("/admin/pages/grid")
	if !strings.Contains(l.HTML, "2001:db8::/64") || strings.Contains(l.HTML, `data-op="exempt-me"`) {
		t.Fatal("the page does not show the exemptions, or still offers Exempt my address")
	}
	if f := l.Click(click(t, l.HTML, "unexempt")); f.Err != nil {
		t.Fatalf("unexempt: %v", f.Err)
	}
	if len(m.Exemptions()) != 1 {
		t.Fatalf("after Remove: %+v", m.Exemptions())
	}
}

func TestOpsPageLimitsNeedManage(t *testing.T) {
	m := openModule(t)
	c, people := opsPanel(t, m)

	page := c.As("walt").Get("/admin/pages/grid")
	if !strings.Contains(page.Body, "Toggle limits") || strings.Contains(page.Body, `data-op="save-limits"`) || strings.Contains(page.Body, `data-op="add-exempt"`) {
		t.Fatal("a watcher sees the limit and exempt forms, or not the limits")
	}

	people.set("walt", "operator")
	l := c.As("walt").Live("/admin/pages/grid")
	save, add, me := submit(t, l.HTML, "save-limits"), submit(t, l.HTML, "add-exempt"), click(t, l.HTML, "exempt-me")
	people.set("walt", "watcher")
	if f := l.Submit(save, map[string]string{"conn_rate": "0", "ip_rate": "0", "global_on": "false"}); f.Err == nil {
		t.Fatal("a watcher saved limits")
	}
	if f := l.Submit(add, map[string]string{"prefix": "0.0.0.0/0"}); f.Err == nil {
		t.Fatal("a watcher exempted everyone")
	}
	if f := l.Click(me); f.Err == nil {
		t.Fatal("a watcher exempted their address")
	}
	if m.hub.Limits() != m.hub.DefaultLimits() || len(m.hub.Exempt()) != 0 {
		t.Fatalf("refused actions changed %+v %v", m.hub.Limits(), m.hub.Exempt())
	}
}
