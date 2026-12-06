package proto

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math/bits"
	"math/rand/v2"
	"testing"
)

func clientMsg(frames ...ClientFrame) []byte {
	var b []byte
	for _, f := range frames {
		b = AppendClient(b, f)
	}
	return b
}

func TestDecodeClientRejectsEveryMalformedClass(t *testing.T) {
	toggle := clientMsg(ClientFrame{Op: OpToggle, Toggle: Toggle{X: 1, Y: 2, V: true, CSeq: 3}})
	patch := func(b []byte, i int, v byte) []byte {
		b = bytes.Clone(b)
		b[i] = v
		return b
	}
	var many []byte
	for range MaxClientFrames + 1 {
		many = AppendClient(many, ClientFrame{Op: OpPing})
	}
	for _, tc := range []struct {
		name string
		msg  []byte
		want error
	}{
		{"empty", nil, ErrEmpty},
		{"over 256 bytes", make([]byte, MaxClientMessage+1), ErrTooLarge},
		{"17 frames", many, ErrTooManyFrames},
		{"short header", []byte{0x12, 0, 4}, ErrTruncated},
		{"body past the end", toggle[:len(toggle)-1], ErrTruncated},
		{"reserved flag", patch(toggle, 1, 2), ErrFlags},
		{"urgent flag from a client", patch(toggle, 1, FlagUrgent), ErrFlags},
		{"unknown op", patch(toggle, 0, 0x14), ErrUnknownOp},
		{"server op", patch(toggle, 0, byte(OpAck)), ErrUnknownOp},
		{"toggle length", append(patch(toggle, 2, 9), 0), ErrLength},
		{"ping length", []byte{0x12, 0, 3, 0, 1, 2, 3}, ErrLength},
		{"toggle x past the world", clientMsg(ClientFrame{Op: OpToggle, Toggle: Toggle{X: 1 << 15}}), ErrRange},
		{"toggle value 2", patch(toggle, 8, 2), ErrRange},
		{"toggle pad byte", patch(toggle, 9, 1), ErrRange},
		{"viewport slot 2", clientMsg(ClientFrame{Op: OpViewport, Viewport: Viewport{Slot: 2}}), ErrRange},
		{"viewport lod 10", clientMsg(ClientFrame{Op: OpViewport, Viewport: Viewport{LOD: 10}}), ErrRange},
		{"viewport past lod side", clientMsg(ClientFrame{Op: OpViewport, Viewport: Viewport{LOD: 9, X1: 1}}), ErrRange},
		{"resync tile past the world", clientMsg(ClientFrame{Op: OpResync, Resync: Resync{TX: 512}}), ErrRange},
		{"resync pad byte", patch(clientMsg(ClientFrame{Op: OpResync}), 5, 1), ErrRange},
		{"bad frame after a good one", append(clientMsg(ClientFrame{Op: OpPing}), 0x99, 0, 0, 0), ErrUnknownOp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeClient(tc.msg, nil); !errors.Is(err, tc.want) {
				t.Fatalf("DecodeClient(%x) = %v, want %v", tc.msg, err, tc.want)
			}
		})
	}
}

func TestDecodeClientRoundTripAndNoAlloc(t *testing.T) {
	msg := clientMsg(
		ClientFrame{Op: OpViewport, Viewport: Viewport{Slot: 1, LOD: 7, X0: 0, Y0: 0, X1: 3, Y1: 3}},
		ClientFrame{Op: OpToggle, Toggle: Toggle{X: 32767, Y: 0, V: true, CSeq: 65535}},
		ClientFrame{Op: OpPing, Ping: Ping{T: 0xdeadbeef}},
		ClientFrame{Op: OpResync, Resync: Resync{LOD: 0, TX: 511, TY: 511}},
	)
	dst := make([]ClientFrame, 0, MaxClientFrames)
	frames, err := DecodeClient(msg, dst)
	if err != nil || len(frames) != 4 {
		t.Fatalf("DecodeClient = %d frames, %v", len(frames), err)
	}
	var again []byte
	for _, f := range frames {
		again = AppendClient(again, f)
	}
	if !bytes.Equal(again, msg) {
		t.Fatalf("re-encoded %x, want %x", again, msg)
	}
	if n := testing.AllocsPerRun(100, func() { _, _ = DecodeClient(msg, dst[:0]) }); n != 0 {
		t.Fatalf("DecodeClient allocates %v times", n)
	}
	bad := []byte{0x99, 0, 0, 0}
	if n := testing.AllocsPerRun(100, func() { _, _ = DecodeClient(bad, dst[:0]) }); n != 0 {
		t.Fatalf("DecodeClient allocates %v times on an error", n)
	}
}

