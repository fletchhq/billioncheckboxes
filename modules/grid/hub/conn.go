package hub

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// frameKind says how the mailbox treats a frame.
type frameKind uint8

const (
	// kindData is batched and counts against the send budget.
	kindData frameKind = iota
	// kindSnapshot is a TILE for a new subscription: budgeted, but sent
	// without waiting to batch.
	kindSnapshot
	// kindControl (HELLO, ACK, PONG, NOTICE) is sent at once and never
	// dropped. Its rate is bounded by the client's own frames.
	kindControl
)

// noKey marks a frame that belongs to no tile.
const noKey = ^uint32(0)

type outFrame struct {
	b   []byte
	key uint32
}

// Conn is one WebSocket viewer. The reader goroutine owns the fields below
// "reader-owned"; the mailbox fields are guarded by mu.
type Conn struct {
	id   uint32
	h    *Hub
	ws   *websocket.Conn
	ip   *ipState
	mini atomic.Bool
	// exempt is true while the connection's address is on the exempt
	// list: no toggle limit, larger messages, a larger mailbox.
	exempt atomic.Bool

	mu          sync.Mutex
	queue       []outFrame
	queued      int
	urgent      bool
	lagging     bool
	lagSince    time.Time
	lagStarts   []time.Time
	resync      map[uint32]struct{}
	closeCode   websocket.StatusCode
	closeReason string

	signal     chan struct{}
	done       chan struct{}
	writerDone chan struct{}
	// writeStart is the UnixNano when the current write began, or 0.
	writeStart atomic.Int64
	finishing  atomic.Bool

	// reader-owned
	pol            *policy
	acks           []byte
	frames         []proto.ClientFrame
	slots          [2][]uint32
	subs           map[uint32]uint8
	toggles        bucket
	viewports      bucket
	strikes        bucket
	lastRateNotice time.Time
}

func newConn(h *Hub, ws *websocket.Conn, ip *ipState, id uint32) *Conn {
	c := &Conn{
		id: id, h: h, ws: ws, ip: ip,
		signal:     make(chan struct{}, 1),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
		frames:     make([]proto.ClientFrame, 0, proto.MaxClientFrames),
		subs:       map[uint32]uint8{},
	}
	c.syncPolicy()
	c.toggles.fill(c.pol.limits.ConnBurst)
	c.setReadLimit(c.exempt.Load())
	c.viewports.init(h.cfg.ViewportRate, h.cfg.ViewportRate)
	c.strikes.init(1, 10)
	return c
}

// push queues b for the connection. A data or snapshot frame that would
// take the mailbox over its budget is dropped; when it belongs to a tile,
// the tile is resent whole once the mailbox drains.
func (c *Conn) push(b []byte, key uint32, kind frameKind) {
	c.mu.Lock()
	if c.closeCode != 0 && kind != kindControl {
		c.mu.Unlock()
		return
	}
	if kind != kindControl {
		if _, stale := c.resync[key]; stale {
			c.mu.Unlock()
			return
		}
		if c.queued+len(b) > c.sendBudget() {
			evict := c.dropLocked(key)
			c.mu.Unlock()
			if evict {
				c.evict()
			}
			return
		}
	}
	c.queue = append(c.queue, outFrame{b, key})
	c.queued += len(b)
	if kind != kindData {
		c.urgent = true
	}
	c.mu.Unlock()
	c.wake()
}

// dropLocked records a dropped frame and reports whether the connection
// has now lagged too often to keep.
func (c *Conn) dropLocked(key uint32) bool {
	if key != noKey {
		if c.resync == nil {
			c.resync = map[uint32]struct{}{}
		}
		c.resync[key] = struct{}{}
	}
	if c.lagging {
		return false
	}
	now := time.Now()
	c.lagging, c.lagSince = true, now
	c.lagStarts = slices.DeleteFunc(c.lagStarts, func(t time.Time) bool { return now.Sub(t) > time.Minute })
	c.lagStarts = append(c.lagStarts, now)
	return len(c.lagStarts) > c.h.cfg.MaxLagEpisodes && !c.exempt.Load()
}

