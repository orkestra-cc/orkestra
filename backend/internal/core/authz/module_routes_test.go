package authz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"

	"github.com/orkestra/backend/internal/core/authz/handlers"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/module"
)

type guardsKey struct{}

// recordingMW is a module.RoleMiddleware whose gates record their name on
// the request and always pass, so a test can read which gates protect each
// mounted operation.
type recordingMW struct{}

var _ module.RoleMiddleware = recordingMW{}

func mark(label string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rec, ok := r.Context().Value(guardsKey{}).(*[]string); ok {
				*rec = append(*rec, label)
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (recordingMW) RequirePermission(p string) func(http.Handler) http.Handler {
	return mark("perm:" + p)
}
func (recordingMW) RequireSystemPermission(p string) func(http.Handler) http.Handler {
	return mark("sys:" + p)
}
func (recordingMW) RequireCapability(c string) func(http.Handler) http.Handler {
	return mark("cap:" + c)
}
func (recordingMW) RequireGlobal() func(http.Handler) http.Handler { return mark("global") }
func (recordingMW) RequireMFA() func(http.Handler) http.Handler    { return mark("mfa") }
func (recordingMW) RequireStepUp(d time.Duration) func(http.Handler) http.Handler {
	return mark("stepup:" + d.String())
}
func (recordingMW) RequireLowRisk(float64) func(http.Handler) http.Handler { return mark("lowrisk") }
func (recordingMW) RequireInternalTenant() func(http.Handler) http.Handler {
	return mark("internal")
}
func (recordingMW) RequireExternalTenant() func(http.Handler) http.Handler {
	return mark("external")
}

// guardsFor mounts the module's routes and returns the gates a GET of path
// crossed, plus the response. The request's resolved tenant is "t-other",
// never the path's, so every handler stops at assertTenantScope with its
// own 404 before touching the (absent) service: the test reads the wiring,
// not the service.
func guardsFor(t *testing.T, path string) ([]string, *httptest.ResponseRecorder) {
	t.Helper()
	cfg := huma.DefaultConfig("test", "1.0.0")
	cfg.OpenAPIPath, cfg.DocsPath, cfg.SchemasPath = "", "", ""
	router := chi.NewRouter()
	m := &Module{handler: handlers.New(nil)}
	m.RegisterRoutes(&module.RouteInfo{
		Operator: &module.APISurface{
			Audience:        module.AudienceOperator,
			ProtectedRouter: router,
			AuthMW:          recordingMW{},
		},
		APIConfig: cfg,
	})

	var got []string
	ctx := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-1")
	ctx = context.WithValue(ctx, ctxauth.KeyTenantID, "t-other")
	ctx = context.WithValue(ctx, guardsKey{}, &got)
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return got, rec
}

// TestRoutes_EffectivePermissionsNeedNoRoleRead pins that GET
// .../authz/me answers any caller the auth middleware resolved a tenant
// for, without authz.role.read. It reports only the caller's OWN
// permissions in the resolved tenant, and the operator console needs it
// for an administrator impersonating a tenant: impersonation conveys only
// platform keys inside the target, never authz.role.read, so behind that
// gate the console could not learn what the administrator may do there
// and kept showing the home tenant's menu. The handler still refuses a
// path tenant other than the resolved one (assertTenantScope).
func TestRoutes_EffectivePermissionsNeedNoRoleRead(t *testing.T) {
	got, rec := guardsFor(t, "/v1/tenants/t-1/authz/me")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not found"`) {
		t.Fatalf("authz/me: status %d body %q, want the handler's own 404 (assertTenantScope)", rec.Code, rec.Body.String())
	}
	if len(got) != 0 {
		t.Fatalf("authz/me crossed gates %v, want none", got)
	}
}

// TestRoutes_RoleAndBindingReadsKeepRoleRead: moving authz/me out of the
// read group must not take the role and binding lists with it.
func TestRoutes_RoleAndBindingReadsKeepRoleRead(t *testing.T) {
	for _, path := range []string{"/v1/tenants/t-1/authz/roles", "/v1/tenants/t-1/authz/bindings"} {
		t.Run(path, func(t *testing.T) {
			got, rec := guardsFor(t, path)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not found"`) {
				t.Fatalf("status %d body %q, want the handler's own 404", rec.Code, rec.Body.String())
			}
			if !slices.Equal(got, []string{"perm:authz.role.read"}) {
				t.Fatalf("gates %v, want [perm:authz.role.read]", got)
			}
		})
	}
}
