// Package ops signs the operator in and out of the /admin console: one
// account, an argon2id password hash, a session cookie, CSRF on every
// form, and a login throttle per address.
package ops

import (
	"bufio"
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/auth"
	"github.com/fletchhq/fletch/cli"
	"github.com/fletchhq/fletch/router"
	"github.com/fletchhq/fletch/router/ratelimit"
	"github.com/fletchhq/fletch/router/secure"
)

var _ fletch.Module = (*Module)(nil)

// The operator's paths.
const (
	LoginPath  = "/ops/login"
	LogoutPath = "/ops/logout"
	cssPath    = "/ops/login.css"
)

// Subject is the session subject of the operator.
const Subject = "admin"

//go:embed login.css
var loginCSS []byte

// Options configures the module. Every field but Host and Home is
// required.
type Options struct {
	// Email is the operator's login name, compared without case.
	Email string
	// PasswordHash is the operator's argon2id hash.
	PasswordHash string
	Hasher       *auth.PasswordHasher
	Cookie       *auth.SessionCookie
	Throttle     *auth.LoginThrottle
	// CSRFSecret signs the login form's CSRF cookie; 32 bytes or more.
	CSRFSecret []byte
	// SecureCookies marks the CSRF cookie Secure; true behind HTTPS.
	SecureCookies bool
	// Host serves the login only on this host, as the console is.
	Host string
	// Home is where a login without a next path lands. Default /admin.
	Home string
}

// Module serves the operator's login and logout.
type Module struct {
	opts Options
}

// New returns the module.
func New(opts Options) (*Module, error) {
	switch {
	case opts.Email == "":
		return nil, errors.New("ops: no operator email")
	case opts.PasswordHash == "":
		return nil, errors.New("ops: no operator password hash")
	case opts.Hasher == nil || opts.Cookie == nil || opts.Throttle == nil:
		return nil, errors.New("ops: Hasher, Cookie, and Throttle are required")
	}
	if _, err := opts.Hasher.Verify("", opts.PasswordHash); errors.Is(err, auth.ErrInvalidHash) {
		return nil, errors.New("ops: the operator password hash is not an argon2id PHC string; make one with `billioncheckboxes admin hash-password`")
	}
	if opts.Home == "" {
		opts.Home = "/admin"
	}
	return &Module{opts: opts}, nil
}

// Name implements fletch.Module.
func (m *Module) Name() string { return "ops" }

// Register implements fletch.Module.
func (m *Module) Register(a *fletch.App) error {
	csrf, err := fletch.CSRF(m.opts.CSRFSecret, auth.WithCSRFPath("/ops"), auth.WithCSRFSecure(m.opts.SecureCookies))
	if err != nil {
		return fmt.Errorf("ops: %w", err)
	}
	rt := a.Router()
	if m.opts.Host != "" {
		rt = rt.Host(m.opts.Host)
	}
	cfg := secure.Default()
	cfg.CSP["script-src"] = []string{"'none'"}
	page := func(h http.HandlerFunc) http.Handler { return secure.New(cfg)(csrf(noStore(h))) }
	rt.Handle(http.MethodGet, LoginPath, page(m.loginForm), router.WithName("ops.login"))
	rt.Handle(http.MethodPost, LoginPath, page(m.login), router.WithName("ops.login_submit"))
	rt.Handle(http.MethodPost, LogoutPath, page(m.logout), router.WithName("ops.logout"))
	rt.Handle(http.MethodGet, cssPath, http.HandlerFunc(serveCSS), router.WithName("ops.css"))
	return nil
}

func noStore(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

func serveCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(loginCSS)
}

