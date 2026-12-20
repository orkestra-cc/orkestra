package handlers

// ADR-0025 D2: the refresh handlers and LogoutHTTP read a JSON body only
// when the request's media type, PARSED, is application/json. A parameter
// (`application/json; charset=utf-8`, which Dart's http package sends) no
// longer leaves the body unread; anything else — a missing type, text/plain,
// a form encoding, a list, a structured suffix — is refused exactly as
// before. That refusal is what forces a cross-site caller into a CORS
// preflight (login-CSRF, see login_csrf_test.go), so the parser must not be
// wider than this table.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// countingRotationService rotates whatever it is handed (or fails with err)
// and records every raw token it saw.
type countingRotationService struct {
	services.AuthService // nil: anything not overridden panics
	mu                   sync.Mutex
	rotated              []string
	err                  error
}

func (s *countingRotationService) PeekRefreshToken(context.Context, string) (*models.RefreshTokenDoc, error) {
	return &models.RefreshTokenDoc{ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (s *countingRotationService) RefreshTokensWithRiskAssessment(_ context.Context, raw string, _ *models.SecurityContext) (*models.TokenResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotated = append(s.rotated, raw)
	if s.err != nil {
		return nil, s.err
	}
	return &models.TokenResponse{
		AccessToken: "at-successor", RefreshToken: "rt-successor", TokenType: "Bearer", ExpiresIn: 900,
		User: &iface.UserManagementResponse{ID: "user-1"},
	}, nil
}

func (s *countingRotationService) rotations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rotated...)
}

func mediaTypeHandler(t *testing.T, svc services.AuthService) *AuthHandler {
	t.Helper()
	cfg := &config.Config{}
	cfg.Auth.Cookie.Name = logoutTestCookieName
	cfg.Auth.Cookie.Secure = true
	return &AuthHandler{authService: svc, config: cfg, jwtService: newStepUpJWT(t)}
}

// refreshRoutes are the two raw renewal handlers; every D2 rule holds on both.
func refreshRoutes(h *AuthHandler) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"/v1/auth/client/refresh-cookie": h.RefreshTokensHTTP,
		"/v1/auth/client/refresh":        h.RefreshTokensWithHeaderHTTP,
	}
}

// bodyRequest posts body with the given Content-Type header values (none
// when contentTypes is empty) and no cookie.
func bodyRequest(path, body string, contentTypes ...string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for _, ct := range contentTypes {
		req.Header.Add("Content-Type", ct)
	}
	return req
}

func refreshCookieValues(rec *httptest.ResponseRecorder) []string {
	var out []string
	for _, c := range rec.Result().Cookies() {
		if c.Name == logoutTestCookieName && c.Value != "" {
			out = append(out, c.Value)
		}
	}
	return out
}

func TestRefreshBody_AcceptedMediaTypes(t *testing.T) {
	for _, ct := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"application/json;charset=UTF-8",
		"Application/JSON",
	} {
		for path := range refreshRoutes(&AuthHandler{}) {
			t.Run(path+" "+ct, func(t *testing.T) {
				svc := &countingRotationService{}
				h := mediaTypeHandler(t, svc)
				rec := httptest.NewRecorder()
				refreshRoutes(h)[path](rec, bodyRequest(path, `{"refreshToken":"rt-held"}`, ct))
				if rec.Code != http.StatusOK {
					t.Fatalf("status %d, want 200 (%s)", rec.Code, rec.Body.String())
				}
				if got := svc.rotations(); len(got) != 1 || got[0] != "rt-held" {
					t.Fatalf("rotated %v, want the body token once", got)
				}
				if got := refreshCookieValues(rec); len(got) != 1 || got[0] != "rt-successor" {
					t.Fatalf("refresh cookies %v, want the successor once", got)
				}
			})
		}
	}
}

func TestRefreshBody_RefusedMediaTypes(t *testing.T) {
	cases := map[string][]string{
		"missing":             nil,
		"empty":               {""},
		"text/plain":          {"text/plain"},
		"text/plain utf-8":    {"text/plain;charset=UTF-8"},
		"urlencoded form":     {"application/x-www-form-urlencoded"},
		"multipart form":      {"multipart/form-data; boundary=x"},
		"list json first":     {"application/json, text/plain"},
		"list json last":      {"text/plain, application/json"},
		"structured suffix":   {"application/problem+json"},
		"json-seq":            {"application/json-seq"},
		"prefix":              {"application/jsonx"},
		"malformed parameter": {"application/json; charset"},
		"two headers":         {"application/json", "text/plain"},
		"two json headers":    {"application/json", "application/json"},
	}
	for name, cts := range cases {
		for path := range refreshRoutes(&AuthHandler{}) {
			t.Run(path+" "+name, func(t *testing.T) {
				svc := &countingRotationService{}
				h := mediaTypeHandler(t, svc)
				rec := httptest.NewRecorder()
				refreshRoutes(h)[path](rec, bodyRequest(path, `{"refreshToken":"rt-held"}`, cts...))
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("status %d, want 401: the body is not read", rec.Code)
				}
				if got := svc.rotations(); len(got) != 0 {
					t.Fatalf("rotated %v: a refused media type must not reach the token store", got)
				}
				if sc := rec.Header().Values("Set-Cookie"); len(sc) != 0 {
					t.Fatalf("Set-Cookie %v on a refused body", sc)
				}
			})
		}
	}
}

