package hub

import (
	"math"
	"runtime"
	"runtime/metrics"
	"slices"
	"sync"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// GlobalStats is the server's live state, sampled once a second. The hub
// sends it to every viewer as STATS and HOTSPOTS frames; Stats returns the
// same sample for the admin console and the telemetry drawer.
type GlobalStats struct {
	At           time.Time     `json:"at"`
	Uptime       time.Duration `json:"uptimeNs"`
	Checked      int64         `json:"checked"`
	ClicksPerSec float64       `json:"clicksPerSec"`
	// Toggles counts toggles applied over the WebSocket since start.
	Toggles     uint64 `json:"toggles"`
	Viewers     int    `json:"viewers"`
	PeakViewers int    `json:"peakViewers"`
	// HeapAlloc is live heap objects; MemTotal is all memory the Go
	// runtime maps. Neither includes the memory-mapped grid.
	HeapAlloc uint64 `json:"heapAlloc"`
	MemTotal  uint64 `json:"memTotal"`
	// RSS is the process's resident memory, the grid pages it has touched
	// included. Zero where the OS does not report it.
	RSS        uint64        `json:"rss"`
	GCPauseP99 time.Duration `json:"gcPauseP99Ns"`
	NumGC      uint64        `json:"numGC"`
	Goroutines int           `json:"goroutines"`
	TickP50    time.Duration `json:"tickP50Ns"`
	TickP99    time.Duration `json:"tickP99Ns"`
	TickHz     int           `json:"tickHz"`
	EgressBps  uint64        `json:"egressBps"`
	// CPU is the process's share of all the machine's cores, 0 to 1.
	CPU       float64   `json:"cpu"`
	Evictions uint64    `json:"evictions"`
	Hotspots  []Hotspot `json:"hotspots"`
	// Sparks are the boxes changed in the last SPARKS period.
	Sparks []proto.Spark `json:"sparks"`
}

// Hotspot is one of the hottest base tiles.
type Hotspot struct {
	TX uint16 `json:"tx"`
	TY uint16 `json:"ty"`
	// Rate estimates the tile's changes per second.
	Rate float64 `json:"rate"`
	// Viewers is the number of connections showing the tile at LOD 0.
	Viewers int `json:"viewers"`
}

// Wire is the STATS frame of s.
func (s GlobalStats) Wire() proto.Stats {
	u32 := func(v uint64) uint32 { return uint32(min(v, math.MaxUint32)) }
	return proto.Stats{
		Checked:      u32(uint64(s.Checked)),
		ClicksPerSec: u32(uint64(s.ClicksPerSec + 0.5)),
		Viewers:      u32(uint64(s.Viewers)),
		PeakViewers:  u32(uint64(s.PeakViewers)),
		HeapAlloc:    s.HeapAlloc,
		MemTotal:     s.MemTotal,
		RSS:          s.RSS,
		GCPauseP99Us: u32(uint64(s.GCPauseP99.Microseconds())),
		NumGC:        u32(s.NumGC),
		Goroutines:   u32(uint64(s.Goroutines)),
		UptimeS:      u32(uint64(s.Uptime.Seconds())),
		TickP99Us:    u32(uint64(s.TickP99.Microseconds())),
		EgressBps:    u32(s.EgressBps),
		CPUPermille:  uint16(min(s.CPU*1000+0.5, 1000)),
		Evictions:    uint16(min(s.Evictions, math.MaxUint16)),
	}
}

// Stats returns the latest sample.
func (h *Hub) Stats() GlobalStats { return *h.stats.Load() }

var metricNames = []string{
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/total:bytes",
	"/gc/cycles/total:gc-cycles",
	"/sched/goroutines:goroutines",
	"/sched/pauses/total/gc:seconds",
}

// sampler turns counters into rates between samples.
type sampler struct {
	h       *Hub
	samples []metrics.Sample
	start   time.Time

	last       time.Time
	lastClicks uint64
	lastEgress uint64
	lastCPU    time.Duration
	lastPauses []uint64
	pauseP99   time.Duration

	mu     sync.Mutex
	sparks []proto.Spark
}

func newSampler(h *Hub) *sampler {
	s := &sampler{h: h, start: time.Now(), samples: make([]metrics.Sample, len(metricNames))}
	for i, n := range metricNames {
		s.samples[i].Name = n
	}
	return s
}

func (s *sampler) setSparks(sp []proto.Spark) {
	s.mu.Lock()
	s.sparks = slices.Clone(sp)
	s.mu.Unlock()
}

func (s *sampler) sample(now time.Time) GlobalStats {
	h := s.h
	metrics.Read(s.samples)
	st := GlobalStats{
		At:          now,
		Uptime:      now.Sub(s.start),
		Checked:     h.grid.Count(),
		Toggles:     h.toggles.Load(),
		PeakViewers: int(h.peak.Load()),
		HeapAlloc:   s.samples[0].Value.Uint64(),
		MemTotal:    s.samples[1].Value.Uint64(),
		NumGC:       s.samples[2].Value.Uint64(),
		Goroutines:  int(s.samples[3].Value.Uint64()),
		RSS:         processRSS(),
		TickHz:      h.tickHz(),
		Evictions:   h.evictions.Load(),
	}
	h.connMu.RLock()
	st.Viewers = len(h.conns)
	h.connMu.RUnlock()
	st.GCPauseP99 = s.pauseP99Since(s.samples[4].Value.Float64Histogram())
	st.TickP50, st.TickP99 = h.ticks.percentiles()

	clicks, egress, cpu := h.grid.Clicks(), h.egress.Load(), processCPU()
	if !s.last.IsZero() {
		dt := now.Sub(s.last).Seconds()
		st.ClicksPerSec = float64(clicks-s.lastClicks) / dt
		st.EgressBps = uint64(float64(egress-s.lastEgress) / dt)
		st.CPU = (cpu - s.lastCPU).Seconds() / dt / float64(runtime.NumCPU())
	}
	s.last, s.lastClicks, s.lastEgress, s.lastCPU = now, clicks, egress, cpu

	shards := make([]*engine.Hotspots, len(h.shards))
	for i, sh := range h.shards {
		shards[i] = sh.hot
	}
	for _, hs := range engine.MergeTop(proto.MaxHotspots, now, shards...) {
		st.Hotspots = append(st.Hotspots, Hotspot{
			TX: uint16(hs.Tile & 511), TY: uint16(hs.Tile >> 9),
			Rate: hs.Rate, Viewers: int(h.viewers[hs.Tile].Load()),
		})
	}
	s.mu.Lock()
	st.Sparks = s.sparks
	s.mu.Unlock()
	return st
}

// pauseP99Since is the 99th percentile of the GC pauses since the last
// sample, or the previous value when there were none.
func (s *sampler) pauseP99Since(hist *metrics.Float64Histogram) time.Duration {
	counts := hist.Counts
	if s.lastPauses == nil {
		s.lastPauses = make([]uint64, len(counts))
	}
	var total uint64
	delta := make([]uint64, len(counts))
	for i, c := range counts {
		delta[i] = c - s.lastPauses[i]
		total += delta[i]
	}
	copy(s.lastPauses, counts)
	if total == 0 {
		return s.pauseP99
	}
	want := (total*99 + 99) / 100
	var seen uint64
	for i, d := range delta {
		if seen += d; seen >= want {
			upper := hist.Buckets[i+1]
			if math.IsInf(upper, 1) {
				upper = hist.Buckets[i]
			}
			s.pauseP99 = time.Duration(upper * float64(time.Second))
			break
		}
	}
	return s.pauseP99
}
