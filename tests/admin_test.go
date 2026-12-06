package tests

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/auth"
	fconfig "github.com/fletchhq/fletch/config"
	"github.com/fletchhq/fletch/testkit"

	"github.com/fletchhq/billioncheckboxes/bootstrap"
	"github.com/fletchhq/billioncheckboxes/config"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

const (
	adminEmail    = "ops@example.test"
	adminPassword = "correct horse battery staple"
)

// adminConfig is testConfig with an operator account. The hash is cheap;
// Verify reads its cost from the hash.
func adminConfig(t *testing.T) config.Config {
	t.Helper()
	hash, err := auth.NewPasswordHasher(auth.WithArgon2(1024, 1, 1)).Hash(adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.Admin = config.AdminConfig{
		Email:         adminEmail,
		PasswordHash:  fconfig.NewSecret(hash),
		SessionSecret: fconfig.NewSecret("test-admin-session-secret-0123456789abcdef"),
	}
	return cfg
}

func newAdminApp(t *testing.T, cfg config.Config) *testkit.TK {
	t.Helper()
	tk := testkit.NewFor(t, func(d testkit.Deps) (*fletch.App, error) {
		return bootstrap.New(cfg, d.Options()...)
	})
	start(t, tk)
	return tk
}

// adminClient sends requests to the app in process and keeps its cookies,
// scoped by path as a browser scopes them.
type adminClient struct {
	t       *testing.T
	h       http.Handler
	ip      string
	host    string
	cookies map[string]*http.Cookie
}

func newBrowser(t *testing.T, tk *testkit.TK) *adminClient {
	return &adminClient{t: t, h: tk.Handler(), ip: "192.0.2.1", cookies: map[string]*http.Cookie{}}
}

func (b *adminClient) do(method, path string, form url.Values, hdr ...string) *testkit.Response {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = b.ip + ":40000"
	if b.host != "" {
		req.Host = b.host
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	for _, c := range b.cookies {
		if p := c.Path; p == "" || p == "/" || req.URL.Path == p || strings.HasPrefix(req.URL.Path, p+"/") {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	res := testkit.Do(b.t, b.h, req)
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		key := c.Name + "|" + c.Path
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, key)
			continue
		}
		b.cookies[key] = c
	}
	return res
}

func (b *adminClient) get(path string, hdr ...string) *testkit.Response {
	return b.do(http.MethodGet, path, nil, hdr...)
}

// csrf is the token of the CSRF cookie set for path.
func (b *adminClient) csrf(path string) string {
	c, ok := b.cookies["fletch_csrf|"+path]
	if !ok {
		b.t.Fatalf("no CSRF cookie for %s: %v", path, b.cookies)
	}
	return c.Value[:strings.LastIndexByte(c.Value, '.')]
}

var csrfField = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

// login submits the login form and returns the answer.
func (b *adminClient) login(email, password, next string) *testkit.Response {
	b.t.Helper()
	page := b.get("/ops/login").RequireStatus(http.StatusOK)
	m := csrfField.FindStringSubmatch(page.Text())
	if m == nil {
		b.t.Fatalf("the login form has no CSRF field:\n%s", page.Text())
	}
	return b.do(http.MethodPost, "/ops/login", url.Values{"_csrf": {m[1]}, "email": {email}, "password": {password}, "next": {next}})
}

func requireRedirect(t *testing.T, res *testkit.Response, status int, prefix string) {
	t.Helper()
	if res.Status != status || !strings.HasPrefix(res.Header.Get("Location"), prefix) {
		t.Fatalf("got %d to %q, want %d to %s…\n%s", res.Status, res.Header.Get("Location"), status, prefix, res.Body)
	}
}

func TestAdminSendsStrangersToTheLogin(t *testing.T) {
	b := newBrowser(t, newAdminApp(t, adminConfig(t)))

	requireRedirect(t, b.get("/admin"), http.StatusFound, "/ops/login?next=%2Fadmin")
	requireRedirect(t, b.get("/admin/pages/grid"), http.StatusFound, "/ops/login?next=%2Fadmin%2Fpages%2Fgrid")
	requireRedirect(t, b.get("/admin/pages/quiver-jobs"), http.StatusFound, "/ops/login")
	requireRedirect(t, b.get("/admin/pages/pulse"), http.StatusFound, "/ops/login")

	b.get("/admin/pages/grid", "Accept", "text/event-stream").RequireStatus(http.StatusUnauthorized)
	tok := b.csrf("/admin")
	b.do(http.MethodPost, "/admin/pages/grid", nil, "X-CSRF-Token", tok, "Content-Type", "application/json").
		RequireStatus(http.StatusUnauthorized)
	b.do(http.MethodPost, "/admin/pages/grid", nil, "Accept", "text/event-stream", "X-CSRF-Token", tok).
		RequireStatus(http.StatusUnauthorized)

	forged := &adminClient{t: t, h: b.h, ip: b.ip, cookies: b.cookies}
	forged.do(http.MethodPost, "/admin/pages/grid", nil, "X-CSRF-Token", "forged", "Content-Type", "application/json").
		RequireStatus(http.StatusForbidden)
}

func TestAdminLoginWorksAndLogoutEndsTheSession(t *testing.T) {
	b := newBrowser(t, newAdminApp(t, adminConfig(t)))

	res := b.login(strings.ToUpper(adminEmail), adminPassword, "/admin/pages/grid")
	requireRedirect(t, res, http.StatusSeeOther, "/admin/pages/grid")
	if _, ok := b.cookies["obc_admin|/"]; !ok {
		t.Fatalf("no session cookie after login: %v", res.Header.Values("Set-Cookie"))
	}
	dash := b.get("/admin").RequireStatus(http.StatusOK).Text()
	for _, want := range []string{"Boxes checked", "Viewers online", "Toggles a second", "Process RSS", "Go heap in use"} {
		if !strings.Contains(dash, want) {
			t.Errorf("the dashboard lacks %q", want)
		}
	}
	csp := b.get("/admin").Header.Get("Content-Security-Policy")
	if csp == "" || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("admin CSP = %q", csp)
	}
	if strings.Contains(csp, "umami") || strings.Contains(dash, "umami") {
		t.Error("the admin dashboard references Umami")
	}
	page := b.get("/admin/pages/grid").RequireStatus(http.StatusOK).Text()
	for _, want := range []string{`data-op="checkpoint"`, `data-op="audit"`, `data-op="freeze"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the Grid page lacks %s", want)
		}
	}
	b.get("/admin/pages/quiver-queues").RequireStatus(http.StatusOK)
	b.get("/admin/pages/pulse").RequireStatus(http.StatusOK)

	b.do(http.MethodPost, "/ops/logout", url.Values{}).RequireStatus(http.StatusForbidden)
	requireRedirect(t, b.do(http.MethodPost, "/ops/logout", url.Values{"_csrf": {b.csrf("/ops")}}), http.StatusSeeOther, "/ops/login")
	requireRedirect(t, b.get("/admin"), http.StatusFound, "/ops/login")
}

func TestAdminLoginRefusesOpenRedirects(t *testing.T) {
	for _, next := range []string{"//evil.example/admin", "https://evil.example", "/admin//evil.example", `/admin\evil`, "/administrator", "/"} {
		b := newBrowser(t, newAdminApp(t, adminConfig(t)))
		if loc := b.login(adminEmail, adminPassword, next).Header.Get("Location"); loc != "/admin" {
			t.Errorf("next=%q landed on %q", next, loc)
		}
	}
}

func TestAdminLoginNeedsCSRF(t *testing.T) {
	b := newBrowser(t, newAdminApp(t, adminConfig(t)))
	form := url.Values{"email": {adminEmail}, "password": {adminPassword}}
	b.do(http.MethodPost, "/ops/login", form).RequireStatus(http.StatusForbidden)
	b.get("/ops/login").RequireStatus(http.StatusOK)
	form.Set("_csrf", "not-the-token")
	b.do(http.MethodPost, "/ops/login", form).RequireStatus(http.StatusForbidden)
	if _, ok := b.cookies["obc_admin|/"]; ok {
		t.Fatal("a login without its CSRF token made a session")
	}
}

func TestAdminLoginIsThrottled(t *testing.T) {
	tk := newAdminApp(t, adminConfig(t))
	b := newBrowser(t, tk)
	for i := range 5 {
		if res := b.login(adminEmail, "wrong password "+string(rune('a'+i)), "/admin"); res.Status != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i+1, res.Status)
		}
	}
	res := b.login(adminEmail, adminPassword, "/admin")
	if res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Fatalf("the right password after 5 failures: %d, Retry-After %q", res.Status, res.Header.Get("Retry-After"))
	}
	if _, ok := b.cookies["obc_admin|/"]; ok {
		t.Fatal("a throttled login made a session")
	}
	other := newBrowser(t, tk)
	other.ip = "198.51.100.9"
	requireRedirect(t, other.login(adminEmail, adminPassword, "/admin"), http.StatusSeeOther, "/admin")
}

func TestTrustedProxiesNameTheClient(t *testing.T) {
	cfg := adminConfig(t)
	cfg.HTTP.TrustedProxies = []string{"192.0.2.0/24"}
	tk := newAdminApp(t, cfg)
	b := newBrowser(t, tk)
	fail := func(client string) *testkit.Response {
		page := b.get("/ops/login", "X-Forwarded-For", client)
		tok := csrfField.FindStringSubmatch(page.Text())[1]
		return b.do(http.MethodPost, "/ops/login", url.Values{"_csrf": {tok}, "email": {adminEmail}, "password": {"nope"}},
			"X-Forwarded-For", client)
	}
	for range 5 {
		fail("203.0.113.5").RequireStatus(http.StatusUnauthorized)
	}
	fail("203.0.113.5").RequireStatus(http.StatusTooManyRequests)
	fail("203.0.113.6").RequireStatus(http.StatusUnauthorized)

	spoof := newBrowser(t, tk)
	spoof.ip = "198.51.100.7"
	page := spoof.get("/ops/login", "X-Forwarded-For", "203.0.113.5")
	tok := csrfField.FindStringSubmatch(page.Text())[1]
	spoof.do(http.MethodPost, "/ops/login", url.Values{"_csrf": {tok}, "email": {adminEmail}, "password": {"nope"}},
		"X-Forwarded-For", "203.0.113.5").RequireStatus(http.StatusUnauthorized)
}

func TestAdminHostServesTheConsoleOnItsHostOnly(t *testing.T) {
	cfg := adminConfig(t)
	cfg.Admin.Host = "ops.example.test"
	b := newBrowser(t, newAdminApp(t, cfg))
	b.host = "obc.example.test"
	b.get("/admin").RequireStatus(http.StatusNotFound)
	b.get("/ops/login").RequireStatus(http.StatusNotFound)
	b.host = "ops.example.test"
	requireRedirect(t, b.get("/admin"), http.StatusFound, "/ops/login")
	requireRedirect(t, b.login(adminEmail, adminPassword, "/admin"), http.StatusSeeOther, "/admin")
	b.get("/admin").RequireStatus(http.StatusOK)
}

func TestProductionRefusesAnUnprotectedConsole(t *testing.T) {
	prod := func() config.Config {
		cfg := adminConfig(t)
		cfg.Env = "production"
		cfg.App.URL = "https://obc.example.test"
		cfg.Grid.TicketSecret = fconfig.NewSecret("test-ticket-secret-0123456789abcdef")
		return cfg
	}
	build := func(cfg config.Config) error {
		_, err := bootstrap.New(cfg)
		return err
	}
	noHash := prod()
	noHash.Admin.PasswordHash = fconfig.Secret{}
	if err := build(noHash); err == nil || !strings.Contains(err.Error(), "ADMIN_PASSWORD_HASH") {
		t.Errorf("production without a password: %v", err)
	}
	short := prod()
	short.Admin.PasswordHash, short.Admin.Password = fconfig.Secret{}, fconfig.NewSecret("hunter2")
	if err := build(short); err == nil {
		t.Error("production took a 7-character password")
	}
	noSecret := prod()
	noSecret.Admin.SessionSecret = fconfig.Secret{}
	if err := build(noSecret); err == nil || !strings.Contains(err.Error(), "ADMIN_SESSION_SECRET") {
		t.Errorf("production without a session secret: %v", err)
	}
	badHash := prod()
	badHash.Admin.PasswordHash = fconfig.NewSecret("plain-text-not-a-hash")
	if err := build(badHash); err == nil {
		t.Error("production took a password hash that is not argon2id")
	}

	cfg := prod()
	cfg.Grid.Path = filepath.Join(t.TempDir(), "grid.obc")
	b := newBrowser(t, newAdminApp(t, cfg))
	requireRedirect(t, b.get("/admin"), http.StatusFound, "/ops/login")
	b.get("/admin", "Accept", "text/event-stream").RequireStatus(http.StatusUnauthorized)
	res := b.get("/ops/login")
	for _, c := range res.Header.Values("Set-Cookie") {
		if !strings.Contains(c, "Secure") || !strings.Contains(c, "HttpOnly") {
			t.Errorf("production cookie %q is not Secure and HttpOnly", c)
		}
	}
}

func TestTileFallback(t *testing.T) {
	tk := newAdminApp(t, adminConfig(t))
	res := tk.Get("/v1/tile/0/3/4").RequireStatus(http.StatusOK)
	if ct := res.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	tiles := decodeTiles(t, res.Body)
	if len(tiles) != 1 || tiles[0].TX != 3 || tiles[0].TY != 4 || tiles[0].LOD != 0 {
		t.Fatalf("tile body: %+v", tiles)
	}
	etag := res.Header.Get("ETag")
	tk.Get("/v1/tile/0/3/4", "If-None-Match", etag).RequireStatus(http.StatusNotModified)

	if dens := decodeTiles(t, tk.Get("/v1/tile/9/0/0").RequireStatus(http.StatusOK).Body); len(dens) != 1 || dens[0].LOD != 9 {
		t.Fatalf("density tile: %+v", dens)
	}
	for _, p := range []string{"/v1/tile/0/512/0", "/v1/tile/9/1/0", "/v1/tile/7/4/0", "/v1/tile/x/0/0"} {
		tk.Get(p).RequireStatus(http.StatusNotFound)
	}
}

func decodeTiles(t *testing.T, body []byte) []proto.Tile {
	t.Helper()
	var out []proto.Tile
	err := proto.DecodeServer(body, func(f *proto.ServerFrame) error {
		if f.Op != proto.OpTile {
			t.Errorf("op %v in a tile response", f.Op)
		}
		out = append(out, f.Tile)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
