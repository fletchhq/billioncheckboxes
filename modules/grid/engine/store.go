package engine

import (
	"errors"
	"log/slog"
	"time"
)

var (
	// ErrLocked is returned when another process holds the grid file.
	ErrLocked = errors.New("engine: grid file is in use by another process")
	// ErrClosed is returned by a closed Store.
	ErrClosed = errors.New("engine: store is closed")
)

// OpenInfo says what Open found and did.
type OpenInfo struct {
	// Created is true for a new file.
	Created bool
	// WasClean is true when the last process closed the file cleanly.
	WasClean bool
	// Rebuilt is true when the counters were recomputed from the bits.
	Rebuilt     bool
	RebuildTime time.Duration
	// OpenTime is the whole of Open, the rebuild included.
	OpenTime  time.Duration
	BootCount uint64
	LastClean time.Time
}

type options struct {
	lockTimeout time.Duration
	syncEvery   time.Duration
	log         *slog.Logger
}

// Option configures Open.
type Option func(*options)

// WithLockTimeout sets how long Open waits for another process to release
// the file. Default 30s, so a new container can wait for the old one's flush.
func WithLockTimeout(d time.Duration) Option { return func(o *options) { o.lockTimeout = d } }

// WithSyncInterval sets how often the mapping is flushed to disk. Zero turns
// the periodic flush off. Default 5s.
func WithSyncInterval(d time.Duration) Option { return func(o *options) { o.syncEvery = d } }

// WithLogger sets where flush errors are logged. Default slog.Default().
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.log = l } }
