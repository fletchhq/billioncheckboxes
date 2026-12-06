package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/loadtest"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// readFrames reads one message and returns its frames.
func readFrames(t *testing.T, ws *websocket.Conn) ([]proto.ServerFrame, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, msg, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	var out []proto.ServerFrame
	err = proto.DecodeServer(msg, func(f *proto.ServerFrame) error { out = append(out, *f); return nil })
	return out, err
}

// awaitOp reads until a frame with op arrives.
func awaitOp(t *testing.T, ws *websocket.Conn, op proto.Op) proto.ServerFrame {
	t.Helper()
	for {
		frames, err := readFrames(t, ws)
		if err != nil {
			t.Fatalf("waiting for op %#x: %v", op, err)
		}
		for _, f := range frames {
			if f.Op == op {
				return f
			}
		}
	}
}

// TestWebSocketEndToEnd runs the real binary: /ws needs a join ticket, a
// ticketed connection gets HELLO and ACKs, the load tool's report comes
// back clean, and SIGTERM sends RESTARTING, closes with 1001, and leaves
// the grid file clean.
func TestWebSocketEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the app binary")
	}
	bin := buildApp(t)
	data := t.TempDir()
	srv, _ := startApp(t, bin, data, "GRID_MAX_CONNS_PER_IP=64", "GRID_UPGRADES_PER_MINUTE=1000")
	base := "http://" + srv.addr

	if resp, err := http.Get(base + "/ws"); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("/ws without a ticket: %v %v, want 403", resp, err)
	}
	resp, err := http.Get(base + "/ws-ticket")
	if err != nil {
		t.Fatal(err)
	}
	var ticket struct{ URL string }
	_ = json.NewDecoder(resp.Body).Decode(&ticket)
	_ = resp.Body.Close()
	if resp, err := http.Get(base + ticket.URL + "x"); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("/ws with a tampered ticket: %v %v, want 403", resp, err)
	}
	ws, _, err := websocket.Dial(context.Background(), "ws://"+srv.addr+ticket.URL, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(proto.MaxServerMessage)
	if h := awaitOp(t, ws, proto.OpHello); h.Hello.TickHz != 20 || h.Hello.MaxTilesMain != 192 {
		t.Fatalf("HELLO = %+v", h.Hello)
	}
	msg := proto.AppendClient(nil, proto.ClientFrame{Op: proto.OpToggle, Toggle: proto.Toggle{X: 42, Y: 43, V: true, CSeq: 1}})
	if err := ws.Write(context.Background(), websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	if a := awaitOp(t, ws, proto.OpAck); a.Ack.Status != proto.AckApplied {
		t.Fatalf("ACK = %+v", a.Ack)
	}

	out, err := exec.Command(bin, "grid", "loadtest", "-url", base, "-conns", "40", "-abusers", "2",
		"-ramp", "1s", "-duration", "3s", "-reconnect", "2s", "-json").Output()
	if err != nil {
		t.Fatalf("grid loadtest: %v", err)
	}
	var rep loadtest.Report
	if err := json.Unmarshal(out, &rep); err != nil {
		t.Fatalf("loadtest report: %v\n%s", err, out)
	}
	if rep.Dropped != 0 || rep.ConnectFailures != 0 || rep.Acks["applied"] == 0 || rep.Propagated == 0 ||
		rep.Acks["rate_limited"] == 0 || rep.Server.Samples == 0 || rep.Server.MaxViewers < 40 {
		t.Fatalf("loadtest report: %s", out)
	}
	t.Logf("loadtest: %d viewers, %d applied, %d rate limited, %d reconnects, propagation p99 %v, tick p99 %v",
		rep.Server.MaxViewers, rep.Acks["applied"], rep.Acks["rate_limited"], rep.Reconnects, rep.PropagateP99, rep.Server.TickP99Median)

	if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if n := awaitOp(t, ws, proto.OpNotice); n.Notice.Code != proto.NoticeRestarting {
		t.Fatalf("NOTICE = %+v", n.Notice)
	}
	for {
		if _, err := readFrames(t, ws); err != nil {
			if code := websocket.CloseStatus(err); code != websocket.StatusGoingAway {
				t.Fatalf("closed with %v (%v), want 1001", code, err)
			}
			break
		}
	}
	if err := srv.cmd.Wait(); err != nil {
		t.Fatalf("server exited with %v; output:\n%s", err, srv.out)
	}
	ro, err := engine.OpenReadOnly(filepath.Join(data, "grid.obc"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	if !ro.Info().WasClean || !ro.Grid().Get(42, 43) {
		t.Fatalf("after SIGTERM: clean %v, toggle kept %v", ro.Info().WasClean, ro.Grid().Get(42, 43))
	}
}
