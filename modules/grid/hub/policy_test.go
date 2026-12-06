//go:build unix

package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// proxied serves s's hub behind trustLoopback, so each test client can
// claim its own address with X-Forwarded-For.
func proxied(t *testing.T, s *testServer) string {
	t.Helper()
	srv := httptest.NewServer(trustLoopback(s.h))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func connectFrom(t testing.TB, url, ip string) *client {
	t.Helper()
	ws, _, err := dial(t, url, http.Header{"X-Forwarded-For": {ip}})
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(proto.MaxServerMessage)
	c := &client{t: t, ws: ws, frames: make(chan received, 4096), closed: make(chan error, 1)}
	t.Cleanup(func() { _ = ws.CloseNow() })
	c.startReading()
	return c
}

func (c *client) hello() proto.Hello {
	c.t.Helper()
	return c.await(2*time.Second, "HELLO", func(f *proto.ServerFrame) bool { return f.Op == proto.OpHello }).f.Hello
}

// blast sends n toggles, perMsg to a message, and counts the ACKs by
// status. Boxes walk the world from (x0, y) so every toggle is valid.
func (c *client) blast(n, perMsg int, x0, y uint16) map[proto.AckStatus]int {
	c.t.Helper()
	got := map[proto.AckStatus]int{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var b []byte
		for i := 0; i < n; {
			b = b[:0]
			for k := 0; k < perMsg && i < n; k, i = k+1, i+1 {
				b = proto.AppendClient(b, toggle(x0+uint16(i%4096), y+uint16(i/4096), i%3 != 0, uint16(i)))
			}
			if err := c.ws.Write(context.Background(), websocket.MessageBinary, b); err != nil {
				return
			}
		}
	}()
	total := 0
	for total < n {
		r := c.await(5*time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck })
		got[r.f.Ack.Status]++
		total++
	}
	<-done
	return got
}

func TestLimitsChangeLiveOnOpenAndNewConnections(t *testing.T) {
	s := startHub(t, Config{ToggleRate: 5, ToggleBurst: 5, IPToggleRate: 1000, IPToggleBurst: 1000})
	c := connect(t, s.url)
	if h := c.hello(); h.ToggleRate != 5 || h.ToggleBurst != 5 {
		t.Fatalf("HELLO %d/%d, want 5/5", h.ToggleRate, h.ToggleBurst)
	}
	if passed, _, _ := c.acks(16); passed < 5 || passed > 6 {
		t.Fatalf("%d passed under 5/s burst 5", passed)
	}

	if _, err := s.h.SetLimits(Limits{}); err != nil {
		t.Fatal(err)
	}
	if passed, limited, _ := c.acks(200); passed != 200 {
		t.Fatalf("with every limit 0 the open connection got %d through and %d limited", passed, limited)
	}
	if h := connect(t, s.url).hello(); h.ToggleRate != 0 || h.ToggleBurst != 0 {
		t.Fatalf("unlimited HELLO %d/%d, want 0/0", h.ToggleRate, h.ToggleBurst)
	}

	l, err := s.h.SetLimits(Limits{ConnRate: 3})
	if err != nil || l.ConnBurst != 3 {
		t.Fatalf("burst 0 normalized to %d (%v), want the rate", l.ConnBurst, err)
	}
	if passed, _, _ := c.acks(16); passed < 3 || passed > 4 {
		t.Fatalf("after tightening to 3/s the open connection got %d through", passed)
	}
	if h := connect(t, s.url).hello(); h.ToggleRate != 3 || h.ToggleBurst != 3 {
		t.Fatalf("HELLO %d/%d, want 3/3", h.ToggleRate, h.ToggleBurst)
	}
}

