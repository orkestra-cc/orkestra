package services

// The mobile ID-token route used to answer a refresh token in the body
// (ADR-0025 moved it to the HttpOnly cookie). It also used to accept an ID token minted for the WEB client ID whenever the caller's
// declared platform was not ios/android or no native client ID was set,
// so a script in a page able to obtain a web ID token could take a
// renewable session in JSON. MobileAudience now answers only a native
// client ID distinct from the web one, and "" (refuse) otherwise; a
// native client ID equal to the web one counts as unset.

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// mapConfigReader serves the legacy per-key reads from a map.
type mapConfigReader map[string]string

func (m mapConfigReader) GetValue(_ context.Context, _, key string) string  { return m[key] }
func (m mapConfigReader) GetSecret(_ context.Context, _, key string) string { return m[key] }
func (m mapConfigReader) ActiveConfigRequiredModule(context.Context, string) (*module.ActiveConfigView, error) {
	return nil, nil
}

const (
	webClientID     = "web-client-id"
	iosClientID     = "ios-client-id"
	androidClientID = "android-client-id"
)

type mobileProviderKeys struct {
	provider          models.OAuthProvider
	web, ios, android string
}

var mobileProviders = []mobileProviderKeys{
	{models.OAuthProviderGoogle, "googleClientId", "googleIOSClientId", "googleAndroidClientId"},
	{models.OAuthProviderApple, "appleClientId", "appleIOSClientId", "appleAndroidClientId"},
}

// Every value the device middleware can hand the handler, plus none and
// values a caller could forge.
var mobilePlatforms = []string{"", "ios", "android", "windows", "macos", "linux", "desktop", "unknown", "web", "IOS", "Android", "blackberry"}

type nativeSetup struct {
	name         string
	ios, android string
}

var nativeSetups = []nativeSetup{
	{"no native client ID", "", ""},
	{"distinct native client IDs", iosClientID, androidClientID},
	{"native client IDs equal to the web one", webClientID, webClientID},
	{"native client IDs equal to the web one but for spaces", " " + webClientID + " ", webClientID + "\t"},
	{"only ios", iosClientID, ""},
	{"only android", "", androidClientID},
}

func resolverWith(p mobileProviderKeys, s nativeSetup) *OAuthConfigResolver {
	return &OAuthConfigResolver{cs: mapConfigReader{p.web: webClientID, p.ios: s.ios, p.android: s.android}}
}

// wantAudience is the rule: the native client ID of the declared platform
// when it is set and distinct from the web one, otherwise nothing.
func wantAudience(s nativeSetup, platform string) string {
	switch platform {
	case "ios":
		if s.ios == iosClientID {
			return iosClientID
		}
	case "android":
		if s.android == androidClientID {
			return androidClientID
		}
	}
	return ""
}

func TestMobileAudience_NeverTheWebClientID(t *testing.T) {
	for _, p := range mobileProviders {
		for _, s := range nativeSetups {
			r := resolverWith(p, s)
			for _, platform := range mobilePlatforms {
				got := r.MobileAudience(context.Background(), p.provider, platform)
				if want := wantAudience(s, platform); got != want {
					t.Errorf("%s, %s, platform %q: audience %q, want %q", p.provider, s.name, platform, got, want)
				}
			}
		}
	}
}

func TestMobileAudience_UnconfiguredProviderIsRefused(t *testing.T) {
	r := &OAuthConfigResolver{cs: mapConfigReader{"googleIOSClientId": iosClientID}}
	if got := r.MobileAudience(context.Background(), models.OAuthProviderGoogle, "ios"); got != "" {
		t.Fatalf("audience %q for a provider with no web client ID, want none", got)
	}
	var nilResolver *OAuthConfigResolver
	if got := nilResolver.MobileAudience(context.Background(), models.OAuthProviderGoogle, "ios"); got != "" {
		t.Fatalf("nil resolver: audience %q, want none", got)
	}
}

// The resolver and the real validators together: an ID token minted for
// the web client ID never passes the mobile check, whatever platform the
// caller declares and whatever native client IDs are set; one minted for
// the platform's own native client ID still does.
func TestMobileAudience_WebIDTokenIsRefusedByTheRealValidators(t *testing.T) {
	key := testKey(t)
	validators := map[models.OAuthProvider]struct {
		iss      string
		validate func(context.Context, *IDTokenValidationRequest) (*UserInfo, error)
	}{
		models.OAuthProviderGoogle: {"https://accounts.google.com", (&googleOAuthService{config: &OAuthProviderConfig{ClientID: webClientID}, keysService: fakeGoogleKeys{key: &key.PublicKey}}).ValidateIDToken},
		models.OAuthProviderApple: {"https://appleid.apple.com", (&appleOAuthService{
			config:     &OAuthProviderConfig{ClientID: webClientID},
			keyFetcher: func(context.Context, string) (interface{}, error) { return &key.PublicKey, nil },
		}).ValidateIDToken},
	}
	for _, p := range mobileProviders {
		v := validators[p.provider]
		token := func(aud string) string {
			c := defaultClaims(v.iss)
			c.Aud, c.Nonce = aud, "n-1"
			return signIDToken(t, key, c)
		}
		for _, s := range nativeSetups {
			r := resolverWith(p, s)
			for _, platform := range mobilePlatforms {
				aud := r.MobileAudience(context.Background(), p.provider, platform)
				if _, err := v.validate(context.Background(), &IDTokenValidationRequest{IDToken: token(webClientID), Audience: aud}); err == nil {
					t.Errorf("%s, %s, platform %q: a web ID token was accepted", p.provider, s.name, platform)
				}
			}
		}
		r := resolverWith(p, nativeSetups[1])
		for platform, native := range map[string]string{"ios": iosClientID, "android": androidClientID} {
			aud := r.MobileAudience(context.Background(), p.provider, platform)
			if _, err := v.validate(context.Background(), &IDTokenValidationRequest{IDToken: token(native), Audience: aud}); err != nil {
				t.Errorf("%s, platform %s: the native ID token was refused: %v", p.provider, platform, err)
			}
		}
	}
}

// A native client ID equal to the web one is a misconfiguration worth a
// WARN, named by provider and platform only: no client ID in the log.
func TestMobileAudience_NativeEqualToWebIsWarnedWithoutValues(t *testing.T) {
	var buf bytes.Buffer
	r := resolverWith(mobileProviders[0], nativeSetups[2])
	r.logger = slog.New(slog.NewTextHandler(&buf, nil))
	if got := r.MobileAudience(context.Background(), models.OAuthProviderGoogle, "android"); got != "" {
		t.Fatalf("audience %q, want none", got)
	}
	out := buf.String()
	if !strings.Contains(out, "equals the web client ID") || !strings.Contains(out, "platform=android") {
		t.Fatalf("want a WARN naming provider and platform, got %q", out)
	}
	if strings.Contains(out, webClientID) {
		t.Fatalf("the log must not carry a client ID: %q", out)
	}
}