func (m *Module) loginForm(w http.ResponseWriter, r *http.Request) {
	if _, err := m.opts.Cookie.Authenticate(r); err == nil {
		http.Redirect(w, r, m.next(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	m.render(w, r, http.StatusOK, LoginPage{Next: m.next(r.URL.Query().Get("next"))})
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.PostFormValue("email"))
	page := LoginPage{Email: email, Next: m.next(r.PostFormValue("next"))}
	ctx, ip := r.Context(), ratelimit.ClientIP(r)
	if wait, err := m.opts.Throttle.Allow(ctx, email, ip); err != nil {
		if !errors.Is(err, auth.ErrTooManyAttempts) {
			slog.ErrorContext(ctx, "ops: login throttle failed", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		slog.WarnContext(ctx, "ops: login throttled", "ip", ip)
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		page.Error = "Too many failed sign-ins. Try again later."
		m.render(w, r, http.StatusTooManyRequests, page)
		return
	}
	if !m.check(email, r.PostFormValue("password")) {
		if err := m.opts.Throttle.RecordFailure(ctx, email, ip); err != nil {
			slog.ErrorContext(ctx, "ops: login throttle failed", "err", err)
		}
		slog.WarnContext(ctx, "ops: failed sign-in", "ip", ip)
		page.Error = "Wrong email or password."
		m.render(w, r, http.StatusUnauthorized, page)
		return
	}
	if err := m.opts.Throttle.Reset(ctx, email, ip); err != nil {
		slog.ErrorContext(ctx, "ops: login throttle failed", "err", err)
	}
	if err := m.opts.Cookie.Login(w, r, Subject, nil); err != nil {
		slog.ErrorContext(ctx, "ops: sign-in failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "ops: operator signed in", "ip", ip)
	http.Redirect(w, r, page.Next, http.StatusSeeOther)
}

// check compares the email and password. It always hashes the password,
// so a wrong email takes as long as a wrong password.
func (m *Module) check(email, password string) bool {
	ok, err := m.opts.Hasher.Verify(password, m.opts.PasswordHash)
	same := subtle.ConstantTimeCompare([]byte(strings.ToLower(email)), []byte(strings.ToLower(m.opts.Email))) == 1
	return err == nil && ok && same
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) {
	if err := m.opts.Cookie.Logout(w, r); err != nil {
		slog.ErrorContext(r.Context(), "ops: sign-out failed", "err", err)
	}
	http.Redirect(w, r, LoginPath, http.StatusSeeOther)
}

// next is where a sign-in lands: next when it is a path inside the
// console, else Home. Anything else, such as //evil.example, is refused.
func (m *Module) next(next string) string {
	home := m.opts.Home
	if next == home || strings.HasPrefix(next, home+"/") || strings.HasPrefix(next, home+"?") {
		if !strings.Contains(next, "//") && !strings.Contains(next, `\`) {
			return next
		}
	}
	return home
}

func (m *Module) render(w http.ResponseWriter, r *http.Request, status int, p LoginPage) {
	p.CSRF = auth.CSRFTokenFromRequest(r)
	var b strings.Builder
	if err := p.Render(r.Context(), &b); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(b.String()))
}

// LoginPage is the sign-in form. Its template is login.crest.
type LoginPage struct {
	Email string
	Next  string
	Error string
	CSRF  string
}

// Command is `admin hash-password`: it reads a password from stdin and
// prints its argon2id hash for ADMIN_PASSWORD_HASH.
func Command() cli.Command {
	return cli.Command{
		Name:    "admin",
		Summary: "Hash the ops console password: admin hash-password < password.txt",
		Usage:   "admin hash-password",
		Run: func(_ context.Context, c *cli.Context) error {
			if c.Arg(0) != "hash-password" {
				return &cli.ExitError{Code: 2, Err: errors.New("usage: admin hash-password (reads the password from stdin)")}
			}
			line, err := bufio.NewReader(c.Stdin).ReadString('\n')
			pw := strings.TrimRight(line, "\r\n")
			if err != nil && pw == "" {
				return &cli.ExitError{Code: 2, Err: errors.New("admin hash-password: no password on stdin")}
			}
			if len(pw) < 12 {
				return &cli.ExitError{Code: 2, Err: errors.New("admin hash-password: use at least 12 characters")}
			}
			hash, err := auth.NewPasswordHasher().Hash(pw)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(c.Stdout, hash)
			return err
		},
	}
}

// SessionTTL and SessionIdle bound an operator session.
const (
	SessionTTL  = 12 * time.Hour
	SessionIdle = time.Hour
)
