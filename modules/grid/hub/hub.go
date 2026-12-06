// Package hub fans the grid out to WebSocket viewers over obc.v1. Sixteen
// shards each own a slice of the tiles. On every tick a shard takes its
// dirty tiles, diffs each against the copy its subscribers already have,
// encodes the change once, and queues it on every subscriber's mailbox. A
// macro goroutine does the same for density tiles, and broadcast loops send
// STATS, HOTSPOTS, and SPARKS.
package hub

import (
	"context"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// NumShards is the number of hub shards. Shard s owns the tiles of dirty
// words w ≡ s (mod NumShards).
const NumShards = 16

// Config sets the hub's rates and limits. Zero fields take the defaults
// documented on each.
type Config struct {
	// TickHz is the LOD 0 fanout rate. Default 20.
	TickHz int
	// MaxConns is the most open connections; more get 503. Default 15000.
	MaxConns int
	// SoftConns is the connection count above which the governor keeps the
	// tick at 10 Hz or below. Default 8000.
	SoftConns int
	// Governor lets the hub lower the tick rate under load and raise it
	// back when calm. Off, the rate stays at TickHz unless SetTickHz
	// changes it.
	Governor bool
	// MaxConnsPerIP is the most connections per IPv4 address or IPv6 /64;
	// more get 429. Default 8. Exempt addresses have no per-address cap.
	MaxConnsPerIP int
	// The toggle limits below are the defaults: SetLimits changes them
	// while the hub runs and ResetLimits restores them.
	//
	// ToggleRate and ToggleBurst limit each connection. Default 10/s, 20.
	ToggleRate, ToggleBurst int
	// IPToggleRate and IPToggleBurst limit each address prefix. Default
	// 20/s, 40.
	IPToggleRate, IPToggleBurst int
	// GlobalToggleRate and GlobalToggleBurst limit the whole server.
	// Default 20000/s, with a burst of one second's rate.
	GlobalToggleRate, GlobalToggleBurst int
	// ViewportRate limits VIEWPORT and RESYNC frames per connection, per
	// second. Default 20.
	ViewportRate int
	// MaxTilesMain and MaxTilesMini cap a viewport slot. Default 192, 16.
	MaxTilesMain, MaxTilesMini int
	// SendBudget is the most bytes a mailbox holds. Default 256 KiB.
	SendBudget int
	// ResumeBelow is the mailbox size under which a lagging connection
	// gets its dropped tiles resent. Default 64 KiB.
	ResumeBelow int
	// Linger is how long the writer waits to batch frames. Default 4 ms.
	Linger time.Duration
	// IdleTimeout closes a connection that sends nothing. Default 45 s.
	IdleTimeout time.Duration
	// WriteStall evicts a connection whose write has not finished in this
	// time. Default 5 s.
	WriteStall time.Duration
	// LagEvict evicts a connection that has lagged this long. Default 10 s.
	LagEvict time.Duration
	// MaxLagEpisodes evicts a connection that starts lagging more often
	// than this in a minute. Default 3.
	MaxLagEpisodes int
	// MaxShadows caps the LOD 0 tiles that keep a copy for diffing; tiles
	// beyond it are sent whole when they change. Default 131072 (64 MiB).
	MaxShadows int
	// OriginPatterns are the browser origins allowed besides the request's
	// own host, as websocket.AcceptOptions takes them.
	OriginPatterns []string
	// BuildID identifies the server build in HELLO.
	BuildID uint32
	// Logger defaults to slog.Default().
	Logger *slog.Logger
}

func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	defDur := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.TickHz, 20)
	def(&c.MaxConns, 15000)
	def(&c.SoftConns, 8000)
	def(&c.MaxConnsPerIP, 8)
	def(&c.ToggleRate, 10)
	def(&c.ToggleBurst, 20)
	def(&c.IPToggleRate, 20)
	def(&c.IPToggleBurst, 40)
	def(&c.GlobalToggleRate, 20000)
	def(&c.GlobalToggleBurst, c.GlobalToggleRate)
	def(&c.ViewportRate, 20)
	def(&c.MaxTilesMain, 192)
	def(&c.MaxTilesMini, 16)
	def(&c.SendBudget, 256<<10)
	def(&c.ResumeBelow, 64<<10)
	def(&c.MaxLagEpisodes, 3)
	def(&c.MaxShadows, 131072)
	defDur(&c.Linger, 4*time.Millisecond)
	defDur(&c.IdleTimeout, 45*time.Second)
	defDur(&c.WriteStall, 5*time.Second)
	defDur(&c.LagEvict, 10*time.Second)
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return c
}