func TestLimitsPerAddressAndGlobalChangeLive(t *testing.T) {
	s := startHub(t, Config{})
	url := proxied(t, s)
	if _, err := s.h.SetLimits(Limits{IPRate: 4, IPBurst: 4}); err != nil {
		t.Fatal(err)
	}
	a, b := connectFrom(t, url, "203.0.113.1"), connectFrom(t, url, "203.0.113.1")
	if h := a.hello(); h.ToggleRate != 4 || h.ToggleBurst != 4 {
		t.Fatalf("HELLO %d/%d, want the address's 4/4", h.ToggleRate, h.ToggleBurst)
	}
	pa, _, _ := a.acks(8)
	pb, _, _ := b.acks(8)
	if pa+pb < 4 || pa+pb > 5 {
		t.Fatalf("two connections of one address got %d+%d through a 4-burst", pa, pb)
	}
	if passed, _, _ := connectFrom(t, url, "203.0.113.2").acks(8); passed < 4 || passed > 5 {
		t.Fatalf("another address got %d of 8, want its own burst of 4", passed)
	}

	if _, err := s.h.SetLimits(Limits{GlobalRate: 3, GlobalBurst: 3}); err != nil {
		t.Fatal(err)
	}
	c := connectFrom(t, url, "203.0.113.3")
	if passed, _, _ := c.acks(16); passed < 3 || passed > 4 {
		t.Fatalf("server-wide 3: %d passed", passed)
	}
	if _, err := s.h.SetLimits(Limits{GlobalRate: 3, GlobalBurst: 3, GlobalOff: true}); err != nil {
		t.Fatal(err)
	}
	if passed, _, _ := c.acks(64); passed != 64 {
		t.Fatalf("with the server-wide limit off %d of 64 passed", passed)
	}
	if h := connectFrom(t, url, "203.0.113.4").hello(); h.ToggleRate != 0 {
		t.Fatalf("HELLO rate %d with every limit off", h.ToggleRate)
	}

	s.h.ResetLimits()
	if got := s.h.Limits(); got != s.h.DefaultLimits() || got.ConnRate != 10 || got.GlobalBurst != 20000 {
		t.Fatalf("ResetLimits left %+v", got)
	}
	if passed, _, _ := connectFrom(t, url, "203.0.113.5").acks(32); passed < 20 || passed > 21 {
		t.Fatalf("after reset %d passed, want the default burst of 20", passed)
	}
}

func TestExemptConnectionBypassesEveryLimit(t *testing.T) {
	s := startHub(t, Config{ToggleRate: 2, ToggleBurst: 2, IPToggleRate: 2, IPToggleBurst: 2, GlobalToggleRate: 2})
	url := proxied(t, s)
	s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8:1::/48")})

	god := connectFrom(t, url, "203.0.113.7")
	if h := god.hello(); h.ToggleRate != 0 || h.ToggleBurst != 0 {
		t.Fatalf("exempt HELLO %d/%d, want 0/0", h.ToggleRate, h.ToggleBurst)
	}
	if got := god.blast(3000, MaxExemptClientFrames, 100, 200); got[proto.AckRateLimited] != 0 || got[proto.AckApplied]+got[proto.AckNoop] != 3000 {
		t.Fatalf("exempt blast: %v", got)
	}
	v6 := connectFrom(t, url, "2001:db8:1:2::9")
	if got := v6.blast(500, 100, 0, 300); got[proto.AckRateLimited] != 0 {
		t.Fatalf("an address inside an exempt /48: %v", got)
	}

	pub := connectFrom(t, url, "198.51.100.1")
	if h := pub.hello(); h.ToggleRate != 2 || h.ToggleBurst != 2 {
		t.Fatalf("public HELLO %d/%d, want 2/2", h.ToggleRate, h.ToggleBurst)
	}
	if passed, limited, _ := pub.acks(16); passed > 3 || limited < 13 {
		t.Fatalf("a public connection got %d through, %d limited, while an exempt one drained the server-wide bucket", passed, limited)
	}

	if got := god.blast(1, 1, 32767, 32767); got[proto.AckApplied]+got[proto.AckNoop] != 1 {
		t.Fatalf("the last box: %v", got)
	}
	s.g.Freeze()
	if got := god.blast(20, 20, 0, 0); got[proto.AckReadOnly] != 20 {
		t.Fatalf("an exempt toggle on a frozen grid: %v", got)
	}
	s.g.Unfreeze()

	bad := []byte{byte(proto.OpToggle), 0, 8, 0, 0x00, 0x80, 0, 0, 1, 0, 1, 0}
	if err := god.ws.Write(context.Background(), websocket.MessageBinary, bad); err != nil {
		t.Fatal(err)
	}
	if code := god.awaitClose(2 * time.Second); code != websocket.StatusPolicyViolation {
		t.Fatalf("an exempt toggle at x 32768 closed with %v, want 1008", code)
	}
}

