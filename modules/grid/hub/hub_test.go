//go:build unix

package hub

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

type testServer struct {
	h   *Hub
	g   *engine.Grid
	url string
}

func startHub(t *testing.T, cfg Config) *testServer {
	t.Helper()
	store, err := engine.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := New(store.Grid(), cfg)
	h.Start()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	return &testServer{h: h, g: store.Grid(), url: "ws" + strings.TrimPrefix(srv.URL, "http")}
}

// received is a server frame with its arrival time. Its slices alias a
// message that is never reused.
type received struct {
	f  proto.ServerFrame
	at time.Time
}

type client struct {
	t      testing.TB
	ws     *websocket.Conn
	frames chan received
	closed chan error
}

func dial(t testing.TB, url string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(context.Background(), url, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}, HTTPHeader: hdr})
}

// connect dials and starts reading.
func connect(t testing.TB, url string) *client {
	t.Helper()
	ws, _, err := dial(t, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(proto.MaxServerMessage)
	c := &client{t: t, ws: ws, frames: make(chan received, 256), closed: make(chan error, 1)}
	t.Cleanup(func() { _ = ws.CloseNow() })
	c.startReading()
	return c
}

// connectSlow dials a client that does not read and has a 16 KiB receive
// buffer, a small TCP window like a phone's on a poor link, so its socket
// fills within a second however fast the test produces changes.
func connectSlow(t testing.TB, url string) *client {
	t.Helper()
	dialer := &net.Dialer{Control: func(_, _ string, rc syscall.RawConn) error {
		var err error
		_ = rc.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 16<<10) })
		return err
	}}
	hc := &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext}}
	ws, _, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}, HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(proto.MaxServerMessage)
	t.Cleanup(func() { _ = ws.CloseNow() })
	return &client{t: t, ws: ws, frames: make(chan received, 256), closed: make(chan error, 1)}
}

func (c *client) startReading() {
	go func() {
		for {
			_, msg, err := c.ws.Read(context.Background())
			if err != nil {
				c.closed <- err
				return
			}
			now := time.Now()
			err = proto.DecodeServer(msg, func(f *proto.ServerFrame) error {
				c.frames <- received{*f, now}
				return nil
			})
			if err != nil {
				c.closed <- err
				return
			}
		}
	}()
}

func (c *client) send(frames ...proto.ClientFrame) {
	c.t.Helper()
	var b []byte
	for _, f := range frames {
		b = proto.AppendClient(b, f)
	}
	if err := c.ws.Write(context.Background(), websocket.MessageBinary, b); err != nil {
		c.t.Fatal(err)
	}
}

// await returns the first frame for which match is true.
func (c *client) await(d time.Duration, what string, match func(*proto.ServerFrame) bool) received {
	c.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case r := <-c.frames:
			if match(&r.f) {
				return r
			}
		case err := <-c.closed:
			c.t.Fatalf("closed while waiting for %s: %v", what, err)
		case <-deadline:
			c.t.Fatalf("no %s within %v", what, d)
		}
	}
}

// awaitAll waits until every matcher has matched some frame, in any order.
func (c *client) awaitAll(d time.Duration, want map[string]func(*proto.ServerFrame) bool) {
	c.t.Helper()
	deadline := time.After(d)
	for len(want) > 0 {
		select {
		case r := <-c.frames:
			for name, match := range want {
				if match(&r.f) {
					delete(want, name)
				}
			}
		case err := <-c.closed:
			c.t.Fatalf("closed while waiting for %d frames: %v", len(want), err)
		case <-deadline:
			c.t.Fatalf("not received within %v: %v", d, slices.Collect(maps.Keys(want)))
		}
	}
}

// awaitClose returns the close status the connection ends with.
func (c *client) awaitClose(d time.Duration) websocket.StatusCode {
	c.t.Helper()
	select {
	case err := <-c.closed:
		return websocket.CloseStatus(err)
	case <-time.After(d):
		c.t.Fatalf("connection still open after %v", d)
	}
	return 0
}

