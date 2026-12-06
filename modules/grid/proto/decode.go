package proto

import "errors"

// ErrBadPayload is returned for a TILE or DELTA whose payload does not
// match its header.
var ErrBadPayload = errors.New("obc: bad tile payload")

// Tile is a decoded TILE frame. Payload aliases the message.
type Tile struct {
	LOD     uint8
	Enc     Enc
	TX, TY  uint16
	Seq     uint32
	Payload []byte
}

// Delta is a decoded DELTA frame. Entries aliases the message.
type Delta struct {
	LOD     uint8
	TX, TY  uint16
	N       uint16
	Seq     uint32
	Entries []byte
}

// ServerFrame is one decoded server frame. Op says which field is set.
type ServerFrame struct {
	Op       Op
	Flags    uint8
	Hello    Hello
	Tile     Tile
	Delta    Delta
	Ack      Ack
	Stats    Stats
	Hotspots []Hotspot
	Sparks   []Spark
	Pong     Pong
	Notice   Notice
}

// DecodeServer calls fn for each frame of a server message, in order. It
// skips frames with an unknown op, so a client stays compatible with ops a
// later server adds. The frame passed to fn is reused between calls.
func DecodeServer(msg []byte, fn func(*ServerFrame) error) error {
	var f ServerFrame
	for len(msg) > 0 {
		if len(msg) < HeaderLen {
			return ErrTruncated
		}
		op, size := Op(msg[0]), int(le.Uint16(msg[2:]))
		if len(msg)-HeaderLen < size {
			return ErrTruncated
		}
		body := msg[HeaderLen : HeaderLen+size]
		f = ServerFrame{Op: op, Flags: msg[1]}
		known, err := decodeServerFrame(&f, body)
		if err != nil {
			return err
		}
		if known {
			if err := fn(&f); err != nil {
				return err
			}
		}
		msg = msg[HeaderLen+size:]
	}
	return nil
}

func decodeServerFrame(f *ServerFrame, b []byte) (known bool, err error) {
	fixed := 0
	switch f.Op {
	case OpHello:
		fixed = helloLen
	case OpAck:
		fixed = ackLen
	case OpStats:
		fixed = statsLen
	case OpPong:
		fixed = pongLen
	}
	if fixed != 0 && len(b) != fixed {
		return true, ErrLength
	}
	switch f.Op {
	case OpHello:
		if b[0] != Version {
			return true, ErrRange
		}
		f.Hello = Hello{Flags: b[1], TickHz: b[5], StatsHz: b[6], ConnID: le.Uint32(b[8:]),
			ToggleRate: le.Uint16(b[12:]), ToggleBurst: le.Uint16(b[14:]), MaxTilesMain: le.Uint16(b[16:]),
			MaxTilesMini: le.Uint16(b[18:]), ServerUnixMs: le.Uint64(b[20:]), BuildID: le.Uint32(b[28:])}
	case OpAck:
		f.Ack = Ack{CSeq: le.Uint16(b), Status: AckStatus(b[2]), Cur: b[3] == 1}
	case OpStats:
		f.Stats = Stats{
			Checked: le.Uint32(b[0:]), ClicksPerSec: le.Uint32(b[4:]), Viewers: le.Uint32(b[8:]), PeakViewers: le.Uint32(b[12:]),
			HeapAlloc: le.Uint64(b[16:]), MemTotal: le.Uint64(b[24:]), RSS: le.Uint64(b[32:]),
			GCPauseP99Us: le.Uint32(b[40:]), NumGC: le.Uint32(b[44:]), Goroutines: le.Uint32(b[48:]),
			UptimeS: le.Uint32(b[52:]), TickP99Us: le.Uint32(b[56:]), EgressBps: le.Uint32(b[60:]),
			CPUPermille: le.Uint16(b[64:]), Evictions: le.Uint16(b[66:]),
		}
	case OpPong:
		f.Pong = Pong{T: le.Uint32(b), ServerUnixMs: le.Uint64(b[4:])}
	case OpHotspots:
		if len(b) < 4 || int(b[0]) > MaxHotspots || len(b) != 4+8*int(b[0]) {
			return true, ErrLength
		}
		for i := range int(b[0]) {
			e := b[4+8*i:]
			f.Hotspots = append(f.Hotspots, Hotspot{TX: le.Uint16(e), TY: le.Uint16(e[2:]), HeatX16: le.Uint16(e[4:]), Viewers: le.Uint16(e[6:])})
		}
	case OpSparks:
		if len(b) < 4 || int(b[0]) > MaxSparks || len(b) != 4+4*int(b[0]) {
			return true, ErrLength
		}
		for i := range int(b[0]) {
			e := b[4+4*i:]
			f.Sparks = append(f.Sparks, Spark{X: le.Uint16(e), Y: le.Uint16(e[2:])})
		}
	case OpNotice:
		if len(b) < 7 || len(b) != 7+int(b[6]) {
			return true, ErrLength
		}
		f.Notice = Notice{Code: NoticeCode(le.Uint16(b)), RetryAfterMs: le.Uint32(b[2:]), Msg: string(b[7:])}
	case OpTile, OpDelta:
		if len(b) < tileHdrLen {
			return true, ErrLength
		}
		lod, enc, tx, ty, n, seq := b[0], Enc(b[1]), le.Uint16(b[2:]), le.Uint16(b[4:]), le.Uint16(b[6:]), le.Uint32(b[8:])
		if lod > MaxLOD || tx >= LODSide(lod) || ty >= LODSide(lod) {
			return true, ErrRange
		}
		if f.Op == OpTile {
			f.Tile = Tile{LOD: lod, Enc: enc, TX: tx, TY: ty, Seq: seq, Payload: b[tileHdrLen:]}
			return true, f.Tile.check()
		}
		f.Delta = Delta{LOD: lod, TX: tx, TY: ty, N: n, Seq: seq, Entries: b[tileHdrLen:]}
		return true, f.Delta.check(enc)
	default:
		return false, nil
	}
	return true, nil
}

