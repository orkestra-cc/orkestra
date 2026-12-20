package handlers

// Login-CSRF (ADR-0025, "What remains to verify"). From 0.14.0 three routes
// set the refresh cookie from a credential that travels in the request body:
// /refresh-cookie and /refresh (a body-sourced refresh token, D1/D5) and
// /{google,apple}/mobile (an ID token plus PKCE verifier, D1). An attacker
// holding such a credential of their OWN could try to make a victim's browser
// send it, so that the answer plants the attacker's session there.
//
// A page on another site has two ways to make the browser send a body:
//
//  1. fetch/XHR. With Content-Type: application/json the request is not
//     CORS-safelisted, so the browser sends a preflight first, which the
//     allowed-origins list refuses and the request never leaves the browser.
//     That half is tested in cmd/server (TestLoginCSRF_CrossSitePreflightIsRefused),
//     where the real CORS middleware lives.
//  2. An HTML form, submitted as a top-level navigation, on whose response a
//     browser does store a SameSite=Lax cookie. A form can only send
//     text/plain, application/x-www-form-urlencoded or multipart/form-data;
//     text/plain lets it forge a JSON-looking body. These tests send each of
//     the three, with the headers a browser adds to a cross-site navigation,
//     and require that nothing is rotated or consumed and no refresh cookie
//     is set.

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/types"
)

// formShape is one body an HTML form on another site can submit.
type formShape struct {
	name        string
	contentType string
	body        string
}

// formShapes returns, for the JSON fields given, the three bodies a form
// can produce. The text/plain one is the classic forgery: a single input
// whose name is the JSON up to a dummy key, so that "name=value" closes it.
func formShapes(t *testing.T, fields map[string]string) []formShape {
	t.Helper()
	var js strings.Builder
	js.WriteString("{")
	form := url.Values{}
	for k, v := range fields {
		js.WriteString(`"` + k + `":"` + v + `",`)
		form.Set(k, v)
	}
	// A text/plain form serialises name + "=" + value.
	textPlain := js.String() + `"pad":"` + "=" + `"}`

	var mp bytes.Buffer
	w := multipart.NewWriter(&mp)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return []formShape{
		{"text/plain", "text/plain", textPlain},
		{"urlencoded", "application/x-www-form-urlencoded", form.Encode()},
		{"multipart", w.FormDataContentType(), mp.String()},
	}
}

// crossSiteNavigation dresses a request as a browser's top-level form POST
// from another site.
func crossSiteNavigation(req *http.Request, contentType string) *http.Request {
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", "https://attacker.example")
	req.Header.Set("Referer", "https://attacker.example/")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	return req
}

func assertNoRefreshCookieNamed(t *testing.T, rec *httptest.ResponseRecorder, name string) {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == name && c.Value != "" {
			t.Fatalf("a cross-site form planted refresh cookie %q (status %d)", c.Value, rec.Code)
		}
	}
}

func TestLoginCSRF_FormNavigationCannotPlantARefreshedSession(t *testing.T) {
	for _, shape := range formShapes(t, map[string]string{"refreshToken": "attacker-rt"}) {
		for path := range refreshRoutes(&AuthHandler{}) {
			t.Run(path+" "+shape.name, func(t *testing.T) {
				svc := &countingRotationService{}
				h := mediaTypeHandler(t, svc)
				req := crossSiteNavigation(httptest.NewRequest(http.MethodPost, path, strings.NewReader(shape.body)), shape.contentType)
				rec := httptest.NewRecorder()
				refreshRoutes(h)[path](rec, req)
				if got := svc.rotations(); len(got) != 0 {
					t.Fatalf("the attacker's token was rotated (%v): the form body was read", got)
				}
				assertNoRefreshCookieNamed(t, rec, logoutTestCookieName)
			})
		}
	}
}

// mobileTestAPI mounts the real mobile routes of h on a Huma API built from
// the production default config (JSON is its only format), with the
// device-info middleware's output injected so the platform resolves.
func mobileTestAPI(t *testing.T, h *AuthHandler) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	h.RegisterOAuthStartRoutes(api, OperatorMount)
	return api
}

// mobileIDTokenFor makes the harness provider answer the nonce claim each
// provider carries: Google the nonce itself, Apple its SHA-256 hex.
func mobileIDTokenFor(hx *callbackHarness, provider models.OAuthProvider, nonce string) string {
	if provider == models.OAuthProviderApple {
		return idTokenWithNonce(hx, strings.TrimPrefix(mobileNonceKey(nonce), services.MobileNonceKeyPrefix))
	}
	return idTokenWithNonce(hx, nonce)
}

