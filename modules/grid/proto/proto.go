// Package proto is obc.v1, the binary WebSocket protocol of One Billion
// Checkboxes. It encodes and decodes frames and imports nothing outside the
// standard library, so docs/protocol.md and the golden vectors in
// testdata/proto describe all of it.
//
// Every integer is little-endian. A WebSocket message is a batch of frames:
//
//	op u8 | flags u8 | len u16 | body[len]
package proto

import "encoding/binary"

// Subprotocol is the WebSocket subprotocol, and the protocol version.
const Subprotocol = "obc.v1"

// Version is the protocol version carried in HELLO.
const Version = 1

const (
	// HeaderLen is the length of a frame header.
	HeaderLen = 4
	// MaxClientMessage is the largest client message in bytes.
	MaxClientMessage = 256
	// MaxClientFrames is the most frames in one client message.
	MaxClientFrames = 16
	// MaxServerMessage is the largest server message in bytes.
	MaxServerMessage = 256 << 10
)

// World geometry, repeated in HELLO.
const (
	WorldBits    = 15
	TileBits     = 6
	MaxLOD       = 9
	TilesPerSide = 1 << (WorldBits - TileBits)
	WordsPerTile = 64
	TileCells    = 1 << (2 * TileBits)
	worldSide    = 1 << WorldBits
)

// Op is a frame's operation.
type Op uint8

// Client operations.
const (
	OpViewport Op = 0x10
	OpToggle   Op = 0x11
	OpPing     Op = 0x12
	OpResync   Op = 0x13
)

// Server operations.
const (
	OpHello    Op = 0x80
	OpTile     Op = 0x81
	OpDelta    Op = 0x82
	OpAck      Op = 0x83
	OpStats    Op = 0x84
	OpHotspots Op = 0x85
	OpSparks   Op = 0x86
	OpPong     Op = 0x87
	OpNotice   Op = 0x88
)

// FlagUrgent marks a server frame that its writer sends without waiting to
// batch it. Clients ignore it; client frames carry no flags.
const FlagUrgent = 1 << 0

// Enc is a TILE payload encoding.
type Enc uint8

// TILE encodings.
const (
	EncZero      Enc = 0
	EncOnes      Enc = 1
	EncRaw       Enc = 2
	EncSparse    Enc = 3
	EncSparseInv Enc = 4
)

// AckStatus is the outcome of a TOGGLE.
type AckStatus uint8

// ACK statuses.
const (
	AckApplied     AckStatus = 0
	AckNoop        AckStatus = 1
	AckRateLimited AckStatus = 2
	AckInvalid     AckStatus = 3
	AckReadOnly    AckStatus = 4
)

// NoticeCode says why the server sent a NOTICE.
type NoticeCode uint16

// NOTICE codes.
const (
	NoticeRestarting  NoticeCode = 1
	NoticeShedding    NoticeCode = 2
	NoticeSlow        NoticeCode = 3
	NoticeRate        NoticeCode = 4
	NoticeViewportCap NoticeCode = 5
	NoticeReadOnly    NoticeCode = 6
)

// Body lengths of the fixed-size frames.
const (
	viewportLen = 10
	toggleLen   = 8
	pingLen     = 4
	resyncLen   = 6
	helloLen    = 32
	ackLen      = 4
	statsLen    = 68
	pongLen     = 12
	tileHdrLen  = 12
)

var le = binary.LittleEndian

// LODSide is the side, in tiles, of the world at lod: 512 >> lod.
func LODSide(lod uint8) uint16 { return TilesPerSide >> lod }

// FullDensity is the density byte of a full cell at lod: the cell's
// capacity 4^lod when that fits a byte, else 255.
func FullDensity(lod uint8) uint8 {
	if c := 1 << (2 * uint(lod)); c <= 255 {
		return uint8(c)
	}
	return 255
}

func appendHeader(dst []byte, op Op, flags uint8, n int) []byte {
	return append(dst, byte(op), flags, byte(n), byte(n>>8))
}

func appendU16(dst []byte, v uint16) []byte { return le.AppendUint16(dst, v) }
func appendU32(dst []byte, v uint32) []byte { return le.AppendUint32(dst, v) }
func appendU64(dst []byte, v uint64) []byte { return le.AppendUint64(dst, v) }
