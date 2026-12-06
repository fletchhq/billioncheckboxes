package bootstrap

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fletchhq/fletch/auth"

	"github.com/fletchhq/billioncheckboxes/config"
)

func TestRequireRealAuthRefusesNoAuthInProduction(t *testing.T) {
	prod := config.Config{Env: "production"}
	if err := requireRealAuth(prod, auth.NoAuth()); err == nil {
		t.Fatal("production took auth.NoAuth for the console")
	}
	if err := requireRealAuth(prod, nil); err == nil {
		t.Fatal("production took no authenticator for the console")
	}
	cookie, err := auth.NewSessionCookie(auth.MemorySessions(), []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if err := requireRealAuth(prod, cookie); err != nil {
		t.Fatalf("a session cookie was refused: %v", err)
	}
}

func TestOnPathWrapsOnlyItsPrefix(t *testing.T) {
	mark := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Wrapped", "1")
			next.ServeHTTP(w, r)
		})
	}
	h := onPath("/admin", mark)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for path, want := range map[string]bool{"/admin": true, "/admin/pages/grid": true, "/administrator": false, "/": false, "/ws": false} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("X-Wrapped") == "1"; got != want {
			t.Errorf("%s wrapped = %v, want %v", path, got, want)
		}
	}
}
