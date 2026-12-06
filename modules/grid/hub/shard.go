package hub

import (
	"context"
	"math/bits"
	"slices"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

type cmdKind uint8

const (
	cmdSubscribe cmdKind = iota
	cmdUnsubscribe
	cmdResync
)

// command changes a connection's subscriptions on the goroutine that owns
// the keys.
type command struct {
	kind cmdKind
	c    *Conn
	keys []uint32
}

const cmdQueue = 4096

// tileSubs is one subscribed LOD 0 tile. shadow is the tile as its
// subscribers have it; nil when the shard is out of shadows, and then the
// tile is sent whole whenever it changes.
type tileSubs struct {
	conns  []*Conn
	shadow *[engine.WordsPerTile]uint64
}

// shard owns the LOD 0 tiles of every dirty word w ≡ id (mod NumShards):
// their subscriptions, their shadows, and their hotspot table. Only its
// goroutine touches them.
type shard struct {
	id         int
	h          *Hub
	cmds       chan command
	tick       chan uint32
	done       chan struct{}
	tiles      map[uint32]*tileSubs
	shadows    int
	maxShadows int
	hot        *engine.Hotspots
	cur        [engine.WordsPerTile]uint64
}

func newShard(h *Hub, id int) *shard {
	return &shard{
		id: id, h: h,
		cmds:       make(chan command, cmdQueue),
		tick:       make(chan uint32, 1),
		done:       make(chan struct{}, 1),
		tiles:      map[uint32]*tileSubs{},
		maxShadows: h.cfg.MaxShadows / NumShards,
		hot:        engine.NewHotspots(64),
	}
}

func (s *shard) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-s.cmds:
			s.apply(cmd)
		case seq := <-s.tick:
			s.runTick(seq)
			s.done <- struct{}{}
		}
	}
}

func (s *shard) apply(cmd command) {
	for _, k := range cmd.keys {
		ts := s.tiles[k]
		switch cmd.kind {
		case cmdSubscribe:
			if ts == nil {
				ts = &tileSubs{}
				if s.shadows < s.maxShadows {
					ts.shadow = new([engine.WordsPerTile]uint64)
					s.h.grid.LoadTile(k, ts.shadow)
					s.shadows++
				}
				s.tiles[k] = ts
			}
			ts.conns = append(ts.conns, cmd.c)
			s.h.viewers[k].Add(1)
			s.snapshot(cmd.c, k, ts)
		case cmdUnsubscribe:
			if ts == nil {
				continue
			}
			i := slices.Index(ts.conns, cmd.c)
			if i < 0 {
				continue
			}
			last := len(ts.conns) - 1
			ts.conns[i], ts.conns[last] = ts.conns[last], nil
			ts.conns = ts.conns[:last]
			s.h.viewers[k].Add(^uint32(0))
			if len(ts.conns) == 0 {
				if ts.shadow != nil {
					s.shadows--
				}
				delete(s.tiles, k)
			}
		case cmdResync:
			if ts != nil && slices.Contains(ts.conns, cmd.c) {
				s.snapshot(cmd.c, k, ts)
			}
		}
	}
}

// snapshot sends tile k whole. With a shadow it sends the shadow, which is
// exactly what later deltas are computed against.
func (s *shard) snapshot(c *Conn, k uint32, ts *tileSubs) {
	words := ts.shadow
	if words == nil {
		s.h.grid.LoadTile(k, &s.cur)
		words = &s.cur
	}
	_, tx, ty := splitKey(k)
	c.push(proto.AppendTile(nil, tx, ty, s.h.seq.Load(), words), k, kindSnapshot)
}

// runTick sends every changed, subscribed tile of the shard. The dirty bit
// is swapped before the tile is read: a write the read misses sets the bit
// again and is sent next tick.
func (s *shard) runTick(seq uint32) {
	g := s.h.grid
	now := time.Now()
	for w := s.id; w < engine.DirtyWords; w += NumShards {
		m := g.SwapDirty(w)
		if m == 0 {
			continue
		}
		s.h.macroDirty[w].Or(m)
		for ; m != 0; m &= m - 1 {
			t := uint32(w)<<6 | uint32(bits.TrailingZeros64(m))
			if n := g.DrainHeat(t); n > 0 {
				s.hot.Observe(t, n, now)
			}
			ts := s.tiles[t]
			if ts == nil {
				continue
			}
			_, tx, ty := splitKey(t)
			g.LoadTile(t, &s.cur)
			var frame []byte
			if ts.shadow != nil {
				frame = proto.AppendTileUpdate(nil, tx, ty, seq, &s.cur, ts.shadow)
				*ts.shadow = s.cur
			} else {
				frame = proto.AppendTile(nil, tx, ty, seq, &s.cur)
			}
			if len(frame) == 0 {
				continue
			}
			for _, c := range ts.conns {
				c.push(frame, t, kindData)
			}
		}
	}
}