// Hub serves /ws. Create it with New, call Start, and Shutdown it before
// closing the grid's store: the hub reads the grid until Shutdown returns.
type Hub struct {
	cfg  Config
	grid *engine.Grid
	log  *slog.Logger

	epoch   time.Time
	shards  [NumShards]*shard
	macro   *macro
	seq     atomic.Uint32
	tickNs  atomic.Int64
	ticks   tickRing
	viewers []atomic.Uint32
	// macroDirty marks the base tiles the shards saw change, for the macro
	// goroutine.
	macroDirty []atomic.Uint64

	connMu sync.RWMutex
	conns  map[uint32]*Conn
	nconns atomic.Int64
	peak   atomic.Int64
	nextID atomic.Uint32
	ips    *ipTable

	banMu sync.Mutex
	bans  map[netip.Prefix]time.Time
	gov   *governor

	defaults Limits
	policyMu sync.Mutex
	policy   atomic.Pointer[policy]

	globalToggles bucket
	toggles       atomic.Uint64
	egress        atomic.Uint64
	evictions     atomic.Uint64

	sampler *sampler
	stats   atomic.Pointer[GlobalStats]

	runCtx   context.Context
	stop     context.CancelFunc
	loops    sync.WaitGroup
	connWG   sync.WaitGroup
	closing  atomic.Bool
	shutOnce sync.Once
}

// New returns a hub over g.
func New(g *engine.Grid, cfg Config) *Hub {
	cfg = cfg.withDefaults()
	h := &Hub{
		cfg: cfg, grid: g, log: cfg.Logger,
		epoch:      time.Now(),
		viewers:    make([]atomic.Uint32, engine.NumTiles),
		macroDirty: make([]atomic.Uint64, engine.DirtyWords),
		conns:      map[uint32]*Conn{},
		ips:        newIPTable(),
		bans:       map[netip.Prefix]time.Time{},
	}
	if cfg.Governor {
		h.gov = newGovernor(cfg.TickHz, cfg.SoftConns)
	}
	def := Limits{
		ConnRate: cfg.ToggleRate, ConnBurst: cfg.ToggleBurst,
		IPRate: cfg.IPToggleRate, IPBurst: cfg.IPToggleBurst,
		GlobalRate: cfg.GlobalToggleRate, GlobalBurst: cfg.GlobalToggleBurst,
	}
	for _, v := range []*int{&def.ConnRate, &def.ConnBurst, &def.IPRate, &def.IPBurst, &def.GlobalRate, &def.GlobalBurst} {
		*v = min(*v, MaxLimit)
	}
	h.defaults = def
	h.policy.Store(&policy{limits: def})
	h.globalToggles.fill(def.GlobalBurst)
	h.SetTickHz(cfg.TickHz)
	for i := range h.shards {
		h.shards[i] = newShard(h, i)
	}
	h.macro = newMacro(h)
	h.sampler = newSampler(h)
	h.stats.Store(&GlobalStats{})
	return h
}

// SetTickHz changes the LOD 0 fanout rate from the next tick on, for a
// governor that trades latency for CPU under load.
func (h *Hub) SetTickHz(hz int) {
	h.tickNs.Store(int64(time.Second) / int64(max(hz, 1)))
}

func (h *Hub) tickHz() int { return int(int64(time.Second) / h.tickNs.Load()) }

func (h *Hub) nowMs(t time.Time) uint32 { return uint32(t.Sub(h.epoch).Milliseconds()) }

// Start starts the shards and the tick, macro, broadcast, and watchdog
// loops.
func (h *Hub) Start() {
	h.runCtx, h.stop = context.WithCancel(context.Background())
	ctx := h.runCtx
	for _, s := range h.shards {
		h.loops.Go(func() { s.run(ctx) })
	}
	h.loops.Go(func() { h.macro.run(ctx) })
	h.loops.Go(func() { h.tickLoop(ctx) })
	h.loops.Go(func() { h.every(ctx, time.Second, h.broadcastStats) })
	h.loops.Go(func() { h.sparksLoop(ctx) })
	h.loops.Go(func() { h.every(ctx, 250*time.Millisecond, h.watchdog) })
}

// Shutdown tells every viewer the server is restarting, closes their
// connections with 1001, and stops the hub. Connections still open after 2
// s, or when ctx ends, are cut. It returns once no hub goroutine can touch
// the grid.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.shutOnce.Do(func() {
		h.closing.Store(true)
		for _, c := range h.snapshotConns(nil) {
			notice := proto.AppendNotice(nil, proto.Notice{Code: proto.NoticeRestarting, RetryAfterMs: uint32(1000 + rand.IntN(2000)), Msg: "server restarting"})
			c.finish(websocket.StatusGoingAway, "server restarting", notice, true, 2*time.Second)
		}
		done := make(chan struct{})
		go func() { h.connWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			for _, c := range h.snapshotConns(nil) {
				_ = c.ws.CloseNow()
			}
			<-done
		}
		if h.stop != nil {
			h.stop()
		}
		h.loops.Wait()
	})
	return nil
}

