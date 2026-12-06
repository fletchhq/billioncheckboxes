package hub

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// MaxLimit is the largest toggle rate or burst a Limits field takes. A
// bucket keeps its tokens in thousandths in 32 bits.
const MaxLimit = 1_000_000

// Limits are the toggle limits in force: tokens a second and burst, per
// connection, per address prefix, and server-wide. A rate of 0 is no limit
// at that level. GlobalOff turns the server-wide limit off and keeps its
// numbers for when it is turned back on.
type Limits struct {
	ConnRate    int  `json:"conn_rate"`
	ConnBurst   int  `json:"conn_burst"`
	IPRate      int  `json:"ip_rate"`
	IPBurst     int  `json:"ip_burst"`
	GlobalRate  int  `json:"global_rate"`
	GlobalBurst int  `json:"global_burst"`
	GlobalOff   bool `json:"global_off"`
}

// Normalize checks l and gives a limited level with burst 0 a burst of one
// second's rate.
func (l Limits) Normalize() (Limits, error) {
	var errs []error
	for _, f := range []struct {
		name string
		v    *int
	}{
		{"connection rate", &l.ConnRate}, {"connection burst", &l.ConnBurst},
		{"address rate", &l.IPRate}, {"address burst", &l.IPBurst},
		{"global rate", &l.GlobalRate}, {"global burst", &l.GlobalBurst},
	} {
		if *f.v < 0 || *f.v > MaxLimit {
			errs = append(errs, fmt.Errorf("the %s must be between 0 and %d", f.name, MaxLimit))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return l, err
	}
	for _, p := range [][2]*int{{&l.ConnRate, &l.ConnBurst}, {&l.IPRate, &l.IPBurst}, {&l.GlobalRate, &l.GlobalBurst}} {
		if *p[0] > 0 && *p[1] == 0 {
			*p[1] = *p[0]
		}
	}
	return l, nil
}

// Hello is the rate and burst HELLO reports to a connection: the tightest
// of the limits that apply to it, or 0 when none does.
func (l Limits) Hello() (rate, burst uint16) {
	r, b := 0, 0
	tighten := func(lr, lb int) {
		if lr <= 0 {
			return
		}
		if r == 0 || lr < r {
			r = lr
		}
		if b == 0 || lb < b {
			b = lb
		}
	}
	tighten(l.ConnRate, l.ConnBurst)
	tighten(l.IPRate, l.IPBurst)
	if !l.GlobalOff {
		tighten(l.GlobalRate, l.GlobalBurst)
	}
	return uint16(min(r, 65535)), uint16(min(b, 65535))
}

// ParseExempt reads an operator's address or range for the exempt list as
// ParsePrefix does. Limits apply to an IPv4 address or an IPv6 /64, so an
// IPv6 range narrower than /64 is refused.
func ParseExempt(s string) (netip.Prefix, error) {
	p, err := ParsePrefix(s)
	if err != nil {
		return p, err
	}
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("%s mixes IPv4 and IPv6; give the IPv4 address", p)
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	if p.Addr().Is6() && p.Bits() > 64 {
		return netip.Prefix{}, fmt.Errorf("%s is narrower than a /64; limits apply to whole /64s, so exempt %s", p, netip.PrefixFrom(p.Addr(), 64).Masked())
	}
	return p, nil
}

// policy is what the toggle path reads: the limits and the exempt ranges.
// It is replaced whole, never changed.
type policy struct {
	limits Limits
	exempt []netip.Prefix
}

// exempts reports whether the connections of client prefix c bypass the
// toggle limits.
func (p *policy) exempts(c netip.Prefix) bool {
	for _, e := range p.exempt {
		if e.Bits() <= c.Bits() && e.Contains(c.Addr()) {
			return true
		}
	}
	return false
}

// DefaultLimits are the limits from the hub's Config, that ResetLimits
// restores.
func (h *Hub) DefaultLimits() Limits { return h.defaults }

// Limits returns the toggle limits in force.
func (h *Hub) Limits() Limits { return h.policy.Load().limits }

// SetLimits changes the toggle limits of every connection, open or new,
// from its next toggle on. It returns the limits as normalized.
func (h *Hub) SetLimits(l Limits) (Limits, error) {
	l, err := l.Normalize()
	if err != nil {
		return l, err
	}
	h.policyMu.Lock()
	defer h.policyMu.Unlock()
	p := *h.policy.Load()
	p.limits = l
	h.policy.Store(&p)
	return l, nil
}

// ResetLimits restores the default limits.
func (h *Hub) ResetLimits() Limits {
	l, _ := h.SetLimits(h.defaults)
	return l
}

// Exempt returns the exempt address ranges, sorted.
func (h *Hub) Exempt() []netip.Prefix { return slices.Clone(h.policy.Load().exempt) }

// IsExempt reports whether the connections of client prefix c bypass the
// toggle limits.
func (h *Hub) IsExempt(c netip.Prefix) bool { return h.policy.Load().exempts(c) }

// SetExempt replaces the address ranges whose connections bypass every
// toggle limit. Writes still stop while the grid is frozen. Open
// connections change at once.
func (h *Hub) SetExempt(ps []netip.Prefix) {
	ex := make([]netip.Prefix, 0, len(ps))
	for _, p := range ps {
		ex = append(ex, p.Masked())
	}
	slices.SortFunc(ex, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	ex = slices.Compact(ex)
	h.policyMu.Lock()
	p := *h.policy.Load()
	p.exempt = ex
	h.policy.Store(&p)
	h.policyMu.Unlock()
	for _, c := range h.snapshotConns(nil) {
		c.setReadLimit(p.exempts(c.ip.prefix))
	}
}

// Exempt connections may send larger messages and get a larger mailbox, so
// a tool can batch thousands of toggles a second. Others keep the limits
// of docs/protocol.md.
const (
	MaxExemptClientMessage = 16 << 10
	MaxExemptClientFrames  = 1024
	exemptSendBudget       = 4 << 20
)

func clientLimits(exempt bool) (bytes, frames int) {
	if exempt {
		return MaxExemptClientMessage, MaxExemptClientFrames
	}
	return proto.MaxClientMessage, proto.MaxClientFrames
}