// D2 point 4: every 401 of the renewal is the end of the session, and a
// failure worth retrying answers 503 — for a body-sourced caller exactly as
// for a cookie-sourced one, since a native app deletes its token on 401.
func TestRefreshBody_OutcomesFollowTheNativeContract(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"invalid token", services.ErrInvalidRefreshToken, http.StatusUnauthorized},
		{"replay", services.ErrRefreshTokenReplay, http.StatusUnauthorized},
		{"session revoked", services.ErrRefreshSessionInactive, http.StatusUnauthorized},
		{"session capped", services.ErrSessionMaxAgeReached, http.StatusUnauthorized},
		{"store outage", errors.Join(services.ErrRefreshLookupUnavailable, errors.New("mongo down")), http.StatusServiceUnavailable},
		{"enforcement outage", services.ErrSessionEnforcementUnavailable, http.StatusServiceUnavailable},
		{"raced", services.ErrRefreshRotationRaced, http.StatusConflict},
	}
	for _, c := range cases {
		for path := range refreshRoutes(&AuthHandler{}) {
			t.Run(path+" "+c.name, func(t *testing.T) {
				h := mediaTypeHandler(t, &countingRotationService{err: c.err})
				rec := httptest.NewRecorder()
				refreshRoutes(h)[path](rec, bodyRequest(path, `{"refreshToken":"rt-held"}`, "application/json; charset=utf-8"))
				if rec.Code != c.want {
					t.Fatalf("status %d, want %d (%s)", rec.Code, c.want, rec.Body.String())
				}
				if got := refreshCookieValues(rec); len(got) != 0 {
					t.Fatalf("a failed renewal set refresh cookie %v", got)
				}
			})
		}
	}
}

// --- LogoutHTTP: the body is read under the same rule ---

type logoutRecordingService struct {
	services.AuthService
	all, device, current int
}

func (s *logoutRecordingService) TerminateAllSessionsByUUID(context.Context, string) error {
	s.all++
	return nil
}

func (s *logoutRecordingService) TerminateSessionByUUID(context.Context, string, string) error {
	s.device++
	return nil
}

func (s *logoutRecordingService) TerminateCurrentSession(context.Context, string, string) error {
	s.current++
	return nil
}

// allDevices is honoured only from a parsed application/json body. Any other
// body is ignored — not refused with an error: the consoles' ordinary logout
// sends no body (the client console no Content-Type at all), and logout
// stays idempotent. Ignoring it is what keeps a cross-site text/plain form from
// signing a victim out of every device.
func TestLogoutBody_AllDevicesOnlyFromAJSONMediaType(t *testing.T) {
	cases := []struct {
		contentTypes []string
		wantAll      bool
	}{
		{[]string{"application/json"}, true},
		{[]string{"application/json; charset=utf-8"}, true},
		{nil, false},
		{[]string{"text/plain"}, false},
		{[]string{"text/plain;charset=UTF-8"}, false},
		{[]string{"application/x-www-form-urlencoded"}, false},
		{[]string{"application/json, text/plain"}, false},
		{[]string{"application/json", "text/plain"}, false},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.contentTypes, " | "), func(t *testing.T) {
			key := logoutTestKey(t)
			h := logoutTestHandler(t, key)
			svc := &logoutRecordingService{}
			h.authService = svc
			req := bodyRequest("/v1/auth/client/logout", `{"allDevices":true}`, c.contentTypes...)
			req.AddCookie(&http.Cookie{Name: logoutTestCookieName, Value: signedRefreshCookie(t, h, "user-1", "device-1")})
			rec := httptest.NewRecorder()
			h.LogoutHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200", rec.Code)
			}
			if got := svc.all == 1; got != c.wantAll {
				t.Fatalf("all-devices logout = %v, want %v (device=%d)", got, c.wantAll, svc.device)
			}
			if !c.wantAll && svc.device != 1 {
				t.Fatalf("the cookie's own device must still be signed out, got %d", svc.device)
			}
		})
	}
}
