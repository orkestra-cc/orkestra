package handlers

// ADR-0025 D5: POST /v1/auth/{tier}/refresh used to rotate a refresh token
// that arrived in the JSON body (the old one becomes `rotated`) and hand the
// successor back nowhere — no Set-Cookie, no body field — so a caller lost
// its session on the first renewal and its next attempt read as reuse. From
// 0.14.0 the successor goes to the HttpOnly Set-Cookie whatever the source,
// and never to the body. The route is deprecated and goes in the next minor.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/config"
)

type bodyRotateAuthService struct {
	services.AuthService // nil: anything not overridden panics
	rotated              []string
}

func (s *bodyRotateAuthService) RefreshTokensWithRiskAssessment(_ context.Context, raw string, _ *models.SecurityContext) (*models.TokenResponse, error) {
	s.rotated = append(s.rotated, raw)
	return &models.TokenResponse{AccessToken: "at-2", RefreshToken: "rt-successor", TokenType: "Bearer", ExpiresIn: 900}, nil
}

func TestRefreshHeader_BodyTokenSuccessorIsInTheCookie(t *testing.T) {
	cfg := &config.Config{}
	cfg.Auth.Cookie.Name = "orkestra_cookie"
	svc := &bodyRotateAuthService{}
	h := &AuthHandler{authService: svc, config: cfg, jwtService: newStepUpJWT(t)}

	req := httptest.NewRequest(http.MethodPost, "/v1/auth/operator/refresh", strings.NewReader(`{"refreshToken":"rt-old"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.RefreshTokensWithHeaderHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if len(svc.rotated) != 1 || svc.rotated[0] != "rt-old" {
		t.Fatalf("rotated %v, want the body token rotated once", svc.rotated)
	}
	if got := rec.Header().Get("X-New-Access-Token"); got != "at-2" {
		t.Fatalf("X-New-Access-Token %q, want the new access token", got)
	}
	if sc := rec.Header().Get("Set-Cookie"); !strings.Contains(sc, "orkestra_cookie=rt-successor") || !strings.Contains(sc, "HttpOnly") {
		t.Fatalf("Set-Cookie %q, want the successor in the HttpOnly refresh cookie", sc)
	}
	if strings.Contains(rec.Body.String(), "rt-successor") {
		t.Fatalf("body %q carries the successor", rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if _, has := body["refreshToken"]; has {
		t.Fatalf("body %v carries a refreshToken field", body)
	}
}
