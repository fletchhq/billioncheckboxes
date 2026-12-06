package grid

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/fletchhq/fletch/cli"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/loadtest"
)

const gridUsage = `grid stats | audit | snapshot [<file>] | restore <file> | loadtest [flags]`

func (m *Module) command() cli.Command {
	lt := &loadtestFlags{}
	return cli.Command{
		Name:    "grid",
		Summary: "Inspect, audit, back up, or restore the grid file, or load-test a server",
		Usage:   gridUsage,
		Flags:   lt.define,
		Run: func(ctx context.Context, c *cli.Context) error {
			switch c.Arg(0) {
			case "stats":
				return m.stats(c.Stdout)
			case "audit":
				return m.audit(c.Stdout)
			case "snapshot":
				return m.snapshot(c.Stdout, c.Arg(1))
			case "loadtest":
				return lt.run(ctx, c)
			case "restore":
				if c.NArg() != 2 {
					return &cli.ExitError{Code: 2, Err: errors.New("usage: grid restore <file>")}
				}
				if err := engine.Restore(m.opts.Path, c.Arg(1)); err != nil {
					return err
				}
				_, err := fmt.Fprintf(c.Stdout, "restored %s from %s; the next start rebuilds its counters\n", m.opts.Path, c.Arg(1))
				return err
			}
			return &cli.ExitError{Code: 2, Err: errors.New("usage: " + gridUsage)}
		},
	}
}

// stats, audit, and snapshot map the file read-only without its lock, so
// they work while a server has the grid open.

func (m *Module) stats(w io.Writer) error {
	s, err := engine.OpenReadOnly(m.opts.Path)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	info := s.Info()
	state := "clean"
	if !info.WasClean {
		state = "open (a server has it, or the last one crashed)"
	}
	last := "never"
	if !info.LastClean.IsZero() {
		last = info.LastClean.UTC().Format(time.RFC3339)
	}
	_, err = fmt.Fprintf(w, "path:        %s\nchecked:     %d of %d\nstate:       %s\nboots:       %d\nlast clean:  %s\n",
		m.opts.Path, s.Grid().Count(), engine.Boxes, state, info.BootCount, last)
	return err
}

func (m *Module) audit(w io.Writer) error {
	s, err := engine.OpenReadOnly(m.opts.Path)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	start := time.Now()
	r := s.Grid().Verify()
	_, _ = fmt.Fprintf(w, "checked %d boxes, %d drifted counters, in %v\n", r.Checked, r.Drifts, time.Since(start).Round(time.Millisecond))
	for _, d := range r.Drift {
		_, _ = fmt.Fprintf(w, "  level %d index %d: stored %d, want %d\n", d.Level, d.Index, d.Stored, d.Want)
	}
	switch {
	case r.OK():
		return nil
	case !s.Info().WasClean:
		_, err := fmt.Fprintln(w, "the file is open or was not closed cleanly: counters may lag the bits, and the next start rebuilds them")
		return err
	}
	return &cli.ExitError{Code: 1, Err: fmt.Errorf("%d counters drifted in a cleanly closed grid", r.Drifts)}
}

func (m *Module) snapshot(w io.Writer, dst string) error {
	if dst == "" {
		dst = filepath.Join(filepath.Dir(m.opts.Path), "backups", "grid-"+time.Now().UTC().Format("20060102T150405Z")+".obc.gz")
	}
	s, err := engine.OpenReadOnly(m.opts.Path)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	if err := s.Snapshot(dst); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "wrote %s\n", dst)
	return err
}

// loadtestFlags are the flags of grid loadtest. The cli declares them on
// the grid command's FlagSet before Run.
type loadtestFlags struct {
	o                     loadtest.Options
	hotTX, hotTY, hotSide uint
	asJSON                bool
}

func (f *loadtestFlags) define(fs *flag.FlagSet) {
	fs.StringVar(&f.o.URL, "url", "http://127.0.0.1:8080", "loadtest: server base URL")
	fs.IntVar(&f.o.Conns, "conns", 1000, "loadtest: simulated viewers")
	fs.Float64Var(&f.o.Hot, "hot", 0.2, "loadtest: share of viewers that toggle in the hot area")
	fs.Float64Var(&f.o.Overview, "overview", 0.3, "loadtest: share of viewers at density zoom")
	fs.IntVar(&f.o.Abusers, "abusers", 0, "loadtest: extra viewers that toggle past the rate limit")
	fs.Float64Var(&f.o.AbuseRate, "abuse-rate", 50, "loadtest: toggles per second per abuser")
	fs.Float64Var(&f.o.ToggleRate, "rate", 8, "loadtest: toggles per second per hot viewer")
	fs.UintVar(&f.hotTX, "hot-tx", 254, "loadtest: hot area's first tile column")
	fs.UintVar(&f.hotTY, "hot-ty", 254, "loadtest: hot area's first tile row")
	fs.UintVar(&f.hotSide, "hot-side", 4, "loadtest: hot area's side in tiles")
	fs.DurationVar(&f.o.Churn, "churn", 3*time.Second, "loadtest: how often hot and overview viewers move")
	fs.DurationVar(&f.o.Reconnect, "reconnect", 0, "loadtest: mean time between a viewer's reconnects; 0 keeps connections")
	fs.DurationVar(&f.o.Ramp, "ramp", 10*time.Second, "loadtest: time over which viewers connect")
	fs.DurationVar(&f.o.Duration, "duration", 30*time.Second, "loadtest: measured time after the ramp")
	fs.IntVar(&f.o.ConnsPerIP, "conns-per-ip", 0, "loadtest: viewers per synthetic X-Forwarded-For address; the server must trust this host as a proxy")
	fs.BoolVar(&f.asJSON, "json", false, "loadtest: print the report as JSON")
}

func (f *loadtestFlags) run(ctx context.Context, c *cli.Context) error {
	if f.hotSide == 0 || f.hotTX+f.hotSide > 512 || f.hotTY+f.hotSide > 512 {
		return &cli.ExitError{Code: 2, Err: errors.New("the hot area must lie inside the 512 × 512 tiles")}
	}
	o := f.o
	o.HotTX, o.HotTY, o.HotSide = uint16(f.hotTX), uint16(f.hotTY), uint16(f.hotSide)
	rep, err := loadtest.Run(ctx, o, c.Stderr)
	if err != nil {
		return err
	}
	if f.asJSON {
		enc := json.NewEncoder(c.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	rep.Print(c.Stdout)
	return nil
}
