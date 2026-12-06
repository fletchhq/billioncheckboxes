package proto

import "math/bits"

// Hello is the HELLO frame, the server's first frame on a connection.
type Hello struct {
	Flags        uint8
	TickHz       uint8
	StatsHz      uint8
	ConnID       uint32
	ToggleRate   uint16
	ToggleBurst  uint16
	MaxTilesMain uint16
	MaxTilesMini uint16
	ServerUnixMs uint64
	BuildID      uint32
}

// Ack is the ACK frame: the outcome of a TOGGLE and the box's value now.
type Ack struct {
	CSeq   uint16
	Status AckStatus
	Cur    bool
}

// Stats is the STATS frame, sent once a second.
type Stats struct {
	Checked      uint32
	ClicksPerSec uint32
	Viewers      uint32
	PeakViewers  uint32
	HeapAlloc    uint64
	MemTotal     uint64
	RSS          uint64
	GCPauseP99Us uint32
	NumGC        uint32
	Goroutines   uint32
	UptimeS      uint32
	TickP99Us    uint32
	EgressBps    uint32
	CPUPermille  uint16
	Evictions    uint16
}

// Hotspot is one entry of a HOTSPOTS frame.
type Hotspot struct {
	TX, TY uint16
	// HeatX16 is the tile's changes per second times 16.
	HeatX16 uint16
	// Viewers is the number of connections showing the tile.
	Viewers uint16
}

// Spark is one recently changed box in a SPARKS frame.
type Spark struct {
	X uint16 `json:"x"`
	Y uint16 `json:"y"`
}

// Pong is the PONG frame.
type Pong struct {
	T            uint32
	ServerUnixMs uint64
}

// Notice is the NOTICE frame.
type Notice struct {
	Code         NoticeCode
	RetryAfterMs uint32
	Msg          string
}

// Frame list limits.
const (
	MaxHotspots = 16
	MaxSparks   = 32
	maxNotice   = 255
)

// AppendHello appends a HELLO frame.
func AppendHello(dst []byte, h Hello) []byte {
	dst = appendHeader(dst, OpHello, FlagUrgent, helloLen)
	dst = append(dst, Version, h.Flags, TileBits, WorldBits, MaxLOD, h.TickHz, h.StatsHz, 0)
	dst = appendU32(dst, h.ConnID)
	for _, v := range [4]uint16{h.ToggleRate, h.ToggleBurst, h.MaxTilesMain, h.MaxTilesMini} {
		dst = appendU16(dst, v)
	}
	dst = appendU64(dst, h.ServerUnixMs)
	return appendU32(dst, h.BuildID)
}

// AppendAck appends an ACK frame.
func AppendAck(dst []byte, a Ack) []byte {
	dst = appendU16(appendHeader(dst, OpAck, FlagUrgent, ackLen), a.CSeq)
	return append(dst, byte(a.Status), boolByte(a.Cur))
}

// AppendStats appends a STATS frame.
func AppendStats(dst []byte, s Stats) []byte {
	dst = appendHeader(dst, OpStats, 0, statsLen)
	for _, v := range [4]uint32{s.Checked, s.ClicksPerSec, s.Viewers, s.PeakViewers} {
		dst = appendU32(dst, v)
	}
	for _, v := range [3]uint64{s.HeapAlloc, s.MemTotal, s.RSS} {
		dst = appendU64(dst, v)
	}
	for _, v := range [6]uint32{s.GCPauseP99Us, s.NumGC, s.Goroutines, s.UptimeS, s.TickP99Us, s.EgressBps} {
		dst = appendU32(dst, v)
	}
	return appendU16(appendU16(dst, s.CPUPermille), s.Evictions)
}

// AppendHotspots appends a HOTSPOTS frame of the first MaxHotspots of hs.
func AppendHotspots(dst []byte, hs []Hotspot) []byte {
	hs = hs[:min(len(hs), MaxHotspots)]
	dst = appendHeader(dst, OpHotspots, 0, 4+8*len(hs))
	dst = append(dst, byte(len(hs)), 0, 0, 0)
	for _, h := range hs {
		for _, v := range [4]uint16{h.TX, h.TY, h.HeatX16, h.Viewers} {
			dst = appendU16(dst, v)
		}
	}
	return dst
}

// AppendSparks appends a SPARKS frame of the last MaxSparks of ss.
func AppendSparks(dst []byte, ss []Spark) []byte {
	ss = ss[max(0, len(ss)-MaxSparks):]
	dst = appendHeader(dst, OpSparks, 0, 4+4*len(ss))
	dst = append(dst, byte(len(ss)), 0, 0, 0)
	for _, s := range ss {
		dst = appendU16(appendU16(dst, s.X), s.Y)
	}
	return dst
}

// AppendPong appends a PONG frame.
func AppendPong(dst []byte, p Pong) []byte {
	dst = appendU32(appendHeader(dst, OpPong, FlagUrgent, pongLen), p.T)
	return appendU64(dst, p.ServerUnixMs)
}

// AppendNotice appends a NOTICE frame. A message longer than 255 bytes is
// cut.
func AppendNotice(dst []byte, n Notice) []byte {
	msg := n.Msg[:min(len(n.Msg), maxNotice)]
	dst = appendHeader(dst, OpNotice, FlagUrgent, 7+len(msg))
	dst = appendU32(appendU16(dst, uint16(n.Code)), n.RetryAfterMs)
	return append(append(dst, byte(len(msg))), msg...)
}