// FuzzDecodeClient checks that no input panics, that a message never
// yields more than MaxClientFrames frames, that decoding stays within dst,
// and that every accepted message re-encodes to itself.
func FuzzDecodeClient(f *testing.F) {
	f.Add(clientMsg(ClientFrame{Op: OpToggle, Toggle: Toggle{X: 5, Y: 6, V: true}}))
	f.Add(clientMsg(ClientFrame{Op: OpViewport, Viewport: Viewport{LOD: 3, X1: 63, Y1: 63}}, ClientFrame{Op: OpPing}))
	f.Add([]byte{0x13, 0, 6, 0, 9, 0, 0, 0, 0, 0})
	f.Add([]byte{})
	dst := make([]ClientFrame, 0, MaxClientFrames)
	f.Fuzz(func(t *testing.T, msg []byte) {
		frames, err := DecodeClient(msg, dst[:0])
		if len(frames) > MaxClientFrames || cap(frames) != MaxClientFrames {
			t.Fatalf("%d frames, cap %d", len(frames), cap(frames))
		}
		if err != nil {
			return
		}
		var again []byte
		for _, fr := range frames {
			again = AppendClient(again, fr)
		}
		if !bytes.Equal(again, msg) {
			t.Fatalf("accepted %x but re-encodes to %x", msg, again)
		}
	})
}

func randomTile(r *rand.Rand, density float64) *[WordsPerTile]uint64 {
	var w [WordsPerTile]uint64
	for i := range w {
		for b := range 64 {
			if r.Float64() < density {
				w[i] |= 1 << b
			}
		}
	}
	return &w
}

func decodeOne(t *testing.T, msg []byte) ServerFrame {
	t.Helper()
	var out []ServerFrame
	if err := DecodeServer(msg, func(f *ServerFrame) error { out = append(out, *f); return nil }); err != nil {
		t.Fatalf("DecodeServer(%x): %v", msg, err)
	}
	if len(out) != 1 {
		t.Fatalf("%d frames, want 1", len(out))
	}
	return out[0]
}

