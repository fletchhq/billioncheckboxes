package proto

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/proto/*.json")

// goldenDir is shared with the browser client's tests, so it sits at the
// repository root.
const goldenDir = "../../../testdata/proto"

// vector is one golden message: its bytes, and either the frames they
// decode to or the error that rejects them.
type vector struct {
	Name   string           `json:"name"`
	Hex    string           `json:"hex"`
	Frames []map[string]any `json:"frames,omitempty"`
	Error  string           `json:"error,omitempty"`
}

var opNames = map[Op]string{
	OpViewport: "VIEWPORT", OpToggle: "TOGGLE", OpPing: "PING", OpResync: "RESYNC",
	OpHello: "HELLO", OpTile: "TILE", OpDelta: "DELTA", OpAck: "ACK", OpStats: "STATS",
	OpHotspots: "HOTSPOTS", OpSparks: "SPARKS", OpPong: "PONG", OpNotice: "NOTICE",
}

var errNames = map[error]string{
	ErrEmpty: "EMPTY", ErrTooLarge: "TOO_LARGE", ErrTooManyFrames: "TOO_MANY_FRAMES", ErrTruncated: "TRUNCATED",
	ErrFlags: "FLAGS", ErrUnknownOp: "UNKNOWN_OP", ErrLength: "LENGTH", ErrRange: "RANGE", ErrBadPayload: "BAD_PAYLOAD",
}

func clientJSON(f ClientFrame) map[string]any {
	m := map[string]any{"op": opNames[f.Op]}
	switch f.Op {
	case OpViewport:
		v := f.Viewport
		m["slot"], m["lod"], m["x0"], m["y0"], m["x1"], m["y1"] = v.Slot, v.LOD, v.X0, v.Y0, v.X1, v.Y1
	case OpToggle:
		m["x"], m["y"], m["v"], m["cseq"] = f.Toggle.X, f.Toggle.Y, boolByte(f.Toggle.V), f.Toggle.CSeq
	case OpPing:
		m["t"] = f.Ping.T
	case OpResync:
		m["lod"], m["tx"], m["ty"] = f.Resync.LOD, f.Resync.TX, f.Resync.TY
	}
	return m
}

// serverJSON describes a frame by what it means, not how it is encoded:
// a TILE lists its set bits or nonzero cells whatever its encoding.
func serverJSON(f *ServerFrame) map[string]any {
	m := map[string]any{"op": opNames[f.Op], "flags": f.Flags}
	switch f.Op {
	case OpHello:
		h := f.Hello
		m["proto"], m["tileBits"], m["worldBits"], m["maxLod"] = Version, TileBits, WorldBits, MaxLOD
		m["helloFlags"], m["tickHz"], m["statsHz"], m["connId"] = h.Flags, h.TickHz, h.StatsHz, h.ConnID
		m["toggleRate"], m["toggleBurst"], m["maxTilesMain"], m["maxTilesMini"] = h.ToggleRate, h.ToggleBurst, h.MaxTilesMain, h.MaxTilesMini
		m["serverUnixMs"], m["buildId"] = h.ServerUnixMs, h.BuildID
	case OpTile:
		t := f.Tile
		m["lod"], m["enc"], m["tx"], m["ty"], m["seq"] = t.LOD, t.Enc, t.TX, t.TY, t.Seq
		if t.LOD == 0 {
			var w [WordsPerTile]uint64
			t.Bits(&w)
			set := []int{}
			for i := range TileCells {
				if w[i>>6]&(1<<(i&63)) != 0 {
					set = append(set, i)
				}
			}
			m["set"] = set
		} else {
			var c [TileCells]uint8
			t.Density(&c)
			cells := [][2]int{}
			for i, q := range c {
				if q != 0 {
					cells = append(cells, [2]int{i, int(q)})
				}
			}
			m["cells"] = cells
		}
	case OpDelta:
		d := f.Delta
		m["lod"], m["tx"], m["ty"], m["seq"] = d.LOD, d.TX, d.TY, d.Seq
		entries := [][2]int{}
		if d.LOD == 0 {
			for i := 0; i < len(d.Entries); i += 2 {
				e := le.Uint16(d.Entries[i:])
				entries = append(entries, [2]int{int(e & 0xfff), int(e >> 15)})
			}
		} else {
			for i := 0; i < len(d.Entries); i += 3 {
				entries = append(entries, [2]int{int(le.Uint16(d.Entries[i:])), int(d.Entries[i+2])})
			}
		}
		m["entries"] = entries
	case OpAck:
		m["cseq"], m["status"], m["cur"] = f.Ack.CSeq, f.Ack.Status, boolByte(f.Ack.Cur)
	case OpStats:
		s := f.Stats
		for k, v := range map[string]any{
			"checked": s.Checked, "clicksPerSec": s.ClicksPerSec, "viewers": s.Viewers, "peakViewers": s.PeakViewers,
			"heapAlloc": s.HeapAlloc, "memTotal": s.MemTotal, "rss": s.RSS, "gcPauseP99Us": s.GCPauseP99Us,
			"numGC": s.NumGC, "goroutines": s.Goroutines, "uptimeS": s.UptimeS, "tickP99Us": s.TickP99Us,
			"egressBps": s.EgressBps, "cpuPermille": s.CPUPermille, "evictions": s.Evictions,
		} {
			m[k] = v
		}
	case OpHotspots:
		spots := [][4]uint16{}
		for _, h := range f.Hotspots {
			spots = append(spots, [4]uint16{h.TX, h.TY, h.HeatX16, h.Viewers})
		}
		m["spots"] = spots
	case OpSparks:
		sparks := [][2]uint16{}
		for _, s := range f.Sparks {
			sparks = append(sparks, [2]uint16{s.X, s.Y})
		}
		m["sparks"] = sparks
	case OpPong:
		m["t"], m["serverUnixMs"] = f.Pong.T, f.Pong.ServerUnixMs
	case OpNotice:
		m["code"], m["retryAfterMs"], m["msg"] = f.Notice.Code, f.Notice.RetryAfterMs, f.Notice.Msg
	}
	return m
}

func clientVector(name string, msg []byte) vector {
	v := vector{Name: name, Hex: hex.EncodeToString(msg)}
	frames, err := DecodeClient(msg, nil)
	if err != nil {
		v.Error = errNames[err]
		return v
	}
	for _, f := range frames {
		v.Frames = append(v.Frames, clientJSON(f))
	}
	return v
}

func serverVector(name string, msg []byte) vector {
	v := vector{Name: name, Hex: hex.EncodeToString(msg)}
	err := DecodeServer(msg, func(f *ServerFrame) error {
		v.Frames = append(v.Frames, serverJSON(f))
		return nil
	})
	if err != nil {
		v.Frames, v.Error = nil, errNames[err]
	}
	return v
}

func tileWith(set ...int) *[WordsPerTile]uint64 {
	var w [WordsPerTile]uint64
	for _, b := range set {
		w[b>>6] |= 1 << (b & 63)
	}
	return &w
}

func allBut(clear ...int) *[WordsPerTile]uint64 {
	w := tileWith(clear...)
	for i := range w {
		w[i] = ^w[i]
	}
	return w
}

func goldenFiles() map[string][]vector {
	stripes := tileWith()
	for i := range stripes {
		stripes[i] = 0x00ff00ff00ff00ff
	}
	var sparse [TileCells]uint8
	sparse[0], sparse[65], sparse[4095] = 1, 200, 255
	var ramp [TileCells]uint8
	for i := range ramp {
		ramp[i] = uint8(i)
	}
	var full16 [TileCells]uint8
	for i := range full16 {
		full16[i] = FullDensity(2)
	}
	prevCells := sparse
	nextCells := sparse
	nextCells[65], nextCells[66] = 0, 3

	twoFrames := AppendClient(AppendClient(nil, ClientFrame{Op: OpPing, Ping: Ping{T: 1}}), ClientFrame{Op: OpToggle, Toggle: Toggle{X: 3, Y: 4}})
	toggle := AppendClient(nil, ClientFrame{Op: OpToggle, Toggle: Toggle{X: 1, Y: 2, V: true, CSeq: 3}})
	var seventeen []byte
	for range MaxClientFrames + 1 {
		seventeen = AppendClient(seventeen, ClientFrame{Op: OpPing})
	}
	withByte := func(b []byte, i int, v byte) []byte {
		b = bytes.Clone(b)
		b[i] = v
		return b
	}

	return map[string][]vector{
		"client.json": {
			clientVector("viewport main lod 0", AppendClient(nil, ClientFrame{Op: OpViewport, Viewport: Viewport{Slot: 0, LOD: 0, X0: 250, Y0: 251, X1: 265, Y1: 262}})),
			clientVector("viewport minimap lod 7", AppendClient(nil, ClientFrame{Op: OpViewport, Viewport: Viewport{Slot: 1, LOD: 7, X1: 3, Y1: 3}})),
			clientVector("viewport clear", AppendClient(nil, ClientFrame{Op: OpViewport, Viewport: Viewport{X0: 1, X1: 0}})),
			clientVector("toggle on", toggle),
			clientVector("toggle off at the far corner", AppendClient(nil, ClientFrame{Op: OpToggle, Toggle: Toggle{X: 32767, Y: 32767, CSeq: 65535}})),
			clientVector("ping", AppendClient(nil, ClientFrame{Op: OpPing, Ping: Ping{T: 0x01020304}})),
			clientVector("resync", AppendClient(nil, ClientFrame{Op: OpResync, Resync: Resync{LOD: 3, TX: 63, TY: 1}})),
			clientVector("batch of two", twoFrames),
		},
		"client_invalid.json": {
			clientVector("empty", []byte{}),
			clientVector("17 frames", seventeen),
			clientVector("short header", []byte{0x12, 0, 4}),
			clientVector("body past the end", toggle[:len(toggle)-1]),
			clientVector("flags set", withByte(toggle, 1, 1)),
			clientVector("unknown op", withByte(toggle, 0, 0x7f)),
			clientVector("wrong length", []byte{0x12, 0, 3, 0, 1, 2, 3}),
			clientVector("x past the world", AppendClient(nil, ClientFrame{Op: OpToggle, Toggle: Toggle{X: 32768}})),
			clientVector("value 2", withByte(toggle, 8, 2)),
			clientVector("viewport past lod 9", AppendClient(nil, ClientFrame{Op: OpViewport, Viewport: Viewport{LOD: 9, Y1: 1}})),
		},
		"tile.json": {
			serverVector("lod 0 zero", AppendTile(nil, 0, 0, 1, tileWith())),
			serverVector("lod 0 ones", AppendTile(nil, 511, 511, 2, allBut())),
			serverVector("lod 0 sparse", AppendTile(nil, 256, 128, 3, tileWith(0, 63, 64, 4095))),
			serverVector("lod 0 sparse inverse", AppendTile(nil, 1, 2, 4, allBut(5, 4000))),
			serverVector("lod 0 raw", AppendTile(nil, 3, 4, 5, stripes)),
			serverVector("lod 5 sparse density", AppendDensity(nil, 5, 15, 0, 6, &sparse)),
			serverVector("lod 4 raw density", AppendDensity(nil, 4, 31, 31, 7, &ramp)),
			serverVector("lod 2 ones density", AppendDensity(nil, 2, 0, 127, 8, &full16)),
		},
		"delta.json": {
			serverVector("lod 0 delta", AppendTileUpdate(nil, 10, 20, 99, allBut(7), allBut(9))),
			serverVector("lod 0 update that is a tile", AppendTileUpdate(nil, 10, 20, 100, tileWith(1), tileWith(2, 3, 4))),
			serverVector("lod 6 delta", AppendDensityUpdate(nil, 6, 7, 7, 101, &nextCells, &prevCells)),
		},
		"control.json": {
			serverVector("hello", AppendHello(nil, Hello{TickHz: 20, StatsHz: 1, ConnID: 77, ToggleRate: 10, ToggleBurst: 20, MaxTilesMain: 192, MaxTilesMini: 16, ServerUnixMs: 1796000000000, BuildID: 0xc0ffee})),
			serverVector("ack applied", AppendAck(nil, Ack{CSeq: 3, Status: AckApplied, Cur: true})),
			serverVector("ack rate limited", AppendAck(nil, Ack{CSeq: 4, Status: AckRateLimited})),
			serverVector("stats", AppendStats(nil, Stats{Checked: 123456, ClicksPerSec: 950, Viewers: 1200, PeakViewers: 4000,
				HeapAlloc: 20 << 20, MemTotal: 48 << 20, RSS: 180 << 20, GCPauseP99Us: 210, NumGC: 33, Goroutines: 2450,
				UptimeS: 86400, TickP99Us: 4100, EgressBps: 5_000_000, CPUPermille: 375, Evictions: 2})),
			serverVector("hotspots", AppendHotspots(nil, []Hotspot{{TX: 256, TY: 256, HeatX16: 1600, Viewers: 40}, {TX: 1, TY: 2, HeatX16: 16, Viewers: 0}})),
			serverVector("sparks", AppendSparks(nil, []Spark{{X: 16384, Y: 16385}, {X: 0, Y: 32767}})),
			serverVector("pong", AppendPong(nil, Pong{T: 1234, ServerUnixMs: 1796000000123})),
			serverVector("notice restarting", AppendNotice(nil, Notice{Code: NoticeRestarting, RetryAfterMs: 2000, Msg: "restarting"})),
			serverVector("batch with an unknown op", append(append(AppendAck(nil, Ack{CSeq: 1}), 0xf0, 0, 1, 0, 0xaa), AppendPong(nil, Pong{T: 2})...)),
		},
	}
}

func TestGoldenVectors(t *testing.T) {
	for name, vectors := range goldenFiles() {
		want := []byte("{\"vectors\": [\n")
		for i, v := range vectors {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			want = append(append(want, "  "...), b...)
			if i < len(vectors)-1 {
				want = append(want, ',')
			}
			want = append(want, '\n')
		}
		want = append(want, "]}\n"...)
		path := filepath.Join(goldenDir, name)
		if *update {
			if err := os.MkdirAll(goldenDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (run go test -run TestGoldenVectors -update)", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from what the codec produces now; if the change is intended, rerun with -update and bump the protocol version for a breaking change", path)
		}
		for _, v := range vectors {
			if v.Error == "" && len(v.Frames) == 0 {
				t.Errorf("%s %q decodes to nothing", name, v.Name)
			}
		}
	}
}