func viewport(slot, lod uint8, x0, y0, x1, y1 uint16) proto.ClientFrame {
	return proto.ClientFrame{Op: proto.OpViewport, Viewport: proto.Viewport{Slot: slot, LOD: lod, X0: x0, Y0: y0, X1: x1, Y1: y1}}
}

func toggle(x, y uint16, v bool, cseq uint16) proto.ClientFrame {
	return proto.ClientFrame{Op: proto.OpToggle, Toggle: proto.Toggle{X: x, Y: y, V: v, CSeq: cseq}}
}

func isTile(tx, ty uint16) func(*proto.ServerFrame) bool {
	return func(f *proto.ServerFrame) bool {
		return f.Op == proto.OpTile && f.Tile.LOD == 0 && f.Tile.TX == tx && f.Tile.TY == ty
	}
}

// hasBit matches a TILE or DELTA of the base tile of (x, y) that shows the
// box with value v.
func hasBit(x, y uint16, v bool) func(*proto.ServerFrame) bool {
	t := engine.TileOf(x, y)
	tx, ty, wb := uint16(t&511), uint16(t>>9), engine.WireBit(x, y)
	return func(f *proto.ServerFrame) bool {
		var words [proto.WordsPerTile]uint64
		switch {
		case f.Op == proto.OpTile && f.Tile.LOD == 0 && f.Tile.TX == tx && f.Tile.TY == ty:
			f.Tile.Bits(&words)
			return (words[wb>>6]>>(wb&63)&1 == 1) == v
		case f.Op == proto.OpDelta && f.Delta.LOD == 0 && f.Delta.TX == tx && f.Delta.TY == ty:
			for i := 0; i < len(f.Delta.Entries); i += 2 {
				e := uint16(f.Delta.Entries[i]) | uint16(f.Delta.Entries[i+1])<<8
				if e&0xfff == wb && (e>>15 == 1) == v {
					return true
				}
			}
		}
		return false
	}
}

func TestToggleReachesAnotherViewerWithinTwoTicks(t *testing.T) {
	s := startHub(t, Config{})
	a, b := connect(t, s.url), connect(t, s.url)
	for _, c := range []*client{a, b} {
		c.await(time.Second, "HELLO", func(f *proto.ServerFrame) bool { return f.Op == proto.OpHello && f.Hello.TickHz == 20 })
		c.send(viewport(0, 0, 1, 1, 2, 2))
		c.await(time.Second, "snapshot", isTile(1, 1))
	}
	const x, y = 100, 100
	before := s.h.seq.Load()
	a.send(toggle(x, y, true, 7))
	ack := a.await(time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck })
	if ack.f.Ack.CSeq != 7 || ack.f.Ack.Status != proto.AckApplied || !ack.f.Ack.Cur {
		t.Fatalf("ACK = %+v", ack.f.Ack)
	}
	got := b.await(time.Second, "the toggle on B", hasBit(x, y, true))
	if got.f.Op != proto.OpDelta {
		t.Fatalf("B got %#x, want a DELTA", got.f.Op)
	}
	if ticks := got.f.Delta.Seq - before; ticks > 2 {
		t.Fatalf("B saw the toggle %d ticks later, want at most 2", ticks)
	}
	if !s.g.Get(x, y) {
		t.Fatal("the grid does not have the toggle")
	}
}

