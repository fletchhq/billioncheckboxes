package grid

import (
	"net/http"
	"strings"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/crest"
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
	rt.Handle(http.MethodGet, "/v1/tile/{lod:[0-9]}/{tx:[0-9]{1,3}}/{ty:[0-9]{1,3}}", m.tilePolls(http.HandlerFunc(m.tile)), router.WithName("grid.tile"))
	rt.Handle(http.MethodGet, "/og.png", http.HandlerFunc(m.ogImage), router.WithName("grid.og"))
	rt.Handle(http.MethodGet, "/favicon.ico", http.HandlerFunc(favicon), router.WithName("grid.favicon"))
}

// favicon sends browsers that ask for /favicon.ico on their own to the
// fingerprinted SVG. The redirect is temporary because the URL changes
// with every asset build.
func favicon(w http.ResponseWriter, r *http.Request) {
	u := crest.AssetURL(r.Context(), "img/favicon.svg")
	if !strings.HasPrefix(u, "/") {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

// pageSecurity is the page's strict CSP: same-origin scripts, styles,
// fonts, and sockets (plus Umami's script and beacon origins), inline code only with the request's nonce, and no
// eval. The client sets styles through the CSSOM, which CSP does not cover.
func pageSecurity() func(http.Handler) http.Handler {
	cfg := secure.Default()
	cfg.CSP["script-src"] = append(cfg.CSP["script-src"], "https://cloud.umami.is")
	cfg.CSP["connect-src"] = []string{"'self'", "https://gateway.umami.is"}
	cfg.CSP["font-src"] = []string{"'self'"}
	cfg.CSP["img-src"] = []string{"'self'", "data:", "blob:"}
	cfg.CSP["manifest-src"] = []string{"'self'"}
	return secure.New(cfg)
}

// edge limits a route to UpgradesPerMinute requests per client address.
// Each route gets its own window. The app's router.TrustedProxies has
// already put the real client address on the request.
func (m *Module) edge(h http.Handler) http.Handler {
	return m.unlessExempt(h, ratelimit.New(m.opts.UpgradesPerMinute, time.Minute,
		ratelimit.WithStore(ratelimit.NewMemoryStore()),
		ratelimit.WithKeyFunc(hub.ClientKey))(h))
}

// tilePolls limits GET /v1/tile per client address. A polling page asks
// for at most 48 tiles every three seconds, and the browser's cache and
// ETags answer most of those.
func (m *Module) tilePolls(h http.Handler) http.Handler {
	return m.unlessExempt(h, ratelimit.New(tilePollsPerMinute, time.Minute,
		ratelimit.WithStore(ratelimit.NewMemoryStore()),
		ratelimit.WithKeyFunc(hub.ClientKey))(h))
}

const tilePollsPerMinute = 1200

// unlessExempt sends requests from an address on the hub's exempt list to
// h and the rest to limited. It reads the address as the limiter and the
// hub do, from RemoteAddr after router.TrustedProxies, so a forwarded
// header from an untrusted peer cannot claim an exemption.
func (m *Module) unlessExempt(h, limited http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, hb := m.current(); hb != nil {
			if p, ok := hub.ClientPrefix(r); ok && hb.IsExempt(p) {
				h.ServeHTTP(w, r)
				return
			}
		}
		limited.ServeHTTP(w, r)
	})
}
