package engine

import (
	"os"

	"golang.org/x/sys/unix"
)

// preallocate reserves size bytes for f. A sparse file would let a full disk
// surface as SIGBUS on a write through the mapping instead of as an error
// here.
func preallocate(f *os.File, size int64) error {
	fs := unix.Fstore_t{Flags: unix.F_ALLOCATEALL, Posmode: unix.F_PEOFPOSMODE, Length: size}
	if err := unix.FcntlFstore(f.Fd(), unix.F_PREALLOCATE, &fs); err != nil {
		return err
	}
	return f.Truncate(size)
}
