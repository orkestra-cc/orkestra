package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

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
