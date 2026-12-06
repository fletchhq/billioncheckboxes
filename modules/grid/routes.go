package grid

import (
	"net/http"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/router"
	"github.com/fletchhq/fletch/router/ratelimit"

	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
)

func (m *Module) routes(a *fletch.App) {
	rt := a.Router()
	rt.Handle(http.MethodGet, "/", http.HandlerFunc(m.index), router.WithName("grid.index"))
	rt.Handle(http.MethodGet, "/ws", m.edge(m.verifyTicket(http.HandlerFunc(m.ws))), router.WithName("grid.ws"))
	rt.Handle(http.MethodGet, "/ws-ticket", m.edge(http.HandlerFunc(m.wsTicket)), router.WithName("grid.ws_ticket"))
	rt.Handle(http.MethodGet, "/v1/stats", http.HandlerFunc(m.statsJSON), router.WithName("grid.stats"))
}

// edge puts the real client address on the request and limits it to
// UpgradesPerMinute requests. Each route gets its own window.
func (m *Module) edge(h http.Handler) http.Handler {
	h = ratelimit.New(m.opts.UpgradesPerMinute, time.Minute,
		ratelimit.WithStore(ratelimit.NewMemoryStore()),
		ratelimit.WithKeyFunc(hub.ClientKey))(h)
	if len(m.opts.TrustedProxies) > 0 {
		h = router.TrustedProxies(m.opts.TrustedProxies...)(h)
	}
	return h
}
