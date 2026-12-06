package grid

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fletchhq/fletch/quiver"
)

// keepSnapshots is how many checkpoints storage/backups keeps.
const keepSnapshots = 48

// SnapshotArgs is the grid.snapshot job: write a checkpoint of the grid.
type SnapshotArgs struct{}

// Kind implements quiver.JobArgs.
func (SnapshotArgs) Kind() string { return "grid.snapshot" }

// OGArgs is the grid.og job: render the share image.
type OGArgs struct{}

// Kind implements quiver.JobArgs.
func (OGArgs) Kind() string { return "grid.og" }

// jobs registers the grid's jobs and schedules them: a checkpoint every
// hour and the share image every five minutes.
func (m *Module) jobs(q quiver.Queue) error {
	if q == nil {
		return nil
	}
	quiver.Handle(q, func(context.Context, *quiver.Job[SnapshotArgs]) error {
		path, err := m.Checkpoint()
		if err == nil {
			slog.Info("grid: checkpoint written", "path", path)
		}
		return err
	})
	quiver.Handle(q, func(context.Context, *quiver.Job[OGArgs]) error { return m.RenderOG() })
	err := errors.Join(
		quiver.Schedule(q, "grid.snapshot", quiver.Interval(time.Hour), func() SnapshotArgs { return SnapshotArgs{} }),
		quiver.Schedule(q, "grid.og", quiver.Interval(5*time.Minute), func() OGArgs { return OGArgs{} }),
	)
	if errors.Is(err, quiver.ErrNoPeriodic) {
		slog.Warn("grid: the job queue cannot schedule; grid.snapshot and grid.og run only when enqueued")
		return nil
	}
	return err
}

// enqueueOG renders the share image soon after start, rather than at the
// first five-minute tick. The job runs on a worker, which stops before
// the grid closes.
func enqueueOG(q quiver.Queue) func(context.Context) error {
	return func(ctx context.Context) error {
		if q == nil {
			return nil
		}
		_, err := quiver.Enqueue(ctx, q, OGArgs{}, quiver.Unique("grid.og.boot", quiver.UniqueFor(time.Minute)))
		return err
	}
}

func (m *Module) backupsDir() string { return filepath.Join(filepath.Dir(m.opts.Path), "backups") }

// Checkpoint flushes the grid to disk and writes a gzip copy of it to
// storage/backups, keeping the newest 48. It runs while toggles keep
// landing: every bit pattern is a valid grid, and a restored copy rebuilds
// its counters.
func (m *Module) Checkpoint() (string, error) {
	s, _ := m.current()
	if s == nil {
		return "", errNotOpen
	}
	if err := s.Sync(); err != nil {
		return "", fmt.Errorf("grid: flush before checkpoint: %w", err)
	}
	dst := filepath.Join(m.backupsDir(), "grid-"+time.Now().UTC().Format("20060102T150405Z")+".obc.gz")
	if err := s.Snapshot(dst); err != nil {
		return "", err
	}
	return dst, pruneSnapshots(m.backupsDir(), keepSnapshots)
}

// pruneSnapshots deletes all but the newest keep checkpoints in dir. Their
// names sort by time.
func pruneSnapshots(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasPrefix(n, "grid-") && strings.HasSuffix(n, ".obc.gz") {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var errs []error
	for _, n := range names[:max(len(names)-keep, 0)] {
		errs = append(errs, os.Remove(filepath.Join(dir, n)))
	}
	return errors.Join(errs...)
}

// AuditResult is what AuditPyramid found.
type AuditResult struct {
	// Checked is the number of checked boxes, counted from the bits.
	Checked int64
	Drifts  int
	Took    time.Duration
}

// String summarizes the audit for the console.
func (r AuditResult) String() string {
	if r.Drifts == 0 {
		return fmt.Sprintf("Counted %d checked boxes in %v: every counter matches its bits.", r.Checked, r.Took.Round(time.Millisecond))
	}
	return fmt.Sprintf("Counted %d checked boxes in %v: %d counters differ from their bits. Toggles in flight cause brief differences; the background auditor repairs any that persist.",
		r.Checked, r.Took.Round(time.Millisecond), r.Drifts)
}

// AuditPyramid checks every stored counter against the bits under it.
func (m *Module) AuditPyramid() (AuditResult, error) {
	s, _ := m.current()
	if s == nil {
		return AuditResult{}, errNotOpen
	}
	start := time.Now()
	r := s.Grid().Verify()
	return AuditResult{Checked: r.Checked, Drifts: r.Drifts, Took: time.Since(start)}, nil
}

// SetFrozen makes the grid read-only, so toggles answer READ_ONLY, or
// writable again.
func (m *Module) SetFrozen(frozen bool) error {
	s, _ := m.current()
	if s == nil {
		return errNotOpen
	}
	if frozen {
		s.Grid().Freeze()
	} else {
		s.Grid().Unfreeze()
	}
	slog.Warn("grid: writes changed by an operator", "frozen", frozen)
	return nil
}

// repairs is the number of counters the background auditor has repaired.
func (m *Module) repairs() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auditor == nil {
		return 0
	}
	return m.auditor.Repairs()
}
