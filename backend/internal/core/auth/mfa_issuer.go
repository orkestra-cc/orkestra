package auth

import (
	"net/url"
	"strings"
)

// resolveMFAIssuer returns the issuer of the TOTP provisioning URI, the name an
// authenticator app shows above the code, next to the account email. It is
// also the WebAuthn relying-party display name.
//
// It must differ between installations a person may enrol in with one email:
// production and staging of one product, and different products. A fixed
// name ("Orkestra", or APP_NAME, which the compose files do not pass to the
// backend) gave such a person identical entries and no way to tell which
// code belongs where. The name is therefore derived from what every backend
// already receives, so nobody installing a staging has to remember to set it:
//
//	<APP_NAME or "Orkestra">[ <ENV> unless production][ (<host of FRONTEND_URL>)]
//
// The host tells products and environments apart; the environment name is
// there too outside production because a staging host need not say
// "staging". The issuer is a label only: a code is checked against the
// secret alone, so entries enrolled under an earlier issuer keep working.
func resolveMFAIssuer(appName, env, frontendURL string) string {
	issuer := strings.TrimSpace(appName)
	if issuer == "" {
		issuer = "Orkestra"
	}
	if e := strings.ToLower(strings.TrimSpace(env)); e != "" && e != "production" {
		issuer += " " + e
	}
	if u, err := url.Parse(strings.TrimSpace(frontendURL)); err == nil {
		if host := u.Hostname(); host != "" {
			issuer += " (" + host + ")"
		}
	}
	// otpauth://totp/<issuer>:<account>: a colon in the issuer would split
	// the label in the wrong place.
	return strings.ReplaceAll(issuer, ":", " ")
}
