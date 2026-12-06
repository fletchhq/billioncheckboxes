package engine

import (
	"errors"
	"sync/atomic"
	"unsafe"
)

var (
	// ErrOutOfRange is returned for a box outside the world.
	ErrOutOfRange = errors.New("engine: box outside the world")
	// ErrFrozen is returned by Set once the grid is frozen.
	ErrFrozen = errors.New("engine: grid is read-only")
)

// clickShards spreads the click counter over cache lines.
const clickShards = 16

type paddedCounter struct {
	n atomic.Uint64
	_ [56]byte
}

// Grid is the bitset and its count pyramid. Its methods are safe for
// concurrent use. The bits and counters live in memory that the Store maps,
// outside the Go heap.
//
// Counters are exact whenever no Set is in flight. While Sets run, a
// counter may be off by the number of Sets in flight under it, so readers
// clamp it.
type Grid struct {
	bits []atomic.Uint64
	l6   []atomic.Int32
	l7   []atomic.Int32
	l8   []atomic.Int32
	l9   []atomic.Int32
	root *atomic.Int64

	frozen atomic.Bool
	dirty  []atomic.Uint64
	heat   []atomic.Uint32
	sparks Sparks
	clicks [clickShards]paddedCounter
}

// newGrid lays a Grid over mem, a mapping of FileSize bytes whose base is
// page-aligned.
func newGrid(mem []byte) *Grid {
	if len(mem) < FileSize {
		panic("engine: mapping smaller than the grid file")
	}
	return &Grid{
		bits:  atomicSlice[atomic.Uint64](mem, bitsOff, NumWords),
		l6:    atomicSlice[atomic.Int32](mem, l6Off, NumTiles),
		l7:    atomicSlice[atomic.Int32](mem, l7Off, NumTiles/4),
		l8:    atomicSlice[atomic.Int32](mem, l8Off, NumTiles/16),
		l9:    atomicSlice[atomic.Int32](mem, l9Off, NumTiles/64),
		root:  (*atomic.Int64)(unsafe.Pointer(&mem[rootOff])),
		dirty: make([]atomic.Uint64, NumTiles/64),
		heat:  make([]atomic.Uint32, NumTiles),
	}
}

func atomicSlice[T any](mem []byte, off, n int) []T {
	return unsafe.Slice((*T)(unsafe.Pointer(&mem[off])), n)
}

// Set sets box (x, y) to v. It is idempotent: setting a box to the value it
// already has changes nothing. It returns the box's previous value and the
// change to the checked count: +1, -1, or 0.
func (g *Grid) Set(x, y uint16, v bool) (prev bool, delta int, err error) {
	if !inWorld(x, y) {
		return false, 0, ErrOutOfRange
	}
	t, w, mask := locate(x, y)
	if g.frozen.Load() {
		return g.bits[w].Load()&mask != 0, 0, ErrFrozen
	}
	var old uint64
	if v {
		old = g.bits[w].Or(mask)
	} else {
		old = g.bits[w].And(^mask)
	}
	prev = old&mask != 0
	if prev == v {
		return prev, 0, nil
	}
	d := int32(1)
	if !v {
		d = -1
	}
	g.l6[t].Add(d)
	g.l7[l7Index(t)].Add(d)
	g.l8[l8Index(t)].Add(d)
	g.l9[l9Index(t)].Add(d)
	g.root.Add(int64(d))
	// The dirty mark must follow the bit write: a reader that swaps the
	// mark before reading the tile then sees this write, or sees the mark
	// on its next swap.
	g.dirty[t>>6].Or(1 << (t & 63))
	g.heat[t].Add(1)
	g.sparks.put(x, y)
	g.clicks[(t>>6)&(clickShards-1)].n.Add(1)
	return prev, int(d), nil
}

// Get reports whether box (x, y) is checked. It is false outside the world.
func (g *Grid) Get(x, y uint16) bool {
	if !inWorld(x, y) {
		return false
	}
	_, w, mask := locate(x, y)
	return g.bits[w].Load()&mask != 0
}

// LoadTile copies tile t's 64 words into dst. The copy is not an atomic
// snapshot of the tile; see SwapDirty for how readers catch later writes.
func (g *Grid) LoadTile(t uint32, dst *[WordsPerTile]uint64) {
	ws := g.bits[t<<6 : t<<6+WordsPerTile]
	for i := range ws {
		dst[i] = ws[i].Load()
	}
}

// Count is the number of checked boxes.
func (g *Grid) Count() int64 { return clamp(g.root.Load(), Boxes) }

// TileCount is the number of checked boxes in tile t.
func (g *Grid) TileCount(t uint32) int { return int(clamp(int64(g.l6[t].Load()), TileSide*TileSide)) }

// SwapDirty clears and returns word i of the dirty-tile bitmap: bit j set
// means tile 64*i+j changed since the last swap. Swap first, then read the
// tiles: a write the read misses marks the tile again.
func (g *Grid) SwapDirty(i int) uint64 { return g.dirty[i].Swap(0) }

// DirtyWords is the length of the dirty-tile bitmap in words.
const DirtyWords = NumTiles / 64

// DrainHeat returns and clears the number of real changes in tile t since
// the last drain.
func (g *Grid) DrainHeat(t uint32) uint32 {
	if g.heat[t].Load() == 0 {
		return 0
	}
	return g.heat[t].Swap(0)
}

// Clicks is the number of real changes since the grid was opened.
func (g *Grid) Clicks() uint64 {
	var n uint64
	for i := range g.clicks {
		n += g.clicks[i].n.Load()
	}
	return n
}

// Sparks is the ring of recently changed boxes.
func (g *Grid) Sparks() *Sparks { return &g.sparks }

// Freeze makes the grid read-only: Set returns ErrFrozen from then on.
func (g *Grid) Freeze() { g.frozen.Store(true) }

// Unfreeze makes the grid writable again.
func (g *Grid) Unfreeze() { g.frozen.Store(false) }

// Frozen reports whether the grid is read-only.
func (g *Grid) Frozen() bool { return g.frozen.Load() }

func clamp(n, hi int64) int64 {
	return min(max(n, 0), hi)
}
