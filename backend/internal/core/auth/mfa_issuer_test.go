package auth

import (
	"strings"
	"testing"
)

// The authenticator app lists an entry as issuer + account email. With the
// issuer fixed to APP_NAME (absent from the backend container, so
// "Orkestra"), production, staging and a second product gave a person three
// identical entries, and on 2026-12-17 the wrong one was used on staging.
func TestMFAIssuer_DistinctPerEnvironmentAndProduct(t *testing.T) {
	cases := []struct {
		name, appName, env, frontendURL, want string
	}{
		{"production names the host only", "", "production", "https://app.example.com", "Orkestra (app.example.com)"},
		{"staging adds the environment", "", "staging", "https://staging.example.com", "Orkestra staging (staging.example.com)"},
		{"development drops the port", "", "development", "http://localhost:8080", "Orkestra development (localhost)"},
		{"APP_NAME stays the base when set", "Acme", "production", "https://acme.example.org/", "Acme (acme.example.org)"},
		{"no URL leaves the environment", "", "staging", "", "Orkestra staging"},
		{"no environment is not production-like", "", "", "https://app.example.com", "Orkestra (app.example.com)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveMFAIssuer(tc.appName, tc.env, tc.frontendURL); got != tc.want {
				t.Fatalf("resolveMFAIssuer(%q, %q, %q) = %q, want %q", tc.appName, tc.env, tc.frontendURL, got, tc.want)
			}
		})
	}

	seen := map[string]string{}
	for _, d := range []struct{ env, url string }{
		{"production", "https://orkestra.product-a.example"},
		{"staging", "https://orkestra-staging.product-a.example"},
		{"production", "https://orkestra.product-b.example"},
		{"development", "http://localhost:8080"},
	} {
		got := resolveMFAIssuer("", d.env, d.url)
		if prev, dup := seen[got]; dup {
			t.Fatalf("%s and %s/%s share the issuer %q", prev, d.env, d.url, got)
		}
		seen[got] = d.env + "/" + d.url
	}
}

// otpauth://totp/<issuer>:<account> — a colon in the issuer would split the
// label in the wrong place, so none may survive.
func TestMFAIssuer_NeverCarriesAColon(t *testing.T) {
	for _, app := range []string{"Acme: Ops", "a:b"} {
		if got := resolveMFAIssuer(app, "staging", "http://[::1]:8080"); strings.Contains(got, ":") {
			t.Fatalf("issuer %q carries a colon", got)
		}
	}
}
