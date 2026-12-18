package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/internal/shared/errors"
	authMiddleware "github.com/orkestra/backend/internal/shared/middleware"
)

// The operator console impersonates by sending X-Impersonate-Tenant-ID next
// to X-Tenant-ID. Where the console and the API are different origins (the
// development stack, a worktree slot) the browser preflights that header;
// without it in AllowedHeaders every request of a chosen impersonation is
// blocked before it leaves the browser.
func TestCORS_PreflightAllowsTheImpersonationOptIn(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{}
	cfg.Server.Environment = "development"
	cfg.Server.MaxBodySize = 1 << 20
	cfg.Server.CORSOrigins = []string{"http://console.test"}
	errorManager := errors.NewManager(logger, true)
	deviceMW := authMiddleware.NewDeviceMiddleware(errorManager, "", false)
	trustedProxies, err := authMiddleware.NewTrustedProxyPolicy(0, nil)
	if err != nil {
		t.Fatalf("trusted proxy policy: %v", err)
	}
	mux := chi.NewRouter()
	setupMiddleware(mux, cfg, errorManager, deviceMW, nil, config.AudienceConfig{}, logger, trustedProxies)
	mux.Get("/v1/users", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	req := httptest.NewRequest(http.MethodOptions, "/v1/users", nil)
	req.Header.Set("Origin", "http://console.test")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	req.Header.Set("Access-Control-Request-Headers", "x-tenant-id, x-impersonate-tenant-id")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	allowed := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
	if !strings.Contains(allowed, strings.ToLower(authMiddleware.ImpersonateTenantHeader)) {
		t.Fatalf("preflight Access-Control-Allow-Headers = %q, want it to include %s (status %d)",
			allowed, authMiddleware.ImpersonateTenantHeader, rec.Code)
	}
}
