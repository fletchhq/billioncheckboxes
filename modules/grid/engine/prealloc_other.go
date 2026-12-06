//go:build unix && !linux && !darwin

package engine

import "os"

func preallocate(f *os.File, size int64) error { return f.Truncate(size) }
