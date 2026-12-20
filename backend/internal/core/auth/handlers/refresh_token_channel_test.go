package handlers

// ADR-0025 D1: from 0.14.0 a refresh token leaves the server ONLY in an
// HttpOnly Set-Cookie header, for every client and every route. A script in a
// page can read a response body but never Set-Cookie (a forbidden response
// header name in the Fetch Standard), so this is what keeps the token out of
// a page script's reach whatever the client declares.
//
// The invariant has two halves, and both are needed:
//
//   - TestRefreshTokenChannel_EveryIssuingRoute drives each route that issues
//     or rotates a refresh token through a successful answer and asserts that
//     no body (nor redirect) carries the token, and that the response sets
//     exactly one non-empty refresh cookie, HttpOnly, holding it.
//   - The structural scans below fail when a new place issues a refresh
//     cookie without being added to that walk, and when any wire type of the
//     auth handlers or the setup wizard grows a refresh-token field.
//
// Password sign-in, PIN sign-in and the first-administrator setup have no
// cheap fake for their concrete services here; their wire types are covered
// by the scans, and the setup handler is driven in its own package
// (internal/shared/setup, TestCreateAdmin_RefreshTokenOnlyInTheCookie).

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
)

// issued is what one successful answer put on the wire.
type issued struct {
	setCookies []string // raw Set-Cookie header values
	body       []byte
	location   string
}

func issuedFromRecorder(rec *httptest.ResponseRecorder) issued {
	return issued{setCookies: rec.Header().Values("Set-Cookie"), body: rec.Body.Bytes(), location: rec.Header().Get("Location")}
}

func issuedFromHuma(t *testing.T, setCookie string, body any) issued {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	var cookies []string
	if setCookie != "" {
		cookies = []string{setCookie}
	}
	return issued{setCookies: cookies, body: raw}
}

// isRefreshTokenKey matches refreshToken, refresh_token, RefreshToken, ...
func isRefreshTokenKey(k string) bool {
	return strings.ReplaceAll(strings.ToLower(k), "_", "") == "refreshtoken"
}

func jsonKeys(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			*out = append(*out, k)
			jsonKeys(child, out)
		}
	case []any:
		for _, child := range x {
			jsonKeys(child, out)
		}
	}
}

// assertOnlyInCookie is the invariant for one answer.
func assertOnlyInCookie(t *testing.T, got issued, cookieName, token string) {
	t.Helper()
	if strings.Contains(string(got.body), token) {
		t.Fatalf("the body carries the refresh token: %s", got.body)
	}
	if strings.Contains(got.location, token) {
		t.Fatalf("the redirect carries the refresh token: %s", got.location)
	}
	if len(got.body) > 0 {
		var decoded any
		if err := json.Unmarshal(got.body, &decoded); err == nil {
			var keys []string
			jsonKeys(decoded, &keys)
			for _, k := range keys {
				if isRefreshTokenKey(k) {
					t.Fatalf("the body has a %q field: %s", k, got.body)
				}
			}
		}
	}
	var held []*http.Cookie
	for _, raw := range got.setCookies {
		c, err := http.ParseSetCookie(raw)
		if err != nil {
			t.Fatalf("unparseable Set-Cookie %q: %v", raw, err)
		}
		if c.Name == cookieName && c.Value != "" {
			held = append(held, c)
		}
	}
	if len(held) != 1 {
		t.Fatalf("%d non-empty %s cookies in %q, want exactly one", len(held), cookieName, got.setCookies)
	}
	c := held[0]
	if c.Value != token {
		t.Fatalf("refresh cookie = %q, want the issued token %q", c.Value, token)
	}
	if !c.HttpOnly {
		t.Fatalf("refresh cookie is not HttpOnly: %q", got.setCookies)
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("refresh cookie SameSite = %v, want Lax: a cross-site subresource must not be able to set it", c.SameSite)
	}
}

