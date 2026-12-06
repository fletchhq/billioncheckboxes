package bootstrap

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/audit"
	"github.com/fletchhq/fletch/auth"
	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/fletch/router/secure"
	"github.com/fletchhq/pulse/pulsesight"
	"github.com/fletchhq/sight"
	"github.com/fletchhq/sight/quiversight"

	"github.com/fletchhq/billioncheckboxes/config"
	"github.com/fletchhq/billioncheckboxes/modules/grid"
	"github.com/fletchhq/billioncheckboxes/modules/ops"
)

// AdminPath is where the ops console is served.
const AdminPath = "/admin"

// operatorRole holds every permission of the console.
const operatorRole = "operator"

// defaultAdminEmail is the operator's login when admin.email is empty, as
// the config file's default.
const defaultAdminEmail = "admin@obc.wtz.nz"

// mountAdmin serves the Sight ops console at /admin, on ADMIN_HOST only when
// it is set: the grid's page and numbers, Quiver's jobs, and Pulse. Only the
// operator, signed in through /ops/login with a session cookie, gets in;
// pages send everyone else to the login and API and Live requests get 401.
func mountAdmin(app *fletch.App, cfg config.Config, gridMod *grid.Module, tel *telemetry) error {
	if cfg.Admin.Email == "" {
		cfg.Admin.Email = defaultAdminEmail
	}
	hash, secret, err := adminCredentials(cfg)
	if err != nil {
		return err
	}
	secureCookies := strings.HasPrefix(cfg.App.URL, "https://")
	cookie, err := app.SessionCookie(derive(secret, "session"), auth.WithCookieName("obc_admin"),
		auth.WithSecure(secureCookies), auth.WithTTL(ops.SessionTTL), auth.WithIdleTimeout(ops.SessionIdle))
	if err != nil {
		return err
	}
	if err := requireRealAuth(cfg, cookie); err != nil {
		return err
	}
	throttle, err := auth.NewLoginThrottle(auth.WithMaxAttempts(5), auth.WithIPLimit(20), auth.WithWindow(15*time.Minute))
	if err != nil {
		return err
	}
	csrfKey := derive(secret, "csrf")
	opsMod, err := ops.New(ops.Options{
		Email: cfg.Admin.Email, PasswordHash: hash, Hasher: auth.NewPasswordHasher(),
		Cookie: cookie, Throttle: throttle, CSRFSecret: csrfKey, SecureCookies: secureCookies,
		Host: cfg.Admin.Host, Home: AdminPath,
	})
	if err != nil {
		return err
	}
	if err := app.Mount(opsMod); err != nil {
		return err
	}
	csrf, err := fletch.CSRF(csrfKey, auth.WithCSRFPath(AdminPath), auth.WithCSRFSecure(secureCookies))
	if err != nil {
		return err
	}
	app.Use(onPath(AdminPath, secure.New(sight.StrictCSP()), csrf))

	pol, err := rbac.NewPolicy(rbac.Role{Name: operatorRole, Permissions: []rbac.Permission{"*"}})
	if err != nil {
		return err
	}
	email := cfg.Admin.Email
	jobs, _ := app.Quiver().(quiver.Manager)
	panel := sight.New("admin",
		sight.WithPath(AdminPath),
		sight.WithBrand(sight.Brand{Name: "One Billion Checkboxes"}),
		sight.WithPolicy(pol),
		sight.WithSubject(func(_ context.Context, id string) (rbac.Subject, error) {
			if id != ops.Subject {
				return rbac.Subject{ID: id}, nil
			}
			return rbac.Subject{ID: id, Roles: []string{operatorRole}, Attrs: map[string]any{"name": email}}, nil
		}),
		sight.WithAuth(cookie),
		sight.WithLoginURL(ops.LoginPath),
		sight.WithState(sight.MemoryState()),
		sight.WithAudit(slogAudit{}),
		sight.WithPlugins(
			gridMod.AdminPlugin(),
			quiversight.Plugin(jobs),
			pulsesight.Plugin(tel.store, pulsesight.WithRecorder(tel.rec), pulsesight.WithGroup("Observability")),
		),
	)
	rt := app.Router()
	rt.Handle(http.MethodGet, quiversight.StylesheetPath, quiversight.StylesheetHandler())
	rt.Handle(http.MethodGet, pulsesight.StylesheetPath, pulsesight.StylesheetHandler())
	if cfg.Admin.Host != "" {
		return fletch.MountAdminHost(app, cfg.Admin.Host, panel)
	}
	return fletch.MountAdmin(app, panel)
}

