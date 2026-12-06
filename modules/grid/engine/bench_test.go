package engine

import (
	"math/rand/v2"
	"testing"
)

// benchPoints spreads boxes over a 512 × 512 region (64 tiles), about
// what a busy viewport holds.
func benchPoints() []Point {
	r := rand.New(rand.NewPCG(1, 1))
	pts := make([]Point, 1<<16)
	for i := range pts {
		pts[i] = Point{uint16(16000 + r.IntN(512)), uint16(16000 + r.IntN(512))}
	}
	return pts
}

func TestSetDoesNotAllocate(t *testing.T) {
	g := newMemGrid(t)
	pts := benchPoints()
	i := 0
	allocs := testing.AllocsPerRun(10_000, func() {
		p := pts[i&(len(pts)-1)]
		_, _, _ = g.Set(p.X, p.Y, i&1 == 0)
		i++
	})
	if allocs != 0 {
		t.Fatalf("Set allocates %v times per call", allocs)
	}
}

// BenchmarkSet is the hot path: every call is a real flip, so it pays for
// the bit, all five counters, the dirty mark, heat, sparks, and clicks.
func BenchmarkSet(b *testing.B) {
	g := newMemGrid(b)
	pts := benchPoints()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		p := pts[i&(len(pts)-1)]
		_, _, _ = g.Set(p.X, p.Y, !g.Get(p.X, p.Y))
		i++
	}
}

// BenchmarkSetNoop is a set to the value the box already has.
func BenchmarkSetNoop(b *testing.B) {
	g := newMemGrid(b)
	pts := benchPoints()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		p := pts[i&(len(pts)-1)]
		_, _, _ = g.Set(p.X, p.Y, false)
		i++
	}
}

// BenchmarkSetWorld flips boxes anywhere in the world, so most calls miss
// the CPU caches and the TLB.
func BenchmarkSetWorld(b *testing.B) {
	g := newMemGrid(b)
	r := rand.New(rand.NewPCG(2, 2))
	pts := make([]Point, 1<<16)
	for i := range pts {
		pts[i] = Point{uint16(r.IntN(Side)), uint16(r.IntN(Side))}
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		p := pts[i&(len(pts)-1)]
		_, _, _ = g.Set(p.X, p.Y, !g.Get(p.X, p.Y))
		i++
	}
}

// BenchmarkSetParallel flips boxes from every P at once; they share the
// root counter's cache line.
func BenchmarkSetParallel(b *testing.B) {
	g := newMemGrid(b)
	pts := benchPoints()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := rand.IntN(len(pts))
		for pb.Next() {
			p := pts[i&(len(pts)-1)]
			_, _, _ = g.Set(p.X, p.Y, !g.Get(p.X, p.Y))
			i++
		}
	})
}

func BenchmarkRebuild(b *testing.B) {
	g := newMemGrid(b)
	applyOps(g, model{}, 1, 100_000)
	for b.Loop() {
		g.Rebuild()
	}
}

func BenchmarkDensityLOD5(b *testing.B) {
	g := newMemGrid(b)
	applyOps(g, model{}, 1, 100_000)
	var dst [DensityCells]uint8
	for b.Loop() {
		_ = g.Density(5, 7, 7, &dst)
	}
}
