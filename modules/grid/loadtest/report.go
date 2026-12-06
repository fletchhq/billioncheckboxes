package loadtest

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// counters are shared by every session of a run.
type counters struct {
	open            atomic.Int64
	connectFailures atomic.Int64
	dropped         atomic.Int64
	reconnects      atomic.Int64
	churns          atomic.Int64
	togglesSent     atomic.Int64
	abuserPassed    atomic.Int64
	msgsIn          atomic.Uint64
	bytesIn         atomic.Uint64
	acks            [5]atomic.Int64
	frames          [256]atomic.Uint64

	mu      sync.Mutex
	closes  map[string]int
	errs    map[string]int
	rtts    []time.Duration
	props   []time.Duration
	server  []serverStats
	maxOpen int64
}

func newCounters() *counters {
	return &counters{closes: map[string]int{}, errs: map[string]int{}}
}

func (c *counters) noteClose(code websocket.StatusCode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if code == -1 {
		c.closes["no close frame"]++
		return
	}
	c.closes[strconv.Itoa(int(code))]++
}

func (c *counters) noteError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	msg := err.Error()
	if len(msg) > 80 {
		msg = msg[:80]
	}
	c.errs[msg]++
}

func (c *counters) addLatencies(p profile, rtts, props []time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p == hot {
		c.rtts = append(c.rtts, rtts...)
		c.props = append(c.props, props...)
	}
}

func (c *counters) addServer(s serverStats) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.server = append(c.server, s)
	c.maxOpen = max(c.maxOpen, c.open.Load())
}

// Report is the outcome of a run. Latencies and rates cover the measured
// period after the ramp.
type Report struct {
	Options   Options        `json:"options"`
	Measured  time.Duration  `json:"measuredNs"`
	Profiles  map[string]int `json:"profiles"`
	MaxOpen   int64          `json:"maxOpen"`
	OpenAtEnd int64          `json:"openAtEnd"`
	// Dropped counts connections the server closed or lost that the
	// viewer did not ask to close, by close code.
	Dropped         int64          `json:"dropped"`
	CloseCodes      map[string]int `json:"closeCodes"`
	ConnectFailures int64          `json:"connectFailures"`
	Errors          map[string]int `json:"errors"`
	Reconnects      int64          `json:"reconnects"`
	ViewportChurns  int64          `json:"viewportChurns"`

	TogglesSent  int64             `json:"togglesSent"`
	Acks         map[string]int64  `json:"acks"`
	AbuserPassed int64             `json:"abuserPassed"`
	AckRTTP50    time.Duration     `json:"ackRttP50Ns"`
	AckRTTP99    time.Duration     `json:"ackRttP99Ns"`
	PropagateP50 time.Duration     `json:"propagateP50Ns"`
	PropagateP99 time.Duration     `json:"propagateP99Ns"`
	Propagated   int               `json:"propagated"`
	MsgsIn       uint64            `json:"msgsIn"`
	BytesIn      uint64            `json:"bytesIn"`
	FramesIn     map[string]uint64 `json:"framesIn"`

	// Server is what /v1/stats reported during the measured period.
	Server ServerSummary `json:"server"`
}

// ServerSummary condenses the server's 1 Hz samples.
type ServerSummary struct {
	Samples       int           `json:"samples"`
	MaxViewers    int           `json:"maxViewers"`
	AppliedPerSec float64       `json:"appliedPerSecMean"`
	TickP50Median time.Duration `json:"tickP50MedianNs"`
	TickP99Median time.Duration `json:"tickP99MedianNs"`
	TickP99Max    time.Duration `json:"tickP99MaxNs"`
	RSSMax        uint64        `json:"rssMax"`
	HeapAllocMax  uint64        `json:"heapAllocMax"`
	MemTotalMax   uint64        `json:"memTotalMax"`
	GoroutinesMax int           `json:"goroutinesMax"`
	GCPauseP99Max time.Duration `json:"gcPauseP99MaxNs"`
	GCCycles      uint64        `json:"gcCycles"`
	EgressBpsMean float64       `json:"egressBpsMean"`
	CPUMean       float64       `json:"cpuMean"`
	Evictions     uint64        `json:"evictions"`
}

var ackNames = [...]string{"applied", "noop", "rate_limited", "invalid", "read_only"}

var opNames = map[proto.Op]string{
	proto.OpHello: "HELLO", proto.OpTile: "TILE", proto.OpDelta: "DELTA", proto.OpAck: "ACK", proto.OpStats: "STATS",
	proto.OpHotspots: "HOTSPOTS", proto.OpSparks: "SPARKS", proto.OpPong: "PONG", proto.OpNotice: "NOTICE",
}

