package handlers

// KNOWN DEFECT, pinned on purpose: POST
// /v1/auth/{tier}/refresh rotates a refresh token that arrives in the JSON
// body (the old one becomes `rotated`) but hands the successor back
// nowhere — no Set-Cookie, no body field. A native client renewing there
// loses its session on the first renewal, and its next attempt with the
// old token reads as reuse. Native clients renew from /refresh-cookie,
// which answers the successor in the body to a body-sourced caller. This
// test fixes today's behaviour so the change lands deliberately, with the
// planned move of the refresh token out of the response body; it is not
// the wanted contract.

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

func TestRefreshHeader_BodyTokenIsRotatedButItsSuccessorIsNotReturned(t *testing.T) {
	cfg := &config.Config{}
	cfg.Auth.Cookie.Name = "orkestra_cookie"
	svc := &bodyRotateAuthService{}
	h := &AuthHandler{authService: svc, config: cfg}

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
	if sc := rec.Header().Values("Set-Cookie"); len(sc) != 0 {
		t.Fatalf("Set-Cookie %v: today a body-sourced refresh sets no cookie", sc)
	}
	if strings.Contains(rec.Body.String(), "rt-successor") {
		t.Fatalf("body %q: today the successor is not in the body", rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if _, has := body["refreshToken"]; has {
		t.Fatalf("body %v carries a refreshToken field", body)
	}
}
