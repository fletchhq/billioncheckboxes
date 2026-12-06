package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/fletchhq/fletch/nock/sqlite"

	"github.com/fletchhq/billioncheckboxes/modules/grid"
	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// saveSettings writes the grid settings into data/app.db as an earlier
// run's /admin would have.
func saveSettings(t *testing.T, data string, s grid.Settings) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(data, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	store, err := grid.NewSQLSettings(context.Background(), db.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

func dialTicketed(t *testing.T, addr string) *websocket.Conn {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/ws-ticket")
	if err != nil {
		t.Fatal(err)
	}
	var ticket struct{ URL string }
	_ = json.NewDecoder(resp.Body).Decode(&ticket)
	_ = resp.Body.Close()
	ws, _, err := websocket.Dial(context.Background(), "ws://"+addr+ticket.URL, &websocket.DialOptions{Subprotocols: []string{proto.Subprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	ws.SetReadLimit(proto.MaxServerMessage)
	return ws
}

// TestSavedLimitsAndExemptionsApplyAtBoot runs the real binary over a
// database with saved limits, then with the loopback address exempt: HELLO
// reports them, and the exempt connection batches 1024 toggles in one
// message.
func TestSavedLimitsAndExemptionsApplyAtBoot(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the app binary")
	}
	bin := buildApp(t)
	data := t.TempDir()
	env := []string{"GRID_MAX_CONNS_PER_IP=64", "GRID_UPGRADES_PER_MINUTE=1000"}

	srv, _ := startApp(t, bin, data, env...)
	if h := awaitOp(t, dialTicketed(t, srv.addr), proto.OpHello).Hello; h.ToggleRate != 10 || h.ToggleBurst != 20 {
		t.Fatalf("a fresh database: HELLO %d/%d, want the configured 10/20", h.ToggleRate, h.ToggleBurst)
	}
	srv.stop(t, syscall.SIGTERM)

	limits := hub.Limits{ConnRate: 7, ConnBurst: 7, GlobalRate: 20000, GlobalBurst: 20000, GlobalOff: true}
	saveSettings(t, data, grid.Settings{Limits: &limits})
	srv, _ = startApp(t, bin, data, env...)
	if h := awaitOp(t, dialTicketed(t, srv.addr), proto.OpHello).Hello; h.ToggleRate != 7 || h.ToggleBurst != 7 {
		t.Fatalf("saved limits: HELLO %d/%d, want 7/7", h.ToggleRate, h.ToggleBurst)
	}
	srv.stop(t, syscall.SIGTERM)

	saveSettings(t, data, grid.Settings{Limits: &limits, Exempt: []grid.Exemption{{Prefix: netip.MustParsePrefix("127.0.0.1/32"), Added: time.Now()}}})
	srv, _ = startApp(t, bin, data, env...)
	ws := dialTicketed(t, srv.addr)
	if h := awaitOp(t, ws, proto.OpHello).Hello; h.ToggleRate != 0 || h.ToggleBurst != 0 {
		t.Fatalf("exempt: HELLO %d/%d, want 0/0", h.ToggleRate, h.ToggleBurst)
	}
	var msg []byte
	for i := range hub.MaxExemptClientFrames {
		msg = proto.AppendClient(msg, proto.ClientFrame{Op: proto.OpToggle, Toggle: proto.Toggle{X: uint16(i), Y: 77, V: true, CSeq: uint16(i)}})
	}
	if err := ws.Write(context.Background(), websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	applied := 0
	for applied < hub.MaxExemptClientFrames {
		frames, err := readFrames(t, ws)
		if err != nil {
			t.Fatalf("after %d ACKs: %v", applied, err)
		}
		for _, f := range frames {
			if f.Op != proto.OpAck {
				continue
			}
			if f.Ack.Status != proto.AckApplied {
				t.Fatalf("ACK %d: %+v", applied, f.Ack)
			}
			applied++
		}
	}
	srv.stop(t, syscall.SIGTERM)
}
