package grid

import (
	"net/http"
	"strings"

	"github.com/fletchhq/billioncheckboxes/modules/grid/views"
)

func (m *Module) index(w http.ResponseWriter, r *http.Request) {
	s := m.current()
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
