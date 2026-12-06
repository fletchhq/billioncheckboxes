package hub

import (
	"hash/maphash"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
)

// bucket is a lock-free token bucket. Its state packs the time of the last
// take, in ms since the hub's epoch, over the tokens left in thousandths,
// so one CAS updates both. The ms clock wraps after 49 days, which the
// modular subtraction tolerates. A bucket made with init has a fixed rate;
// a toggle bucket gets its rate and burst on every take, so an operator's
// change applies to it at once.
type bucket struct {
	state atomic.Uint64
	rate  uint64 // tokens per second, so thousandths per ms
	burst uint64 // tokens, in thousandths
}

// init fills the bucket and fixes its rate. Call it before any take.
func (b *bucket) init(rate, burst int) {
	b.rate, b.burst = uint64(rate), uint64(burst)*1000
	b.state.Store(b.burst)
}

// take spends one token at nowMs and reports whether there was one.
func (b *bucket) take(nowMs uint32) bool { return b.takeAt(nowMs, b.rate, b.burst) }

// takeLimit spends one token under the limit rate a second with burst. A
// rate of zero is no limit, and leaves the bucket full for when a limit
// comes back.
func (b *bucket) takeLimit(nowMs uint32, rate, burst int) bool {
	if rate <= 0 {
		if b.state.Load()&0xffffffff != full {
			b.state.Store(full)
		}
		return true
	}
	return b.takeAt(nowMs, uint64(rate), uint64(burst)*1000)
}

func (b *bucket) takeAt(nowMs uint32, rate, burst uint64) bool {
	for {
		old := b.state.Load()
		last, left := uint32(old>>32), old&0xffffffff
		elapsed := uint64(nowMs - last)
		tokens := min(left+elapsed*rate, burst)
		if tokens < 1000 {
			return false
		}
		if b.state.CompareAndSwap(old, uint64(nowMs)<<32|(tokens-1000)) {
			return true
		}
	}
}

// full is more tokens than any burst, which a take caps to the burst.
const full = 0xffffffff

// fill sets a toggle bucket to burst tokens.
func (b *bucket) fill(burst int) { b.state.Store(uint64(max(burst, 0)) * 1000) }

// ipState is what the hub tracks per client address prefix.
type ipState struct {
	prefix  netip.Prefix
	conns   int // guarded by the table shard's mutex
	toggles bucket
}

const ipShards = 64

type ipShard struct {
	mu sync.Mutex
	m  map[netip.Prefix]*ipState
}

// ipTable holds the state of every prefix with an open connection.
type ipTable struct {
	seed   maphash.Seed
	shards [ipShards]ipShard
}

func newIPTable() *ipTable {
	t := &ipTable{seed: maphash.MakeSeed()}
	for i := range t.shards {
		t.shards[i].m = map[netip.Prefix]*ipState{}
	}
	return t
}

func (t *ipTable) shard(p netip.Prefix) *ipShard {
	return &t.shards[maphash.Comparable(t.seed, p)%ipShards]
}

// acquire counts a new connection from p, unless p already has max.
func (t *ipTable) acquire(p netip.Prefix, max, toggleBurst int) (*ipState, bool) {
	s := t.shard(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.m[p]
	if st == nil {
		st = &ipState{prefix: p}
		st.toggles.fill(toggleBurst)
		s.m[p] = st
	}
	if st.conns >= max {
		return nil, false
	}
	st.conns++
	return st, true
}

func (t *ipTable) release(st *ipState) {
	s := t.shard(st.prefix)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.conns--; st.conns == 0 {
		delete(s.m, st.prefix)
	}
}

// ClientPrefix is the address prefix that limits, bans, and exemptions
// apply to: the IPv4 address, or the IPv6 /64, of r.RemoteAddr. Put
// router.TrustedProxies in front so RemoteAddr is the real client.
func ClientPrefix(r *http.Request) (netip.Prefix, bool) { return clientPrefix(r) }

func clientPrefix(r *http.Request) (netip.Prefix, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Prefix{}, false
	}
	a = a.Unmap().WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p, true
}

// ClientKey is the rate-limit key of r: its IPv4 address or IPv6 /64.
func ClientKey(r *http.Request) string {
	p, ok := clientPrefix(r)
	if !ok {
		return r.RemoteAddr
	}
	return p.String()
}