func TestSlowConsumerIsEvictedWithoutHurtingHealthyViewers(t *testing.T) {
	healthy := 500
	if raceEnabled {
		healthy = 100
	}
	s := startHub(t, Config{MaxConnsPerIP: healthy + 1})

	slow := connectSlow(t, s.url)
	slow.send(viewport(0, 0, 0, 0, 15, 11))

	var lags []time.Duration
	var lagMu sync.Mutex
	var viewers []*client
	for i := range healthy {
		c := connect(t, s.url)
		x := uint16(i % 16)
		c.send(viewport(0, 0, x, 0, x, 0))
		viewers = append(viewers, c)
	}
	// Cleanups run last-in first-out: these stop the test's goroutines
	// before startHub's cleanups shut the hub and unmap the grid, even when
	// an assertion fails.
	measuring := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(func() { close(measuring); wg.Wait() })
	for _, c := range viewers {
		wg.Go(func() {
			for {
				select {
				case r := <-c.frames:
					if r.f.Op != proto.OpDelta && r.f.Op != proto.OpTile || r.f.Tile.LOD != 0 && r.f.Delta.LOD != 0 {
						continue
					}
					seq := r.f.Delta.Seq
					if r.f.Op == proto.OpTile {
						seq = r.f.Tile.Seq
					}
					lag := r.at.Sub(s.h.ticks.started(seq))
					lagMu.Lock()
					lags = append(lags, lag)
					lagMu.Unlock()
				case err := <-c.closed:
					t.Errorf("a healthy viewer was closed: %v", err)
					return
				case <-measuring:
					return
				}
			}
		})
	}

	stopStorm := make(chan struct{})
	var stormWG sync.WaitGroup
	t.Cleanup(func() { close(stopStorm); stormWG.Wait() })
	stormWG.Go(func() {
		for i := uint32(0); ; i++ {
			select {
			case <-stopStorm:
				return
			default:
			}
			for range 256 {
				i = i*1664525 + 1013904223
				_, _, _ = s.g.Set(uint16(i>>8)%1024, uint16(i>>20)%768, i&1 == 1)
			}
			time.Sleep(200 * time.Microsecond)
		}
	})

	start := time.Now()
	for s.h.evictions.Load() == 0 {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the slow consumer was not evicted within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	evictedAfter := time.Since(start)
	slow.startReading()
	sawNotice := false
	for !sawNotice {
		select {
		case r := <-slow.frames:
			sawNotice = r.f.Op == proto.OpNotice && r.f.Notice.Code == proto.NoticeSlow
		case err := <-slow.closed:
			if code := websocket.CloseStatus(err); code != websocket.StatusTryAgainLater {
				t.Fatalf("the slow consumer closed with %v (%v), want 1013", code, err)
			}
			t.Fatal("closed with 1013 before the SLOW notice")
		case <-time.After(15 * time.Second):
			t.Fatal("the slow consumer got no SLOW notice")
		}
	}
	if code := slow.awaitClose(15 * time.Second); code != websocket.StatusTryAgainLater {
		t.Fatalf("the slow consumer closed with %v, want 1013", code)
	}
	time.Sleep(200 * time.Millisecond)
	lagMu.Lock()
	defer lagMu.Unlock()
	slices.Sort(lags)
	if len(lags) < healthy {
		t.Fatalf("only %d frames reached %d healthy viewers", len(lags), healthy)
	}
	p50, p99 := lags[len(lags)/2], lags[len(lags)*99/100]
	t.Logf("evicted after %v; %d healthy viewers, %d frames, tick lag p50 %v p99 %v; evictions %d",
		evictedAfter.Round(time.Millisecond), healthy, len(lags), p50, p99, s.h.evictions.Load())
	if p99 >= 60*time.Millisecond {
		t.Fatalf("healthy tick lag p99 %v, want under 60ms", p99)
	}
	if n := s.h.evictions.Load(); n != 1 {
		t.Fatalf("%d evictions, want only the slow consumer", n)
	}
}

func TestReconnectGetsAFreshSnapshot(t *testing.T) {
	s := startHub(t, Config{})
	a := connect(t, s.url)
	a.send(viewport(0, 0, 3, 3, 3, 3))
	a.await(time.Second, "snapshot", hasBit(200, 200, false))
	_ = a.ws.Close(websocket.StatusNormalClosure, "")
	_, _, _ = s.g.Set(200, 200, true)
	_, _, _ = s.g.Set(201, 200, true)
	b := connect(t, s.url)
	b.send(viewport(0, 0, 3, 3, 3, 3))
	r := b.await(time.Second, "snapshot", isTile(3, 3))
	var w [proto.WordsPerTile]uint64
	r.f.Tile.Bits(&w)
	n := 0
	for _, word := range w {
		for ; word != 0; word &= word - 1 {
			n++
		}
	}
	if !hasBit(200, 200, true)(&r.f) || !hasBit(201, 200, true)(&r.f) || n != 2 {
		t.Fatalf("snapshot after reconnect has %d boxes, want the 2 set while away", n)
	}
	b.send(proto.ClientFrame{Op: proto.OpResync, Resync: proto.Resync{TX: 3, TY: 3}})
	b.await(time.Second, "resynced tile", isTile(3, 3))
}

func burst(n int) []proto.ClientFrame {
	var frames []proto.ClientFrame
	for i := range n {
		frames = append(frames, toggle(uint16(i), 0, true, uint16(i)))
	}
	return frames
}

// acks sends n toggles in messages of at most MaxClientFrames and counts
// the ACKs that were not rate limited, and the RATE notices among them.
func (c *client) acks(n int) (passed, limited, notices int) {
	c.t.Helper()
	frames := burst(n)
	for len(frames) > 0 {
		k := min(len(frames), proto.MaxClientFrames)
		c.send(frames[:k]...)
		frames = frames[k:]
	}
	for passed+limited < n {
		r := c.await(time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck || f.Op == proto.OpNotice })
		switch {
		case r.f.Op == proto.OpNotice && r.f.Notice.Code == proto.NoticeRate:
			notices++
		case r.f.Op == proto.OpNotice:
		case r.f.Ack.Status == proto.AckRateLimited:
			limited++
		default:
			passed++
		}
	}
	return passed, limited, notices
}

