package loadtest

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

type endReason uint8

const (
	endDone endReason = iota
	endReconnect
	endDropped
)

// session is one connection of a viewer.
type session struct {
	r   *run
	p   profile
	ws  *websocket.Conn
	rng *rand.Rand

	mu      sync.Mutex
	tiles   map[uint32]*[proto.WordsPerTile]uint64
	sent    map[uint16]pending // by cseq
	byBox   map[uint32]pending // awaiting the box's change on the wire, by tile<<12 | wireBit
	cseq    uint16
	rtts    []time.Duration
	props   []time.Duration
	readErr chan error
}

type pending struct {
	key uint32
	v   bool
	at  time.Time
}

func (r *run) connect(ctx context.Context, i int, p profile, rng *rand.Rand) (*session, error) {
	xff := r.forwardedFor(i)
	u, err := r.ticket(ctx, xff)
	if err != nil {
		return nil, err
	}
	ws, err := dialWS(ctx, u, xff)
	if err != nil {
		return nil, err
	}
	s := &session{
		r: r, p: p, ws: ws, rng: rng,
		tiles:   map[uint32]*[proto.WordsPerTile]uint64{},
		sent:    map[uint16]pending{},
		byBox:   map[uint32]pending{},
		readErr: make(chan error, 1),
	}
	r.stats.open.Add(1)
	go s.read()
	return s, nil
}

func (s *session) close() {
	_ = s.ws.Close(websocket.StatusNormalClosure, "")
	s.r.stats.open.Add(-1)
	s.mu.Lock()
	s.r.stats.addLatencies(s.p, s.rtts, s.props)
	s.mu.Unlock()
}

