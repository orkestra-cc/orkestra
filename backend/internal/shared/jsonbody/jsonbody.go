// Package jsonbody holds the one media-type rule every route that sets the
// refresh cookie from a request body applies (ADR-0025 D2, extended to the
// Huma sign-in routes by maintainer decision on 2026-12-20).
//
// A page on another site can make a browser send a body without a CORS
// preflight only as text/plain, application/x-www-form-urlencoded,
// multipart/form-data (an HTML form, a no-cors fetch) or with no
// Content-Type at all (a no-cors fetch with an untyped Blob). application/json
// is never CORS-safelisted, so a cross-site fetch carrying it is preflighted
// and refused by the allowed-origins list. Refusing every body whose parsed
// type is not application/json therefore keeps a cross-site page from making a
// victim's browser sign in — or renew — with the attacker's credential and
// store the attacker's session (login-CSRF).
package jsonbody

import (
	"mime"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// IsJSON reports whether the Content-Type header values of a request allow
// its body to be read as JSON: exactly one value whose parsed media type is
// application/json. Parameters are accepted (Dart's http package sends
// `application/json; charset=utf-8`), and the type is case-insensitive.
// A missing or empty type, text/plain, a form encoding, a list, a `+json`
// suffix or a malformed parameter are refused. Do not widen it.
func IsJSON(contentTypes []string) bool {
	if len(contentTypes) != 1 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentTypes[0])
	return err == nil && mediaType == "application/json"
}

// Require is a Huma operation middleware that answers 415, before the body is
// read and before the handler runs (so no refresh cookie), any request IsJSON
// refuses. Attach it to an operation through huma.Operation.Middlewares; it
// changes nothing for operations that do not carry it.
//
// Huma alone is not enough: it refuses text/plain and the form encodings, but
// reads a body with no Content-Type as JSON.
func Require(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		var values []string
		ctx.EachHeader(func(name, value string) {
			if http.CanonicalHeaderKey(name) == "Content-Type" {
				values = append(values, value)
			}
		})
		if !IsJSON(values) {
			_ = huma.WriteErr(api, ctx, http.StatusUnsupportedMediaType,
				"Content-Type must be application/json")
			return
		}
		next(ctx)
	}
}
