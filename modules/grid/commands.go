package grid

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/fletchhq/fletch/cli"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
)

const gridUsage = `grid stats | audit | snapshot [<file>] | restore <file>`

func (m *Module) command() cli.Command {
	return cli.Command{
		Name:    "grid",
		Summary: "Inspect, audit, back up, or restore the grid file",
		Usage:   gridUsage,
		Run: func(ctx context.Context, c *cli.Context) error {
			switch c.Arg(0) {
			case "stats":
				return m.stats(c.Stdout)
			case "audit":
				return m.audit(c.Stdout)
			case "snapshot":
				return m.snapshot(c.Stdout, c.Arg(1))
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
	defer s.Close()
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
	defer s.Close()
	start := time.Now()
	r := s.Grid().Verify()
	fmt.Fprintf(w, "checked %d boxes, %d drifted counters, in %v\n", r.Checked, r.Drifts, time.Since(start).Round(time.Millisecond))
	for _, d := range r.Drift {
		fmt.Fprintf(w, "  level %d index %d: stored %d, want %d\n", d.Level, d.Index, d.Stored, d.Want)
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
	defer s.Close()
	if err := s.Snapshot(dst); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "wrote %s\n", dst)
	return err
}