func (c *Conn) sendBudget() int {
	if c.exempt.Load() {
		return max(c.h.cfg.SendBudget, exemptSendBudget)
	}
	return c.h.cfg.SendBudget
}

// syncPolicy picks up a change to the limits or the exempt list. The
// reader calls it before each message it handles.
func (c *Conn) syncPolicy() {
	if p := c.h.policy.Load(); p != c.pol {
		c.pol = p
		ex := p.exempts(c.ip.prefix)
		if c.exempt.Swap(ex) != ex {
			c.setReadLimit(ex)
		}
	}
}

// setReadLimit sizes the largest message the connection may send. It is
// safe to call from any goroutine.
func (c *Conn) setReadLimit(exempt bool) {
	if c.ws != nil {
		n, _ := clientLimits(exempt)
		c.ws.SetReadLimit(int64(n))
	}
}

func (c *Conn) wake() {
	select {
	case c.signal <- struct{}{}:
	default:
	}
}

// finish closes the connection with code once the writer has sent what is
// queued, notice last. Eviction drops the queued data first. If the writer
// cannot finish within grace, the connection is cut without a handshake.
func (c *Conn) finish(code websocket.StatusCode, reason string, notice []byte, dropQueued bool, grace time.Duration) {
	if !c.finishing.CompareAndSwap(false, true) {
		return
	}
	c.mu.Lock()
	if dropQueued {
		c.queue, c.queued = c.queue[:0], 0
	}
	c.closeCode, c.closeReason = code, reason
	c.mu.Unlock()
	if notice != nil {
		c.push(notice, noKey, kindControl)
	}
	c.wake()
	go func() {
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-c.writerDone:
		case <-t.C:
			_ = c.ws.CloseNow()
		}
	}()
}

// evict closes a slow consumer with 1013.
func (c *Conn) evict() {
	if c.finishing.Load() {
		return
	}
	c.h.evictions.Add(1)
	notice := proto.AppendNotice(nil, proto.Notice{Code: proto.NoticeSlow, RetryAfterMs: 5000, Msg: "slow consumer"})
	c.finish(websocket.StatusTryAgainLater, "slow consumer", notice, true, 2*c.h.cfg.WriteStall)
}

// writeLoop sends the mailbox, one WebSocket message per drain.
func (c *Conn) writeLoop() {
	defer close(c.writerDone)
	var buf []byte
	for {
		select {
		case <-c.signal:
		case <-c.done:
			return
		}
		c.linger()
		for {
			var code websocket.StatusCode
			buf, code = c.drain(buf[:0])
			if len(buf) > 0 {
				c.writeStart.Store(time.Now().UnixNano())
				err := c.ws.Write(context.Background(), websocket.MessageBinary, buf)
				c.writeStart.Store(0)
				if err != nil {
					return
				}
				c.h.egress.Add(uint64(len(buf)))
				c.afterWrite()
				continue
			}
			if code != 0 {
				c.mu.Lock()
				reason := c.closeReason
				c.mu.Unlock()
				_ = c.ws.Close(code, reason)
				return
			}
			break
		}
	}
}

// linger waits up to 4 ms for more frames, unless an urgent one is queued.
func (c *Conn) linger() {
	t := time.NewTimer(c.h.cfg.Linger)
	defer t.Stop()
	for {
		c.mu.Lock()
		urgent := c.urgent || c.closeCode != 0
		c.mu.Unlock()
		if urgent {
			return
		}
		select {
		case <-t.C:
			return
		case <-c.signal:
		case <-c.done:
			return
		}
	}
}

// drain moves up to one message's worth of frames into buf. With the queue
// empty it returns the close code, if one is set.
func (c *Conn) drain(buf []byte) ([]byte, websocket.StatusCode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for n < len(c.queue) && (n == 0 || len(buf)+len(c.queue[n].b) <= proto.MaxServerMessage) {
		buf = append(buf, c.queue[n].b...)
		c.queued -= len(c.queue[n].b)
		n++
	}
	rest := copy(c.queue, c.queue[n:])
	clear(c.queue[rest:])
	c.queue = c.queue[:rest]
	if rest == 0 {
		c.urgent = false
	}
	if n == 0 {
		return buf, c.closeCode
	}
	return buf, 0
}

