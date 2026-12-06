//go:build !unix

package engine

import (
	"context"
	"errors"
)

// errUnsupported is returned by every Store function on hosts without
// mmap and flock. The app still builds there so its other commands, such as
// grid loadtest, can run.
var errUnsupported = errors.New("engine: the grid file needs a unix host")

// Store is unavailable on this host.
type Store struct{}

// Open fails on this host.
func Open(string, ...Option) (*Store, error) { return nil, errUnsupported }

// OpenMemory fails on this host.
func OpenMemory() (*Store, error) { return nil, errUnsupported }

// OpenReadOnly fails on this host.
func OpenReadOnly(string) (*Store, error) { return nil, errUnsupported }

// Restore fails on this host.
func Restore(string, string) error { return errUnsupported }

// Grid is nil on this host.
func (*Store) Grid() *Grid { return nil }

// Info is empty on this host.
func (*Store) Info() OpenInfo { return OpenInfo{} }

// Path is empty on this host.
func (*Store) Path() string { return "" }

// Ping fails on this host.
func (*Store) Ping(context.Context) error { return errUnsupported }

// Sync fails on this host.
func (*Store) Sync() error { return errUnsupported }

// Snapshot fails on this host.
func (*Store) Snapshot(string) error { return errUnsupported }

// Close does nothing on this host.
func (*Store) Close() error { return nil }