func TestTileRoundTripPicksTheSmallestEncoding(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[Enc]bool{}
	for _, d := range []float64{0, 0.001, 0.01, 0.06, 0.2, 0.5, 0.94, 0.99, 0.999, 1} {
		for range 20 {
			words := randomTile(r, d)
			msg := AppendTile(nil, 7, 9, 42, words)
			f := decodeOne(t, msg)
			if f.Op != OpTile || f.Tile.TX != 7 || f.Tile.TY != 9 || f.Tile.Seq != 42 {
				t.Fatalf("header = %+v", f.Tile)
			}
			var got [WordsPerTile]uint64
			f.Tile.Bits(&got)
			if got != *words {
				t.Fatalf("density %v enc %d: tile does not round-trip", d, f.Tile.Enc)
			}
			p := 0
			for _, w := range words {
				p += bits.OnesCount64(w)
			}
			want := min(512, 2+2*p, 2+2*(4096-p))
			if p == 0 || p == 4096 {
				want = 0
			}
			if len(f.Tile.Payload) != want {
				t.Fatalf("popcount %d: payload %d bytes, smallest is %d", p, len(f.Tile.Payload), want)
			}
			seen[f.Tile.Enc] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("encodings exercised: %v", seen)
	}
}

func TestTileUpdateAppliesAndPrefersTheSmallerFrame(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, flips := range []int{0, 1, 5, 100, 300, 2000} {
		prev := randomTile(r, 0.5)
		cur := *prev
		for range flips {
			b := r.IntN(4096)
			cur[b>>6] ^= 1 << (b & 63)
		}
		msg := AppendTileUpdate(nil, 1, 2, 3, &cur, prev)
		if cur == *prev {
			if len(msg) != 0 {
				t.Fatalf("no change but appended %d bytes", len(msg))
			}
			continue
		}
		f := decodeOne(t, msg)
		got := *prev
		switch f.Op {
		case OpDelta:
			f.Delta.ApplyBits(&got)
		case OpTile:
			f.Tile.Bits(&got)
		}
		if got != cur {
			t.Fatalf("%d flips: %v does not bring the client up to date", flips, f.Op)
		}
		if tile := AppendTile(nil, 1, 2, 3, &cur); len(msg) > len(tile) {
			t.Fatalf("%d flips: sent %d bytes, a TILE is %d", flips, len(msg), len(tile))
		}
	}
}

func TestDensityRoundTripAndUpdate(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	for _, lod := range []uint8{1, 3, 4, 9} {
		for _, nz := range []float64{0, 0.01, 0.3, 1} {
			var cells [TileCells]uint8
			for i := range cells {
				if r.Float64() < nz {
					cells[i] = uint8(1 + r.IntN(int(FullDensity(lod))))
				}
			}
			f := decodeOne(t, AppendDensity(nil, lod, 0, 0, 1, &cells))
			var got [TileCells]uint8
			f.Tile.Density(&got)
			if got != cells {
				t.Fatalf("lod %d nz %v enc %d: density does not round-trip", lod, nz, f.Tile.Enc)
			}
			next := cells
			next[17], next[4000] = FullDensity(lod), 0
			if next == cells {
				continue
			}
			u := decodeOne(t, AppendDensityUpdate(nil, lod, 0, 0, 2, &next, &cells))
			got = cells
			if u.Op == OpDelta {
				u.Delta.ApplyDensity(&got)
			} else {
				u.Tile.Density(&got)
			}
			if got != next {
				t.Fatalf("lod %d: update does not apply", lod)
			}
		}
	}
	var full [TileCells]uint8
	for i := range full {
		full[i] = FullDensity(4)
	}
	if f := decodeOne(t, AppendDensity(nil, 4, 0, 0, 0, &full)); f.Tile.Enc != EncOnes {
		t.Fatalf("a full lod 4 tile is enc %d, want ONES", f.Tile.Enc)
	}
}

func TestFixedFramesHaveTheirSpecifiedBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  []byte
		want string
	}{
		{"ack", AppendAck(nil, Ack{CSeq: 0x0102, Status: AckRateLimited, Cur: true}), "8301040002010201"},
		{"pong", AppendPong(nil, Pong{T: 7, ServerUnixMs: 0x0102030405060708}), "87010c00070000000807060504030201"},
		{"notice", AppendNotice(nil, Notice{Code: NoticeSlow, RetryAfterMs: 1000, Msg: "hi"}), "880109000300e803000002" + "6869"},
		{"toggle", AppendClient(nil, ClientFrame{Op: OpToggle, Toggle: Toggle{X: 0x4000, Y: 1, V: true, CSeq: 9}}), "1100080000400100" + "01000900"},
	} {
		if g := hex.EncodeToString(tc.got); g != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, g, tc.want)
		}
	}
	if n := len(AppendStats(nil, Stats{})); n != HeaderLen+68 {
		t.Errorf("STATS is %d bytes, want 72", n)
	}
	if n := len(AppendHello(nil, Hello{})); n != HeaderLen+32 {
		t.Errorf("HELLO is %d bytes, want 36", n)
	}
}

func TestDecodeServerSkipsUnknownOpsAndRejectsBadPayloads(t *testing.T) {
	msg := append([]byte{0xf0, 0, 2, 0, 9, 9}, AppendPong(nil, Pong{T: 1})...)
	var ops []Op
	if err := DecodeServer(msg, func(f *ServerFrame) error { ops = append(ops, f.Op); return nil }); err != nil || len(ops) != 1 || ops[0] != OpPong {
		t.Fatalf("ops %v, err %v", ops, err)
	}
	var w [WordsPerTile]uint64
	w[0] = 1
	tile := AppendTile(nil, 0, 0, 0, &w)
	tile[HeaderLen+tileHdrLen] = 2 // claims two set bits, carries one
	if err := DecodeServer(tile, func(*ServerFrame) error { return nil }); !errors.Is(err, ErrBadPayload) {
		t.Fatalf("short sparse payload: %v", err)
	}
}
