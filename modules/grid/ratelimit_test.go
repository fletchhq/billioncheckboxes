//go:build unix

package grid

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/fletchhq/fletch/router"
)

func TestExemptAddressSkipsHTTPRateLimits(t *testing.T) {
	m := openModule(t)
	m.opts.UpgradesPerMinute = 3
	_, h := m.current()
	h.SetExempt([]netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")})
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })

	limits := []struct {
		name  string
		wrap  func(http.Handler) http.Handler
		limit int
	}{
		{"edge", m.edge, m.opts.UpgradesPerMinute},
		{"tilePolls", m.tilePolls, tilePollsPerMinute},
	}
	clients := []struct {
		name, peer, xff string
		exempt          bool
	}{
		{"exempt behind trusted proxy", "10.0.0.1:4000", "203.0.113.7", true},
		{"exempt direct", "203.0.113.7:4000", "", true},
		{"other behind trusted proxy", "10.0.0.1:4000", "203.0.113.8", false},
		{"spoofed from untrusted peer", "198.51.100.1:4000", "203.0.113.7", false},
	}
	for _, l := range limits {
		for _, c := range clients {
			t.Run(l.name+"/"+c.name, func(t *testing.T) {
				srv := router.TrustedProxies("10.0.0.1/32")(l.wrap(ok))
				first429 := 0
				for i := 1; i <= l.limit+20; i++ {
					r := httptest.NewRequest(http.MethodGet, "/v1/tile/0/0/0", nil)
					r.RemoteAddr = c.peer
					if c.xff != "" {
						r.Header.Set("X-Forwarded-For", c.xff)
					}
					w := httptest.NewRecorder()
					srv.ServeHTTP(w, r)
					if w.Code == http.StatusTooManyRequests {
						first429 = i
						break
					}
					if w.Code != http.StatusOK {
						t.Fatalf("request %d: %d", i, w.Code)
					}
				}
				switch {
				case c.exempt && first429 != 0:
					t.Fatalf("exempt client got 429 at request %d of limit %d", first429, l.limit)
				case !c.exempt && first429 != l.limit+1:
					t.Fatalf("first 429 at request %d, want %d", first429, l.limit+1)
				}
			})
		}
	}
}