func TestToggleRateLimits(t *testing.T) {
	t.Run("per connection", func(t *testing.T) {
		s := startHub(t, Config{})
		c := connect(t, s.url)
		if passed, limited, notices := c.acks(32); passed < 20 || passed > 21 || limited < 11 || notices != 1 {
			t.Fatalf("%d passed, %d limited, %d RATE notices: want the burst of 20 through, the rest limited, one notice", passed, limited, notices)
		}
	})
	t.Run("per address", func(t *testing.T) {
		s := startHub(t, Config{ToggleBurst: 40, IPToggleBurst: 40})
		a, b := connect(t, s.url), connect(t, s.url)
		if passed, _, _ := a.acks(30); passed != 30 {
			t.Fatalf("first connection: %d of 30 passed", passed)
		}
		if passed, _, _ := b.acks(30); passed < 10 || passed > 12 {
			t.Fatalf("second connection: %d passed, want the address's 10 remaining", passed)
		}
	})
	t.Run("server wide", func(t *testing.T) {
		s := startHub(t, Config{GlobalToggleRate: 5})
		if passed, _, _ := connect(t, s.url).acks(16); passed < 5 || passed > 6 {
			t.Fatalf("%d passed, want the server's 5", passed)
		}
	})
}

func TestAdmissionLimits(t *testing.T) {
	s := startHub(t, Config{MaxConnsPerIP: 2, MaxConns: 3})
	connect(t, s.url)
	connect(t, s.url)
	if _, resp, err := dial(t, s.url, nil); err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third connection from one address: %v %v, want 429", resp, err)
	}
	// Other addresses through a trusted proxy count separately, up to the
	// server's cap.
	srv := httptest.NewServer(trustLoopback(s.h))
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	if ws, _, err := dial(t, url, http.Header{"X-Forwarded-For": {"203.0.113.9"}}); err != nil {
		t.Fatal(err)
	} else {
		t.Cleanup(func() { _ = ws.CloseNow() })
	}
	_, resp, err := dial(t, url, http.Header{"X-Forwarded-For": {"203.0.113.10"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("connection over the server cap: %v %v, want 503 with Retry-After", resp, err)
	}
}

// trustLoopback stands in for router.TrustedProxies with the test's
// loopback peer as the proxy.
func trustLoopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := r.Header.Get("X-Forwarded-For"); ip != "" {
			r.RemoteAddr = ip + ":1"
		}
		next.ServeHTTP(w, r)
	})
}