func TestExemptMessageLimits(t *testing.T) {
	s := startHub(t, Config{})
	url := proxied(t, s)
	s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")})

	frames := func(n int) []byte {
		var b []byte
		for i := range n {
			b = proto.AppendClient(b, toggle(uint16(i), 9, true, uint16(i)))
		}
		return b
	}
	pub := connectFrom(t, url, "198.51.100.1")
	_ = pub.ws.Write(context.Background(), websocket.MessageBinary, frames(17))
	if code := pub.awaitClose(2 * time.Second); code != websocket.StatusPolicyViolation {
		t.Fatalf("a public 17-toggle message closed with %v, want 1008", code)
	}
	pub = connectFrom(t, url, "198.51.100.1")
	_ = pub.ws.Write(context.Background(), websocket.MessageBinary, frames(22))
	if code := pub.awaitClose(2 * time.Second); code != websocket.StatusMessageTooBig {
		t.Fatalf("a public 264-byte message closed with %v, want 1009", code)
	}

	god := connectFrom(t, url, "203.0.113.7")
	if err := god.ws.Write(context.Background(), websocket.MessageBinary, frames(MaxExemptClientFrames)); err != nil {
		t.Fatal(err)
	}
	for range MaxExemptClientFrames {
		god.await(2*time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck })
	}
	_ = god.ws.Write(context.Background(), websocket.MessageBinary, frames(MaxExemptClientFrames+1))
	if code := god.awaitClose(2 * time.Second); code != websocket.StatusMessageTooBig && code != websocket.StatusPolicyViolation {
		t.Fatalf("an exempt message over its frame cap closed with %v", code)
	}

	// Lifting the exemption brings back the public limits on an open
	// connection.
	god = connectFrom(t, url, "203.0.113.7")
	god.hello()
	s.h.SetExempt(nil)
	if passed, limited, _ := god.acks(32); passed > 21 || limited < 11 {
		t.Fatalf("after the exemption was lifted: %d passed, %d limited", passed, limited)
	}
	_ = god.ws.Write(context.Background(), websocket.MessageBinary, frames(100))
	if code := god.awaitClose(2 * time.Second); code != websocket.StatusMessageTooBig {
		t.Fatalf("a large message after the exemption was lifted closed with %v, want 1009", code)
	}
}

func TestExemptOnAnOpenConnection(t *testing.T) {
	s := startHub(t, Config{})
	url := proxied(t, s)
	c := connectFrom(t, url, "203.0.113.8")
	c.hello()
	s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.8/32")})
	if got := c.blast(2000, MaxExemptClientFrames, 0, 400); got[proto.AckRateLimited] != 0 {
		t.Fatalf("a connection exempted while open: %v", got)
	}
}

func TestExemptAddressSkipsPerAddressConnectionCap(t *testing.T) {
	s := startHub(t, Config{MaxConnsPerIP: 2, MaxConns: 7})
	url := proxied(t, s)
	s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8:1::/48")})
	status := func(ip string) int {
		t.Helper()
		ws, resp, err := dial(t, url, http.Header{"X-Forwarded-For": {ip}})
		if err == nil {
			t.Cleanup(func() { _ = ws.CloseNow() })
			return http.StatusSwitchingProtocols
		}
		if resp == nil {
			t.Fatalf("dial %s: %v", ip, err)
		}
		return resp.StatusCode
	}

	if got := status("198.51.100.1"); got != http.StatusSwitchingProtocols {
		t.Fatal(got)
	}
	if got := status("198.51.100.1"); got != http.StatusSwitchingProtocols {
		t.Fatal(got)
	}
	if got := status("198.51.100.1"); got != http.StatusTooManyRequests {
		t.Fatalf("a public third connection: %d, want 429", got)
	}
	for i := range 4 {
		if got := status("203.0.113.7"); got != http.StatusSwitchingProtocols {
			t.Fatalf("exempt connection %d of a per-address cap of 2: %d", i+1, got)
		}
	}
	if got := status("2001:db8:1:2::9"); got != http.StatusSwitchingProtocols {
		t.Fatalf("an address inside an exempt /48: %d", got)
	}
	if got := status("203.0.113.7"); got != http.StatusServiceUnavailable {
		t.Fatalf("an exempt connection over the server cap: %d, want 503", got)
	}

	s.h.Ban(netip.MustParsePrefix("203.0.113.7/32"), time.Minute)
	if got := status("203.0.113.7"); got != http.StatusForbidden {
		t.Fatalf("a banned exempt address: %d, want 403", got)
	}
}

// TestExemptHighSpeedPaintingIsNotEvicted paints thousands of boxes a
// second into the tiles the exempt connection itself watches, so it gets
// a DELTA stream on top of its ACKs, and must stay connected.
func TestExemptHighSpeedPaintingIsNotEvicted(t *testing.T) {
	s := startHub(t, Config{})
	url := proxied(t, s)
	s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.9/32")})
	c := connectFrom(t, url, "203.0.113.9")
	c.hello()
	c.send(viewport(proto.SlotMain, 0, 0, 0, 15, 11))
	start := time.Now()
	const n = 40000
	got := c.blast(n, MaxExemptClientFrames, 0, 0)
	took := time.Since(start)
	if got[proto.AckApplied]+got[proto.AckNoop] != n {
		t.Fatalf("exempt painting: %v", got)
	}
	select {
	case err := <-c.closed:
		t.Fatalf("closed while painting: %v", err)
	default:
	}
	if ev := s.h.evictions.Load(); ev != 0 {
		t.Fatalf("%d evictions", ev)
	}
	t.Logf("%d toggles in %v (%.0f/s)", n, took, n/took.Seconds())
}

