package engine

import (
	"fmt"
	"math/bits"
	"sync/atomic"
)

// DensityCells is the number of cells in a density tile: 64 × 64, row-major.
const DensityCells = TileSide * TileSide

// subMasks[k][j*(8>>k)+i] selects the 2^k × 2^k sub-block (i, j) of an
// 8 × 8 word, for k = 1 and 2.
var subMasks = [3][]uint64{1: blockMasks(1), 2: blockMasks(2)}

func blockMasks(k int) []uint64 {
	s := 1 << k
	per := 8 / s
	out := make([]uint64, per*per)
	for j := range per {
		for i := range per {
			var m uint64
			for r := j * s; r < j*s+s; r++ {
				m |= uint64(1<<s-1) << (8*r + s*i)
			}
			out[j*per+i] = m
		}
	}
	return out
}

// DensityTiles is the side, in density tiles, of the world at lod.
func DensityTiles(lod int) int { return TilesPerSide >> lod }

// CellCapacity is the number of boxes one cell covers at lod: 4^lod.
func CellCapacity(lod int) int { return 1 << (2 * lod) }

// Density fills dst with the quantized density of each cell of density tile
// (dx, dy) at lod 1–9. A density tile is 64 × 64 cells; a cell at lod k
// covers 2^k × 2^k boxes. Levels 1–5 are counted from the bits, 6–9 read the
// stored counters.
func (g *Grid) Density(lod, dx, dy int, dst *[DensityCells]uint8) error {
	if lod < 1 || lod > MaxLOD {
		return fmt.Errorf("engine: lod %d outside 1–%d", lod, MaxLOD)
	}
	if n := DensityTiles(lod); dx < 0 || dy < 0 || dx >= n || dy >= n {
		return fmt.Errorf("engine: density tile (%d, %d) outside the %d × %d grid of lod %d", dx, dy, n, n, lod)
	}
	capacity := CellCapacity(lod)
	if lod >= 6 {
		level := [][]atomic.Int32{6: g.l6, 7: g.l7, 8: g.l8, 9: g.l9}[lod]
		side := Side >> lod
		for row := range TileSide {
			base := (dy*TileSide+row)*side + dx*TileSide
			for col := range TileSide {
				dst[row*TileSide+col] = Quantize(int(level[base+col].Load()), capacity)
			}
		}
		return nil
	}
	s := 1 << lod
	for row := range TileSide {
		y0 := (dy*TileSide + row) << lod
		for col := range TileSide {
			x0 := (dx*TileSide + col) << lod
			var n int
			if lod < 3 {
				_, w, _ := locate(uint16(x0), uint16(y0))
				per := 8 >> lod
				sub := ((y0&7)>>lod)*per + (x0&7)>>lod
				n = bits.OnesCount64(g.bits[w].Load() & subMasks[lod][sub])
			} else {
				for y := y0; y < y0+s; y += 8 {
					for x := x0; x < x0+s; x += 8 {
						_, w, _ := locate(uint16(x), uint16(y))
						n += bits.OnesCount64(g.bits[w].Load())
					}
				}
			}
			dst[row*TileSide+col] = Quantize(n, capacity)
		}
	}
	return nil
}

// Quantize maps a count n of capacity boxes to a byte. It is exact when
// capacity ≤ 255, and otherwise never maps a nonzero count to 0, so a single
// checked box shows at every zoom. n is clamped to [0, capacity].
func Quantize(n, capacity int) uint8 {
	n = min(max(n, 0), capacity)
	switch {
	case n == 0:
		return 0
	case capacity <= 255:
		return uint8(n)
	}
	return uint8(max(1, (n*255+capacity-1)/capacity))
}
