//go:build unix

package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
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

// Store is a Grid in a MAP_SHARED mapping of grid.obc. The kernel's page
// cache holds every write, so a process crash loses nothing; a host crash
// loses at most the sync interval.
type Store struct {
	path     string
	f        *os.File
	mem      []byte
	grid     *Grid
	info     OpenInfo
	readOnly bool

	mu     sync.Mutex // serializes msync with Close
	closed bool
	stop   chan struct{}
	done   chan struct{}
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

// Open maps the grid file at path, creating it when it is missing. It takes
// an exclusive lock on the file. When the last process did not close it
// cleanly, Open recomputes the counters from the bits before it returns.
func Open(path string, opts ...Option) (*Store, error) {
	start := time.Now()
	o := options{lockTimeout: 30 * time.Second, syncEvery: 5 * time.Second, log: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	if !littleEndianHost() {
		return nil, errors.New("engine: big-endian hosts are not supported")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	s, err := openFile(path, f, o)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("open grid %s: %w", path, err)
	}
	s.info.OpenTime = time.Since(start)
	if o.syncEvery > 0 {
		go s.flusher(o.syncEvery, o.log)
	} else {
		close(s.done)
	}
	return s, nil
}

func openFile(path string, f *os.File, o options) (*Store, error) {
	if err := lock(f, o.lockTimeout); err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	created := st.Size() == 0
	switch {
	case created:
		if err := preallocate(f, FileSize); err != nil {
			return nil, fmt.Errorf("allocate: %w", err)
		}
	case st.Size() != FileSize:
		return nil, fmt.Errorf("grid file is %d bytes, want %d", st.Size(), FileSize)
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, FileSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap: %w", err)
	}
	s := &Store{path: path, f: f, mem: mem, grid: newGrid(mem), stop: make(chan struct{}), done: make(chan struct{})}
	s.info.Created = created
	h, err := readHeader(mem)
	switch {
	case created:
		h = header{}
	case errors.Is(err, errBadCRC):
		h.flags &^= flagClean
	case err != nil:
		unix.Munmap(mem)
		return nil, err
	}
	s.info.WasClean = h.clean()
	s.info.LastClean = h.lastClean()
	if !created && !h.clean() {
		t := time.Now()
		s.grid.Rebuild()
		s.info.Rebuilt, s.info.RebuildTime = true, time.Since(t)
	}
	h.flags &^= flagClean
	h.bootCount++
	s.info.BootCount = h.bootCount
	h.put(mem[:headerSize])
	if err := unix.Msync(mem[:headerSize], unix.MS_SYNC); err != nil {
		unix.Munmap(mem)
		return nil, fmt.Errorf("msync header: %w", err)
	}
	return s, nil
}

func lock(f *os.File, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("flock: %w", err)
		}
		if time.Now().After(deadline) {
			return ErrLocked
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// OpenMemory returns a Store backed by anonymous memory, for tests and
// tools. It is still off the Go heap. Close releases it.
func OpenMemory() (*Store, error) {
	mem, err := unix.Mmap(-1, 0, FileSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("mmap: %w", err)
	}
	s := &Store{mem: mem, grid: newGrid(mem), stop: make(chan struct{}), done: make(chan struct{})}
	s.info.Created = true
	close(s.done)
	return s, nil
}

// OpenReadOnly maps the grid file at path read-only, without taking its
// lock, so tools can read a grid a server has open. Its Grid is frozen. When
// a server has the file open, counters may lag bits that change meanwhile.
func OpenReadOnly(path string) (*Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() != FileSize {
		return nil, fmt.Errorf("open grid %s: %d bytes, want %d", path, st.Size(), FileSize)
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, FileSize, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap: %w", err)
	}
	h, err := readHeader(mem)
	if err != nil && !errors.Is(err, errBadCRC) {
		unix.Munmap(mem)
		return nil, fmt.Errorf("open grid %s: %w", path, err)
	}
	s := &Store{path: path, mem: mem, grid: newGrid(mem), readOnly: true, stop: make(chan struct{}), done: make(chan struct{})}
	s.grid.Freeze()
	s.info.WasClean = err == nil && h.clean()
	s.info.BootCount = h.bootCount
	s.info.LastClean = h.lastClean()
	close(s.done)
	return s, nil
}

// Grid is the store's grid. It is invalid after Close.
func (s *Store) Grid() *Grid { return s.grid }

// Info says what Open found and did.
func (s *Store) Info() OpenInfo { return s.info }

// Path is the grid file's path, or "" for a memory store.
func (s *Store) Path() string { return s.path }

// Ping reports whether the store is open.
func (s *Store) Ping(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return nil
}

// Sync flushes the mapping to disk and waits for it.
func (s *Store) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return s.syncLocked()
}

func (s *Store) syncLocked() error {
	if s.f == nil {
		return nil
	}
	return unix.Msync(s.mem, unix.MS_SYNC)
}

func (s *Store) flusher(every time.Duration, log *slog.Logger) {
	defer close(s.done)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			if err := s.Sync(); err != nil && !errors.Is(err, ErrClosed) {
				log.Error("grid msync failed", "error", err)
			}
		}
	}
}

// Close freezes the grid, flushes it, marks the file clean so the next Open
// skips the rebuild, and unmaps it. No Set or other Grid call may run
// during or after Close.
func (s *Store) Close() error {
	s.grid.Freeze()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	close(s.stop)
	<-s.done

	var errs []error
	if s.f != nil && !s.readOnly {
		errs = append(errs, s.syncLocked())
		if errs[0] == nil {
			h, _ := readHeader(s.mem)
			h.flags |= flagClean
			h.lastCleanMs = time.Now().UnixMilli()
			h.put(s.mem[:headerSize])
			errs = append(errs, unix.Msync(s.mem[:headerSize], unix.MS_SYNC))
		}
	}
	errs = append(errs, unix.Munmap(s.mem))
	if s.f != nil {
		errs = append(errs, s.f.Close())
	}
	return errors.Join(errs...)
}
