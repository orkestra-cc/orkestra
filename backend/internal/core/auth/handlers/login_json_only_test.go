package handlers

// Every Huma route that sets the refresh cookie from a request body refuses,
// before the body is read, a request whose parsed Content-Type is not
// application/json (jsonbody.Require; maintainer decision of 2026-12-20,
// recorded in ADR-0025). Huma alone refuses text/plain and the form encodings
// but reads a typeless body as JSON — the shape a cross-site no-cors fetch
// with an untyped Blob produces — so without the middleware only the
// browser's SameSite=Lax rule stood between such a page and a planted
// session. The raw refresh routes apply the same rule
// (refresh_media_type_test.go); the setup wizard is tested in its package.

import (
	"go/ast"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
)

// issuingRoutesAPI mounts the real registrations of every Huma operation
// that issues a refresh cookie, on the production default config.
func issuingRoutesAPI(t *testing.T, hx *callbackHarness, mfa *MFAHandler, webauthn *WebAuthnHandler) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	hx.operator.RegisterOAuthStartRoutes(api, OperatorMount)
	NewPasswordAuthHandler(nil, "orkestra_cookie", "", true).RegisterPublicRoutes(api, OperatorMount)
	NewPINHandler(services.NewPINAuthService(services.PINAuthConfig{
		Policy: services.NewAuthPolicyServiceForTest(map[string]string{"pinLoginEnabledAdmin": "true"}),
	}), "orkestra_cookie", "", true).RegisterPublicRoutes(api, OperatorMount)
	mfa.RegisterPublicRoutes(api, OperatorMount)
	webauthn.RegisterPublicRoutes(api, OperatorMount)
	return api
}

var issuingHumaPaths = []string{
	"/v1/auth/operator/login",
	"/v1/auth/operator/login/pin",
	"/v1/auth/operator/google/mobile",
	"/v1/auth/operator/apple/mobile",
	"/v1/auth/operator/mfa/login/verify",
	"/v1/auth/operator/mfa/webauthn/login/finish",
}

// validLoginBody is a body the route's schema accepts.
func validLoginBody(path, idToken, challengeID string) string {
	switch {
	case strings.HasSuffix(path, "/login"):
		return `{"email":"u@example.com","password":"correct-horse-battery"}`
	case strings.HasSuffix(path, "/login/pin"):
		return `{"username":"u","pin":"12345"}`
	case strings.HasSuffix(path, "/mobile"):
		return `{"id_token":"` + idToken + `","code_verifier":"` + testVerifier + `"}`
	case strings.HasSuffix(path, "/mfa/login/verify"):
		return `{"challengeId":"` + challengeID + `","code":"123456"}`
	default: // passkey login finish
		return `{"loginChallengeId":"` + challengeID + `","webauthnChallengeId":"wa-1","assertionResponse":{}}`
	}
}

func TestLoginRoutes_RefuseANonJSONBodyBeforeReadingIt(t *testing.T) {
	shapes := map[string][]string{
		"no Content-Type":   nil,
		"text/plain":        {"text/plain;charset=UTF-8"},
		"urlencoded form":   {"application/x-www-form-urlencoded"},
		"multipart form":    {"multipart/form-data; boundary=x"},
		"structured suffix": {"application/problem+json"},
		"list":              {"application/json, text/plain"},
	}
	policy := services.NewAuthPolicyServiceForTest(map[string]string{})
	for _, path := range issuingHumaPaths {
		for name, cts := range shapes {
			t.Run(path+" "+name, func(t *testing.T) {
				hx := newCallbackHarness(t)
				svc := newChallengeService(t)
				issuer := &completionIssuer{}
				mfa := newCompletionMFAHandler(t, policy, svc, issuer)
				wa := NewWebAuthnHandler(completionWebAuthn{}, svc, completionJWT{}, completionUsers{}, issuer, "cookie", "", false)
				wa.SetPolicy(policy)
				api := issuingRoutesAPI(t, hx, mfa, wa)
				nonce := beginMobile(t, hx.operator, models.OAuthProviderGoogle, challengeOf(testVerifier))
				ch, err := svc.BeginLogin(t.Context(), services.LoginChallengeInput{UserUUID: "u-1", SessionID: "sid-1", SourceAMR: []string{"oauth"}, LoginMethod: "oauth", Audience: "operator"})
				if err != nil {
					t.Fatal(err)
				}
				// A body the route would otherwise accept.
				body := validLoginBody(path, mobileIDTokenFor(hx, models.OAuthProviderGoogle, nonce), ch.ID)
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				for _, ct := range cts {
					req.Header.Add("Content-Type", ct)
				}
				var rec *httptest.ResponseRecorder
				func() {
					// A route whose handler has no service here (password)
					// panics if the body ever reaches it: that is the failure
					// this test reports, not a crash of the package.
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("the body reached the handler (panic: %v)", r)
						}
					}()
					rec = serveMobile(api, req)
				}()
				if rec.Code != http.StatusUnsupportedMediaType {
					t.Fatalf("status %d, want 415 (%s)", rec.Code, rec.Body.String())
				}
				for _, c := range rec.Result().Cookies() {
					if c.Value != "" {
						t.Fatalf("Set-Cookie %q on a refused body", rec.Header().Values("Set-Cookie"))
					}
				}
				if issuer.issued != 0 || hx.opAuth.mobileCalls != 0 || !hx.state.recordExists(nonce) {
					t.Fatal("the refused body reached a sign-in")
				}
				if _, err := svc.Peek(t.Context(), ch.ID); err != nil {
					t.Fatal("the refused body consumed the second-factor challenge")
				}
			})
		}
	}
}