func TestRefreshTokenChannel_EveryIssuingRoute(t *testing.T) {
	type route struct {
		name   string
		cookie string
		token  string
		drive  func(t *testing.T) issued
	}
	var routes []route

	// /refresh-cookie and /refresh, each fed from the cookie, from a JSON
	// body (D1, D5: the successor goes to Set-Cookie whatever the source),
	// and from a browser that still carries a stale parent-domain sibling
	// (the parent-domain clears are empty cookies, not a second token).
	for path, pick := range map[string]func(*AuthHandler) http.HandlerFunc{
		"/v1/auth/client/refresh-cookie": func(h *AuthHandler) http.HandlerFunc { return h.RefreshTokensHTTP },
		"/v1/auth/client/refresh":        func(h *AuthHandler) http.HandlerFunc { return h.RefreshTokensWithHeaderHTTP },
	} {
		path, pick := path, pick
		for _, source := range []string{"cookie", "body", "two cookies"} {
			source := source
			routes = append(routes, route{
				name: path + " from " + source, cookie: logoutTestCookieName, token: "rt-successor",
				drive: func(t *testing.T) issued {
					h := mediaTypeHandler(t, &countingRotationService{})
					h.cookieDomain = "api.tenant.example.com"
					var req *http.Request
					switch source {
					case "cookie":
						req = withCookie(http.MethodPost, path, "rt-held")
					case "two cookies":
						req = withCookie(http.MethodPost, path, "rt-stale", "rt-held")
					default:
						req = bodyRequest(path, `{"refreshToken":"rt-held"}`, "application/json; charset=utf-8")
					}
					rec := httptest.NewRecorder()
					pick(h)(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
					}
					return issuedFromRecorder(rec)
				},
			})
		}
	}

	// The mobile ID-token routes, on the wire through Huma.
	for _, provider := range []models.OAuthProvider{models.OAuthProviderGoogle, models.OAuthProviderApple} {
		provider := provider
		routes = append(routes, route{
			name: "/v1/auth/operator/" + string(provider) + "/mobile", cookie: "orkestra_cookie", token: "orkestra-rt",
			drive: func(t *testing.T) issued {
				hx := newCallbackHarness(t)
				api := mobileTestAPI(t, hx.operator)
				nonce := beginMobile(t, hx.operator, provider, challengeOf(testVerifier))
				body := `{"id_token":"` + mobileIDTokenFor(hx, provider, nonce) + `","code_verifier":"` + testVerifier + `"}`
				req := httptest.NewRequest(http.MethodPost, "/v1/auth/operator/"+string(provider)+"/mobile", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				rec := serveMobile(api, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
				}
				// The same attributes the web callback writes for this tier.
				for _, c := range rec.Result().Cookies() {
					if c.Name == "orkestra_cookie" && c.Value != "" {
						if c.Domain != "console.example" || !c.Secure || c.Path != "/" || c.MaxAge != int((7*24*time.Hour).Seconds()) {
							t.Fatalf("mobile refresh cookie = %+v, want the operator tier's domain, Secure, Path=/ and refresh TTL", c)
						}
					}
				}
				return issuedFromRecorder(rec)
			},
		})
	}

	// The two second-factor finishes, including for a challenge the mobile
	// route opened (D4: nothing about the challenge decides delivery now).
	policy := services.NewAuthPolicyServiceForTest(map[string]string{})
	for _, platform := range []string{"ios", "android", "web", ""} {
		platform := platform
		challenge := func(t *testing.T, svc services.MFAChallengeService) *services.MFAChallenge {
			t.Helper()
			ch, err := svc.BeginLogin(t.Context(), services.LoginChallengeInput{
				UserUUID: "u-1", SessionID: "sid-1", SourceAMR: []string{"oauth"}, LoginMethod: "oauth",
				Audience: "client", Platform: platform,
			})
			if err != nil {
				t.Fatalf("BeginLogin: %v", err)
			}
			return ch
		}
		routes = append(routes,
			route{
				name: "mfa/login/verify, platform " + strconv.Quote(platform), cookie: "cookie", token: "rt",
				drive: func(t *testing.T) issued {
					svc := newChallengeService(t)
					r := &MFALoginVerifyRequest{}
					r.Body.ChallengeID = challenge(t, svc).ID
					r.Body.Code = "123456"
					resp, err := newCompletionMFAHandler(t, policy, svc, &completionIssuer{}).LoginVerify(t.Context(), r)
					if err != nil {
						t.Fatalf("LoginVerify: %v", err)
					}
					return issuedFromHuma(t, resp.SetCookie, resp.Body)
				},
			},
			route{
				name: "mfa/webauthn/login/finish, platform " + strconv.Quote(platform), cookie: "cookie", token: "rt",
				drive: func(t *testing.T) issued {
					svc := newChallengeService(t)
					r := &webAuthnLoginFinishRequest{}
					r.Body.LoginChallengeID = challenge(t, svc).ID
					r.Body.WebAuthnChallengeID = "wa-1"
					r.Body.AssertionResponse = json.RawMessage(`{}`)
					h := NewWebAuthnHandler(completionWebAuthn{}, svc, completionJWT{}, completionUsers{}, &completionIssuer{}, "cookie", "", false)
					h.SetPolicy(policy)
					resp, err := h.LoginFinish(t.Context(), r)
					if err != nil {
						t.Fatalf("LoginFinish: %v", err)
					}
					return issuedFromHuma(t, resp.SetCookie, resp.Body)
				},
			},
		)
	}

	// The web OAuth callback, inline (operator tier) and through the relay
	// (client tier).
	routes = append(routes,
		route{
			name: "web oauth callback, inline", cookie: "orkestra_cookie", token: "orkestra-rt",
			drive: func(t *testing.T) issued {
				hx := newCallbackHarness(t)
				rec := httptest.NewRecorder()
				hx.dispatcher.HandleGoogleCallbackHTTP(rec, hx.request(t, callbackOpts{tier: services.AudienceOperator, cookie: true}))
				if rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
					t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
				}
				return issuedFromRecorder(rec)
			},
		},
		route{
			name: "web oauth relay completion", cookie: "orkestra_cookie", token: "orkestra-rt",
			drive: func(t *testing.T) issued {
				hx := newCallbackHarness(t)
				first := httptest.NewRecorder()
				hx.dispatcher.HandleGoogleCallbackHTTP(first, hx.request(t, callbackOpts{tier: services.AudienceClient, startHost: clientAPIHost}))
				rec := httptest.NewRecorder()
				hx.client.HandleOAuthRelayCompleteHTTP(rec, relayRequest("relay-1", testCSRF))
				if rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
					t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
				}
				return issuedFromRecorder(rec)
			},
		},
	)

	for _, r := range routes {
		t.Run(r.name, func(t *testing.T) {
			assertOnlyInCookie(t, r.drive(t), r.cookie, r.token)
		})
	}
}

