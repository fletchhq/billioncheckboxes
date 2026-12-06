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
// modular subtraction tolerates.
type bucket struct {
	state atomic.Uint64
	rate  uint64 // tokens per second, so thousandths per ms
	burst uint64 // tokens, in thousandths
}

// init fills the bucket. Call it before any take.
func (b *bucket) init(rate, burst int) {
	b.rate, b.burst = uint64(rate), uint64(burst)*1000
	b.state.Store(b.burst)
}

// take spends one token at nowMs and reports whether there was one.
func (b *bucket) take(nowMs uint32) bool {
	for {
		old := b.state.Load()
		last, left := uint32(old>>32), old&0xffffffff
		elapsed := uint64(nowMs - last)
		tokens := min(left+elapsed*b.rate, b.burst)
		if tokens < 1000 {
			return false
		}
		if b.state.CompareAndSwap(old, uint64(nowMs)<<32|(tokens-1000)) {
			return true
		}
	}
}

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
func (t *ipTable) acquire(p netip.Prefix, max, toggleRate, toggleBurst int) (*ipState, bool) {
	s := t.shard(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.m[p]
	if st == nil {
		st = &ipState{prefix: p}
		st.toggles.init(toggleRate, toggleBurst)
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

// clientPrefix is the address prefix that limits apply to: the IPv4
// address, or the IPv6 /64, of r.RemoteAddr. Put router.TrustedProxies in
// front so RemoteAddr is the real client.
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
