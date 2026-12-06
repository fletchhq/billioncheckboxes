package grid

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/fletchhq/billioncheckboxes/modules/grid/views"
)

func (m *Module) index(w http.ResponseWriter, r *http.Request) {
	s, _ := m.current()
	if s == nil {
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	page := views.Index{Checked: s.Grid().Count()}
	var b strings.Builder
	if err := page.Render(r.Context(), &b); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// Ticket is the body of GET /ws-ticket.
type Ticket struct {
	// URL is the path and query to open the WebSocket on.
	URL     string    `json:"url"`
	Expires time.Time `json:"expires"`
}

func (m *Module) wsTicket(w http.ResponseWriter, r *http.Request) {
	expires := time.Now().Add(m.opts.TicketTTL)
	u, err := m.tickets.SignAt("/ws", expires)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(Ticket{URL: u, Expires: expires.UTC().Truncate(time.Second)})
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
	json.NewEncoder(w).Encode(h.Stats())
}
