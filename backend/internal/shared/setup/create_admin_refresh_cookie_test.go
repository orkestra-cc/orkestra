package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// ADR-0025 D1, the setup wizard's share of the invariant walked in
// internal/core/auth/handlers (TestRefreshTokenChannel_EveryIssuingRoute):
// the first administrator's refresh token is in the HttpOnly cookie and
// nowhere in the body.
func TestCreateAdmin_RefreshTokenOnlyInTheCookie(t *testing.T) {
	admin := &stubAdmin{resp: &authModels.TokenResponse{
		AccessToken: "at-admin", RefreshToken: "rt-admin", TokenType: "Bearer", ExpiresIn: 900,
		User: &iface.UserManagementResponse{ID: "admin-1", Email: "admin@example.com"},
	}}
	svc := NewService(&stubUsers{count: 0}, admin, &fakeFinalizationStore{}, nil, nil, nil, nil)
	h := NewHandler(svc, config.CookieConfig{Name: "orkestra_cookie", Secure: true})

	req := &CreateAdminRequest{}
	req.Body.Email, req.Body.Password, req.Body.FullName = "admin@example.com", "verysecretpw!", "Admin"
	resp, err := h.CreateAdmin(context.Background(), req)
	if err != nil {
		t.Fatalf("CreateAdmin: %v", err)
	}
	body, err := json.Marshal(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "rt-admin") || strings.Contains(strings.ToLower(string(body)), "refresh") {
		t.Fatalf("the body carries the refresh token: %s", body)
	}
	c, err := http.ParseSetCookie(resp.SetCookie)
	if err != nil {
		t.Fatalf("Set-Cookie %q: %v", resp.SetCookie, err)
	}
	if c.Name != "orkestra_cookie" || c.Value != "rt-admin" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("refresh cookie = %+v, want rt-admin HttpOnly SameSite=Lax", c)
	}
}

// The setup route sets the refresh cookie from a request body, so it refuses
// a body whose parsed Content-Type is not application/json before reading it
// (jsonbody.Require, ADR-0025), and takes the same body as JSON.
func TestCreateAdmin_RefusesANonJSONBody(t *testing.T) {
	newAPI := func(admin *stubAdmin) humatest.TestAPI {
		_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
		svc := NewService(&stubUsers{count: 0}, admin, &fakeFinalizationStore{}, nil, nil, nil, nil)
		NewHandler(svc, config.CookieConfig{Name: "orkestra_cookie", Secure: true}).RegisterPublicRoutes(api)
		return api
	}
	tokens := func() *stubAdmin {
		return &stubAdmin{resp: &authModels.TokenResponse{
			AccessToken: "at-admin", RefreshToken: "rt-admin", TokenType: "Bearer", ExpiresIn: 900,
			User: &iface.UserManagementResponse{ID: "admin-1", Email: "admin@example.com"},
		}}
	}
	body := `{"email":"admin@example.com","password":"verysecretpw!","fullName":"Admin"}`
	post := func(api humatest.TestAPI, contentTypes ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/setup/admin", strings.NewReader(body))
		for _, ct := range contentTypes {
			req.Header.Add("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		api.Adapter().ServeHTTP(rec, req)
		return rec
	}
	for name, cts := range map[string][]string{
		"no Content-Type": nil,
		"text/plain":      {"text/plain;charset=UTF-8"},
		"urlencoded form": {"application/x-www-form-urlencoded"},
	} {
		admin := tokens()
		rec := post(newAPI(admin), cts...)
		if rec.Code != http.StatusUnsupportedMediaType || len(rec.Header().Values("Set-Cookie")) != 0 || admin.callCount != 0 {
			t.Fatalf("%s: status %d, Set-Cookie %q, admin created %d times; want 415, nothing set, nothing created", name, rec.Code, rec.Header().Values("Set-Cookie"), admin.callCount)
		}
	}
	admin := tokens()
	rec := post(newAPI(admin), "application/json; charset=utf-8")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Set-Cookie"), "orkestra_cookie=rt-admin") {
		t.Fatalf("JSON: status %d, Set-Cookie %q (%s)", rec.Code, rec.Header().Get("Set-Cookie"), rec.Body.String())
	}
}
