//go:build !unix

package hub

import "time"

// processCPU is unknown on this OS.
func processCPU() time.Duration { return 0 }
