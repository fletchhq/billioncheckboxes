package proto

import "errors"

// Errors for a malformed client message. Each one closes the connection
// with 1008; the error text is the close reason. They are plain values, so
// decoding never allocates.
var (
	ErrEmpty         = errors.New("obc: empty message")
	ErrTooLarge      = errors.New("obc: message too large")
	ErrTooManyFrames = errors.New("obc: too many frames")
	ErrTruncated     = errors.New("obc: truncated frame")
	ErrFlags         = errors.New("obc: reserved flags set")
	ErrUnknownOp     = errors.New("obc: unknown op")
	ErrLength        = errors.New("obc: wrong frame length")
	ErrRange         = errors.New("obc: field out of range")
)

// Viewport is a VIEWPORT frame: the tiles a slot shows, an inclusive
// rectangle in tiles of lod. X1 < X0 or Y1 < Y0 clears the slot.
type Viewport struct {
	// Slot is 0 for the main view and 1 for the minimap.
	Slot uint8
	LOD  uint8
	X0   uint16
	Y0   uint16
	X1   uint16
	Y1   uint16
}

// Empty reports whether v clears its slot.
func (v Viewport) Empty() bool { return v.X1 < v.X0 || v.Y1 < v.Y0 }

// Toggle is a TOGGLE frame: set box (X, Y) to V.
type Toggle struct {
	X, Y uint16
	V    bool
	// CSeq is the client's sequence number, echoed in the ACK.
	CSeq uint16
}

// Ping is a PING frame.
type Ping struct {
	// T is the client's clock in ms, echoed in the PONG.
	T uint32
}

// Resync is a RESYNC frame: a request for a fresh TILE.
type Resync struct {
	LOD    uint8
	TX, TY uint16
}

// ClientFrame is one decoded client frame. Op says which field is set.
type ClientFrame struct {
	Op       Op
	Viewport Viewport
	Toggle   Toggle
	Ping     Ping
	Resync   Resync
}

// Slots.
const (
	SlotMain    = 0
	SlotMinimap = 1
)

// DecodeClient appends the frames of msg to dst. It checks every field: a
// message is accepted only when every frame is well formed and in range, so
// AppendClient of the result gives back msg. It does not allocate when dst
// has room for MaxClientFrames frames.
func DecodeClient(msg []byte, dst []ClientFrame) ([]ClientFrame, error) {
	return DecodeClientLimit(msg, dst, MaxClientMessage, MaxClientFrames)
}

// DecodeClientLimit is DecodeClient with other message limits, for a
// connection the server exempts from the usual ones.
func DecodeClientLimit(msg []byte, dst []ClientFrame, maxBytes, maxFrames int) ([]ClientFrame, error) {
	switch {
	case len(msg) == 0:
		return dst, ErrEmpty
	case len(msg) > maxBytes:
		return dst, ErrTooLarge
	}
	for n := 0; len(msg) > 0; n++ {
		if n == maxFrames {
			return dst, ErrTooManyFrames
		}
		if len(msg) < HeaderLen {
			return dst, ErrTruncated
		}
		op, flags, size := Op(msg[0]), msg[1], int(le.Uint16(msg[2:]))
		if flags != 0 {
			return dst, ErrFlags
		}
		if len(msg)-HeaderLen < size {
			return dst, ErrTruncated
		}
		f, err := decodeClientFrame(op, msg[HeaderLen:HeaderLen+size])
		if err != nil {
			return dst, err
		}
		dst = append(dst, f)
		msg = msg[HeaderLen+size:]
	}
	return dst, nil
}

func decodeClientFrame(op Op, b []byte) (ClientFrame, error) {
	f := ClientFrame{Op: op}
	var want int
	switch op {
	case OpViewport:
		want = viewportLen
	case OpToggle:
		want = toggleLen
	case OpPing:
		want = pingLen
	case OpResync:
		want = resyncLen
	default:
		return f, ErrUnknownOp
	}
	if len(b) != want {
		return f, ErrLength
	}
	switch op {
	case OpViewport:
		v := Viewport{Slot: b[0], LOD: b[1], X0: le.Uint16(b[2:]), Y0: le.Uint16(b[4:]), X1: le.Uint16(b[6:]), Y1: le.Uint16(b[8:])}
		if v.Slot > SlotMinimap || v.LOD > MaxLOD {
			return f, ErrRange
		}
		if side := LODSide(v.LOD); v.X0 >= side || v.Y0 >= side || v.X1 >= side || v.Y1 >= side {
			return f, ErrRange
		}
		f.Viewport = v
	case OpToggle:
		t := Toggle{X: le.Uint16(b[0:]), Y: le.Uint16(b[2:]), V: b[4] == 1, CSeq: le.Uint16(b[6:])}
		if t.X >= worldSide || t.Y >= worldSide || b[4] > 1 || b[5] != 0 {
			return f, ErrRange
		}
		f.Toggle = t
	case OpPing:
		f.Ping = Ping{T: le.Uint32(b)}
	case OpResync:
		r := Resync{LOD: b[0], TX: le.Uint16(b[2:]), TY: le.Uint16(b[4:])}
		if r.LOD > MaxLOD || b[1] != 0 {
			return f, ErrRange
		}
		if side := LODSide(r.LOD); r.TX >= side || r.TY >= side {
			return f, ErrRange
		}
		f.Resync = r
	}
	return f, nil
}

// AppendClient appends f, encoded, to dst.
func AppendClient(dst []byte, f ClientFrame) []byte {
	switch f.Op {
	case OpViewport:
		v := f.Viewport
		dst = appendHeader(dst, OpViewport, 0, viewportLen)
		dst = append(dst, v.Slot, v.LOD)
		for _, c := range [4]uint16{v.X0, v.Y0, v.X1, v.Y1} {
			dst = appendU16(dst, c)
		}
	case OpToggle:
		t := f.Toggle
		dst = appendHeader(dst, OpToggle, 0, toggleLen)
		dst = appendU16(appendU16(dst, t.X), t.Y)
		dst = append(dst, boolByte(t.V), 0)
		dst = appendU16(dst, t.CSeq)
	case OpPing:
		dst = appendU32(appendHeader(dst, OpPing, 0, pingLen), f.Ping.T)
	case OpResync:
		r := f.Resync
		dst = append(appendHeader(dst, OpResync, 0, resyncLen), r.LOD, 0)
		dst = appendU16(appendU16(dst, r.TX), r.TY)
	default:
		panic("proto: AppendClient of a server op")
	}
	return dst
}

func boolByte(v bool) byte {
	if v {
		return 1
	}
	return 0
}
