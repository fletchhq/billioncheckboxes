package engine

import (
	"errors"
	"math/bits"
	"math/rand/v2"
	"sync/atomic"
	"testing"
)

func newMemStore(tb testing.TB) *Store {
	tb.Helper()
	s, err := OpenMemory()
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = s.Close() })
	return s
}

func newMemGrid(tb testing.TB) *Grid { return newMemStore(tb).Grid() }

func TestLocate(t *testing.T) {
	for _, c := range []struct {
		x, y       uint16
		tile, word uint32
		mask       uint64
	}{
		{0, 0, 0, 0, 1},
		{7, 0, 0, 0, 1 << 7},
		{0, 1, 0, 0, 1 << 8},
		{8, 0, 0, 1, 1},
		{0, 8, 0, 8, 1},
		{63, 63, 0, 63, 1 << 63},
		{64, 0, 1, 64, 1},
		{0, 64, 512, 512 << 6, 1},
		{32767, 32767, NumTiles - 1, NumWords - 1, 1 << 63},
	} {
		tile, word, mask := locate(c.x, c.y)
		if tile != c.tile || word != c.word || mask != c.mask {
			t.Errorf("locate(%d, %d) = %d, %d, %#x; want %d, %d, %#x", c.x, c.y, tile, word, mask, c.tile, c.word, c.mask)
		}
	}
}

func TestEveryBoxOfATileHasItsOwnBit(t *testing.T) {
	for _, base := range []Point{{0, 0}, {32704, 32704}, {640, 12800}} {
		seen := map[uint16]bool{}
		tile0 := TileOf(base.X, base.Y)
		for ly := range uint16(TileSide) {
			for lx := range uint16(TileSide) {
				x, y := base.X+lx, base.Y+ly
				if got := TileOf(x, y); got != tile0 {
					t.Fatalf("TileOf(%d, %d) = %d, want %d", x, y, got, tile0)
				}
				wb := WireBit(x, y)
				if wb >= 4096 || seen[wb] {
					t.Fatalf("WireBit(%d, %d) = %d: out of range or repeated", x, y, wb)
				}
				seen[wb] = true
				if bx, by := BoxOf(tile0, wb); bx != x || by != y {
					t.Fatalf("BoxOf(%d, %d) = (%d, %d), want (%d, %d)", tile0, wb, bx, by, x, y)
				}
			}
		}
	}
}

func TestParentIndexes(t *testing.T) {
	for _, tile := range []uint32{0, 1, 511, 512, 513, 1023, 1<<17 + 300, NumTiles - 1} {
		tx, ty := tile&511, tile>>9
		if got, want := l7Index(tile), (ty>>1)*256+tx>>1; got != want {
			t.Errorf("l7Index(%d) = %d, want %d", tile, got, want)
		}
		if got, want := l8Index(tile), (ty>>2)*128+tx>>2; got != want {
			t.Errorf("l8Index(%d) = %d, want %d", tile, got, want)
		}
		if got, want := l9Index(tile), (ty>>3)*64+tx>>3; got != want {
			t.Errorf("l9Index(%d) = %d, want %d", tile, got, want)
		}
	}
}

func TestSetIsIdempotent(t *testing.T) {
	g := newMemGrid(t)
	for _, p := range []Point{{0, 0}, {32767, 32767}, {0, 32767}, {32767, 0}, {16384, 16385}} {
		steps := []struct {
			v         bool
			prev      bool
			delta     int
			wantCount int64
		}{
			{true, false, 1, 1},
			{true, true, 0, 1},
			{true, true, 0, 1},
			{false, true, -1, 0},
			{false, false, 0, 0},
		}
		for i, s := range steps {
			prev, delta, err := g.Set(p.X, p.Y, s.v)
			if err != nil || prev != s.prev || delta != s.delta {
				t.Fatalf("%v step %d: Set(%v) = %v, %d, %v; want %v, %d, nil", p, i, s.v, prev, delta, err, s.prev, s.delta)
			}
			if g.Get(p.X, p.Y) != s.v || g.Count() != s.wantCount {
				t.Fatalf("%v step %d: Get = %v, Count = %d; want %v, %d", p, i, g.Get(p.X, p.Y), g.Count(), s.v, s.wantCount)
			}
			if r := g.Verify(); !r.OK() {
				t.Fatalf("%v step %d: drift %+v", p, i, r.Drift)
			}
		}
	}
}