func (r *run) report(measured time.Duration) *Report {
	c := r.stats
	c.mu.Lock()
	defer c.mu.Unlock()
	rep := &Report{
		Options: r.opts, Measured: measured, Profiles: map[string]int{},
		MaxOpen: c.maxOpen, OpenAtEnd: c.open.Load(),
		Dropped: c.dropped.Load(), CloseCodes: c.closes, ConnectFailures: c.connectFailures.Load(), Errors: c.errs,
		Reconnects: c.reconnects.Load(), ViewportChurns: c.churns.Load(),
		TogglesSent: c.togglesSent.Load(), Acks: map[string]int64{}, AbuserPassed: c.abuserPassed.Load(),
		AckRTTP50: percentile(c.rtts, 0.5), AckRTTP99: percentile(c.rtts, 0.99),
		PropagateP50: percentile(c.props, 0.5), PropagateP99: percentile(c.props, 0.99), Propagated: len(c.props),
		MsgsIn: c.msgsIn.Load(), BytesIn: c.bytesIn.Load(), FramesIn: map[string]uint64{},
	}
	for i := range r.opts.Conns + r.opts.Abusers {
		rep.Profiles[profileNames[r.profileOf(i)]]++
	}
	for i, name := range ackNames {
		rep.Acks[name] = c.acks[i].Load()
	}
	for op, name := range opNames {
		rep.FramesIn[name] = c.frames[op].Load()
	}
	s := &rep.Server
	s.Samples = len(c.server)
	var p50s, p99s []time.Duration
	for i, st := range c.server {
		s.MaxViewers = max(s.MaxViewers, st.Viewers)
		s.AppliedPerSec += st.ClicksPerSec / float64(len(c.server))
		p50s, p99s = append(p50s, st.TickP50), append(p99s, st.TickP99)
		s.TickP99Max = max(s.TickP99Max, st.TickP99)
		s.RSSMax = max(s.RSSMax, st.RSS)
		s.HeapAllocMax = max(s.HeapAllocMax, st.HeapAlloc)
		s.MemTotalMax = max(s.MemTotalMax, st.MemTotal)
		s.GoroutinesMax = max(s.GoroutinesMax, st.Goroutines)
		s.GCPauseP99Max = max(s.GCPauseP99Max, st.GCPauseP99)
		s.EgressBpsMean += float64(st.EgressBps) / float64(len(c.server))
		s.CPUMean += st.CPU / float64(len(c.server))
		s.Evictions = st.Evictions
		if i > 0 {
			s.GCCycles = st.NumGC - c.server[0].NumGC
		}
	}
	s.TickP50Median, s.TickP99Median = percentile(p50s, 0.5), percentile(p99s, 0.5)
	return rep
}

// Print writes the report for a person.
func (rep *Report) Print(w io.Writer) {
	mib := func(b uint64) string { return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20)) }
	s := rep.Server
	_, _ = fmt.Fprintf(w, "\nmeasured %v after a %v ramp\n", rep.Measured.Round(time.Second), rep.Options.Ramp)
	_, _ = fmt.Fprintf(w, "viewers     %v; max open %d, open at end %d\n", rep.Profiles, rep.MaxOpen, rep.OpenAtEnd)
	_, _ = fmt.Fprintf(w, "drops       %d unexpected closes %v; %d connect failures; %d reconnects; %d viewport churns\n",
		rep.Dropped, rep.CloseCodes, rep.ConnectFailures, rep.Reconnects, rep.ViewportChurns)
	if len(rep.Errors) > 0 {
		keys := make([]string, 0, len(rep.Errors))
		for k := range rep.Errors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = fmt.Fprintf(w, "  error ×%d: %s\n", rep.Errors[k], k)
		}
	}
	_, _ = fmt.Fprintf(w, "toggles     %d sent; acks %v; abusers got %d through\n", rep.TogglesSent, rep.Acks, rep.AbuserPassed)
	_, _ = fmt.Fprintf(w, "latency     ACK RTT p50 %.2fms p99 %.2fms; toggle → own DELTA p50 %.2fms p99 %.2fms (%d samples)\n",
		ms(rep.AckRTTP50), ms(rep.AckRTTP99), ms(rep.PropagateP50), ms(rep.PropagateP99), rep.Propagated)
	_, _ = fmt.Fprintf(w, "received    %d messages, %s, frames %v\n", rep.MsgsIn, mib(rep.BytesIn), rep.FramesIn)
	_, _ = fmt.Fprintf(w, "server      %d samples: viewers max %d, applied %.0f/s, tick p50 %.2fms p99 %.2fms (median of 1 s samples), tick p99 max %.2fms\n",
		s.Samples, s.MaxViewers, s.AppliedPerSec, ms(s.TickP50Median), ms(s.TickP99Median), ms(s.TickP99Max))
	_, _ = fmt.Fprintf(w, "            RSS max %s, HeapAlloc max %s, Go memory max %s, goroutines max %d\n",
		mib(s.RSSMax), mib(s.HeapAllocMax), mib(s.MemTotalMax), s.GoroutinesMax)
	_, _ = fmt.Fprintf(w, "            GC %d cycles, pause p99 max %.3fms; egress %.1f MB/s; CPU %.0f%% of all cores; evictions %d\n",
		s.GCCycles, ms(s.GCPauseP99Max), s.EgressBpsMean/1e6, s.CPUMean*100, s.Evictions)
}
