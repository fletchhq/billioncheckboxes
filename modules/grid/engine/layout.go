// Package engine holds the grid of One Billion Checkboxes: a 32,768 × 32,768
// bitset, the coarse count pyramid above it, and the memory-mapped file that
// persists both. It imports nothing from Fletch.
//
// The world is 512 × 512 tiles of 64 × 64 boxes. A tile is 64 words, and
// each uint64 word is one 8 × 8 block of boxes, so the count of an 8 × 8
// block is a single popcount.
package engine

import "math/bits"

const (
	// WorldBits is log2 of the world's side in boxes.
	WorldBits = 15
	// TileBits is log2 of a tile's side in boxes.
	TileBits = 6
	// Side is the world's side in boxes.
	Side = 1 << WorldBits
	// TileSide is a tile's side in boxes.
	TileSide = 1 << TileBits
	// TilesPerSide is the world's side in tiles.
	TilesPerSide = Side / TileSide
	// NumTiles is the number of tiles.
	NumTiles = TilesPerSide * TilesPerSide
	// WordsPerTile is the number of uint64 words in a tile.
	WordsPerTile = TileSide * TileSide / 64
	// NumWords is the number of uint64 words in the bitset.
	NumWords = NumTiles * WordsPerTile
	// Boxes is the number of boxes in the world.
	Boxes = Side * Side
	// MaxLOD is the coarsest level of detail: one density tile for the world.
	MaxLOD = 9
)

// Point is a box's coordinates.
type Point struct{ X, Y uint16 }

// locate returns the tile index, the global word index, and the bit mask of
// box (x, y), which must be inside the world.
func locate(x, y uint16) (tile, word uint32, mask uint64) {
	tx, ty := uint32(x)>>TileBits, uint32(y)>>TileBits
	lx, ly := uint32(x)&(TileSide-1), uint32(y)&(TileSide-1)
	tile = ty<<9 | tx
	w := (ly>>3)<<3 | lx>>3
	b := (ly&7)<<3 | lx&7
	return tile, tile<<6 | w, 1 << b
}

// TileOf returns the index of the tile that holds box (x, y): ty<<9 | tx.
func TileOf(x, y uint16) uint32 {
	t, _, _ := locate(x, y)
	return t
}

// WireBit returns the 12-bit index of box (x, y) inside its tile: the word
// (8 × 8 block) in bits 6–11 and the bit inside that word in bits 0–5.
func WireBit(x, y uint16) uint16 {
	_, w, mask := locate(x, y)
	return uint16(w&63)<<6 | uint16(bits.TrailingZeros64(mask))
}

// BoxOf is the inverse of TileOf and WireBit.
func BoxOf(tile uint32, wireBit uint16) (x, y uint16) {
	w, b := uint32(wireBit>>6)&63, uint32(wireBit)&63
	lx := (w&7)<<3 | b&7
	ly := (w>>3)<<3 | b>>3
	return uint16((tile&(TilesPerSide-1))<<TileBits | lx), uint16((tile>>9)<<TileBits | ly)
}

func inWorld(x, y uint16) bool { return x < Side && y < Side }

// Parent tile indexes at L7, L8, and L9, for a tile index t = ty<<9 | tx.
func l7Index(t uint32) uint32 { return (t>>10)<<8 | (t&511)>>1 }
func l8Index(t uint32) uint32 { return (t>>11)<<7 | (t&511)>>2 }
func l9Index(t uint32) uint32 { return (t>>12)<<6 | (t&511)>>3 }

// File layout of grid.obc. The bits and the counters are the grid's own
// memory: the engine works on the mapped file directly.
const (
	headerSize = 4096
	bitsOff    = headerSize
	bitsLen    = NumWords * 8
	ctrOff     = bitsOff + bitsLen

	l6Len   = NumTiles * 4
	l7Len   = NumTiles / 4 * 4
	l8Len   = NumTiles / 16 * 4
	l9Len   = NumTiles / 64 * 4
	rootLen = 8
	ctrLen  = l6Len + l7Len + l8Len + l9Len + rootLen

	l6Off   = ctrOff
	l7Off   = l6Off + l6Len
	l8Off   = l7Off + l7Len
	l9Off   = l8Off + l8Len
	rootOff = l9Off + l9Len

	// FileSize is the size of grid.obc in bytes.
	FileSize = ctrOff + ctrLen
	// BitsSize is the bitset's share of the mapped file, CountersSize the
	// pyramid's.
	BitsSize     = bitsLen
	CountersSize = ctrLen
)
