package engine

import (
	"math/bits"
	"runtime"
	"sync"
	"sync/atomic"
)

// LevelRoot is the Drift level of the root counter, the global count.
const LevelRoot = 10

// tilePopcount counts the checked boxes of tile t from its bits.
func (g *Grid) tilePopcount(t uint32) int32 {
	var n int
	for i := t << 6; i < t<<6+WordsPerTile; i++ {
		n += bits.OnesCount64(g.bits[i].Load())
	}
	return int32(n)
}

// Rebuild recomputes every counter from the bits. No Set may run meanwhile.
func (g *Grid) Rebuild() {
	workers := min(runtime.GOMAXPROCS(0), 8)
	chunk := NumTiles / workers
	var wg sync.WaitGroup
	for w := range workers {
		lo, hi := w*chunk, (w+1)*chunk
		if w == workers-1 {
			hi = NumTiles
		}
		wg.Go(func() {
			for t := lo; t < hi; t++ {
				g.l6[t].Store(g.tilePopcount(uint32(t)))
			}
		})
	}
	wg.Wait()
	sumChildren(g.l7, g.l6, 256)
	sumChildren(g.l8, g.l7, 128)
	sumChildren(g.l9, g.l8, 64)
	var root int64
	for i := range g.l9 {
		root += int64(g.l9[i].Load())
	}
	g.root.Store(root)
}

// sumChildren sets each counter of parent, a level side × side, to the sum
// of its four children in child, a level 2·side × 2·side.
func sumChildren(parent, child []atomic.Int32, side int) {
	for i := range parent {
		parent[i].Store(childSum(child, side, i))
	}
}

func childSum(child []atomic.Int32, side, i int) int32 {
	py, px := i/side, i%side
	cs := side * 2
	c := (2*py)*cs + 2*px
	return child[c].Load() + child[c+1].Load() + child[c+cs].Load() + child[c+cs+1].Load()
}

// Drift is a counter that disagrees with what is under it.
type Drift struct {
	// Level is 6–9 for the tile pyramid, 10 for the root.
	Level  int
	Index  int
	Stored int64
	Want   int64
}

// Report is the result of Verify.
type Report struct {
	// Checked is the number of checked boxes, counted from the bits.
	Checked int64
	// Drifts counts every counter that disagrees; Drift lists the first 64.
	Drifts int
	Drift  []Drift
}

// OK reports whether every counter matched.
func (r Report) OK() bool { return r.Drifts == 0 }

// Verify checks every stored counter against the bits (L6) or against its
// children (L7 to the root). It changes nothing. Counters are exact only
// when no Set is in flight, so verify a quiescent grid.
func (g *Grid) Verify() Report {
	var r Report
	add := func(level, i int, stored, want int64) {
		if stored == want {
			return
		}
		r.Drifts++
		if len(r.Drift) < 64 {
			r.Drift = append(r.Drift, Drift{Level: level, Index: i, Stored: stored, Want: want})
		}
	}
	for t := range g.l6 {
		p := g.tilePopcount(uint32(t))
		r.Checked += int64(p)
		add(6, t, int64(g.l6[t].Load()), int64(p))
	}
	for level, lv := range [][]atomic.Int32{g.l7, g.l8, g.l9} {
		child := [][]atomic.Int32{g.l6, g.l7, g.l8}[level]
		side := 256 >> level
		for i := range lv {
			add(7+level, i, int64(lv[i].Load()), int64(childSum(child, side, i)))
		}
	}
	var sum int64
	for i := range g.l9 {
		sum += int64(g.l9[i].Load())
	}
	add(LevelRoot, 0, g.root.Load(), sum)
	return r
}
