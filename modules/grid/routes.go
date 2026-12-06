package grid

import (
	"net/http"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/router"
	"github.com/fletchhq/fletch/router/ratelimit"
	"github.com/fletchhq/fletch/router/secure"

	"github.com/fletchhq/billioncheckboxes/modules/grid/hub"
)

// posPattern is a deep link: /@x,y with an optional zoom, /@x,y,z. The
// router only lets a parameter start a segment, so the @ is part of it.
const posPattern = "/{pos:@[0-9]{1,5},[0-9]{1,5}(,-?[0-9]{1,2}(\\.[0-9]{1,3})?)?}"

func (m *Module) routes(a *fletch.App) {
	rt := a.Router()
	page := pageSecurity()
	rt.Handle(http.MethodGet, "/", page(http.HandlerFunc(m.index)), router.WithName("grid.index"))
	rt.Handle(http.MethodGet, posPattern, page(http.HandlerFunc(m.index)), router.WithName("grid.at"))
	rt.Handle(http.MethodGet, "/ws", m.edge(m.verifyTicket(http.HandlerFunc(m.ws))), router.WithName("grid.ws"))
	rt.Handle(http.MethodGet, "/ws-ticket", m.edge(http.HandlerFunc(m.wsTicket)), router.WithName("grid.ws_ticket"))
	rt.Handle(http.MethodGet, "/v1/stats", http.HandlerFunc(m.statsJSON), router.WithName("grid.stats"))
}

// pageSecurity is the page's strict CSP: same-origin scripts, styles,
// fonts, and sockets, inline code only with the request's nonce, and no
// eval. The client sets styles through the CSSOM, which CSP does not cover.
func pageSecurity() func(http.Handler) http.Handler {
	cfg := secure.Default()
	cfg.CSP["connect-src"] = []string{"'self'"}
	cfg.CSP["font-src"] = []string{"'self'"}
	cfg.CSP["img-src"] = []string{"'self'", "data:", "blob:"}
	cfg.CSP["manifest-src"] = []string{"'self'"}
	return secure.New(cfg)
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
