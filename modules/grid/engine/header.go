package engine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"time"
)

// Header of grid.obc, little-endian:
//
//	0   magic "OBCGRID1"     8   version u32     12  worldBits u8
//	13  tileBits u8          14  reserved [2]    16  flags u32
//	20  reserved u32         24  bootCount u64   32  lastCleanUnixMs i64
//	40  bitsOff u64          48  bitsLen u64     56  ctrOff u64
//	64  ctrLen u64           72  crc32c u32 of bytes 0–71
const (
	magic         = "OBCGRID1"
	formatVersion = 1
	headerCRCEnd  = 72

	// flagClean is set by a clean Close and cleared on open: an open file
	// without it may have counters that disagree with its bits.
	flagClean = 1 << 0
)

var (
	// ErrNotGrid is returned for a file that is not a grid file.
	ErrNotGrid = errors.New("engine: not a grid file")
	errBadCRC  = errors.New("engine: grid header checksum mismatch")
	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

type header struct {
	flags       uint32
	bootCount   uint64
	lastCleanMs int64
}

func (h header) clean() bool { return h.flags&flagClean != 0 }

func (h header) lastClean() time.Time {
	if h.lastCleanMs == 0 {
		return time.Time{}
	}
	return time.UnixMilli(h.lastCleanMs)
}

// put writes h with the fixed geometry and its checksum into b.
func (h header) put(b []byte) {
	le := binary.LittleEndian
	copy(b[0:8], magic)
	le.PutUint32(b[8:], formatVersion)
	b[12], b[13], b[14], b[15] = WorldBits, TileBits, 0, 0
	le.PutUint32(b[16:], h.flags)
	le.PutUint32(b[20:], 0)
	le.PutUint64(b[24:], h.bootCount)
	le.PutUint64(b[32:], uint64(h.lastCleanMs))
	le.PutUint64(b[40:], bitsOff)
	le.PutUint64(b[48:], bitsLen)
	le.PutUint64(b[56:], ctrOff)
	le.PutUint64(b[64:], ctrLen)
	le.PutUint32(b[headerCRCEnd:], crc32.Checksum(b[:headerCRCEnd], castagnoli))
}

// readHeader parses b. It returns ErrNotGrid when the magic is wrong,
// errBadCRC (with the fields it could read) when the checksum is wrong, and
// an error when the file is another version or geometry.
func readHeader(b []byte) (header, error) {
	if len(b) < headerSize || string(b[0:8]) != magic {
		return header{}, ErrNotGrid
	}
	le := binary.LittleEndian
	h := header{
		flags:       le.Uint32(b[16:]),
		bootCount:   le.Uint64(b[24:]),
		lastCleanMs: int64(le.Uint64(b[32:])),
	}
	if crc32.Checksum(b[:headerCRCEnd], castagnoli) != le.Uint32(b[headerCRCEnd:]) {
		return h, errBadCRC
	}
	if v := le.Uint32(b[8:]); v != formatVersion {
		return h, fmt.Errorf("engine: grid file version %d, want %d", v, formatVersion)
	}
	if b[12] != WorldBits || b[13] != TileBits ||
		le.Uint64(b[40:]) != bitsOff || le.Uint64(b[48:]) != bitsLen ||
		le.Uint64(b[56:]) != ctrOff || le.Uint64(b[64:]) != ctrLen {
		return h, errors.New("engine: grid file has another geometry")
	}
	return h, nil
}

func littleEndianHost() bool { return binary.NativeEndian.Uint16([]byte{1, 0}) == 1 }
