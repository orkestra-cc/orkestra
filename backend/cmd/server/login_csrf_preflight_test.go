package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/internal/shared/errors"
	authMiddleware "github.com/orkestra/backend/internal/shared/middleware"
)

// Login-CSRF, first shape (ADR-0025, "What remains to verify"): a page on
// another site that wants the browser to POST a JSON body to a route that
// sets the refresh cookie from it must send Content-Type: application/json,
// which is not CORS-safelisted, so the browser preflights. The real CORS
// middleware must answer an origin outside the allowlist with no
// Access-Control-Allow-Origin — the browser then never sends the request —
// and must not run the route. The second shape (an HTML form, which needs no
// preflight) is refused by the handlers themselves:
// internal/core/auth/handlers/login_csrf_test.go.
func TestLoginCSRF_CrossSitePreflightIsRefused(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{}
	cfg.Server.Environment = "production"
	cfg.Server.MaxBodySize = 1 << 20
	cfg.Server.CORSOrigins = []string{"https://console.example"}
	errorManager := errors.NewManager(logger, true)
	deviceMW := authMiddleware.NewDeviceMiddleware(errorManager, "", false)
	trustedProxies, err := authMiddleware.NewTrustedProxyPolicy(0, nil)
	if err != nil {
		t.Fatalf("trusted proxy policy: %v", err)
	}
	mux := chi.NewRouter()
	setupMiddleware(mux, cfg, errorManager, deviceMW, nil, config.AudienceConfig{}, logger, trustedProxies)

	paths := []string{
		"/v1/auth/client/refresh-cookie",
		"/v1/auth/client/refresh",
		"/v1/auth/client/google/mobile",
		"/v1/auth/client/apple/mobile",
		"/v1/auth/operator/refresh-cookie",
		"/v1/auth/operator/refresh",
		"/v1/auth/operator/google/mobile",
		"/v1/auth/operator/apple/mobile",
	}
	reached := map[string]int{}
	for _, p := range paths {
		p := p
		handler := func(w http.ResponseWriter, _ *http.Request) {
			reached[p]++
			w.WriteHeader(http.StatusOK)
		}
		mux.Post(p, handler)
		mux.Options(p, handler)
	}

	preflight := func(path, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodOptions, path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		req.Header.Set("Access-Control-Request-Headers", "content-type")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			rec := preflight(p, "https://attacker.example")
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("preflight from another site answered Access-Control-Allow-Origin %q", got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
				t.Fatalf("preflight from another site answered Access-Control-Allow-Credentials %q", got)
			}
			if reached[p] != 0 {
				t.Fatal("the preflight reached the route")
			}
			// Control: the console's own origin is allowed, so the refusal
			// above is the allowlist's doing.
			rec = preflight(p, "https://console.example")
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://console.example" {
				t.Fatalf("allowed origin got Access-Control-Allow-Origin %q", got)
			}
			if reached[p] != 0 {
				t.Fatal("a preflight reached the route")
			}
		})
	}
}