func TestSetRejectsBoxesOutsideTheWorld(t *testing.T) {
	g := newMemGrid(t)
	for _, p := range []Point{{Side, 0}, {0, Side}, {65535, 65535}} {
		if _, _, err := g.Set(p.X, p.Y, true); !errors.Is(err, ErrOutOfRange) {
			t.Errorf("Set%v err = %v, want ErrOutOfRange", p, err)
		}
	}
	if g.Count() != 0 || !g.Verify().OK() {
		t.Fatal("an out-of-range Set changed the grid")
	}
}

func TestFrozenGridRefusesSets(t *testing.T) {
	g := newMemGrid(t)
	_, _, _ = g.Set(5, 5, true)
	g.Freeze()
	prev, delta, err := g.Set(5, 5, false)
	if !errors.Is(err, ErrFrozen) || !prev || delta != 0 || !g.Get(5, 5) {
		t.Fatalf("frozen Set = %v, %d, %v; box now %v", prev, delta, err, g.Get(5, 5))
	}
}

func TestSetMarksDirtyHeatAndClicks(t *testing.T) {
	g := newMemGrid(t)
	tile := TileOf(130, 70) // tile (2, 1) = 514
	_, _, _ = g.Set(130, 70, true)
	_, _, _ = g.Set(130, 70, true) // no-op: no mark, no heat
	_, _, _ = g.Set(131, 70, true)
	if got := g.SwapDirty(int(tile >> 6)); got != 1<<(tile&63) {
		t.Fatalf("dirty word = %#x, want %#x", got, uint64(1)<<(tile&63))
	}
	if got := g.SwapDirty(int(tile >> 6)); got != 0 {
		t.Fatalf("dirty word after swap = %#x, want 0", got)
	}
	if got := g.DrainHeat(tile); got != 2 {
		t.Fatalf("heat = %d, want 2", got)
	}
	if got := g.DrainHeat(tile); got != 0 {
		t.Fatalf("heat after drain = %d, want 0", got)
	}
	if got := g.Clicks(); got != 2 {
		t.Fatalf("clicks = %d, want 2", got)
	}
}

func TestSparksKeepTheNewestBoxes(t *testing.T) {
	g := newMemGrid(t)
	sp := g.Sparks()
	got, cur := sp.Since(0, 32, nil)
	if len(got) != 0 || cur != 0 {
		t.Fatalf("empty ring gave %v, %d", got, cur)
	}
	for i := range uint16(3) {
		_, _, _ = g.Set(i, 2*i, true)
	}
	got, cur = sp.Since(0, 32, nil)
	if want := []Point{{0, 0}, {1, 2}, {2, 4}}; len(got) != 3 || got[0] != want[0] || got[2] != want[2] || cur != 3 {
		t.Fatalf("Since = %v, %d; want %v, 3", got, cur, want)
	}
	for i := range uint16(2000) {
		_, _, _ = g.Set(i, 100, true)
	}
	got, cur = sp.Since(cur, 32, got[:0])
	if len(got) != 32 || got[31] != (Point{1999, 100}) || cur != 2003 {
		t.Fatalf("Since after overflow = %d entries ending %v, cursor %d", len(got), got[len(got)-1], cur)
	}
}