func TestMalformedClientMessagesClose(t *testing.T) {
	s := startHub(t, Config{})
	var vectors struct {
		Vectors []struct{ Name, Hex, Error string }
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "proto", "client_invalid.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			msg, _ := hex.DecodeString(v.Hex)
			c := connect(t, s.url)
			if err := c.ws.Write(context.Background(), websocket.MessageBinary, msg); err != nil {
				t.Fatal(err)
			}
			if code := c.awaitClose(2 * time.Second); code != websocket.StatusPolicyViolation {
				t.Fatalf("%s (%s) closed with %v, want 1008", v.Name, v.Error, code)
			}
		})
	}
	t.Run("text message", func(t *testing.T) {
		c := connect(t, s.url)
		_ = c.ws.Write(context.Background(), websocket.MessageText, []byte("hi"))
		if code := c.awaitClose(2 * time.Second); code != websocket.StatusUnsupportedData {
			t.Fatalf("closed with %v, want 1003", code)
		}
	})
	t.Run("message over 256 bytes", func(t *testing.T) {
		c := connect(t, s.url)
		_ = c.ws.Write(context.Background(), websocket.MessageBinary, make([]byte, proto.MaxClientMessage+1))
		if code := c.awaitClose(2 * time.Second); code != websocket.StatusMessageTooBig {
			t.Fatalf("closed with %v, want 1009", code)
		}
	})
	t.Run("no subprotocol", func(t *testing.T) {
		ws, _, err := websocket.Dial(context.Background(), s.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = ws.Read(context.Background())
		if code := websocket.CloseStatus(err); code != websocket.StatusPolicyViolation {
			t.Fatalf("closed with %v, want 1008", code)
		}
	})
	t.Run("viewport flood", func(t *testing.T) {
		c := connect(t, s.url)
		for i := 0; ; i++ {
			err := c.ws.Write(context.Background(), websocket.MessageBinary, proto.AppendClient(nil, viewport(0, 9, 0, 0, 0, 0)))
			if err != nil || i > 200 {
				break
			}
		}
		if code := c.awaitClose(2 * time.Second); code != websocket.StatusPolicyViolation {
			t.Fatalf("closed with %v, want 1008", code)
		}
	})
}

func TestViewportIsClampedToItsCap(t *testing.T) {
	s := startHub(t, Config{})
	c := connect(t, s.url)
	c.send(viewport(0, 0, 0, 0, 19, 19))
	c.await(time.Second, "VIEWPORT_CAP", func(f *proto.ServerFrame) bool {
		return f.Op == proto.OpNotice && f.Notice.Code == proto.NoticeViewportCap
	})
	tiles := 0
	deadline := time.After(500 * time.Millisecond)
	for done := false; !done; {
		select {
		case r := <-c.frames:
			if r.f.Op == proto.OpTile {
				tiles++
			}
		case <-deadline:
			done = true
		}
	}
	if tiles == 0 || tiles > 192 {
		t.Fatalf("%d snapshots, want 1–192", tiles)
	}
}

func TestDensityTilesFollowToggles(t *testing.T) {
	s := startHub(t, Config{})
	c := connect(t, s.url)
	c.send(viewport(0, 3, 0, 0, 0, 0), viewport(1, 7, 0, 0, 3, 3))
	c.await(time.Second, "lod 3 snapshot", func(f *proto.ServerFrame) bool { return f.Op == proto.OpTile && f.Tile.LOD == 3 })
	_, _, _ = s.g.Set(9, 9, true)
	r := c.await(time.Second, "lod 3 delta", func(f *proto.ServerFrame) bool { return f.Op == proto.OpDelta && f.Delta.LOD == 3 })
	var cells [proto.TileCells]uint8
	r.f.Delta.ApplyDensity(&cells)
	if cells[1*64+1] != 1 {
		t.Fatalf("lod 3 cell (1, 1) = %d, want 1", cells[65])
	}
	c.awaitAll(2*time.Second, map[string]func(*proto.ServerFrame) bool{
		"lod 7 delta": func(f *proto.ServerFrame) bool { return f.Op == proto.OpDelta && f.Delta.LOD == 7 },
		"SPARKS": func(f *proto.ServerFrame) bool {
			return f.Op == proto.OpSparks && slices.Contains(f.Sparks, proto.Spark{X: 9, Y: 9})
		},
	})
}

