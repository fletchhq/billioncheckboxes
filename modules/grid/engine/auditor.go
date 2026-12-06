package engine

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

type counterKey struct {
	level int
	index int
}

// Auditor repairs counter drift on a live grid. Each sweep compares every
// counter with what is under it, bottom-up: L6 with the tile's bits, L7–L9
// with their children, the root with L9. A counter is repaired only when two
// consecutive sweeps see the same difference while the counter stays still
// around its read, which a Set in flight cannot cause.
//
// Drift should never happen; a repair is logged as an error.
type Auditor struct {
	g       *Grid
	log     *slog.Logger
	suspect map[counterKey]int64
	repairs atomic.Uint64
}

// NewAuditor returns an auditor of g that logs repairs to log.
func NewAuditor(g *Grid, log *slog.Logger) *Auditor {
	return &Auditor{g: g, log: log, suspect: map[counterKey]int64{}}
}

// Repairs is the number of counters repaired so far.
func (a *Auditor) Repairs() uint64 { return a.repairs.Load() }

// Run sweeps every interval until ctx is done.
func (a *Auditor) Run(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.Sweep()
		}
	}
}

// Sweep audits every counter once and returns the number it repaired. Only
// one goroutine may call it at a time.
func (a *Auditor) Sweep() int {
	g := a.g
	n := 0
	for t := range g.l6 {
		n += a.check(6, t, &g.l6[t], func() int64 { return int64(g.tilePopcount(uint32(t))) })
	}
	for i, lv := range [][]atomic.Int32{g.l7, g.l8, g.l9} {
		child := [][]atomic.Int32{g.l6, g.l7, g.l8}[i]
		side := 256 >> i
		for j := range lv {
			n += a.check(7+i, j, &lv[j], func() int64 { return int64(childSum(child, side, j)) })
		}
	}
	c1 := g.root.Load()
	var sum int64
	for i := range g.l9 {
		sum += int64(g.l9[i].Load())
	}
	n += a.judge(LevelRoot, 0, c1, g.root.Load(), sum, func(d int64) { g.root.Add(d) })
	return n
}

func (a *Auditor) check(level, i int, c *atomic.Int32, want func() int64) int {
	c1 := int64(c.Load())
	w := want()
	c2 := int64(c.Load())
	return a.judge(level, i, c1, c2, w, func(d int64) { c.Add(int32(d)) })
}

func (a *Auditor) judge(level, i int, c1, c2, want int64, repair func(int64)) int {
	k := counterKey{level, i}
	if c1 != c2 || c1 == want {
		delete(a.suspect, k)
		return 0
	}
	d := want - c1
	if prev, ok := a.suspect[k]; !ok || prev != d {
		a.suspect[k] = d
		return 0
	}
	delete(a.suspect, k)
	repair(d)
	a.repairs.Add(1)
	a.log.Error("grid counter drift repaired", "level", level, "index", i, "stored", c1, "want", want)
	return 1
}
