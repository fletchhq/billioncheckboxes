package grid

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fletchhq/fletch/cli"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
)

func runGrid(t *testing.T, m *Module, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := m.command().Run(t.Context(), &cli.Context{Name: "grid", Args: args, Stdout: &out, Stderr: &out})
	return out.String(), err
}

func TestGridCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grid.obc")
	s, err := engine.Open(path, engine.WithSyncInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []engine.Point{{X: 0, Y: 0}, {X: 32767, Y: 32767}, {X: 500, Y: 600}} {
		_, _, _ = s.Grid().Set(p.X, p.Y, true)
	}
	m := New(Options{Path: path})

	out, err := runGrid(t, m, "stats")
	if err != nil || !strings.Contains(out, "checked:     3 of 1073741824") || !strings.Contains(out, "state:       open") {
		t.Fatalf("stats on an open grid: %v\n%s", err, out)
	}
	snap := filepath.Join(dir, "snap.obc.gz")
	if out, err := runGrid(t, m, "snapshot", snap); err != nil || !strings.Contains(out, "wrote "+snap) {
		t.Fatalf("snapshot: %v\n%s", err, out)
	}
	if _, err := runGrid(t, m, "restore", snap); !errors.Is(err, engine.ErrLocked) {
		t.Fatalf("restore onto an open grid: %v", err)
	}
	_, _, _ = s.Grid().Set(1, 1, true)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	out, err = runGrid(t, m, "audit")
	if err != nil || !strings.Contains(out, "checked 4 boxes, 0 drifted counters") {
		t.Fatalf("audit: %v\n%s", err, out)
	}
	if out, err := runGrid(t, m, "restore", snap); err != nil || !strings.Contains(out, "restored") {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	out, err = runGrid(t, m, "audit")
	if err != nil || !strings.Contains(out, "checked 3 boxes, 0 drifted counters") {
		t.Fatalf("audit after restore: %v\n%s", err, out)
	}

	var exit *cli.ExitError
	if _, err := runGrid(t, m, "bogus"); !errors.As(err, &exit) || exit.Code != 2 {
		t.Fatalf("unknown subcommand: %v", err)
	}
}