// adminCredentials returns the operator's password hash and the secret the
// console's cookies are signed with. Production needs both configured;
// elsewhere a missing password or secret is made up for this run.
func adminCredentials(cfg config.Config) (hash string, secret []byte, err error) {
	ac := cfg.Admin
	hasher := auth.NewPasswordHasher()
	switch {
	case !ac.PasswordHash.IsEmpty():
		hash = ac.PasswordHash.Expose()
	case !ac.Password.IsEmpty():
		pw := ac.Password.Expose()
		if cfg.Production() && len(pw) < 12 {
			return "", nil, errors.New("ADMIN_PASSWORD must be at least 12 characters in production")
		}
		if hash, err = hasher.Hash(pw); err != nil {
			return "", nil, err
		}
	case cfg.Production():
		return "", nil, errors.New("the /admin console needs ADMIN_PASSWORD_HASH (from `billioncheckboxes admin hash-password`) or ADMIN_PASSWORD in production")
	default:
		pw := randomString(18)
		if hash, err = hasher.Hash(pw); err != nil {
			return "", nil, err
		}
		slog.Warn("admin: no ADMIN_PASSWORD_HASH or ADMIN_PASSWORD; this run's /admin password is made up and printed here, outside production only",
			"email", ac.Email, "password", pw)
	}
	secret = []byte(ac.SessionSecret.Expose())
	switch {
	case len(secret) >= auth.MinSecretLen:
	case cfg.Production():
		return "", nil, fmt.Errorf("ADMIN_SESSION_SECRET of at least %d bytes is required in production", auth.MinSecretLen)
	case len(secret) == 0:
		secret = []byte(randomString(32))
	default:
		return "", nil, fmt.Errorf("admin.session_secret must be at least %d bytes", auth.MinSecretLen)
	}
	return hash, secret, nil
}

// requireRealAuth refuses an authenticator that lets everyone in, such as
// auth.NoAuth, for the console in production.
func requireRealAuth(cfg config.Config, a auth.Authenticator) error {
	if a == nil || (cfg.Production() && a.Describe().Provider == auth.NoAuth().Describe().Provider) {
		return errors.New("the /admin console needs a real authenticator in production, not auth.NoAuth")
	}
	return nil
}

// derive is a key for one use, so the session and CSRF cookies are not
// signed with the same key.
func derive(secret []byte, use string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("billioncheckboxes/admin/" + use))
	return mac.Sum(nil)
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("admin: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// onPath applies mw to requests under prefix only.
func onPath(prefix string, mw ...func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := next
		for i := len(mw) - 1; i >= 0; i-- {
			wrapped = mw[i](wrapped)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p := r.URL.Path; p == prefix || strings.HasPrefix(p, prefix+"/") {
				wrapped.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// slogAudit writes the console's audit events to the log.
type slogAudit struct{}

func (slogAudit) Record(ctx context.Context, e audit.Event) error {
	e = e.WithDefaults()
	if err := e.Validate(); err != nil {
		return err
	}
	slog.InfoContext(ctx, "audit", "action", e.Action, "actor", e.Actor, "resource", e.Resource,
		"outcome", string(e.Outcome), "ip", e.IP, "metadata", e.Metadata)
	return nil
}
