package engine

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func openStore(t *testing.T, path string, opts ...Option) *Store {
	t.Helper()
	s, err := Open(path, append([]Option{WithLockTimeout(0), WithSyncInterval(0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// applyOps sets n boxes from seed's sequence on g and on m.
func applyOps(g *Grid, m model, seed uint64, n int) {
	r := rand.New(rand.NewPCG(seed, 3))
	for range n {
		p, v := randomPoint(r), r.IntN(3) != 0
		_, _, _ = g.Set(p.X, p.Y, v)
		m.set(p, v)
	}
}

func TestCleanRestartSkipsTheRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	s := openStore(t, path)
	if info := s.Info(); !info.Created || info.Rebuilt || info.BootCount != 1 {
		t.Fatalf("new file: %+v", info)
	}
	m := model{}
	applyOps(s.Grid(), m, 1, 20_000)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Size() != FileSize {
		t.Fatalf("file is %d bytes, want %d", st.Size(), FileSize)
	}

	s = openStore(t, path)
	defer func() { _ = s.Close() }()
	info := s.Info()
	if info.Created || !info.WasClean || info.Rebuilt || info.BootCount != 2 || info.LastClean.IsZero() {
		t.Fatalf("clean reopen: %+v", info)
	}
	checkAgainstModel(t, s.Grid(), m)
	if err := s.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// corrupt rewrites the header of the closed grid file at path with fix and
// scribbles over its counters.
func corrupt(t *testing.T, path string, fix func(hdr []byte)) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	hdr := make([]byte, headerSize)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		t.Fatal(err)
	}
	fix(hdr)
	if _, err := f.WriteAt(hdr, 0); err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = byte(i*31 + 7)
	}
	for _, off := range []int64{l6Off, l6Off + 512*1024, l7Off, l8Off, l9Off, rootOff - 4088} {
		if _, err := f.WriteAt(junk, off); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDirtyFileRebuildsTheCounters(t *testing.T) {
	for _, c := range []struct {
		name string
		fix  func(hdr []byte)
	}{
		{"clean flag cleared", func(hdr []byte) {
			h, err := readHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			h.flags &^= flagClean
			h.put(hdr)
		}},
		{"header checksum broken", func(hdr []byte) { hdr[30] ^= 0xff }},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "grid.obc")
			s := openStore(t, path)
			m := model{}
			applyOps(s.Grid(), m, 2, 50_000)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			corrupt(t, path, c.fix)

			s = openStore(t, path)
			defer func() { _ = s.Close() }()
			if info := s.Info(); info.WasClean || !info.Rebuilt {
				t.Fatalf("dirty reopen: %+v", info)
			}
			checkAgainstModel(t, s.Grid(), m)
		})
	}
}

func TestOpenRefusesForeignAndMisSizedFiles(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "short.obc")
	_ = os.WriteFile(short, []byte("hello"), 0o644)
	if _, err := Open(short, WithLockTimeout(0)); err == nil {
		t.Fatal("opened a 5-byte file")
	}
	foreign := filepath.Join(dir, "foreign.obc")
	if err := os.WriteFile(foreign, make([]byte, FileSize), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(foreign, WithLockTimeout(0)); !errors.Is(err, ErrNotGrid) {
		t.Fatalf("foreign file: err %v, want ErrNotGrid", err)
	}
}

func TestSecondOpenIsLockedOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	s := openStore(t, path)
	start := time.Now()
	if _, err := Open(path, WithLockTimeout(150*time.Millisecond)); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open: err %v, want ErrLocked", err)
	}
	if waited := time.Since(start); waited < 150*time.Millisecond {
		t.Fatalf("gave up after %v, before the lock timeout", waited)
	}
	if err := Restore(path, path); !errors.Is(err, ErrLocked) {
		t.Fatalf("Restore onto an open grid: err %v, want ErrLocked", err)
	}
	_ = s.Close()
	if err := s.Ping(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Ping after Close = %v", err)
	}
	_ = openStore(t, path).Close()
}