// ServeHTTP upgrades a request to an obc.v1 connection after admission:
// the server-wide cap answers 503 and the per-address cap, which exempt
// addresses skip, 429. Put router.TrustedProxies, the upgrade rate limit,
// and the join-ticket check in front of it.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.closing.Load() || h.runCtx == nil {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "server restarting", http.StatusServiceUnavailable)
		return
	}
	prefix, ok := clientPrefix(r)
	if !ok {
		http.Error(w, "unknown client address", http.StatusBadRequest)
		return
	}
	if h.banned(prefix.Addr()) {
		http.Error(w, "this address is banned", http.StatusForbidden)
		return
	}
	if n := h.nconns.Add(1); n > int64(h.cfg.MaxConns) {
		h.nconns.Add(-1)
		w.Header().Set("Retry-After", strconv.Itoa(5+rand.IntN(10)))
		http.Error(w, "server full", http.StatusServiceUnavailable)
		return
	}
	defer h.nconns.Add(-1)
	pol := h.policy.Load()
	perIP := h.cfg.MaxConnsPerIP
	if pol.exempts(prefix) {
		perIP = math.MaxInt
	}
	ip, ok := h.ips.acquire(prefix, perIP, pol.limits.IPBurst)
	if !ok {
		w.Header().Set("Retry-After", "10")
		http.Error(w, "too many connections from your address", http.StatusTooManyRequests)
		return
	}
	defer h.ips.release(ip)
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:    []string{proto.Subprotocol},
		OriginPatterns:  h.cfg.OriginPatterns,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return
	}
	if ws.Subprotocol() != proto.Subprotocol {
		_ = ws.Close(websocket.StatusPolicyViolation, "subprotocol "+proto.Subprotocol+" required")
		return
	}
	h.connWG.Add(1)
	defer h.connWG.Done()
	h.serve(newConn(h, ws, ip, h.nextID.Add(1)))
}

func (h *Hub) serve(c *Conn) {
	h.connMu.Lock()
	h.conns[c.id] = c
	if n := int64(len(h.conns)); n > h.peak.Load() {
		h.peak.Store(n)
	}
	h.connMu.Unlock()
	rate, burst := c.pol.limits.Hello()
	if c.exempt.Load() {
		rate, burst = 0, 0
	}
	c.push(proto.AppendHello(nil, proto.Hello{
		TickHz: uint8(h.tickHz()), StatsHz: 1, ConnID: c.id,
		ToggleRate: rate, ToggleBurst: burst,
		MaxTilesMain: uint16(h.cfg.MaxTilesMain), MaxTilesMini: uint16(h.cfg.MaxTilesMini),
		ServerUnixMs: uint64(time.Now().UnixMilli()), BuildID: h.cfg.BuildID,
	}), noKey, kindControl)
	go c.writeLoop()

	c.readLoop(h.runCtx)

	if c.finishing.Load() {
		<-c.writerDone
	}
	close(c.done)
	<-c.writerDone
	_ = c.ws.CloseNow()
	keys := make([]uint32, 0, len(c.subs))
	for k := range c.subs {
		keys = append(keys, k)
	}
	h.request(c, cmdUnsubscribe, keys)
	h.connMu.Lock()
	delete(h.conns, c.id)
	h.connMu.Unlock()
}

// request sends a subscription command for keys to the goroutines that own
// them. When an owner's queue stays full for a second the connection is
// evicted: the hub never waits on a connection, but a connection may wait
// on the hub.
func (h *Hub) request(c *Conn, kind cmdKind, keys []uint32) {
	if len(keys) == 0 {
		return
	}
	var perShard [NumShards][]uint32
	var macroKeys []uint32
	for _, k := range keys {
		if lod, _, _ := splitKey(k); lod == 0 {
			s := shardOf(k)
			perShard[s] = append(perShard[s], k)
		} else {
			macroKeys = append(macroKeys, k)
		}
	}
	send := func(ch chan command, keys []uint32) {
		if len(keys) == 0 {
			return
		}
		cmd := command{kind: kind, c: c, keys: keys}
		select {
		case ch <- cmd:
			return
		default:
		}
		t := time.NewTimer(time.Second)
		defer t.Stop()
		select {
		case ch <- cmd:
		case <-t.C:
			if kind != cmdUnsubscribe {
				c.evict()
				return
			}
			ch <- cmd // an unsubscribe must land, or the shard keeps the conn
		}
	}
	for s, ks := range perShard {
		send(h.shards[s].cmds, ks)
	}
	send(h.macro.cmds, macroKeys)
}

