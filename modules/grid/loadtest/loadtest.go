// Package loadtest drives a One Billion Checkboxes server with a swarm of
// obc.v1 viewers: idle ones, overview ones at density zoom, hot ones that
// toggle in one area, and abusers that toggle far past the rate limit. It
// needs only the standard library, the protocol, and the WebSocket client,
// so it cross-compiles for any load generator.
package loadtest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// Options configures a run.
type Options struct {
	// URL is the server's base URL, such as http://127.0.0.1:8080.
	URL string
	// Conns is the number of simulated viewers.
	Conns int
	// Hot and Overview are the shares of viewers that toggle in the hot
	// area and that watch at density zoom; the rest idle at LOD 0.
	Hot, Overview float64
	// Abusers toggle at AbuseRate per second, far past the limits.
	Abusers   int
	AbuseRate float64
	// ToggleRate is each hot viewer's toggles per second.
	ToggleRate float64
	// HotTX, HotTY, and HotSide place the hot area: HotSide × HotSide base
	// tiles from tile (HotTX, HotTY).
	HotTX, HotTY, HotSide uint16
	// Churn is how often hot and overview viewers move their viewport.
	Churn time.Duration
	// Reconnect is the mean time between a viewer's reconnects; zero
	// keeps connections open.
	Reconnect time.Duration
	// Ramp spreads the first connections over this time.
	Ramp time.Duration
	// Duration is how long to measure after the ramp.
	Duration time.Duration
	// ConnsPerIP groups viewers under one synthetic X-Forwarded-For
	// address each, for a server that trusts the generator as a proxy.
	// Zero sends no header.
	ConnsPerIP int
}

func (o *Options) defaults() {
	if o.Conns <= 0 {
		o.Conns = 1000
	}
	if o.Hot == 0 && o.Overview == 0 {
		o.Hot, o.Overview = 0.2, 0.3
	}
	if o.AbuseRate <= 0 {
		o.AbuseRate = 50
	}
	if o.ToggleRate <= 0 {
		o.ToggleRate = 8
	}
	if o.HotSide == 0 {
		o.HotTX, o.HotTY, o.HotSide = 254, 254, 4
	}
	if o.Churn <= 0 {
		o.Churn = 3 * time.Second
	}
	if o.Ramp <= 0 {
		o.Ramp = 10 * time.Second
	}
	if o.Duration <= 0 {
		o.Duration = 30 * time.Second
	}
}

type profile uint8

const (
	idle profile = iota
	overview
	hot
	abuser
)

var profileNames = [...]string{"idle", "overview", "hot", "abuser"}

// Run runs the swarm until the ramp and the measured period end, printing
// progress to log every 5 s.
func Run(ctx context.Context, o Options, log io.Writer) (*Report, error) {
	o.defaults()
	base, err := url.Parse(strings.TrimSuffix(o.URL, "/"))
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("loadtest: bad server URL %q", o.URL)
	}
	r := &run{opts: o, base: base, stats: newCounters()}
	r.http = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		MaxIdleConnsPerHost: 256, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	measureFrom := time.Now().Add(o.Ramp)
	end := measureFrom.Add(o.Duration)
	r.measureFrom = measureFrom
	for i := range o.Conns + o.Abusers {
		p := r.profileOf(i)
		delay := time.Duration(float64(o.Ramp) * float64(i) / float64(o.Conns+o.Abusers))
		wg.Go(func() { r.viewer(ctx, i, p, delay, end) })
	}
	wg.Go(func() { r.pollServer(ctx, end, log) })
	wg.Wait()
	return r.report(time.Since(measureFrom)), nil
}

type run struct {
	opts        Options
	base        *url.URL
	http        *http.Client
	stats       *counters
	measureFrom time.Time
}

func (r *run) profileOf(i int) profile {
	if i >= r.opts.Conns {
		return abuser
	}
	f := float64(i%100) / 100
	switch {
	case f < r.opts.Hot:
		return hot
	case f < r.opts.Hot+r.opts.Overview:
		return overview
	}
	return idle
}

// forwardedFor is viewer i's synthetic client address: 10.0.0.0/8 for
// IPv4, grouped ConnsPerIP to an address.
func (r *run) forwardedFor(i int) string {
	if r.opts.ConnsPerIP <= 0 {
		return ""
	}
	n := uint32(i/r.opts.ConnsPerIP) + 1
	return netip.AddrFrom4([4]byte{10, byte(n >> 16), byte(n >> 8), byte(n)}).String()
}