func TestStatsAndHotspots(t *testing.T) {
	s := startHub(t, Config{})
	c := connect(t, s.url)
	c.send(viewport(0, 0, 5, 5, 5, 5))
	for i := range uint16(50) {
		c.send(toggle(5*64+i%8, 5*64+i/8, true, i))
		time.Sleep(25 * time.Millisecond)
	}
	r := c.await(3*time.Second, "STATS with the toggles", func(f *proto.ServerFrame) bool {
		return f.Op == proto.OpStats && f.Stats.Checked > 0
	})
	st := r.f.Stats
	if st.Viewers != 1 || st.Goroutines == 0 || st.HeapAlloc == 0 || st.UptimeS > 60 {
		t.Fatalf("STATS = %+v", st)
	}
	if processRSS() > 0 && st.RSS == 0 {
		t.Fatal("STATS has no RSS")
	}
	r = c.await(2*time.Second, "HOTSPOTS", func(f *proto.ServerFrame) bool { return f.Op == proto.OpHotspots && len(f.Hotspots) > 0 })
	if top := r.f.Hotspots[0]; top.TX != 5 || top.TY != 5 || top.Viewers != 1 || top.HeatX16 == 0 {
		t.Fatalf("hottest tile = %+v, want (5, 5) with one viewer", top)
	}
	g := s.h.Stats()
	if g.Checked < int64(st.Checked) || g.TickP99 <= 0 || len(g.Hotspots) == 0 {
		t.Fatalf("Stats() = %+v", g)
	}
}

func TestShutdownNoticesAndClosesWith1001(t *testing.T) {
	s := startHub(t, Config{})
	c := connect(t, s.url)
	c.await(time.Second, "HELLO", func(f *proto.ServerFrame) bool { return f.Op == proto.OpHello })
	s.g.Freeze()
	c.send(toggle(1, 1, true, 1))
	r := c.await(time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck })
	if r.f.Ack.Status != proto.AckReadOnly {
		t.Fatalf("toggle on a frozen grid: %+v", r.f.Ack)
	}
	done := make(chan struct{})
	go func() { _ = s.h.Shutdown(context.Background()); close(done) }()
	n := c.await(time.Second, "RESTARTING", func(f *proto.ServerFrame) bool { return f.Op == proto.OpNotice })
	if n.f.Notice.Code != proto.NoticeRestarting || n.f.Notice.RetryAfterMs < 1000 || n.f.Notice.RetryAfterMs > 3000 {
		t.Fatalf("notice = %+v", n.f.Notice)
	}
	if code := c.awaitClose(3 * time.Second); code != websocket.StatusGoingAway {
		t.Fatalf("closed with %v, want 1001", code)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Shutdown did not return")
	}
	if _, resp, err := dial(t, s.url, nil); err == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("dial after shutdown: %v %v", resp, err)
	}
}

func TestBucket(t *testing.T) {
	var b bucket
	b.init(10, 3)
	got := 0
	for range 5 {
		if b.take(1000) {
			got++
		}
	}
	if got != 3 {
		t.Fatalf("burst: %d takes, want 3", got)
	}
	if b.take(1050) || !b.take(1100) {
		t.Fatal("refill at 10/s: want no token after 50ms and one after 100ms")
	}
	var spent atomic.Int64
	var c bucket
	c.init(1, 1000)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				if c.take(5) {
					spent.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if spent.Load() != 1000 {
		t.Fatalf("concurrent takes spent %d tokens of 1000", spent.Load())
	}
}

func TestProcessRSSIsTheResidentSize(t *testing.T) {
	rss := processRSS()
	if rss == 0 {
		t.Skip("this OS does not report RSS")
	}
	if rss < 1<<20 || rss > 64<<30 {
		t.Fatalf("RSS %d bytes is not plausible", rss)
	}
	before := rss
	b := make([]byte, 256<<20)
	for i := range b {
		if i%4096 == 0 {
			b[i] = 1
		}
	}
	if after := processRSS(); after < before+200<<20 {
		t.Fatalf("RSS %d → %d after touching 256 MiB", before, after)
	}
	runtime.KeepAlive(b)
}
