//go:build unix

package engine

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Snapshot writes a copy of the grid file to dst, gzip-compressed when dst
// ends in .gz. The write is atomic: a temp file in dst's directory, fsync,
// then rename. It is safe while Sets run, because every bit pattern is a
// valid grid; the copy is marked not clean, so the server that opens it
// after Restore recomputes the counters from the bits.
func (s *Store) Snapshot(dst string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	h, _ := readHeader(s.mem)
	h.flags &^= flagClean
	hdr := make([]byte, headerSize)
	h.put(hdr)
	return writeAtomic(dst, func(w io.Writer) error {
		if _, err := w.Write(hdr); err != nil {
			return err
		}
		_, err := w.Write(s.mem[headerSize:FileSize])
		return err
	})
}

func writeAtomic(dst string, write func(io.Writer) error) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = func() error {
		if !strings.HasSuffix(dst, ".gz") {
			return write(tmp)
		}
		zw, err := gzip.NewWriterLevel(tmp, gzip.BestSpeed)
		if err != nil {
			return err
		}
		if err := write(zw); err != nil {
			return err
		}
		return zw.Close()
	}()
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", dst, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// Restore replaces the grid file at dst with the snapshot at src, plain or
// gzip-compressed. It takes dst's lock, so it fails with ErrLocked while a
// server has the grid open. The restored file is marked not clean, so the
// next Open recomputes its counters.
func Restore(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	br := bufio.NewReader(in)
	var r io.Reader = br
	if m, _ := br.Peek(2); len(m) == 2 && m[0] == 0x1f && m[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("restore %s: %w", src, err)
		}
		defer func() { _ = zr.Close() }()
		r = zr
	}
	hdr := make([]byte, headerSize)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return fmt.Errorf("restore %s: %w", src, err)
	}
	h, err := readHeader(hdr)
	if err != nil {
		return fmt.Errorf("restore %s: %w", src, err)
	}
	h.flags &^= flagClean
	h.put(hdr)

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := lock(f, 0); err != nil {
		return err
	}
	return writeAtomic(dst, func(w io.Writer) error {
		if _, err := w.Write(hdr); err != nil {
			return err
		}
		n, err := io.Copy(w, io.LimitReader(r, FileSize-headerSize+1))
		if err != nil {
			return err
		}
		if n != FileSize-headerSize {
			return errors.New("snapshot has the wrong size")
		}
		return nil
	})
}
