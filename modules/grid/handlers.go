package grid

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/views"
)

// index serves the page at / and at a deep link /@x,y[,z]. A deep link
// opens the canvas at that box and skips the landing hero.
func (m *Module) index(w http.ResponseWriter, r *http.Request) {
	s, h := m.current()
	if s == nil {
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	st := h.Stats()
	page := views.Index{
		Checked:      s.Grid().Count(),
		Viewers:      st.Viewers,
		ClicksPerSec: st.ClicksPerSec,
		RSS:          st.RSS,
		MemTotal:     st.MemTotal,
		GCPauseP99:   st.GCPauseP99,
		BaseURL:      strings.TrimSuffix(m.opts.BaseURL, "/"),
		Path:         "/",
		BitsSize:     engine.BitsSize,
		CountersSize: engine.CountersSize,
	}
	if raw := r.PathValue("pos"); raw != "" {
		pos, ok := ParsePos(raw)
		if !ok {
			http.NotFound(w, r)
			return
		}
		page.At, page.Path = &pos, "/"+pos.String()
	}
	var b strings.Builder
	if err := page.Render(r.Context(), &b); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(b.String()))
}

// ParsePos reads a deep link without its leading slash: @x,y or @x,y,z,
// with x and y inside the world and z the zoom, log2 of CSS pixels per box,
// clamped to the zoom range.
func ParsePos(s string) (views.Pos, bool) {
	parts := strings.Split(strings.TrimPrefix(s, "@"), ",")
	if len(parts) < 2 || len(parts) > 3 {
		return views.Pos{}, false
	}
	x, errX := strconv.Atoi(parts[0])
	y, errY := strconv.Atoi(parts[1])
	if errX != nil || errY != nil || x < 0 || y < 0 || x >= engine.Side || y >= engine.Side {
		return views.Pos{}, false
	}
	p := views.Pos{X: x, Y: y}
	if len(parts) == 3 {
		z, err := strconv.ParseFloat(parts[2], 64)
		if err != nil || math.IsNaN(z) {
			return views.Pos{}, false
		}
		p.Z, p.HasZ = min(max(z, views.MinZoom), views.MaxZoom), true
	}
	return p, true
}

// Ticket is the body of GET /ws-ticket.
type Ticket struct {
	// URL is the path and query to open the WebSocket on.
	URL     string    `json:"url"`
	Expires time.Time `json:"expires"`
}

func (m *Module) wsTicket(w http.ResponseWriter, r *http.Request) {
	_, h := m.current()
	if h == nil {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	if status, retry := h.Admission(r); status != 0 {
		if retry > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	expires := time.Now().Add(m.opts.TicketTTL)
	u, err := m.tickets.SignAt("/ws", expires)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(Ticket{URL: u, Expires: expires.UTC().Truncate(time.Second)})
}

func (m *Module) verifyTicket(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := m.tickets.Verify(r); err != nil {
			http.Error(w, "a valid join ticket is required: GET /ws-ticket", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (m *Module) ws(w http.ResponseWriter, r *http.Request) {
	_, h := m.current()
	if h == nil {
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	h.ServeHTTP(w, r)
}

// statsJSON serves the latest GlobalStats sample.
func (m *Module) statsJSON(w http.ResponseWriter, r *http.Request) {
	_, h := m.current()
	if h == nil {
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "max-age=1")
	_ = json.NewEncoder(w).Encode(h.Stats())
}