// afterWrite ends a lag once the mailbox is low, and asks for the tiles
// whose frames were dropped.
func (c *Conn) afterWrite() {
	c.mu.Lock()
	if !c.lagging || c.queued >= c.h.cfg.ResumeBelow || c.closeCode != 0 {
		c.mu.Unlock()
		return
	}
	c.lagging = false
	keys := make([]uint32, 0, len(c.resync))
	for k := range c.resync {
		keys = append(keys, k)
	}
	c.resync = nil
	c.mu.Unlock()
	c.h.request(c, cmdResync, keys)
}

// lagState reports, for the watchdog, how long the connection has lagged
// and how long its current write has run.
func (c *Conn) lagState(now time.Time) (lag, write time.Duration) {
	c.mu.Lock()
	if c.lagging {
		lag = now.Sub(c.lagSince)
	}
	c.mu.Unlock()
	if s := c.writeStart.Load(); s != 0 {
		write = now.Sub(time.Unix(0, s))
	}
	return lag, write
}

// readLoop reads client messages until the connection ends. A message that
// breaks the protocol closes it with 1003 or 1008.
func (c *Conn) readLoop(ctx context.Context) {
	for {
		rctx, cancel := context.WithTimeout(ctx, c.h.cfg.IdleTimeout)
		typ, msg, err := c.ws.Read(rctx)
		cancel()
		if err != nil {
			return
		}
		if typ != websocket.MessageBinary {
			c.finish(websocket.StatusUnsupportedData, "binary frames only", nil, true, time.Second)
			return
		}
		c.syncPolicy()
		maxBytes, maxFrames := clientLimits(c.exempt.Load())
		frames, err := proto.DecodeClientLimit(msg, c.frames[:0], maxBytes, maxFrames)
		if err != nil {
			c.finish(websocket.StatusPolicyViolation, err.Error(), nil, true, time.Second)
			return
		}
		c.frames = frames[:0]
		for _, f := range frames {
			if err := c.handle(f); err != nil {
				c.finish(websocket.StatusPolicyViolation, err.Error(), nil, true, time.Second)
				return
			}
		}
		c.flushAcks()
	}
}

var errViewportRate = errors.New("obc: viewport changes too fast")

func (c *Conn) handle(f proto.ClientFrame) error {
	now := time.Now()
	nowMs := c.h.nowMs(now)
	switch f.Op {
	case proto.OpPing:
		c.push(proto.AppendPong(nil, proto.Pong{T: f.Ping.T, ServerUnixMs: uint64(now.UnixMilli())}), noKey, kindControl)
	case proto.OpToggle:
		c.toggle(f.Toggle, now, nowMs)
	case proto.OpViewport, proto.OpResync:
		if !c.viewports.take(nowMs) {
			if !c.strikes.take(nowMs) {
				return errViewportRate
			}
			c.rateNotice(now)
			return nil
		}
		if f.Op == proto.OpViewport {
			c.viewport(f.Viewport)
			return nil
		}
		r := f.Resync
		if key := tileKey(r.LOD, r.TX, r.TY); c.subs[key] != 0 {
			c.h.request(c, cmdResync, []uint32{key})
		}
	}
	return nil
}

// limited spends a token from each limit that applies and reports whether
// one of them had none.
func (c *Conn) limited(nowMs uint32) bool {
	if c.exempt.Load() {
		return false
	}
	l := &c.pol.limits
	global := l.GlobalRate
	if l.GlobalOff {
		global = 0
	}
	return !c.toggles.takeLimit(nowMs, l.ConnRate, l.ConnBurst) ||
		!c.ip.toggles.takeLimit(nowMs, l.IPRate, l.IPBurst) ||
		!c.h.globalToggles.takeLimit(nowMs, global, l.GlobalBurst)
}