func TestLimitAndExemptChangesRaceWithToggles(t *testing.T) {
	s := startHub(t, Config{})
	url := proxied(t, s)
	var wg sync.WaitGroup
	stop, start := make(chan struct{}), time.Now()
	for i := range 4 {
		c := connectFrom(t, url, "203.0.113."+string(rune('1'+i)))
		c.hello()
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				var b []byte
				for k := range 16 {
					b = proto.AppendClient(b, toggle(uint16(i*64+k), 1, true, uint16(k)))
				}
				if c.ws.Write(context.Background(), websocket.MessageBinary, b) != nil {
					return
				}
				for len(c.frames) > 0 {
					<-c.frames
				}
			}
		})
	}
	for i := 0; i < 300 || time.Since(start) < 300*time.Millisecond; i++ {
		_, _ = s.h.SetLimits(Limits{ConnRate: i % 7, IPRate: i % 5, GlobalRate: i % 3, GlobalOff: i%2 == 0})
		if i%3 == 0 {
			s.h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")})
		} else {
			s.h.SetExempt(nil)
		}
		_ = s.h.Limits()
		_ = s.h.Exempt()
	}
	close(stop)
	wg.Wait()
}

func TestLimitsNormalizeAndHello(t *testing.T) {
	if _, err := (Limits{ConnRate: -1}).Normalize(); err == nil {
		t.Fatal("a negative rate was accepted")
	}
	if _, err := (Limits{GlobalBurst: MaxLimit + 1}).Normalize(); err == nil {
		t.Fatal("a burst over MaxLimit was accepted")
	}
	l, err := (Limits{ConnRate: 7, IPRate: 9, IPBurst: 30, GlobalRate: 100000}).Normalize()
	if err != nil || l.ConnBurst != 7 || l.IPBurst != 30 || l.GlobalBurst != 100000 {
		t.Fatalf("%+v %v", l, err)
	}
	for _, tc := range []struct {
		l          Limits
		rate, burt uint16
	}{
		{Limits{ConnRate: 10, ConnBurst: 20, IPRate: 5, IPBurst: 40, GlobalRate: 20000, GlobalBurst: 20000}, 5, 20},
		{Limits{IPRate: 20, IPBurst: 40, GlobalRate: 20000, GlobalBurst: 20000}, 20, 40},
		{Limits{GlobalRate: 900000, GlobalBurst: 900000}, 65535, 65535},
		{Limits{GlobalRate: 50, GlobalBurst: 50, GlobalOff: true}, 0, 0},
		{Limits{}, 0, 0},
	} {
		if r, b := tc.l.Hello(); r != tc.rate || b != tc.burt {
			t.Errorf("%+v: HELLO %d/%d, want %d/%d", tc.l, r, b, tc.rate, tc.burt)
		}
	}
}

func TestParseExempt(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":         "203.0.113.7/32",
		" 2001:db8::1 ":       "2001:db8::/64",
		"198.51.100.0/24":     "198.51.100.0/24",
		"2001:db8:1::/48":     "2001:db8:1::/48",
		"::ffff:203.0.113.7":  "203.0.113.7/32",
		"::ffff:10.0.0.0/104": "10.0.0.0/8",
	} {
		p, err := ParseExempt(in)
		if err != nil || p.String() != want {
			t.Errorf("ParseExempt(%q) = %v, %v; want %s", in, p, err, want)
		}
	}
	for _, in := range []string{"2001:db8::1/128", "2001:db8::/96", "nope", ""} {
		if p, err := ParseExempt(in); err == nil {
			t.Errorf("ParseExempt(%q) = %v, want an error", in, p)
		}
	}
	pol := &policy{exempt: []netip.Prefix{netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("203.0.113.7/32")}}
	for p, want := range map[string]bool{"2001:db8:5:6::/64": true, "2001:db9::/64": false, "203.0.113.7/32": true, "203.0.113.8/32": false} {
		if got := pol.exempts(netip.MustParsePrefix(p)); got != want {
			t.Errorf("exempts(%s) = %v", p, got)
		}
	}
}

func TestBucketTakeLimit(t *testing.T) {
	var b bucket
	b.fill(3)
	n := 0
	for range 10 {
		if b.takeLimit(1000, 1, 3) {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d taken from a burst of 3", n)
	}
	if !b.takeLimit(1000, 0, 0) {
		t.Fatal("rate 0 refused a take")
	}
	if !b.takeLimit(1000, 1, 1) || b.takeLimit(1000, 1, 1) || !b.takeLimit(2000, 1, 1) || b.takeLimit(2000, 1, 1) {
		t.Fatal("a limit set after no limit did not start from its full burst")
	}
	b.fill(50)
	if !b.takeLimit(3000, 1, 2) || !b.takeLimit(3000, 1, 2) || b.takeLimit(3000, 1, 2) {
		t.Fatal("a lowered burst did not cap the bucket at once")
	}
}