func TestBlockMasksPartitionAWord(t *testing.T) {
	for k := 1; k <= 2; k++ {
		var all uint64
		for _, m := range subMasks[k] {
			if all&m != 0 || bits.OnesCount64(m) != 1<<(2*k) {
				t.Fatalf("lod %d: mask %#x overlaps or has the wrong size", k, m)
			}
			all |= m
		}
		if all != ^uint64(0) {
			t.Fatalf("lod %d masks cover %#x", k, all)
		}
	}
}

func TestQuantize(t *testing.T) {
	for _, c := range []struct {
		n, capacity int
		want        uint8
	}{
		{0, 4, 0}, {3, 4, 3}, {64, 64, 64}, {0, 1 << 18, 0}, {1, 1 << 18, 1},
		{1 << 18, 1 << 18, 255}, {1 << 17, 1 << 18, 128}, {-3, 256, 0}, {300, 256, 255},
		{1, 1 << 30, 1},
	} {
		if got := Quantize(c.n, c.capacity); got != c.want {
			t.Errorf("Quantize(%d, %d) = %d, want %d", c.n, c.capacity, got, c.want)
		}
	}
}

// model is the naive reference: the set of checked boxes.
type model map[Point]bool

func (m model) set(p Point, v bool) (prev bool, delta int) {
	prev = m[p]
	switch {
	case v && !prev:
		m[p] = true
		return prev, 1
	case !v && prev:
		delete(m, p)
		return prev, -1
	}
	return prev, 0
}

// randomPoint draws mostly from a few hot regions, so ops collide, and
// sometimes from anywhere, edges and corners included.
func randomPoint(r *rand.Rand) Point {
	switch r.IntN(10) {
	case 0:
		return Point{uint16(r.IntN(Side)), uint16(r.IntN(Side))}
	case 1:
		edges := []uint16{0, 1, 63, 64, Side - 64, Side - 1}
		return Point{edges[r.IntN(len(edges))], edges[r.IntN(len(edges))]}
	}
	hot := [][2]int{{0, 0}, {16384 - 100, 16384 - 100}, {Side - 300, Side - 300}, {4096, 28000}}
	h := hot[r.IntN(len(hot))]
	return Point{uint16(h[0] + r.IntN(300)), uint16(h[1] + r.IntN(300))}
}

// checkAgainstModel compares the grid with m: the bits, the total, every
// tile count, the stored pyramid, and the density tiles that hold boxes of
// m at every LOD.
func checkAgainstModel(t *testing.T, g *Grid, m model) {
	t.Helper()
	if r := g.Verify(); !r.OK() || r.Checked != int64(len(m)) {
		t.Fatalf("Verify: checked %d (model %d), %d drifts %+v", r.Checked, len(m), r.Drifts, r.Drift)
	}
	if g.Count() != int64(len(m)) {
		t.Fatalf("Count = %d, model %d", g.Count(), len(m))
	}
	tiles := map[uint32]int{}
	for p := range m {
		if !g.Get(p.X, p.Y) {
			t.Fatalf("box %v is clear, model has it", p)
		}
		tiles[TileOf(p.X, p.Y)]++
	}
	for tile, n := range tiles {
		if got := g.TileCount(tile); got != n {
			t.Fatalf("TileCount(%d) = %d, model %d", tile, got, n)
		}
	}
	for lod := 1; lod <= MaxLOD; lod++ {
		want := map[[2]int]*[DensityCells]int{}
		for p := range m {
			cx, cy := int(p.X)>>lod, int(p.Y)>>lod
			k := [2]int{cx / TileSide, cy / TileSide}
			if want[k] == nil {
				want[k] = new([DensityCells]int)
			}
			want[k][(cy%TileSide)*TileSide+cx%TileSide]++
		}
		var got [DensityCells]uint8
		for k, cells := range want {
			if err := g.Density(lod, k[0], k[1], &got); err != nil {
				t.Fatal(err)
			}
			for i, n := range cells {
				if q := Quantize(n, CellCapacity(lod)); got[i] != q {
					t.Fatalf("lod %d tile %v cell %d = %d, want %d (count %d)", lod, k, i, got[i], q, n)
				}
			}
		}
	}
}