// --- structural scans ---

type parsedFile struct {
	path string
	file *ast.File
}

func parseNonTestGo(t *testing.T, dirs ...string) (*token.FileSet, []parsedFile) {
	t.Helper()
	fset := token.NewFileSet()
	var out []parsedFile
	for _, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range matches {
			if strings.HasSuffix(m, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, m, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", m, err)
			}
			out = append(out, parsedFile{path: m, file: f})
		}
	}
	if len(out) == 0 {
		t.Fatal("no source files found: the scan would pass vacuously")
	}
	return fset, out
}

// The wire types of these two packages: the auth handlers and the setup
// wizard are where every refresh token is put on the wire.
var wireDirs = []string{".", filepath.Join("..", "..", "..", "shared", "setup")}

// funcName renders a FuncDecl as Receiver.Name or Name.
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	typ := fd.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// Request bodies may carry a refresh token: that is how a native app renews
// and how a logout names the session. Nothing else may.
var refreshTokenFieldAllowed = map[string]bool{
	"RefreshTokenRequest": true, // POST /refresh-cookie, /refresh body
	"LogoutRequest":       true, // logout options; LogoutHTTP reads allDevices from it
}

// tokenCarrierTypes are service-side types that hold a refresh token. A wire
// struct may not embed or reference one: TokenResponse's own JSON tag would
// put the token back in the body (the /refresh-cookie bug ADR-0025 closes).
var tokenCarrierTypes = map[string]bool{"TokenResponse": true, "TokenPair": true}

// refersToTokenCarrier reports whether a field type expression names one of
// tokenCarrierTypes (bare, qualified, pointer, slice or map element).
func refersToTokenCarrier(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if tokenCarrierTypes[x.Name] {
				found = true
			}
		case *ast.SelectorExpr:
			if tokenCarrierTypes[x.Sel.Name] {
				found = true
			}
			return false
		case *ast.StructType:
			return false // a nested struct is scanned on its own
		}
		return !found
	})
	return found
}