func serveMobile(api humatest.TestAPI, req *http.Request) *httptest.ResponseRecorder {
	ctx := context.WithValue(req.Context(), "deviceInfo", &types.DeviceInfo{DeviceID: "dev-1", Platform: "ios", IP: "203.0.113.7"})
	rec := httptest.NewRecorder()
	api.Adapter().ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func TestLoginCSRF_FormNavigationCannotPlantAMobileSession(t *testing.T) {
	for _, provider := range []models.OAuthProvider{models.OAuthProviderGoogle, models.OAuthProviderApple} {
		hx := newCallbackHarness(t)
		api := mobileTestAPI(t, hx.operator)
		// The attacker went through begin themselves and holds a valid ID
		// token for their own account plus its verifier.
		nonce := beginMobile(t, hx.operator, provider, challengeOf(testVerifier))
		idToken := mobileIDTokenFor(hx, provider, nonce)
		path := "/v1/auth/operator/" + string(provider) + "/mobile"
		for _, shape := range formShapes(t, map[string]string{"id_token": idToken, "code_verifier": testVerifier}) {
			t.Run(string(provider)+" "+shape.name, func(t *testing.T) {
				req := crossSiteNavigation(httptest.NewRequest(http.MethodPost, path, strings.NewReader(shape.body)), shape.contentType)
				rec := serveMobile(api, req)
				if rec.Code < 400 {
					t.Fatalf("status %d: the form body was accepted (%s)", rec.Code, rec.Body.String())
				}
				assertNoRefreshCookieNamed(t, rec, "orkestra_cookie")
				if !hx.state.recordExists(nonce) {
					t.Fatal("the attacker's begin record was consumed: the form body reached the completion")
				}
				if hx.operator.authService.(*fakeAuthService).mobileCalls != 0 {
					t.Fatal("a session was minted from a form body")
				}
			})
		}
		// Control: the same credential as JSON is accepted, so the refusals
		// above are the media type's doing and not a broken fixture.
		t.Run(string(provider)+" json control", func(t *testing.T) {
			body := `{"id_token":"` + idToken + `","code_verifier":"` + testVerifier + `"}`
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := serveMobile(api, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200 (%s)", rec.Code, rec.Body.String())
			}
		})
	}
}

// RESIDUAL, pinned on purpose. A request with NO Content-Type is not one a
// form can make, but a cross-site no-cors fetch with an untyped body (a Blob
// or ArrayBuffer) is, and Huma reads a typeless body as JSON. So the mobile
// routes — like /login and /login/pin, already before ADR-0025 — accept it
// and answer the refresh cookie. What stops the plant is the browser: the
// answer to a cross-site SUBRESOURCE request may not store a SameSite=Lax
// cookie (RFC 6265bis storage model), and only a top-level navigation, which
// always carries a Content-Type, may. This test fixes both halves so a change
// to either lands deliberately: the server-side read, and the Lax attribute
// the defence rests on. The raw refresh routes refuse a typeless body
// (TestRefreshBody_RefusedMediaTypes).
func TestLoginCSRF_UntypedBodyOnTheMobileRouteRestsOnSameSiteLax(t *testing.T) {
	hx := newCallbackHarness(t)
	api := mobileTestAPI(t, hx.operator)
	nonce := beginMobile(t, hx.operator, models.OAuthProviderGoogle, challengeOf(testVerifier))
	body := `{"id_token":"` + mobileIDTokenFor(hx, models.OAuthProviderGoogle, nonce) + `","code_verifier":"` + testVerifier + `"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/operator/google/mobile", strings.NewReader(body))
	req.Header.Set("Origin", "https://attacker.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	rec := serveMobile(api, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: Huma no longer reads a typeless body as JSON — update this test and the auth AGENTS.md residual note (%s)", rec.Code, rec.Body.String())
	}
	var lax bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == "orkestra_cookie" && c.Value != "" {
			lax = c.SameSite == http.SameSiteLaxMode && c.HttpOnly
		}
	}
	if !lax {
		t.Fatalf("the refresh cookie must be HttpOnly and SameSite=Lax: it is the only control on this shape (%q)", rec.Header().Values("Set-Cookie"))
	}
}