func TestSetMatchesANaiveModel(t *testing.T) {
	ops := 1_000_000
	if testing.Short() {
		ops = 50_000
	}
	g := newMemGrid(t)
	m := model{}
	r := rand.New(rand.NewPCG(1, 2))
	var total int64
	for i := range ops {
		p, v := randomPoint(r), r.IntN(3) != 0
		prev, delta, err := g.Set(p.X, p.Y, v)
		wprev, wdelta := m.set(p, v)
		if err != nil || prev != wprev || delta != wdelta {
			t.Fatalf("op %d Set(%v, %v) = %v, %d, %v; model %v, %d", i, p, v, prev, delta, err, wprev, wdelta)
		}
		total += int64(delta)
	}
	if total != int64(len(m)) {
		t.Fatalf("sum of deltas %d, model %d", total, len(m))
	}
	checkAgainstModel(t, g, m)
}

func TestDensityRejectsBadArguments(t *testing.T) {
	g := newMemGrid(t)
	var dst [DensityCells]uint8
	for _, c := range [][3]int{{0, 0, 0}, {10, 0, 0}, {9, 1, 0}, {1, 256, 0}, {3, -1, 0}} {
		if err := g.Density(c[0], c[1], c[2], &dst); err == nil {
			t.Errorf("Density%v: no error", c)
		}
	}
}

func FuzzSet(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0})
	f.Add([]byte{0xff, 0x7f, 0xff, 0x7f, 1, 0xff, 0xff, 0, 0, 1})
	f.Add([]byte{0x40, 0, 0x40, 0, 1, 0x3f, 0, 0x3f, 0, 1, 0x40, 0, 0x40, 0, 0})
	s, err := OpenMemory()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = s.Close() })
	g := s.Grid()
	f.Fuzz(func(t *testing.T, ops []byte) {
		m := model{}
		touched := map[uint32]bool{}
		for i := 0; i+5 <= len(ops); i += 5 {
			x := uint16(ops[i]) | uint16(ops[i+1])<<8
			y := uint16(ops[i+2]) | uint16(ops[i+3])<<8
			v := ops[i+4]&1 == 1
			prev, delta, err := g.Set(x, y, v)
			if !inWorld(x, y) {
				if !errors.Is(err, ErrOutOfRange) {
					t.Fatalf("Set(%d, %d) outside the world: err %v", x, y, err)
				}
				continue
			}
			wprev, wdelta := m.set(Point{x, y}, v)
			if err != nil || prev != wprev || delta != wdelta {
				t.Fatalf("Set(%d, %d, %v) = %v, %d, %v; model %v, %d", x, y, v, prev, delta, err, wprev, wdelta)
			}
			touched[TileOf(x, y)] = true
		}
		check := func(want int64) {
			for tile := range touched {
				if n := g.tilePopcount(tile); g.l6[tile].Load() != n {
					t.Fatalf("tile %d: L6 %d, bits %d", tile, g.l6[tile].Load(), n)
				}
				for _, lv := range []struct {
					parent, child []atomic.Int32
					side          int
					i             uint32
				}{
					{g.l7, g.l6, 256, l7Index(tile)}, {g.l8, g.l7, 128, l8Index(tile)}, {g.l9, g.l8, 64, l9Index(tile)},
				} {
					if got, want := lv.parent[lv.i].Load(), childSum(lv.child, lv.side, int(lv.i)); got != want {
						t.Fatalf("tile %d: parent counter %d (side %d) = %d, children sum %d", tile, lv.i, lv.side, got, want)
					}
				}
			}
			if g.root.Load() != want {
				t.Fatalf("root = %d, want %d", g.root.Load(), want)
			}
		}
		check(int64(len(m)))
		for p := range m {
			_, _, _ = g.Set(p.X, p.Y, false)
		}
		check(0)
	})
}