func TestRefreshTokenChannel_NoWireTypeCarriesARefreshToken(t *testing.T) {
	fset, files := parseNonTestGo(t, wireDirs...)
	var offences []string
	for _, pf := range files {
		// owner is the named type (or function, for an anonymous struct
		// literal) a struct belongs to.
		var visit func(n ast.Node, owner string)
		visit = func(n ast.Node, owner string) {
			ast.Inspect(n, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.TypeSpec:
					if x.Type != nil {
						visit(x.Type, x.Name.Name)
					}
					return false
				case *ast.FuncDecl:
					if x.Body != nil {
						visit(x.Body, funcName(x))
					}
					return false
				case *ast.StructType:
					if refreshTokenFieldAllowed[owner] {
						return true
					}
					for _, f := range x.Fields.List {
						if refersToTokenCarrier(f.Type) {
							offences = append(offences, fset.Position(f.Pos()).String()+" in "+owner+" (references a token-carrying type)")
							continue
						}
						// The wire name: the json tag's when set, else the Go
						// name encoding/json falls back to.
						var names []string
						for _, id := range f.Names {
							names = append(names, id.Name)
						}
						if f.Tag != nil {
							if tag, err := strconv.Unquote(f.Tag.Value); err == nil {
								if jsonName, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); jsonName != "" && jsonName != "-" {
									names = []string{jsonName}
								} else if jsonName == "-" {
									names = nil
								}
							}
						}
						for _, name := range names {
							if isRefreshTokenKey(name) {
								offences = append(offences, fset.Position(f.Pos()).String()+" in "+owner)
							}
						}
					}
				}
				return true
			})
		}
		visit(pf.file, "")
	}
	if len(offences) > 0 {
		sort.Strings(offences)
		t.Fatalf("a wire type carries a refresh-token field (ADR-0025 D1: the token travels only in Set-Cookie):\n  %s",
			strings.Join(offences, "\n  "))
	}
}

// Every function that writes a refresh cookie. Adding one means adding its
// route to TestRefreshTokenChannel_EveryIssuingRoute (or, for a concrete
// service with no fake, to the list in this file's header) and here.
var refreshCookieIssuers = map[string]string{
	"AuthHandler.writeRotatedRefresh":   "/refresh-cookie and /refresh (driven)",
	"AuthHandler.completeMobileAuth":    "/{google,apple}/mobile (driven)",
	"MFAHandler.LoginVerify":            "mfa/login/verify (driven)",
	"WebAuthnHandler.LoginFinish":       "mfa/webauthn/login/finish (driven)",
	"AuthHandler.finishOAuthCompletion": "web OAuth callback and relay (driven)",
	"PasswordAuthHandler.Login":         "password sign-in (structural)",
	"PINHandler.Login":                  "PIN sign-in (structural)",
	"Handler.CreateAdmin":               "first-administrator setup (driven in internal/shared/setup)",
}

func TestRefreshTokenChannel_EveryCookieIssuerIsWalked(t *testing.T) {
	_, files := parseNonTestGo(t, wireDirs...)
	found := map[string]bool{}
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var callee string
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					callee = fn.Name
				case *ast.SelectorExpr:
					callee = fn.Sel.Name
				}
				// Every cookie writer of the two packages: a refresh cookie
				// written through SetSecureCookie or http.SetCookie must be
				// in the walk too. (The OAuth state cookie goes through
				// Header().Add, and is not a refresh token.)
				switch callee {
				case "buildRefreshCookie", "SetRefreshTokenCookie", "SetSecureCookie", "SetCookie":
					found[funcName(fd)] = true
				}
				return true
			})
		}
	}
	for name := range found {
		if _, ok := refreshCookieIssuers[name]; !ok {
			t.Errorf("%s writes a refresh cookie but is not in the ADR-0025 invariant walk: add its route to TestRefreshTokenChannel_EveryIssuingRoute and to refreshCookieIssuers", name)
		}
	}
	for name := range refreshCookieIssuers {
		if !found[name] {
			t.Errorf("refreshCookieIssuers lists %s, which no longer writes a refresh cookie: update the list", name)
		}
	}
}