func shardOf(tile uint32) int { return int(tile>>6) % NumShards }

func (h *Hub) snapshotConns(dst []*Conn) []*Conn {
	h.connMu.RLock()
	defer h.connMu.RUnlock()
	for _, c := range h.conns {
		dst = append(dst, c)
	}
	return dst
}

func (h *Hub) every(ctx context.Context, d time.Duration, fn func(time.Time)) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			fn(now)
		}
	}
}

// tickLoop runs the LOD 0 fanout: every tick, each shard processes its
// dirty tiles, and the tick ends when all sixteen have.
func (h *Hub) tickLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	next := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		seq := h.seq.Add(1)
		start := time.Now()
		h.ticks.begin(seq, start)
		for _, s := range h.shards {
			select {
			case s.tick <- seq:
			case <-ctx.Done():
				return
			}
		}
		for _, s := range h.shards {
			select {
			case <-s.done:
			case <-ctx.Done():
				return
			}
		}
		h.ticks.end(time.Since(start))
		next = next.Add(time.Duration(h.tickNs.Load()))
		if now := time.Now(); next.Before(now) {
			next = now
		}
		timer.Reset(time.Until(next))
	}
}

func (h *Hub) broadcastStats(now time.Time) {
	st := h.sampler.sample(now)
	h.stats.Store(&st)
	if h.gov != nil {
		if hz := h.gov.next(st.TickHz, st); hz != st.TickHz {
			h.SetTickHz(hz)
			h.log.Warn("grid: governor changed the tick rate", "from_hz", st.TickHz, "to_hz", hz,
				"tick_p99_ms", st.TickP99.Milliseconds(), "cpu", st.CPU, "viewers", st.Viewers)
		}
	}
	frame := proto.AppendStats(nil, st.Wire())
	spots := make([]proto.Hotspot, len(st.Hotspots))
	for i, s := range st.Hotspots {
		spots[i] = proto.Hotspot{TX: s.TX, TY: s.TY, HeatX16: uint16(min(s.Rate*16, 65535)), Viewers: uint16(min(s.Viewers, 65535))}
	}
	frame = proto.AppendHotspots(frame, spots)
	for _, c := range h.snapshotConns(nil) {
		c.push(frame, noKey, kindData)
	}
}

func (h *Hub) sparksLoop(ctx context.Context) {
	var cursor uint64
	var pts []engine.Point
	var sparks []proto.Spark
	h.every(ctx, 200*time.Millisecond, func(time.Time) {
		pts, cursor = h.grid.Sparks().Since(cursor, proto.MaxSparks, pts[:0])
		if len(pts) == 0 {
			return
		}
		sparks = sparks[:0]
		for _, p := range pts {
			sparks = append(sparks, proto.Spark{X: p.X, Y: p.Y})
		}
		h.sampler.setSparks(sparks)
		frame := proto.AppendSparks(nil, sparks)
		for _, c := range h.snapshotConns(nil) {
			if c.mini.Load() {
				c.push(frame, noKey, kindData)
			}
		}
	})
}

// watchdog evicts connections whose write has stalled or that have lagged
// too long.
func (h *Hub) watchdog(now time.Time) {
	for _, c := range h.snapshotConns(nil) {
		lag, write := c.lagState(now)
		if lag > h.cfg.LagEvict || write > h.cfg.WriteStall {
			c.evict()
		}
	}
}

// tickRing keeps the start time and duration of recent ticks.
type tickRing struct {
	mu     sync.Mutex
	starts [256]int64
	durs   [200]time.Duration
	n      int
}

func (r *tickRing) begin(seq uint32, t time.Time) {
	r.mu.Lock()
	r.starts[seq%uint32(len(r.starts))] = t.UnixNano()
	r.mu.Unlock()
}

func (r *tickRing) end(d time.Duration) {
	r.mu.Lock()
	r.durs[r.n%len(r.durs)] = d
	r.n++
	r.mu.Unlock()
}

// started is when tick seq began, if it is recent.
func (r *tickRing) started(seq uint32) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Unix(0, r.starts[seq%uint32(len(r.starts))])
}

// percentiles of the recent tick durations.
func (r *tickRing) percentiles() (p50, p99 time.Duration) {
	r.mu.Lock()
	d := slices.Clone(r.durs[:min(r.n, len(r.durs))])
	r.mu.Unlock()
	if len(d) == 0 {
		return 0, 0
	}
	slices.Sort(d)
	return d[len(d)/2], d[min(len(d)-1, len(d)*99/100)]
}