func (c *Conn) toggle(t proto.Toggle, now time.Time, nowMs uint32) {
	g := c.h.grid
	ack := proto.Ack{CSeq: t.CSeq}
	switch {
	case c.limited(nowMs):
		ack.Status, ack.Cur = proto.AckRateLimited, g.Get(t.X, t.Y)
		c.rateNotice(now)
	default:
		prev, d, err := g.Set(t.X, t.Y, t.V)
		switch {
		case errors.Is(err, engine.ErrFrozen):
			ack.Status, ack.Cur = proto.AckReadOnly, prev
		case err != nil:
			ack.Status, ack.Cur = proto.AckInvalid, false
		case d == 0:
			ack.Status, ack.Cur = proto.AckNoop, t.V
		default:
			ack.Status, ack.Cur = proto.AckApplied, t.V
			c.h.toggles.Add(1)
		}
	}
	c.acks = proto.AppendAck(c.acks, ack)
}

// flushAcks queues the ACKs of one client message as one frame batch.
func (c *Conn) flushAcks() {
	if len(c.acks) > 0 {
		c.push(c.acks, noKey, kindControl)
		c.acks = nil
	}
}

func (c *Conn) rateNotice(now time.Time) {
	if now.Sub(c.lastRateNotice) < time.Second {
		return
	}
	c.lastRateNotice = now
	c.push(proto.AppendNotice(nil, proto.Notice{Code: proto.NoticeRate, RetryAfterMs: 1000}), noKey, kindControl)
}

// viewport replaces a slot's tiles and subscribes to the difference.
func (c *Conn) viewport(v proto.Viewport) {
	limit := c.h.cfg.MaxTilesMain
	if v.Slot == proto.SlotMinimap {
		limit = c.h.cfg.MaxTilesMini
	}
	var keys []uint32
	if !v.Empty() {
		var clamped bool
		v, clamped = clampViewport(v, limit)
		if clamped {
			c.push(proto.AppendNotice(nil, proto.Notice{Code: proto.NoticeViewportCap, Msg: "viewport clamped"}), noKey, kindControl)
		}
		for y := v.Y0; y <= v.Y1; y++ {
			for x := v.X0; x <= v.X1; x++ {
				keys = append(keys, tileKey(v.LOD, x, y))
			}
		}
	}
	bit := uint8(1) << v.Slot
	var add, remove []uint32
	for _, k := range keys {
		if c.subs[k] == 0 {
			add = append(add, k)
		}
		c.subs[k] |= bit
	}
	for _, k := range c.slots[v.Slot] {
		if slices.Contains(keys, k) {
			continue
		}
		if c.subs[k] &^= bit; c.subs[k] == 0 {
			delete(c.subs, k)
			remove = append(remove, k)
		}
	}
	c.slots[v.Slot] = keys
	c.mini.Store(len(c.slots[proto.SlotMinimap]) > 0)
	c.h.request(c, cmdUnsubscribe, remove)
	c.h.request(c, cmdSubscribe, add)
}

// clampViewport shrinks v around its center until it holds at most limit
// tiles.
func clampViewport(v proto.Viewport, limit int) (proto.Viewport, bool) {
	clamped := false
	for int(v.X1-v.X0+1)*int(v.Y1-v.Y0+1) > limit {
		clamped = true
		if v.X1-v.X0 >= v.Y1-v.Y0 {
			if (v.X1-v.X0)%2 == 0 {
				v.X0++
			} else {
				v.X1--
			}
		} else {
			if (v.Y1-v.Y0)%2 == 0 {
				v.Y0++
			} else {
				v.Y1--
			}
		}
	}
	return v, clamped
}

// tileKey names tile (tx, ty) at lod. At lod 0 it is the engine's tile
// index.
func tileKey(lod uint8, tx, ty uint16) uint32 {
	return uint32(lod)<<18 | uint32(ty)<<9 | uint32(tx)
}

func splitKey(k uint32) (lod uint8, tx, ty uint16) {
	return uint8(k >> 18), uint16(k & 511), uint16(k >> 9 & 511)
}
