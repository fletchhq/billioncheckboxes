//go:build !linux && !darwin

package hub

// processRSS is unknown on this OS.
func processRSS() uint64 { return 0 }
