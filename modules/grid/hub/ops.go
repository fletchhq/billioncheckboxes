package hub

import (
	"cmp"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// Client is one address prefix with open connections.
type Client struct {
	Prefix netip.Prefix
	Conns  int
}

// Ban refuses an address range until a time.
type Ban struct {
	Prefix netip.Prefix
	Until  time.Time
}

// ParsePrefix reads an operator's address or range: 203.0.113.7 is that
// address, 2001:db8::1 its /64, and a CIDR is itself.
func ParsePrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not an IP address or CIDR", s)
	}
	a = a.Unmap().WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	return a.Prefix(bits)
}

// Clients returns the address prefixes with the most open connections,
// at most limit of them.
func (h *Hub) Clients(limit int) []Client {
	counts := map[netip.Prefix]int{}
	for _, c := range h.snapshotConns(nil) {
		counts[c.ip.prefix]++
	}
	out := make([]Client, 0, len(counts))
	for p, n := range counts {
		out = append(out, Client{Prefix: p, Conns: n})
	}
	slices.SortFunc(out, func(a, b Client) int {
		if c := cmp.Compare(b.Conns, a.Conns); c != 0 {
			return c
		}
		return cmp.Compare(a.Prefix.String(), b.Prefix.String())
	})
	return out[:min(limit, len(out))]
}

// Kick closes every connection from p with 1008 and returns how many it
// closed. The clients may reconnect; Ban keeps them out.
func (h *Hub) Kick(p netip.Prefix) int {
	n := 0
	for _, c := range h.snapshotConns(nil) {
		if p.Contains(c.ip.prefix.Addr()) && !c.finishing.Load() {
			notice := proto.AppendNotice(nil, proto.Notice{Code: proto.NoticeRate, RetryAfterMs: 60000, Msg: "disconnected by an operator"})
			c.finish(websocket.StatusPolicyViolation, "disconnected by an operator", notice, true, time.Second)
			n++
		}
	}
	return n
}

// Ban refuses new connections and join tickets from p for d, and kicks the
// ones it has. It returns how many it kicked.
func (h *Hub) Ban(p netip.Prefix, d time.Duration) int {
	h.banMu.Lock()
	h.bans[p.Masked()] = time.Now().Add(d)
	h.banMu.Unlock()
	return h.Kick(p)
}

// Unban lifts the ban on p.
func (h *Hub) Unban(p netip.Prefix) {
	h.banMu.Lock()
	delete(h.bans, p.Masked())
	h.banMu.Unlock()
}

// Bans returns the bans in force, soonest to end first.
func (h *Hub) Bans() []Ban {
	now := time.Now()
	h.banMu.Lock()
	defer h.banMu.Unlock()
	var out []Ban
	for p, until := range h.bans {
		if until.After(now) {
			out = append(out, Ban{Prefix: p, Until: until})
		} else {
			delete(h.bans, p)
		}
	}
	slices.SortFunc(out, func(a, b Ban) int { return a.Until.Compare(b.Until) })
	return out
}

func (h *Hub) banned(a netip.Addr) bool {
	now := time.Now()
	h.banMu.Lock()
	defer h.banMu.Unlock()
	for p, until := range h.bans {
		if until.After(now) && p.Contains(a) {
			return true
		}
	}
	return false
}

// Admission says whether r may get a join ticket now: 0 when it may, else
// the status to refuse it with, 403 for a banned address or 503 while the
// server restarts, is full, or is shedding load. A 503 tells the page to
// fall back to polling GET /v1/tile.
func (h *Hub) Admission(r *http.Request) (status int, retryAfter time.Duration) {
	if p, ok := clientPrefix(r); ok && h.banned(p.Addr()) {
		return http.StatusForbidden, 0
	}
	switch {
	case h.closing.Load() || h.runCtx == nil:
		return http.StatusServiceUnavailable, 2 * time.Second
	case h.nconns.Load() >= int64(h.cfg.MaxConns):
		return http.StatusServiceUnavailable, 15 * time.Second
	}
	return 0, 0
}