func (t *Tile) check() error {
	p := t.Payload
	switch {
	case t.Enc == EncZero || t.Enc == EncOnes:
		if len(p) != 0 {
			return ErrBadPayload
		}
	case t.Enc == EncRaw && t.LOD == 0:
		if len(p) != 8*WordsPerTile {
			return ErrBadPayload
		}
	case t.Enc == EncRaw:
		if len(p) != TileCells {
			return ErrBadPayload
		}
	case t.Enc == EncSparse && t.LOD > 0:
		if len(p) < 2 || len(p) != 2+3*int(le.Uint16(p)) {
			return ErrBadPayload
		}
		for i := 2; i < len(p); i += 3 {
			if le.Uint16(p[i:]) >= TileCells {
				return ErrBadPayload
			}
		}
	case (t.Enc == EncSparse || t.Enc == EncSparseInv) && t.LOD == 0:
		if len(p) < 2 || len(p) != 2+2*int(le.Uint16(p)) {
			return ErrBadPayload
		}
		for i := 2; i < len(p); i += 2 {
			if le.Uint16(p[i:]) >= TileCells {
				return ErrBadPayload
			}
		}
	default:
		return ErrBadPayload
	}
	return nil
}

func (d *Delta) check(enc Enc) error {
	if enc != EncZero {
		return ErrBadPayload
	}
	size := 2
	if d.LOD > 0 {
		size = 3
	}
	if len(d.Entries) != size*int(d.N) {
		return ErrBadPayload
	}
	for i := 0; i < len(d.Entries); i += size {
		e := le.Uint16(d.Entries[i:])
		if d.LOD == 0 && e&0x7000 != 0 || d.LOD > 0 && e >= TileCells {
			return ErrBadPayload
		}
	}
	return nil
}

// Bits expands a LOD 0 tile into dst.
func (t *Tile) Bits(dst *[WordsPerTile]uint64) {
	var fill uint64
	if t.Enc == EncOnes || t.Enc == EncSparseInv {
		fill = ^fill
	}
	for i := range dst {
		dst[i] = fill
	}
	switch t.Enc {
	case EncRaw:
		for i := range dst {
			dst[i] = le.Uint64(t.Payload[8*i:])
		}
	case EncSparse, EncSparseInv:
		for i := 2; i < len(t.Payload); i += 2 {
			b := le.Uint16(t.Payload[i:])
			dst[b>>6] ^= 1 << (b & 63)
		}
	}
}

// Density expands a density tile into dst.
func (t *Tile) Density(dst *[TileCells]uint8) {
	var fill uint8
	if t.Enc == EncOnes {
		fill = FullDensity(t.LOD)
	}
	for i := range dst {
		dst[i] = fill
	}
	switch t.Enc {
	case EncRaw:
		copy(dst[:], t.Payload)
	case EncSparse:
		for i := 2; i < len(t.Payload); i += 3 {
			dst[le.Uint16(t.Payload[i:])] = t.Payload[i+2]
		}
	}
}

// ApplyBits writes a LOD 0 delta's absolute values into words.
func (d *Delta) ApplyBits(words *[WordsPerTile]uint64) {
	for i := 0; i < len(d.Entries); i += 2 {
		e := le.Uint16(d.Entries[i:])
		w, m := e>>6&63, uint64(1)<<(e&63)
		if e&(1<<15) != 0 {
			words[w] |= m
		} else {
			words[w] &^= m
		}
	}
}

// ApplyDensity writes a density delta's values into cells.
func (d *Delta) ApplyDensity(cells *[TileCells]uint8) {
	for i := 0; i < len(d.Entries); i += 3 {
		cells[le.Uint16(d.Entries[i:])] = d.Entries[i+2]
	}
}
