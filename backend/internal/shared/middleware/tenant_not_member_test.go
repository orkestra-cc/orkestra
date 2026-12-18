package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/orkestra/backend/internal/shared/errcode"
)

// An X-Tenant-ID naming a tenant the caller is not a member of, from a
// caller without system.tenants.admin, is refused with a 403 that carries
// its own code. The console keys its workspace recovery on that code: a
// codeless 403 is indistinguishable from any other permission refusal. The
// status, the title, the detail and the errors[] item are the ones the
// response had before the code existed — the code is additive.
func TestSetUserContext_NonMember_RejectionCarriesTenantNotMemberCode(t *testing.T) {
	m := newTestMiddleware(&fakeAuthz{allow: false}, &fakeTenantProvider{}, nil)
	claims := baseClaims("user-1", nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/anything", nil)
	req.Header.Set(TenantIDHeader, "tenant-X")
	rec := httptest.NewRecorder()

	m.setUserContext(rec, req, claims, http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatalf("downstream handler must not run")
	}))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		Status int    `json:"status"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
		Type   string `json:"type"`
		Code   string `json:"code"`
		Errors []struct {
			Message  string `json:"message"`
			Location string `json:"location"`
			Value    string `json:"value"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
	}
	if body.Code != errcode.TenantNotMember {
		t.Errorf("code = %q, want %q", body.Code, errcode.TenantNotMember)
	}
	const text = "not a member of requested tenant"
	if body.Status != http.StatusForbidden || body.Title != text || body.Detail != text || body.Type != "about:blank" {
		t.Errorf("envelope changed: %+v", body)
	}
	if len(body.Errors) != 1 || body.Errors[0].Message != text ||
		body.Errors[0].Location != "resolve_tenant" || body.Errors[0].Value != "INSUFFICIENT_PERMISSIONS" {
		t.Errorf("errors[] changed: %+v", body.Errors)
	}
}