func appendTileHeader(dst []byte, op Op, size int, lod uint8, enc Enc, tx, ty, n uint16, seq uint32) []byte {
	dst = appendHeader(dst, op, 0, tileHdrLen+size)
	dst = append(dst, lod, byte(enc))
	dst = appendU16(appendU16(appendU16(dst, tx), ty), n)
	return appendU32(dst, seq)
}

// bitsEncoding picks the smallest encoding of a LOD 0 tile, ties going to
// the lower Enc, and returns its payload size.
func bitsEncoding(words *[WordsPerTile]uint64) (Enc, int) {
	p := 0
	for _, w := range words {
		p += bits.OnesCount64(w)
	}
	switch p {
	case 0:
		return EncZero, 0
	case TileCells:
		return EncOnes, 0
	}
	enc, size := EncRaw, 8*WordsPerTile
	if s := 2 + 2*p; s < size {
		enc, size = EncSparse, s
	}
	if s := 2 + 2*(TileCells-p); s < size {
		enc, size = EncSparseInv, s
	}
	return enc, size
}

// AppendTile appends a LOD 0 TILE frame of base tile (tx, ty) holding
// words, in the smallest encoding.
func AppendTile(dst []byte, tx, ty uint16, seq uint32, words *[WordsPerTile]uint64) []byte {
	enc, size := bitsEncoding(words)
	dst = appendTileHeader(dst, OpTile, size, 0, enc, tx, ty, 0, seq)
	switch enc {
	case EncRaw:
		for _, w := range words {
			dst = appendU64(dst, w)
		}
	case EncSparse, EncSparseInv:
		inv := uint64(0)
		if enc == EncSparseInv {
			inv = ^inv
		}
		dst = appendU16(dst, uint16((size-2)/2))
		for i, w := range words {
			for v := w ^ inv; v != 0; v &= v - 1 {
				dst = appendU16(dst, uint16(i<<6|bits.TrailingZeros64(v)))
			}
		}
	}
	return dst
}

// AppendTileUpdate appends what brings a client holding prev up to cur for
// base tile (tx, ty): a DELTA, or a TILE when that is smaller (ties go to
// the DELTA). It appends nothing when cur equals prev.
func AppendTileUpdate(dst []byte, tx, ty uint16, seq uint32, cur, prev *[WordsPerTile]uint64) []byte {
	n := 0
	for i := range cur {
		n += bits.OnesCount64(cur[i] ^ prev[i])
	}
	if n == 0 {
		return dst
	}
	if _, size := bitsEncoding(cur); size < 2*n {
		return AppendTile(dst, tx, ty, seq, cur)
	}
	dst = appendTileHeader(dst, OpDelta, 2*n, 0, EncZero, tx, ty, uint16(n), seq)
	for i := range cur {
		for v := cur[i] ^ prev[i]; v != 0; v &= v - 1 {
			b := bits.TrailingZeros64(v)
			e := uint16(i<<6 | b)
			if cur[i]&(1<<b) != 0 {
				e |= 1 << 15
			}
			dst = appendU16(dst, e)
		}
	}
	return dst
}

// densityEncoding picks the smallest encoding of a density tile at lod.
func densityEncoding(lod uint8, cells *[TileCells]uint8) (Enc, int) {
	nz, full := 0, 0
	f := FullDensity(lod)
	for _, q := range cells {
		if q != 0 {
			nz++
		}
		if q == f {
			full++
		}
	}
	switch {
	case nz == 0:
		return EncZero, 0
	case full == TileCells:
		return EncOnes, 0
	}
	if s := 2 + 3*nz; s < TileCells {
		return EncSparse, s
	}
	return EncRaw, TileCells
}

// AppendDensity appends a TILE frame of density tile (dx, dy) at lod 1–9,
// in the smallest encoding.
func AppendDensity(dst []byte, lod uint8, dx, dy uint16, seq uint32, cells *[TileCells]uint8) []byte {
	enc, size := densityEncoding(lod, cells)
	dst = appendTileHeader(dst, OpTile, size, lod, enc, dx, dy, 0, seq)
	switch enc {
	case EncRaw:
		dst = append(dst, cells[:]...)
	case EncSparse:
		dst = appendU16(dst, uint16((size-2)/3))
		for i, q := range cells {
			if q != 0 {
				dst = append(appendU16(dst, uint16(i)), q)
			}
		}
	}
	return dst
}

// AppendDensityUpdate is AppendTileUpdate for a density tile at lod 1–9.
func AppendDensityUpdate(dst []byte, lod uint8, dx, dy uint16, seq uint32, cur, prev *[TileCells]uint8) []byte {
	n := 0
	for i := range cur {
		if cur[i] != prev[i] {
			n++
		}
	}
	if n == 0 {
		return dst
	}
	if _, size := densityEncoding(lod, cur); size < 3*n {
		return AppendDensity(dst, lod, dx, dy, seq, cur)
	}
	dst = appendTileHeader(dst, OpDelta, 3*n, lod, EncZero, dx, dy, uint16(n), seq)
	for i := range cur {
		if cur[i] != prev[i] {
			dst = append(appendU16(dst, uint16(i)), cur[i])
		}
	}
	return dst
}
