//go:build unix

package grid

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/sight"
	"github.com/fletchhq/sight/sighttest"
)

// openModule opens a grid module on a file of its own, without an app.
func openModule(t *testing.T) *Module {
	t.Helper()
	m := New(Options{Path: filepath.Join(t.TempDir(), "grid.obc")})
	m.opts.Hub.TickHz = 20
	if err := m.open(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.close(context.Background()) })
	return m
}

type roleTable struct {
	mu    sync.Mutex
	roles map[string]string
}

func (r *roleTable) set(user, role string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roles[user] = role
}

func (r *roleTable) subject(_ context.Context, user string) (rbac.Subject, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return rbac.Subject{ID: user, Roles: []string{r.roles[user]}}, nil
}

func opsPanel(t *testing.T, m *Module) (*sighttest.Client, *roleTable) {
	t.Helper()
	pol, err := rbac.NewPolicy(
		rbac.Role{Name: "operator", Permissions: []rbac.Permission{"*"}},
		rbac.Role{Name: "watcher", Permissions: []rbac.Permission{"admin:access", PermView}},
	)
	if err != nil {
		t.Fatal(err)
	}
	people := &roleTable{roles: map[string]string{"olga": "operator", "walt": "watcher"}}
	panel := sight.New("admin",
		sight.WithAuth(sighttest.Auth()),
		sight.WithSubject(people.subject),
		sight.WithSubjectTTL(0),
		sight.WithPolicy(pol),
		sight.WithCSRFSecret([]byte("grid-test-csrf-secret-0123456789abcdef")),
		sight.WithPlugins(m.AdminPlugin()),
	)
	mux := http.NewServeMux()
	if err := sight.Mount(mux, panel); err != nil {
		t.Fatal(err)
	}
	return sighttest.New(t, mux), people
}

// click returns the Live click handler of the button with data-op op.
func click(t *testing.T, html, op string) string {
	t.Helper()
	m := regexp.MustCompile(`data-op="` + regexp.QuoteMeta(op) + `"[^>]*data-f-click="([^"]+)"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no %s button in:\n%s", op, html)
	}
	return m[1]
}

func TestOpsPageActions(t *testing.T) {
	m := openModule(t)
	c, _ := opsPanel(t, m)

	dash := c.As("olga").Get("/admin").Body
	for _, want := range []string{"Boxes checked", "Viewers online", "Toggles a second", "Process RSS", "Go heap in use"} {
		if !strings.Contains(dash, want) {
			t.Errorf("the dashboard lacks %q", want)
		}
	}

	l := c.As("olga").Live("/admin/pages/grid")
	if f := l.Click(click(t, l.HTML, "freeze")); f.Err != nil {
		t.Fatalf("freeze: %v", f.Err)
	}
	s, _ := m.current()
	if !s.Grid().Frozen() {
		t.Fatal("Freeze left the grid writable")
	}
	if _, _, err := s.Grid().Set(1, 1, true); err == nil {
		t.Fatal("a frozen grid took a toggle")
	}
	l = c.As("olga").Live("/admin/pages/grid")
	if f := l.Click(click(t, l.HTML, "unfreeze")); f.Err != nil {
		t.Fatalf("unfreeze: %v", f.Err)
	}
	if s.Grid().Frozen() {
		t.Fatal("Unfreeze left the grid read-only")
	}
	_, _, _ = s.Grid().Set(5, 5, true)

	if f := l.Click(click(t, l.HTML, "checkpoint")); f.Err != nil {
		t.Fatalf("checkpoint: %v", f.Err)
	}
	snaps, _ := filepath.Glob(filepath.Join(m.backupsDir(), "grid-*.obc.gz"))
	if len(snaps) != 1 {
		t.Fatalf("checkpoint wrote %v", snaps)
	}
	f := l.Click(click(t, l.HTML, "audit"))
	if f.Err != nil || !strings.Contains(string(f.Events["admin:toast"]), "every counter matches") {
		t.Fatalf("audit: %v %s", f.Err, f.Events["admin:toast"])
	}
}

func TestOpsPageActionsNeedManage(t *testing.T) {
	m := openModule(t)
	c, people := opsPanel(t, m)

	page := c.As("walt").Get("/admin/pages/grid")
	if page.Status != http.StatusOK || strings.Contains(page.Body, `data-op="freeze"`) {
		t.Fatalf("a watcher's Grid page: %d, has freeze: %v", page.Status, strings.Contains(page.Body, `data-op="freeze"`))
	}

	people.set("walt", "operator")
	l := c.As("walt").Live("/admin/pages/grid")
	freeze := click(t, l.HTML, "freeze")
	people.set("walt", "watcher")
	if f := l.Click(freeze); f.Err == nil {
		t.Fatal("a watcher froze the grid")
	}
	if s, _ := m.current(); s.Grid().Frozen() {
		t.Fatal("a refused freeze froze the grid")
	}
}

func TestCheckpointKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"grid-20260101T000000Z.obc.gz", "grid-20260102T000000Z.obc.gz", "grid-20260103T000000Z.obc.gz", "notes.txt"} {
		_ = os.WriteFile(filepath.Join(dir, n), nil, 0o644)
	}
	if err := pruneSnapshots(dir, 2); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	want := []string{"grid-20260102T000000Z.obc.gz", "grid-20260103T000000Z.obc.gz", "notes.txt"}
	if len(left) != len(want) {
		t.Fatalf("left %v", left)
	}
	for i, p := range left {
		if filepath.Base(p) != want[i] {
			t.Fatalf("left %v, want %v", left, want)
		}
	}
}

func TestRenderOGShowsALoneBox(t *testing.T) {
	m := openModule(t)
	s, _ := m.current()
	_, _, _ = s.Grid().Set(32767, 0, true)
	if err := m.RenderOG(); err != nil {
		t.Fatal(err)
	}
	img, err := renderOG(s.Grid())
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != ogWidth || b.Dy() != ogHeight {
		t.Fatalf("size %v", b)
	}
	x0, y0 := (ogWidth-ogSquare)/2, (ogHeight-ogSquare)/2
	if got := img.RGBAAt(x0+ogSquare-1, y0); got == ogEmpty {
		t.Fatal("the top-right cell with a checked box is drawn empty")
	}
	if got := img.RGBAAt(x0, y0+ogSquare-1); got != ogEmpty {
		t.Fatalf("an empty corner is %v", got)
	}
	if st, err := os.Stat(m.ogPath()); err != nil || st.Size() == 0 {
		t.Fatalf("og.png: %v", err)
	}
}