func TestSnapshotAndRestore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "grid.obc")
	s := openStore(t, path)
	m := model{}
	applyOps(s.Grid(), m, 3, 30_000)
	for _, name := range []string{"snap.obc", "backups/snap.obc.gz"} {
		if err := s.Snapshot(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	applyOps(s.Grid(), model{}, 4, 30_000) // changes after the snapshot
	_ = s.Close()

	for _, name := range []string{"snap.obc", "backups/snap.obc.gz"} {
		t.Run(name, func(t *testing.T) {
			if err := Restore(path, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			s := openStore(t, path)
			defer func() { _ = s.Close() }()
			if !s.Info().Rebuilt {
				t.Fatalf("a restored snapshot must rebuild its counters: %+v", s.Info())
			}
			checkAgainstModel(t, s.Grid(), m)
		})
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".*tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}

func TestOpenReadOnlySeesALiveGrid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	s := openStore(t, path)
	defer func() { _ = s.Close() }()
	_, _, _ = s.Grid().Set(100, 200, true)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	if !ro.Grid().Get(100, 200) || ro.Grid().Count() != 1 || ro.Info().WasClean {
		t.Fatalf("read-only view: get %v, count %d, info %+v", ro.Grid().Get(100, 200), ro.Grid().Count(), ro.Info())
	}
	if _, _, err := ro.Grid().Set(1, 1, true); !errors.Is(err, ErrFrozen) {
		t.Fatalf("Set on a read-only grid: %v", err)
	}
	_, _, _ = s.Grid().Set(101, 200, true)
	if !ro.Grid().Get(101, 200) {
		t.Fatal("read-only view missed a write through the shared mapping")
	}
}

// crashEnv makes the test binary act as a crash victim: see TestMain.
const crashEnv = "OBC_ENGINE_CRASH_HELPER"

func TestMain(m *testing.M) {
	if spec := os.Getenv(crashEnv); spec != "" {
		os.Exit(crashHelper(spec))
	}
	os.Exit(m.Run())
}

// crashHelper opens the grid named by spec ("path seed ops"), applies ops
// toggles from seed's sequence, reports "applied", and waits to be killed.
// With ops < 0 it toggles at random until it is killed.
func crashHelper(spec string) int {
	var path string
	var seed uint64
	var ops int
	if _, err := fmt.Sscan(spec, &path, &seed, &ops); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	s, err := Open(path, WithSyncInterval(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	g := s.Grid()
	if ops >= 0 {
		applyOps(g, model{}, seed, ops)
		fmt.Println("applied")
		time.Sleep(time.Hour)
		return 0
	}
	r := rand.New(rand.NewPCG(seed+1, 5))
	for {
		p := randomPoint(r)
		_, _, _ = g.Set(p.X, p.Y, r.IntN(2) == 0)
	}
}

func startCrashHelper(t *testing.T, path string, seed uint64, ops int) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), crashEnv+"="+path+" "+strconv.FormatUint(seed, 10)+" "+strconv.Itoa(ops))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if ops >= 0 {
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil || line != "applied\n" {
			t.Fatalf("crash helper said %q, %v", line, err)
		}
	}
	return cmd
}

// TestSIGKILLLosesNothing kills a writer that never flushed and never
// closed. Its writes are in the page cache, so the reopened grid holds them
// all, and the dirty file's counters are rebuilt to match.
func TestSIGKILLLosesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	const seed, ops = 11, 200_000
	cmd := startCrashHelper(t, path, seed, ops)
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || err.Error() != "signal: killed" {
		t.Fatalf("helper ended with %v, want signal: killed", err)
	}

	s := openStore(t, path)
	defer func() { _ = s.Close() }()
	info := s.Info()
	if info.WasClean || !info.Rebuilt {
		t.Fatalf("after SIGKILL: %+v", info)
	}
	t.Logf("warm-crash rebuild %v, open %v", info.RebuildTime, info.OpenTime)
	if !raceEnabled && info.OpenTime > 300*time.Millisecond {
		t.Errorf("warm-crash open took %v, budget 300ms", info.OpenTime)
	}
	m := model{}
	applyOps(newMemGrid(t), m, seed, ops)
	checkAgainstModel(t, s.Grid(), m)
}

func TestSIGKILLMidWriteRebuildsExactly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	for round := range 3 {
		cmd := startCrashHelper(t, path, uint64(20+round), -1)
		time.Sleep(time.Duration(30+round*40) * time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGKILL)
		_ = cmd.Wait()
		s := openStore(t, path)
		if !s.Info().Rebuilt {
			t.Fatalf("round %d: no rebuild after SIGKILL: %+v", round, s.Info())
		}
		if r := s.Grid().Verify(); !r.OK() || r.Checked == 0 {
			t.Fatalf("round %d: %+v", round, r)
		}
		_ = s.Close()
	}
}

func TestGridLivesOffTheGoHeap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grid.obc")
	s := openStore(t, path)
	defer func() { _ = s.Close() }()
	g := s.Grid()
	for i := range uint16(10_000) {
		_, _, _ = g.Set(i, i, true)
	}
	if r := g.Verify(); !r.OK() { // touches every page of the bitset
		t.Fatal(r.Drift)
	}
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/gc/heap/goal:bytes"}}
	metrics.Read(sample)
	heap := sample[0].Value.Uint64()
	t.Logf("heap objects %.2f MiB, GC goal %.2f MiB, grid mapped %.2f MiB",
		float64(heap)/(1<<20), float64(sample[1].Value.Uint64())/(1<<20), float64(FileSize)/(1<<20))
	if heap >= 32<<20 {
		t.Fatalf("heap is %d bytes with the grid mapped, want < 32 MiB", heap)
	}
}

func TestHeaderLayout(t *testing.T) {
	b := make([]byte, headerSize)
	header{flags: flagClean, bootCount: 7, lastCleanMs: 1234}.put(b)
	le := binary.LittleEndian
	if string(b[:8]) != "OBCGRID1" || le.Uint32(b[8:]) != 1 || b[12] != 15 || b[13] != 6 ||
		le.Uint32(b[16:]) != 1 || le.Uint64(b[24:]) != 7 || le.Uint64(b[32:]) != 1234 ||
		le.Uint64(b[40:]) != 4096 || le.Uint64(b[48:]) != 128<<20 || le.Uint64(b[56:]) != 4096+128<<20 || le.Uint64(b[64:]) != ctrLen {
		t.Fatalf("header bytes: % x", b[:76])
	}
	if h, err := readHeader(b); err != nil || !h.clean() || h.bootCount != 7 {
		t.Fatalf("readHeader = %+v, %v", h, err)
	}
	if ctrLen != 1_392_648 {
		t.Fatalf("counters are %d bytes", ctrLen)
	}
}
