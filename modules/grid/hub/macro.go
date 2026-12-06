package hub

import (
	"context"
	"math/bits"
	"slices"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// Macro rates: LOD 1–5 every round, LOD 6–9 every coarseEvery rounds.
const (
	macroRound  = 100 * time.Millisecond
	coarseEvery = 5
	coarseLOD   = 6
)

// densitySubs is one subscribed density tile and the copy its subscribers
// have.
type densitySubs struct {
	conns  []*Conn
	shadow [engine.DensityCells]uint8
}

// macro owns every density tile subscription (LOD 1–9). It learns which
// base tiles changed from the shards, through Hub.macroDirty.
type macro struct {
	h       *Hub
	cmds    chan command
	subs    map[uint32]*densitySubs
	pending map[uint32]struct{}
	round   int
	buf     [engine.DensityCells]uint8
}

func newMacro(h *Hub) *macro {
	return &macro{h: h, cmds: make(chan command, cmdQueue), subs: map[uint32]*densitySubs{}, pending: map[uint32]struct{}{}}
}

func (m *macro) run(ctx context.Context) {
	t := time.NewTicker(macroRound)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-m.cmds:
			m.apply(cmd)
		case <-t.C:
			m.round++
			m.collect()
			m.flush()
		}
	}
}

func (m *macro) apply(cmd command) {
	for _, k := range cmd.keys {
		ds := m.subs[k]
		switch cmd.kind {
		case cmdSubscribe:
			if ds == nil {
				ds = &densitySubs{}
				lod, dx, dy := splitKey(k)
				_ = m.h.grid.Density(int(lod), int(dx), int(dy), &ds.shadow)
				m.subs[k] = ds
			}
			ds.conns = append(ds.conns, cmd.c)
			m.snapshot(cmd.c, k, ds)
		case cmdUnsubscribe:
			if ds == nil {
				continue
			}
			if i := slices.Index(ds.conns, cmd.c); i >= 0 {
				ds.conns = slices.Delete(ds.conns, i, i+1)
			}
			if len(ds.conns) == 0 {
				delete(m.subs, k)
				delete(m.pending, k)
			}
		case cmdResync:
			if ds != nil && slices.Contains(ds.conns, cmd.c) {
				m.snapshot(cmd.c, k, ds)
			}
		}
	}
}

func (m *macro) snapshot(c *Conn, k uint32, ds *densitySubs) {
	lod, dx, dy := splitKey(k)
	c.push(proto.AppendDensity(nil, lod, dx, dy, m.h.seq.Load(), &ds.shadow), k, kindSnapshot)
}

// collect marks the subscribed density tiles above every changed base
// tile as pending.
func (m *macro) collect() {
	for w := range m.h.macroDirty {
		if m.h.macroDirty[w].Load() == 0 {
			continue
		}
		bitsSet := m.h.macroDirty[w].Swap(0)
		if len(m.subs) == 0 {
			continue
		}
		for ; bitsSet != 0; bitsSet &= bitsSet - 1 {
			t := uint32(w)<<6 | uint32(bits.TrailingZeros64(bitsSet))
			tx, ty := uint16(t&511), uint16(t>>9)
			for lod := uint8(1); lod <= engine.MaxLOD; lod++ {
				k := tileKey(lod, tx>>lod, ty>>lod)
				if _, ok := m.subs[k]; ok {
					m.pending[k] = struct{}{}
				}
			}
		}
	}
}

// flush recomputes the pending density tiles due this round and sends what
// changed.
func (m *macro) flush() {
	seq := m.h.seq.Load()
	for k := range m.pending {
		lod, dx, dy := splitKey(k)
		if lod >= coarseLOD && m.round%coarseEvery != 0 {
			continue
		}
		delete(m.pending, k)
		ds := m.subs[k]
		_ = m.h.grid.Density(int(lod), int(dx), int(dy), &m.buf)
		frame := proto.AppendDensityUpdate(nil, lod, dx, dy, seq, &m.buf, &ds.shadow)
		ds.shadow = m.buf
		if len(frame) == 0 {
			continue
		}
		for _, c := range ds.conns {
			c.push(frame, k, kindData)
		}
	}
}
