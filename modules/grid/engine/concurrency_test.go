package engine

import (
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestConcurrentWritersLeaveNoDrift runs writers that fight over the same
// boxes and tiles (and the same L7–L9 parents) alongside writers in tiles of
// their own, then checks that every counter is exact.
func TestConcurrentWritersLeaveNoDrift(t *testing.T) {
	const writers = 8
	ops := 1_000_000
	if testing.Short() {
		ops = 200_000
	}
	g := newMemGrid(t)
	var sum atomic.Int64
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 7))
			var local int64
			for range ops {
				var p Point
				switch r.IntN(4) {
				case 0: // the same 8 × 8 block for everyone: one contended word
					p = Point{uint16(r.IntN(8)), uint16(r.IntN(8))}
				case 1: // four shared tiles across a tile and L7 boundary
					p = Point{uint16(64 + r.IntN(128)), uint16(64 + r.IntN(128))}
				case 2: // a tile of its own
					p = Point{uint16(4096 + w*64 + r.IntN(64)), uint16(9000 + r.IntN(64))}
				default: // anywhere
					p = Point{uint16(r.IntN(Side)), uint16(r.IntN(Side))}
				}
				_, d, err := g.Set(p.X, p.Y, r.IntN(2) == 0)
				if err != nil {
					t.Error(err)
					return
				}
				local += int64(d)
			}
			sum.Add(local)
		})
	}
	wg.Wait()
	r := g.Verify()
	if !r.OK() {
		t.Fatalf("%d drifted counters after concurrent writes: %+v", r.Drifts, r.Drift)
	}
	if r.Checked != sum.Load() || g.Count() != sum.Load() {
		t.Fatalf("checked %d, Count %d, sum of deltas %d", r.Checked, g.Count(), sum.Load())
	}
	a := NewAuditor(g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if n := a.Sweep() + a.Sweep(); n != 0 {
		t.Fatalf("auditor repaired %d counters on an exact grid", n)
	}
}

// TestAuditorUnderLoadRepairsNothing sweeps while writers run: transient
// differences from Sets in flight must never be "repaired".
func TestAuditorUnderLoadRepairsNothing(t *testing.T) {
	g := newMemGrid(t)
	a := NewAuditor(g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 9))
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _, _ = g.Set(uint16(r.IntN(256)), uint16(r.IntN(256)), r.IntN(2) == 0)
			}
		})
	}
	sweeps := 4
	if raceEnabled {
		sweeps = 2
	}
	for range sweeps {
		a.Sweep()
	}
	close(stop)
	wg.Wait()
	if a.Repairs() != 0 {
		t.Fatalf("auditor repaired %d counters under load", a.Repairs())
	}
	if r := g.Verify(); !r.OK() {
		t.Fatalf("drift after load: %+v", r.Drift)
	}
}

func TestAuditorRepairsDriftOnTheSecondSweep(t *testing.T) {
	g := newMemGrid(t)
	for i := range uint16(500) {
		_, _, _ = g.Set(i*13%Side, i*7, true)
	}
	tile := TileOf(13, 7)
	g.l6[tile].Add(5)
	g.l8[100].Add(-2)
	g.root.Add(9)
	// L6 and L8 disagree with what is under them, and their parents (L7, L9)
	// disagree with them: 5 mismatches. Only the 3 corrupted ones need repair.
	if r := g.Verify(); r.Drifts != 5 {
		t.Fatalf("Verify found %d drifts after corrupting 3 counters: %+v", r.Drifts, r.Drift)
	}
	a := NewAuditor(g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if n := a.Sweep(); n != 0 {
		t.Fatalf("first sweep repaired %d; a single sighting must not repair", n)
	}
	if n := a.Sweep(); n != 3 {
		t.Fatalf("second sweep repaired %d, want 3", n)
	}
	if r := g.Verify(); !r.OK() || r.Checked != 500 || g.Count() != 500 {
		t.Fatalf("after repair: %+v, Count %d", r, g.Count())
	}
}

func TestHotspotsRankDecayAndMerge(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	h := NewHotspots(2)
	h.Observe(10, 100, t0)
	h.Observe(20, 10, t0)
	h.Observe(30, 5, t0) // colder than the coldest entry: dropped
	top := h.Top(16, t0)
	if len(top) != 2 || top[0].Tile != 10 || top[1].Tile != 20 || top[0].Score != 100 {
		t.Fatalf("Top = %+v", top)
	}
	h.Observe(30, 50, t0) // hotter than tile 20: replaces it
	if top = h.Top(16, t0); top[1].Tile != 30 || len(top) != 2 {
		t.Fatalf("after replacement Top = %+v", top)
	}
	later := t0.Add(HeatHalfLife)
	if top = h.Top(1, later); len(top) != 1 || top[0].Score < 49.99 || top[0].Score > 50.01 {
		t.Fatalf("after one half-life Top = %+v, want tile 10 at 50", top)
	}
	h.Observe(30, 60, later)
	if top = h.Top(2, later); top[0].Tile != 30 {
		t.Fatalf("fresh heat should lead: %+v", top)
	}

	far := t0.Add(maxExponent * 3 * HeatHalfLife)
	h.Observe(10, 1, far) // forces a rescale
	if top = h.Top(1, far); top[0].Tile != 10 || top[0].Score < 0.99 || top[0].Score > 1.01 {
		t.Fatalf("after rescale Top = %+v", top)
	}

	a, b := NewHotspots(4), NewHotspots(4)
	a.Observe(1, 10, t0)
	b.Observe(1, 10, t0)
	b.Observe(2, 15, t0)
	m := MergeTop(16, t0, a, b)
	if len(m) != 2 || m[0].Tile != 1 || m[0].Score != 20 || m[1].Tile != 2 {
		t.Fatalf("MergeTop = %+v", m)
	}
	if want := 20 * 0.6931471805599453 / 8; m[0].Rate < want-1e-9 || m[0].Rate > want+1e-9 {
		t.Fatalf("rate = %v, want %v", m[0].Rate, want)
	}
}

func TestHotspotsFromGridHeat(t *testing.T) {
	g := newMemGrid(t)
	for i := range uint16(40) {
		_, _, _ = g.Set(i, 0, true) // tile 0
	}
	for i := range uint16(4) {
		_, _, _ = g.Set(5000+i, 5000, true)
	}
	now := time.Now()
	h := NewHotspots(64)
	for tile := range uint32(NumTiles) {
		h.Observe(tile, g.DrainHeat(tile), now)
	}
	top := h.Top(16, now)
	if len(top) != 2 || top[0].Tile != 0 || top[0].Score != 40 || top[1].Tile != TileOf(5000, 5000) {
		t.Fatalf("Top = %+v", top)
	}
}
