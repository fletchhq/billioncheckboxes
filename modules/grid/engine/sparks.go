package engine

import "sync/atomic"

const sparkRing = 1024

// Sparks is a lossy ring of the most recently changed boxes, for the
// minimap's activity pings. Writers never wait; a reader that falls more
// than the ring's size behind gets only the newest entries.
type Sparks struct {
	cursor atomic.Uint64
	ring   [sparkRing]atomic.Uint32
}

func (s *Sparks) put(x, y uint16) {
	i := s.cursor.Add(1) - 1
	s.ring[i%sparkRing].Store(uint32(x)<<16 | uint32(y))
}

// Since appends to dst the boxes written after cursor since, at most limit
// of them and newest last, and returns the cursor to pass next time. An
// entry still being written may show its previous value.
func (s *Sparks) Since(since uint64, limit int, dst []Point) ([]Point, uint64) {
	end := s.cursor.Load()
	start := max(since, end-min(end, sparkRing), end-min(end, uint64(max(limit, 0))))
	for i := start; i < end; i++ {
		v := s.ring[i%sparkRing].Load()
		dst = append(dst, Point{X: uint16(v >> 16), Y: uint16(v)})
	}
	return dst, end
}
