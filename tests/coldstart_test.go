package tests

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
)

// server is the app binary running in a test.
type server struct {
	cmd  *exec.Cmd
	out  *syncBuffer
	addr string
}

// syncBuffer is the server's output; exec writes it from its own goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func buildApp(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "app")
	cmd := exec.Command("go", "build", "-o", bin, "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// startApp runs bin from the repository root with its grid and database in
// data, plus env, and returns once /readyz answers 200, with the time that
// took from exec.
func startApp(t *testing.T, bin, data string, env ...string) (*server, time.Duration) {
	t.Helper()
	s := &server{out: &syncBuffer{}, addr: freeAddr(t)}
	s.cmd = exec.Command(bin, "serve")
	s.cmd.Dir = ".."
	s.cmd.Env = append(os.Environ(),
		"FLETCH_ADDR="+s.addr,
		"GRID_PATH="+filepath.Join(data, "grid.obc"),
		"DATABASE_URL="+filepath.Join(data, "app.db"),
		"FLETCH_DEV=", "FLETCH_ENV=",
	)
	s.cmd.Env = append(s.cmd.Env, env...)
	s.cmd.Stdout, s.cmd.Stderr = s.out, s.out
	client := &http.Client{Timeout: 200 * time.Millisecond}
	begin := time.Now()
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.cmd.Process.Kill(); _ = s.cmd.Wait() })
	for time.Since(begin) < 10*time.Second {
		resp, err := client.Get("http://" + s.addr + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return s, time.Since(begin)
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("/readyz never answered 200; output:\n%s", s.out)
	return nil, 0
}

func (s *server) stop(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := s.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	err := s.cmd.Wait()
	if sig == syscall.SIGTERM && err != nil {
		t.Fatalf("server exited with %v after SIGTERM; output:\n%s", err, s.out)
	}
}

func gridLog(t *testing.T, s *server) string {
	t.Helper()
	for _, line := range strings.Split(s.out.String(), "\n") {
		if strings.Contains(line, "grid opened") {
			return line
		}
	}
	t.Fatalf("no grid opened log line in:\n%s", s.out)
	return ""
}

// TestColdStartAndCrashRestart runs the real binary: a clean restart reaches
// /readyz without a rebuild within 100 ms, and a restart after SIGKILL
// rebuilds the counters and is ready within 300 ms.
func TestColdStartAndCrashRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the app binary")
	}
	bin := buildApp(t)
	data := t.TempDir()

	first, _ := startApp(t, bin, data)
	if line := gridLog(t, first); !strings.Contains(line, "created=true") {
		t.Fatalf("first start: %s", line)
	}
	resp, err := http.Get("http://" + first.addr + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	first.stop(t, syscall.SIGTERM)
	ro, err := engine.OpenReadOnly(filepath.Join(data, "grid.obc"))
	if err != nil {
		t.Fatal(err)
	}
	if !ro.Info().WasClean {
		t.Fatal("SIGTERM left the grid file unclean")
	}
	_ = ro.Close()

	clean, cold := startApp(t, bin, data)
	t.Logf("clean cold start: exec to /readyz 200 in %v", cold)
	if line := gridLog(t, clean); !strings.Contains(line, "was_clean=true") || !strings.Contains(line, "rebuilt=false") {
		t.Fatalf("clean restart: %s", line)
	}
	if cold > 100*time.Millisecond {
		t.Errorf("clean cold start took %v, budget 100ms", cold)
	}
	clean.stop(t, syscall.SIGKILL)

	crashed, warm := startApp(t, bin, data)
	t.Logf("warm-crash start: exec to /readyz 200 in %v (%s)", warm, gridLog(t, crashed))
	if line := gridLog(t, crashed); !strings.Contains(line, "was_clean=false") || !strings.Contains(line, "rebuilt=true") {
		t.Fatalf("restart after SIGKILL: %s", line)
	}
	if warm > 300*time.Millisecond {
		t.Errorf("warm-crash start took %v, budget 300ms", warm)
	}
	crashed.stop(t, syscall.SIGTERM)
}
