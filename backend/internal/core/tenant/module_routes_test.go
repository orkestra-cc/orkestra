package tenant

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

	"github.com/orkestra/backend/internal/core/tenant/handlers"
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
// never the path's, so every scoped handler stops at assertTenantScope with
// its own 404 before touching the (absent) service: the test reads the
// wiring, not the service.
func guardsFor(t *testing.T, path string) ([]string, *httptest.ResponseRecorder) {
	t.Helper()
	cfg := huma.DefaultConfig("test", "1.0.0")
	cfg.OpenAPIPath, cfg.DocsPath, cfg.SchemasPath = "", "", ""
	router := chi.NewRouter()
	m := &Module{handler: handlers.New(nil, nil)}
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

// The tenant itself, its divisions and the member list sit behind
// tenant.read: a membership in the resolved tenant. The member list then
// requires, in its handler, tenant.member.read or system.tenants.admin
// (handlers/member_list_test.go): a platform tenant administrator who is
// a member with any role keeps reading it, which a route gate on
// tenant.member.read alone would refuse.
func TestRoutes_TenantReadsKeepTenantRead(t *testing.T) {
	for _, path := range []string{"/v1/tenants/t-1", "/v1/tenants/t-1/divisions", "/v1/tenants/t-1/members"} {
		t.Run(path, func(t *testing.T) {
			got, rec := guardsFor(t, path)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"tenant not found"`) {
				t.Fatalf("status %d body %q, want the handler's own 404 (assertTenantScope)", rec.Code, rec.Body.String())
			}
			if !slices.Equal(got, []string{"perm:tenant.read"}) {
				t.Fatalf("gates %v, want [perm:tenant.read]", got)
			}
		})
	}
}
