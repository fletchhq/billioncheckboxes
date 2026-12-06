//go:build unix

package hub

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

func TestGovernorShedsUnderLoadAndRecoversWhenCalm(t *testing.T) {
	g := newGovernor(20, 8000)
	hot := GlobalStats{TickP99: 30 * time.Millisecond}
	calm := GlobalStats{TickP99: 2 * time.Millisecond, CPU: 0.1}

	hz := g.next(20, hot)
	if hz != 10 {
		t.Fatalf("a slow tick at 20 Hz → %d Hz, want 10", hz)
	}
	if hz = g.next(hz, GlobalStats{CPU: 0.9}); hz != 5 {
		t.Fatalf("a busy CPU at 10 Hz → %d Hz, want 5", hz)
	}
	if hz = g.next(hz, hot); hz != 5 {
		t.Fatalf("5 Hz is the floor, got %d", hz)
	}
	for range calmFor - 1 {
		if hz = g.next(hz, calm); hz != 5 {
			t.Fatalf("climbed to %d Hz before %d calm seconds", hz, calmFor)
		}
	}
	if hz = g.next(hz, calm); hz != 10 {
		t.Fatalf("after %d calm seconds → %d Hz, want 10", calmFor, hz)
	}
	for range calmFor {
		hz = g.next(hz, calm)
	}
	if hz != 20 {
		t.Fatalf("a calm server ends at %d Hz, want 20", hz)
	}

	crowded := calm
	crowded.Viewers = 9000
	if hz = g.next(20, crowded); hz != 10 {
		t.Fatalf("over the soft cap → %d Hz, want 10", hz)
	}
	for range 3 * calmFor {
		hz = g.next(hz, crowded)
	}
	if hz != 10 {
		t.Fatalf("calm but over the soft cap climbed to %d Hz", hz)
	}
}

func TestGovernorChangesTheHubTickRate(t *testing.T) {
	s := startHub(t, Config{Governor: true})
	s.h.SetTickHz(20)
	st := GlobalStats{TickHz: 20, TickP99: time.Second}
	if hz := s.h.gov.next(st.TickHz, st); hz != 10 {
		t.Fatalf("governor → %d Hz", hz)
	}
	if startHub(t, Config{}).h.gov != nil {
		t.Fatal("the governor runs without Config.Governor")
	}
}

func TestParsePrefix(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7/32",
		" 203.0.113.0/24 ":   "203.0.113.0/24",
		"203.0.113.9/24":     "203.0.113.0/24",
		"2001:db8::1":        "2001:db8::/64",
		"::ffff:203.0.113.7": "203.0.113.7/32",
	} {
		p, err := ParsePrefix(in)
		if err != nil || p.String() != want {
			t.Errorf("ParsePrefix(%q) = %v, %v; want %s", in, p, err, want)
		}
	}
	if _, err := ParsePrefix("obc.wtz.nz"); err == nil {
		t.Error("a host name parsed as a prefix")
	}
}

func TestBanKicksAndRefusesAnAddress(t *testing.T) {
	store := startHub(t, Config{})
	srv := httptest.NewServer(trustLoopback(store.h))
	t.Cleanup(srv.Close)
	url := "ws" + srv.URL[len("http"):]
	hdr := http.Header{"X-Forwarded-For": {"203.0.113.10"}}

	ws, _, err := dial(t, url, hdr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	c := &client{t: t, ws: ws, frames: make(chan received, 256), closed: make(chan error, 1)}
	c.startReading()
	other := connect(t, store.url)

	waitFor(t, func() bool { return len(store.h.Clients(10)) == 2 })
	if cl := store.h.Clients(1); len(cl) != 1 || cl[0].Conns != 1 {
		t.Fatalf("Clients(1) = %v", cl)
	}

	p := netip.MustParsePrefix("203.0.113.0/24")
	if n := store.h.Ban(p, time.Minute); n != 1 {
		t.Fatalf("Ban kicked %d connections, want 1", n)
	}
	if code := c.awaitClose(2 * time.Second); code != websocket.StatusPolicyViolation {
		t.Fatalf("a banned viewer closed with %d, want 1008", code)
	}
	if _, resp, err := dial(t, url, hdr); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a banned address connected: %v %v", resp, err)
	}
	r := httptest.NewRequest(http.MethodGet, "/ws-ticket", nil)
	r.RemoteAddr = "203.0.113.99:5"
	if st, _ := store.h.Admission(r); st != http.StatusForbidden {
		t.Fatalf("Admission of a banned address = %d", st)
	}
	if bans := store.h.Bans(); len(bans) != 1 || bans[0].Prefix != p {
		t.Fatalf("Bans() = %v", bans)
	}
	other.send(toggle(1, 1, true, 1))
	other.await(time.Second, "ACK", func(f *proto.ServerFrame) bool { return f.Op == proto.OpAck })

	store.h.Unban(p)
	if st, _ := store.h.Admission(r); st != 0 {
		t.Fatalf("Admission after Unban = %d", st)
	}
	if len(store.h.Bans()) != 0 {
		t.Fatal("the ban outlived Unban")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