// viewer connects, behaves as its profile until end, and reconnects when
// told to or when the server closes it.
func (r *run) viewer(ctx context.Context, i int, p profile, delay time.Duration, end time.Time) {
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		return
	}
	rng := rand.New(rand.NewPCG(uint64(i), uint64(time.Now().UnixNano())))
	reconnecting := false
	for time.Now().Before(end) && ctx.Err() == nil {
		s, err := r.connect(ctx, i, p, rng)
		if err != nil {
			r.stats.connectFailures.Add(1)
			r.stats.noteError(err)
			time.Sleep(time.Duration(500+rng.IntN(1500)) * time.Millisecond)
			continue
		}
		if reconnecting {
			r.stats.reconnects.Add(1)
		}
		why := s.drive(ctx, end)
		s.close()
		switch why {
		case endReconnect:
			reconnecting = true
		case endDone:
			return
		case endDropped:
			reconnecting = true
			time.Sleep(time.Duration(500+rng.IntN(1500)) * time.Millisecond)
		}
	}
}

// ticket asks the server for a join ticket.
func (r *run) ticket(ctx context.Context, xff string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.base.String()+"/ws-ticket", nil)
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ws-ticket: %s", resp.Status)
	}
	var t struct{ URL string }
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return "", err
	}
	u := *r.base
	u.Scheme = map[string]string{"https": "wss"}[r.base.Scheme]
	if u.Scheme == "" {
		u.Scheme = "ws"
	}
	ref, err := url.Parse(t.URL)
	if err != nil {
		return "", err
	}
	return u.ResolveReference(ref).String(), nil
}

func (r *run) pollServer(ctx context.Context, end time.Time, log io.Writer) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if now.After(end) {
				return
			}
			var st serverStats
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.base.String()+"/v1/stats", nil)
			if resp, err := r.http.Do(req); err == nil {
				err = json.NewDecoder(resp.Body).Decode(&st)
				_ = resp.Body.Close()
				if err == nil && now.After(r.measureFrom) {
					r.stats.addServer(st)
				}
			}
			if n++; n%5 == 0 && log != nil {
				phase := "ramp"
				if now.After(r.measureFrom) {
					phase = "measure"
				}
				_, _ = fmt.Fprintf(log, "%-7s open %5d  toggles %7d  applied/s %6.0f  tick p50 %5.2fms p99 %5.2fms  rss %4d MiB  heap %3d MiB  goroutines %5d  drops %d\n",
					phase, r.stats.open.Load(), r.stats.togglesSent.Load(), st.ClicksPerSec,
					ms(st.TickP50), ms(st.TickP99), st.RSS>>20, st.HeapAlloc>>20, st.Goroutines, r.stats.dropped.Load())
			}
		}
	}
}

// serverStats is the part of /v1/stats the report uses.
type serverStats struct {
	Viewers      int           `json:"viewers"`
	ClicksPerSec float64       `json:"clicksPerSec"`
	HeapAlloc    uint64        `json:"heapAlloc"`
	MemTotal     uint64        `json:"memTotal"`
	RSS          uint64        `json:"rss"`
	GCPauseP99   time.Duration `json:"gcPauseP99Ns"`
	NumGC        uint64        `json:"numGC"`
	Goroutines   int           `json:"goroutines"`
	TickP50      time.Duration `json:"tickP50Ns"`
	TickP99      time.Duration `json:"tickP99Ns"`
	EgressBps    uint64        `json:"egressBps"`
	CPU          float64       `json:"cpu"`
	Evictions    uint64        `json:"evictions"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// dialWS opens the WebSocket for url with the obc.v1 subprotocol.
func dialWS(ctx context.Context, wsURL, xff string) (*websocket.Conn, error) {
	hdr := http.Header{}
	if xff != "" {
		hdr.Set("X-Forwarded-For", xff)
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}, HTTPHeader: hdr})
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial: %s", resp.Status)
		}
		return nil, err
	}
	ws.SetReadLimit(proto.MaxServerMessage)
	return ws, nil
}

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return d[min(len(d)-1, int(float64(len(d))*p))]
}