// Control: the same routes take a JSON body (parameters allowed) past the
// check. The mobile route and the two second-factor finishes complete and
// set the cookie; the PIN route's unwired service answers its own 403 and the
// password route — no service in this harness — is not driven past the check
// (jsonbody's own control covers that the check lets JSON through).
func TestLoginRoutes_TakeTheSameBodyAsJSON(t *testing.T) {
	policy := services.NewAuthPolicyServiceForTest(map[string]string{})
	hx := newCallbackHarness(t)
	svc := newChallengeService(t)
	issuer := &completionIssuer{}
	mfa := newCompletionMFAHandler(t, policy, svc, issuer)
	wa := NewWebAuthnHandler(completionWebAuthn{}, svc, completionJWT{}, completionUsers{}, issuer, "cookie", "", false)
	wa.SetPolicy(policy)
	api := issuingRoutesAPI(t, hx, mfa, wa)

	send := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		return serveMobile(api, req)
	}
	nonce := beginMobile(t, hx.operator, models.OAuthProviderGoogle, challengeOf(testVerifier))
	if rec := send("/v1/auth/operator/google/mobile", validLoginBody("/v1/auth/operator/google/mobile", mobileIDTokenFor(hx, models.OAuthProviderGoogle, nonce), "")); rec.Code != http.StatusOK || refreshCookie(rec) == nil {
		t.Fatalf("mobile: status %d, cookie %v (%s)", rec.Code, refreshCookie(rec), rec.Body.String())
	}
	for _, path := range []string{"/v1/auth/operator/mfa/login/verify", "/v1/auth/operator/mfa/webauthn/login/finish"} {
		ch, err := svc.BeginLogin(t.Context(), services.LoginChallengeInput{UserUUID: "u-1", SessionID: "sid-1", SourceAMR: []string{"oauth"}, LoginMethod: "oauth", Audience: "operator"})
		if err != nil {
			t.Fatal(err)
		}
		rec := send(path, validLoginBody(path, "", ch.ID))
		if rec.Code != http.StatusOK || !strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), "cookie=rt") {
			t.Fatalf("%s: status %d, Set-Cookie %q (%s)", path, rec.Code, rec.Header().Values("Set-Cookie"), rec.Body.String())
		}
	}
	if rec := send("/v1/auth/operator/login/pin", validLoginBody("/v1/auth/operator/login/pin", "", "")); rec.Code != http.StatusForbidden {
		t.Fatalf("pin: status %d, want the unwired service's 403 — the body must get past the media-type check (%s)", rec.Code, rec.Body.String())
	}
}

// Structural half: every huma.Register whose handler reaches a refresh
// cookie writer — directly or through any chain of helpers — carries the
// check, so a new issuing operation, or a registration that drops it, fails
// here and not in a browser. The issuer set is closed to a fixpoint over the
// call graph of handlers/ and shared/setup/ (by function name, which can only
// over-approximate), so it does not depend on refreshCookieIssuers being
// kept up to date.
func TestLoginRoutes_EveryIssuingOperationCarriesTheCheck(t *testing.T) {
	fset, files := parseNonTestGo(t, wireDirs...)
	calls := map[string]map[string]bool{} // function name → names it calls
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			set := calls[fd.Name.Name]
			if set == nil {
				set = map[string]bool{}
				calls[fd.Name.Name] = set
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					switch fn := call.Fun.(type) {
					case *ast.Ident:
						set[fn.Name] = true
					case *ast.SelectorExpr:
						set[fn.Sel.Name] = true
					}
				}
				return true
			})
		}
	}
	issuers := map[string]bool{"buildRefreshCookie": true, "SetRefreshTokenCookie": true, "SetSecureCookie": true, "SetCookie": true}
	for changed := true; changed; {
		changed = false
		for name, callees := range calls {
			if issuers[name] {
				continue
			}
			for callee := range callees {
				if issuers[callee] {
					issuers[name], changed = true, true
					break
				}
			}
		}
	}
	found := 0
	for _, pf := range files {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 3 {
				return true
			}
			fn, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || fn.Sel.Name != "Register" {
				return true
			}
			if pkg, ok := fn.X.(*ast.Ident); !ok || pkg.Name != "huma" {
				return true
			}
			handler, ok := call.Args[2].(*ast.SelectorExpr)
			if !ok || !issuers[handler.Sel.Name] {
				return true
			}
			op, ok := call.Args[1].(*ast.CompositeLit)
			if !ok {
				t.Errorf("%s: the operation of %s is not a literal; this scan cannot see its middlewares", fset.Position(call.Pos()), handler.Sel.Name)
				return true
			}
			found++
			for _, elt := range op.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Middlewares" && strings.Contains(exprString(kv.Value), "jsonbody.Require") {
						return true
					}
				}
			}
			t.Errorf("%s: the operation of %s sets the refresh cookie but has no jsonbody.Require middleware", fset.Position(call.Pos()), handler.Sel.Name)
			return true
		})
	}
	// Password, PIN, two mobile, two second-factor finishes, setup: a floor,
	// so a broken scan cannot pass by finding nothing.
	if found < 7 {
		t.Fatalf("found %d issuing huma.Register calls, want at least 7: the scan is broken", found)
	}
}

func exprString(e ast.Expr) string {
	var b strings.Builder
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			b.WriteString(x.Name)
		case *ast.SelectorExpr:
			b.WriteString(exprString(x.X) + "." + x.Sel.Name)
			return false
		}
		return true
	})
	return b.String()
}