func (s *session) send(frames ...proto.ClientFrame) error {
	var b []byte
	for _, f := range frames {
		b = proto.AppendClient(b, f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.ws.Write(ctx, websocket.MessageBinary, b)
}

// viewports for the profile, around an anchor that churn moves.
func (s *session) viewports(anchorX, anchorY uint16) []proto.ClientFrame {
	o := s.r.opts
	mini := proto.ClientFrame{Op: proto.OpViewport, Viewport: proto.Viewport{Slot: proto.SlotMinimap, LOD: 7, X1: 3, Y1: 3}}
	main := proto.Viewport{Slot: proto.SlotMain}
	switch s.p {
	case hot, abuser:
		// a 12 × 8 tile screen centered on the hot area
		cx, cy := o.HotTX+o.HotSide/2+anchorX%3, o.HotTY+o.HotSide/2+anchorY%3
		main.X0, main.Y0 = clampSub(cx, 6), clampSub(cy, 4)
		main.X1, main.Y1 = min(main.X0+11, 511), min(main.Y0+7, 511)
	case overview:
		main.LOD = 4
		side := proto.LODSide(4)
		main.X0, main.Y0 = anchorX%(side-8), anchorY%(side-6)
		main.X1, main.Y1 = main.X0+7, main.Y0+5
	default:
		main.X0, main.Y0 = anchorX%500, anchorY%500
		main.X1, main.Y1 = main.X0+5, main.Y0+3
	}
	return []proto.ClientFrame{{Op: proto.OpViewport, Viewport: main}, mini}
}

func clampSub(a, b uint16) uint16 {
	if a < b {
		return 0
	}
	return a - b
}

// drive runs the profile until end, a reconnect, or a server close.
func (s *session) drive(ctx context.Context, end time.Time) endReason {
	o := s.r.opts
	ax, ay := uint16(s.rng.IntN(512)), uint16(s.rng.IntN(512))
	if err := s.send(s.viewports(ax, ay)...); err != nil {
		return endDropped
	}
	var reconnect <-chan time.Time
	if o.Reconnect > 0 {
		reconnect = time.After(time.Duration(s.rng.ExpFloat64() * float64(o.Reconnect)))
	}
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	churn := time.NewTicker(o.Churn + time.Duration(s.rng.IntN(1000))*time.Millisecond)
	defer churn.Stop()
	var toggleC <-chan time.Time
	switch s.p {
	case hot:
		t := time.NewTicker(time.Duration(float64(time.Second) / o.ToggleRate))
		defer t.Stop()
		toggleC = t.C
	case abuser:
		t := time.NewTicker(time.Duration(float64(time.Second) / o.AbuseRate))
		defer t.Stop()
		toggleC = t.C
	}
	done := time.NewTimer(time.Until(end))
	defer done.Stop()
	for {
		select {
		case <-ctx.Done():
			return endDone
		case <-done.C:
			return endDone
		case err := <-s.readErr:
			if time.Now().Before(end) {
				s.r.stats.dropped.Add(1)
				s.r.stats.noteClose(websocket.CloseStatus(err))
			}
			return endDropped
		case <-reconnect:
			return endReconnect
		case <-ping.C:
			_ = s.send(proto.ClientFrame{Op: proto.OpPing, Ping: proto.Ping{T: uint32(time.Now().UnixMilli())}})
		case <-churn.C:
			if s.p == hot || s.p == overview {
				ax, ay = ax+1, ay+uint16(s.rng.IntN(2))
				_ = s.send(s.viewports(ax, ay)...)
				s.r.stats.churns.Add(1)
			}
		case <-toggleC:
			if f, ok := s.nextToggle(); ok {
				if err := s.send(f); err != nil {
					return endDropped
				}
				s.r.stats.togglesSent.Add(1)
			}
		}
	}
}

// nextToggle flips a random box of the hot area to the opposite of what
// the session last saw, and records it for the latency measurements.
func (s *session) nextToggle() (proto.ClientFrame, bool) {
	o := s.r.opts
	x := (o.HotTX+uint16(s.rng.IntN(int(o.HotSide))))<<proto.TileBits | uint16(s.rng.IntN(64))
	y := (o.HotTY+uint16(s.rng.IntN(int(o.HotSide))))<<proto.TileBits | uint16(s.rng.IntN(64))
	tile, wb := uint32(y>>6)<<9|uint32(x>>6), wireBit(x, y)
	s.mu.Lock()
	defer s.mu.Unlock()
	words, ok := s.tiles[tile]
	if !ok && s.p == hot {
		return proto.ClientFrame{}, false
	}
	v := true
	if ok {
		v = words[wb>>6]&(1<<(wb&63)) == 0
	}
	s.cseq++
	if s.p == hot {
		pd := pending{key: tile<<12 | uint32(wb), v: v, at: time.Now()}
		s.sent[s.cseq] = pd
		s.byBox[pd.key] = pd
	}
	return proto.ClientFrame{Op: proto.OpToggle, Toggle: proto.Toggle{X: x, Y: y, V: v, CSeq: s.cseq}}, true
}

func wireBit(x, y uint16) uint16 {
	lx, ly := x&63, y&63
	return ((ly>>3)<<3|lx>>3)<<6 | (ly&7)<<3 | lx&7
}

func (s *session) read() {
	for {
		_, msg, err := s.ws.Read(context.Background())
		if err != nil {
			s.readErr <- err
			return
		}
		now := time.Now()
		st := s.r.stats
		st.msgsIn.Add(1)
		st.bytesIn.Add(uint64(len(msg)))
		err = proto.DecodeServer(msg, func(f *proto.ServerFrame) error {
			st.frames[f.Op].Add(1)
			s.onFrame(f, now)
			return nil
		})
		if err != nil {
			st.noteError(err)
			s.readErr <- err
			return
		}
	}
}

func (s *session) onFrame(f *proto.ServerFrame, now time.Time) {
	st := s.r.stats
	switch f.Op {
	case proto.OpAck:
		st.acks[min(int(f.Ack.Status), len(st.acks)-1)].Add(1)
		if s.p == abuser && f.Ack.Status != proto.AckRateLimited {
			st.abuserPassed.Add(1)
		}
		s.mu.Lock()
		if pd, ok := s.sent[f.Ack.CSeq]; ok {
			delete(s.sent, f.Ack.CSeq)
			if now.After(s.r.measureFrom) {
				s.rtts = append(s.rtts, now.Sub(pd.at))
			}
			if f.Ack.Status != proto.AckApplied {
				delete(s.byBox, pd.key)
			}
		}
		s.mu.Unlock()
	case proto.OpTile:
		if f.Tile.LOD != 0 {
			return
		}
		t := uint32(f.Tile.TY)<<9 | uint32(f.Tile.TX)
		s.mu.Lock()
		words := s.tiles[t]
		if words == nil {
			words = new([proto.WordsPerTile]uint64)
			s.tiles[t] = words
		}
		f.Tile.Bits(words)
		for key, pd := range s.byBox {
			if key>>12 == t && (words[key>>6&63]&(1<<(key&63)) != 0) == pd.v {
				s.observe(key, pd, now)
			}
		}
		s.mu.Unlock()
	case proto.OpDelta:
		if f.Delta.LOD != 0 {
			return
		}
		t := uint32(f.Delta.TY)<<9 | uint32(f.Delta.TX)
		s.mu.Lock()
		if words := s.tiles[t]; words != nil {
			f.Delta.ApplyBits(words)
		}
		for i := 0; i < len(f.Delta.Entries); i += 2 {
			e := uint16(f.Delta.Entries[i]) | uint16(f.Delta.Entries[i+1])<<8
			key := t<<12 | uint32(e&0xfff)
			if pd, ok := s.byBox[key]; ok && pd.v == (e>>15 == 1) {
				s.observe(key, pd, now)
			}
		}
		s.mu.Unlock()
	}
}

// observe records the time from sending a toggle to seeing it on the wire.
func (s *session) observe(key uint32, pd pending, now time.Time) {
	delete(s.byBox, key)
	if pd.at.After(s.r.measureFrom) {
		s.props = append(s.props, now.Sub(pd.at))
	}
}
