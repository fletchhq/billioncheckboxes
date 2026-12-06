package engine

import (
	"math"
	"slices"
	"sync"
	"time"
)

// HeatHalfLife is how fast a tile's heat score decays.
const HeatHalfLife = 8 * time.Second

// Hotspot is a hot tile.
type Hotspot struct {
	Tile uint32
	// Score is the tile's decayed change count.
	Score float64
	// Rate estimates the tile's changes per second.
	Rate float64
}

type hotEntry struct {
	tile uint32
	// fwd is the score scaled by 2^((t − epoch)/HeatHalfLife) at the time
	// of each observation (forward decay), so entries compare without
	// decaying each one.
	fwd float64
}

// Hotspots is a decaying space-saving table of the hottest tiles. Each hub
// shard owns one and feeds it the heat it drains; an aggregator merges the
// tables with MergeTop. The mutex is only contended by that merge.
type Hotspots struct {
	mu       sync.Mutex
	capacity int
	epoch    time.Time
	entries  []hotEntry
}

// NewHotspots returns a table that tracks up to capacity tiles.
func NewHotspots(capacity int) *Hotspots {
	return &Hotspots{capacity: capacity, entries: make([]hotEntry, 0, capacity)}
}

// maxExponent bounds the forward-decay gain before the table is rescaled.
const maxExponent = 256

func (h *Hotspots) gain(now time.Time) float64 {
	if h.epoch.IsZero() {
		h.epoch = now
	}
	e := float64(now.Sub(h.epoch)) / float64(HeatHalfLife)
	if e > maxExponent {
		scale := math.Exp2(-e)
		for i := range h.entries {
			h.entries[i].fwd *= scale
		}
		h.epoch, e = now, 0
	}
	return math.Exp2(e)
}

// Observe adds n changes of tile at time now. A tile not in a full table
// replaces the coldest entry when n outweighs that entry's decayed score.
func (h *Hotspots) Observe(tile, n uint32, now time.Time) {
	if n == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	add := float64(n) * h.gain(now)
	coldest := -1
	for i := range h.entries {
		if h.entries[i].tile == tile {
			h.entries[i].fwd += add
			return
		}
		if coldest < 0 || h.entries[i].fwd < h.entries[coldest].fwd {
			coldest = i
		}
	}
	switch {
	case len(h.entries) < h.capacity:
		h.entries = append(h.entries, hotEntry{tile, add})
	case coldest >= 0 && add > h.entries[coldest].fwd:
		h.entries[coldest] = hotEntry{tile, add}
	}
}

// scores returns the decayed score of each entry at time now.
func (h *Hotspots) scores(now time.Time) map[uint32]float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.gain(now)
	out := make(map[uint32]float64, len(h.entries))
	for _, e := range h.entries {
		out[e.tile] = e.fwd / g
	}
	return out
}

// Top returns the k hottest tiles at time now, hottest first.
func (h *Hotspots) Top(k int, now time.Time) []Hotspot { return MergeTop(k, now, h) }

// MergeTop merges tables into the k hottest tiles at time now, hottest
// first. A tile in several tables sums its scores.
func MergeTop(k int, now time.Time, tables ...*Hotspots) []Hotspot {
	sum := map[uint32]float64{}
	for _, t := range tables {
		for tile, s := range t.scores(now) {
			sum[tile] += s
		}
	}
	out := make([]Hotspot, 0, len(sum))
	perSecond := math.Ln2 / HeatHalfLife.Seconds()
	for tile, s := range sum {
		out = append(out, Hotspot{Tile: tile, Score: s, Rate: s * perSecond})
	}
	slices.SortFunc(out, func(a, b Hotspot) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return int(a.Tile) - int(b.Tile)
	})
	return out[:min(k, len(out))]
}
