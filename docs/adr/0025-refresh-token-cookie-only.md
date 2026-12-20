---
title: ADR-0025 — The refresh token leaves the server only in an HttpOnly Set-Cookie, for every client
status: accepted
public: true
---

# ADR-0025 — The refresh token leaves the server only in an HttpOnly `Set-Cookie`, for every client

| Field | Value |
|---|---|
| **Status** | ✅ Accepted — adopted 2026-12-19 by @salvatore.balestrino (BDFL); the decisions taken on acceptance are at the end |
| **Date** | 2026-12-19 |
| **Authors** | @salvatore.balestrino |
| **Supersedes** | — |
| **Related** | [ADR-0003](0003-three-audience-host-split.md) (per-audience refresh cookie); [ADR-0017](0017-session-lifetime-and-token-retention.md) (session lifetime, enforced on every refresh path); [ADR-0020](0020-bearer-only-require-auth.md) (rotation only through the explicit refresh endpoints; it left the fate of `/refresh` open) |

## Context

### Where the refresh token goes today

The server decides, route by route, whether a refresh token is also written
into the JSON body of a response. The browser consoles never need the body:
they hold the token in the HttpOnly cookie, which page scripts cannot read.
Native apps were given the body, and the decision about who counts as a
native app rests on different signals depending on the route:

| Route | Body carries the refresh token when | Who decides |
|---|---|---|
| `POST /v1/auth/{tier}/login` (password) | never: cookie only | — |
| `POST /v1/auth/{tier}/login/pin` | `platform` in the request body is `ios` or `android` (cookie always set too) | **the client**, by declaring it |
| `POST /v1/auth/{tier}/{google,apple}/mobile` | always (field `refresh_token`; the other routes name it `refreshToken`); no cookie is set | the route. The accepted ID-token audience used to come from the platform the client declares (below) |
| `POST /v1/auth/{tier}/mfa/login/verify`, `…/mfa/webauthn/login/finish` | the challenge carries `NativeClient`, which only the mobile route sets (cookie always set too) | the server |
| `POST /v1/auth/{tier}/refresh-cookie` | the incoming token came in the JSON body; a cookie-sourced call gets the successor in the cookie only | the client, but it must already hold a token |
| `POST /v1/auth/{tier}/refresh` | never. A body-sourced token is rotated, but **its successor is returned nowhere**: no cookie, no body field | — |
| Web OAuth callbacks, first-administrator setup | never: cookie only | — |

The mobile route used to fall back to the **web** client ID as the expected
audience whenever the declared platform (`X-Platform` or the User-Agent) was
not `ios`/`android` or no native client ID was configured. A script in a page
able to obtain a web ID token (Google Identity Services, Sign in with Apple JS
on an origin registered for that client ID) could therefore take a renewable
session in JSON. A fix merged on `dev` for 0.13.2 closes that ("rule A′"):
the route accepts only the native client ID of the platform, distinct from the
web one, and refuses otherwise. A native ID *equal* to the web one counts as
unset; a second web-type client (a Google Web application client, an Apple
Services ID) put in a native field cannot be told apart in code, so the 0.13.2
docs say the native fields take platform-type clients only. That fix has two
costs this ADR is about:

- **Google Sign-In on Android stops working on the mobile route.** Google's
  Android guide has the app pass the web client ID to Credential Manager:
  "Set the `setServerClientId` parameter. The `webClientId` is the Web Client
  ID you set up for OAuth in your Google Cloud Project" (read 2026-12-19,
  <https://developer.android.com/identity/sign-in/credential-manager-siwg-implementation>).
  The same holds for iOS once a backend needs the ID token: "Retrieving a
  user's ID token requires a second client ID — your *server* client ID —
  which represents your backend … This is the OAuth client ID for your backend
  project, not the ID for your iOS or macOS app" (read 2026-12-19,
  <https://developers.google.com/identity/sign-in/ios/start-integrating>). On
  those platforms the audience of an app's ID token is the audience of a
  page's.
- **The audience still comes from what the client declares**, and password and
  PIN have no identity provider to vouch for anything: the PIN route hands the
  body to whoever writes `"platform": "android"`.

### Why "recognise the native app" is the wrong question

From the HTTP request alone the server cannot tell, cheaply and reliably, an
app from a page. A header or a body field is a declaration. The identity
provider's claims cover only Google and Apple sign-in; Google defines `aud` as
"one of the OAuth 2.0 client IDs of your application" and `azp` as "the
`client_id` of the authorized presenter … only needed when the party requesting
the ID token is not the same as the audience" (read 2026-12-19,
<https://developers.google.com/identity/openid-connect/openid-connect>), and no
Google page read says to use `azp` to tell clients apart. Device attestation
(App Attest, Play Integrity) proves an authentic app, at a cost of weeks of
work, external services with quotas, and devices it cannot cover.

The question that matters is narrower: **can a script in a page read this
refresh token?** The browser answers it for free on every route, if the token
travels only in `Set-Cookie`. MDN: "Browsers block frontend JavaScript code
from accessing the `Set-Cookie` header, as required by the Fetch spec, which
defines `Set-Cookie` as a forbidden response header name that must be filtered
out from any response exposed to frontend code" (read 2026-12-19,
<https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie>).
The Fetch Standard (Living Standard, last updated 19 December 2026) lists
`Set-Cookie` and `Set-Cookie2` as the forbidden response-header names
(<https://fetch.spec.whatwg.org/>). A native HTTP client, by contrast, reads
response headers as it likes: Dart's `HttpClientResponse.cookies` gives
"Cookies set by the server (from the 'set-cookie' header)" (read 2026-12-19,
<https://api.dart.dev/stable/dart-io/HttpClientResponse-class.html>).

Rotation, which Orkestra already does, does not help either. RFC 9700 accepts
it as sufficient for public clients: "Refresh tokens for public clients MUST
be sender-constrained or use refresh token rotation" (§2.2.2, read 2026-12-19,
<https://www.rfc-editor.org/rfc/rfc9700>). But a script that starts its own
flow is the legitimate client as far as rotation or a sender constraint can
tell.

## Decision

### D1 — No response body carries a refresh token

From 0.14.0 a refresh token leaves the server **only** in an HttpOnly
`Set-Cookie` header, for every client and every route:

- `/{google,apple}/mobile` sets the refresh cookie, as the web callbacks do,
  and drops `refresh_token` from its body.
- `/login/pin` drops `refreshToken` from its body (the cookie it sets today
  stays).
- `mfa/login/verify` and `mfa/webauthn/login/finish` drop `refreshToken` from
  their body (the cookie they set today stays).
- `/refresh-cookie` answers the successor in `Set-Cookie` **whatever the
  source** of the incoming token, cookie or JSON body, and drops
  `refreshToken` from its body.
- `/refresh`: see D5.

The access token stays in the body (or in `X-New-Access-Token` for
`/refresh`); it is short-lived and is what a page legitimately holds. For the
routes documented in the OpenAPI contract (the mobile routes, `/login/pin`,
the two second-factor finishes) the field leaves the response schemas.
`/refresh-cookie` and `/refresh` are raw routes outside that contract: their
change is in the code, the docs and the release notes. One invariant test
walks every route that issues or rotates a refresh token and asserts that no
response body carries one and that the response sets the cookie.

### D2 — The native-client contract

A native app signs in on any route (password, PIN, Google, Apple, second
factor) and then:

1. reads the `Set-Cookie` header of the response whose name is the
   installation's refresh cookie name (`COOKIE_NAME_REFRESH`, by default
   `COOKIE_NAME_PREFIX` + `cookie`, i.e. `orkestra_cookie`; the same for both
   tiers, whose token carries the tier in its `aud`);
2. keeps the value in the platform's secure storage (Keychain, Android
   Keystore through `flutter_secure_storage` or equivalent), not in a general
   cookie jar that may drop `Secure` cookies over plain `http` in development;
3. renews with `POST /v1/auth/{tier}/refresh-cookie` and
   `{"refreshToken": "<value>"}` in the JSON body, sending no cookie, and
   takes the successor from that response's `Set-Cookie`, replacing the one
   it held;
4. treats any `401` from the refresh endpoint as the end of the session and
   deletes the stored token, whether or not the response carries an empty
   refresh cookie: the server clears the cookie only on some terminal errors
   (a session past its cap or inactive), not on an expired, revoked or
   replayed token. A failure worth retrying answers `503`, never `401`.
   Logout clears the cookie too.

`mobile/README.md` carries the contract; the server sets exactly one
non-empty refresh cookie per response that issues one.

Today the refresh handlers, and `LogoutHTTP` for its body, read a JSON body
only when `Content-Type` is exactly `application/json`; a value with
parameters (`application/json; charset=utf-8`, which Dart's `http` package
sends for a `String` body) leaves the body unread. In 0.14.0 they parse the
media type instead, and **the parsed type must be `application/json`**: a
missing type, `text/plain` or a form encoding is refused. That exact check is
what keeps a cross-site page from posting a body token with a simple request
today (D1 and D5 make a body-sourced call set a cookie, see "What remains to
verify"), so the parser must not widen it.

Every sign-in request must carry the same parsed `application/json` type:
the Huma sign-in routes that set the refresh cookie answer `415` otherwise
(added on 2026-12-20, see the dated note under "What remains to verify").

### D3 — No client-declared platform decides delivery

The password sign-in does not gain a `platform` field. The PIN route keeps
accepting `platform` (`ios`, `android`, `web`): the PIN service records it on
the session. It no longer decides where the token goes, and its schema
description ("ios and android receive the refresh token in the body") changes
in 0.14.0. After D1 password and PIN behave the same way, and so does every
other route.

### D4 — `NativeClient` stops deciding delivery

The flag on the second-factor challenge (`MFAChallenge.NativeClient`) no
longer puts the token in the body. Delivery is its only reader today, so after
D1 nothing reads it: it is removed in 0.14.0 (decided on acceptance).

### D5 — `/refresh` is corrected, then removed

In 0.14.0 `POST /v1/auth/{tier}/refresh` writes the successor in `Set-Cookie`
for a body-sourced token too, so no caller loses its session on the first
renewal. The route is announced as deprecated in the docs and the release
notes (it is not in the OpenAPI contract); nothing in-tree calls it, and
`/refresh-cookie` does everything it does. It is removed in the next minor
release after 0.14.0 (decided on acceptance).

### D6 — Dead code goes with the change

Two unused paths that a future caller could reconnect are removed in 0.14.0:
`googleKeysService.ValidateIDToken`, which skips the audience check when the
expected audience is empty and names that audience in its error, and the Huma
handler `AuthHandler.RefreshTokens` (with `RefreshTokensResponse`), which is
registered nowhere and, like `/refresh`, rotates a body token without
returning its successor.

## Consequences

- **Web consoles: no change.** Both SPAs already sign in with the cookie and
  rotate through `/refresh-cookie` with the cookie; neither reads a refresh
  token from a body.
- **Native apps: a contract change, and an order to respect.** An app that
  reads the refresh token from the body of `/mobile`, `/login/pin`, the
  second-factor finishes or `/refresh-cookie` must read `Set-Cookie` instead,
  and must send its sign-in requests with a JSON `Content-Type` (`415`
  otherwise, D2).
  An app that is not updated loses more than a feature: at its first renewal
  after the upgrade the server rotates the token, the app finds no successor,
  and its next attempt with the old token is a replay, which revokes the
  family, ends the session and records a `refresh_token_replay` security
  event. So the app update, preferring `Set-Cookie` and falling back to the
  body, must reach its users **before** the server is upgraded; on `/mobile`,
  which sets no cookie before 0.14.0, only the body exists until then. No app
  in the in-tree repositories is affected: the Flutter app has no sign-in code
  yet, and none of the forks maintained alongside this repository calls these
  routes.
- **Flutter web and any other build that runs in a browser** is a page: it
  cannot read `Set-Cookie`, and it uses the browser cookie with credentials,
  as the SPAs do.
- **Forks.** Nothing to do unless a fork ships a native app; then it updates
  the app before 0.14.0 reaches its servers. A fork that has added routes
  issuing refresh tokens must follow D1; the invariant test covers only the
  routes the base ships.
- **Existing installations.** No data migration and no configuration change;
  server-side sessions and tokens are untouched, only the channel changes.
- **What this closes.** A refresh token is never at a place a page script can
  read, on any route, whatever the client declares.
- **What it does not close.** A script injected in a page still acts as the
  user while the page is open, as today. A browser extension with the cookies
  permission can read cookies. How a native app keeps its token is up to the
  app.
- **What it makes possible, not decided here.** With the token out of every
  body, accepting the web client ID as an audience on the mobile route would
  give a page nothing the web sign-in does not, so Google Sign-In on Android
  (and on iOS with `GIDServerClientID`) and Sign in with Apple on Android could
  be supported as the providers document them. That reverses part of the
  0.13.2 fix and is not adopted (decided on acceptance). Rule A′ stays either
  way.

## Contract change and migration to 0.14.0

1. **0.13.2 (merged on `dev`, not yet released):** rule A′ on the mobile
   route; the docs say Google Sign-In on Android is unsupported there and that
   native clients renew from `/refresh-cookie`. A test pins `/refresh`'s
   missing successor as today's behaviour.
2. **Before 0.14.0 is deployed:** a native app that uses these routes ships
   the update that prefers `Set-Cookie` (Consequences).
3. **0.14.0, one release, no transition period with both channels:** D1–D6,
   with the invariant test, the OpenAPI change for the documented routes, the
   media-type parsing of D2, the PIN schema description of D3, the docs
   (`backend/internal/core/auth/AGENTS.md`, `docs/site/modules/core/auth.mdx`,
   `docs/site/architecture/authentication-flow.mdx`, `mobile/README.md`) and a
   release note under **Breaking changes** that names each route, the `415`
   of the sign-in routes (D2) and the order of step 2. A period with body *and* cookie would keep the PIN route
   open to any page for its whole length, and after A′ it would buy nothing on
   `/mobile`, which no in-tree app calls.
4. **The minor after 0.14.0:** `/refresh` is removed (D5).

## Alternatives considered

- **Recognise the app from the identity provider (`aud` + `azp`).** Accept a
  Google token whose `azp` is a configured native client and refuse
  `azp` = web client; for Apple, a dedicated Services ID for Android. Rejected
  as the answer: it covers only Google and Apple, not password or PIN; Apple on
  Android stays awkward; its strength depends on how Google binds an Android
  client to the package and signing certificate, which we have not verified;
  and the audience would still be selected per platform. An `azp` check stays
  possible as hygiene on the mobile route, not as a boundary.
- **Device attestation (App Attest, Play Integrity) bound to `begin`.** Proves
  an authentic app on an intact device, for any route it is applied to.
  Rejected for this problem: weeks of backend and app work, per-installation
  keys and a service account, external services with quotas and outages, and
  a policy to choose for devices without support (lock users out, or reopen
  the hole). It makes sense only if a product needs "authentic app" for other
  reasons (fraud, API abuse).
- **A client-declared `platform` on the password sign-in.** Rejected: any page
  able to submit the sign-in form, for example a script reading the form,
  would get the body. It is the PIN route's problem copied to a wider route.
- **Keep the successor in the body for a body-sourced `/refresh-cookie` call.**
  Harmless in itself, since the caller already holds a refresh token, and it
  would spare native apps a header read on renewal. Rejected for a single rule
  that one test can assert ("no body carries a refresh token") and a single
  contract for native apps.
- **A transition period with body and cookie.** Rejected (step 3 above).
- **DPoP alone.** A script that starts its own flow makes its own key; binding
  the token to it proves nothing about who the client is.

## What remains to verify

Not tested against a real provider: everything above about the content of a
real ID token is from the providers' documentation, read on 2026-12-19, and
none of these were checked with a token minted by Google or Apple.

- That a Google ID token obtained on Android through Credential Manager with
  `setServerClientId` carries `aud` = the web client ID and `azp` = the Android
  client ID. The Android page says which client ID the app passes; it does not
  state the claims.
- The same for iOS with `GIDServerClientID` set.
- That an Apple ID token on native iOS carries `aud` = the App ID (bundle).
  Apple describes `client_id` as "The identifier (App ID or Services ID) for
  your app" and, for Android and the web, a flow that ends with "a form_post to
  the redirect_uri value you provided" (read 2026-12-19,
  <https://developer.apple.com/tutorials/data/documentation/signinwithapple/incorporating-sign-in-with-apple-into-other-platforms.json>).
- How Google binds an Android OAuth client to the package name and signing
  certificate, i.e. how much an `azp` check would be worth.
- That a Flutter app on iOS and Android reads the raw `Set-Cookie` header of
  each route through the HTTP client it actually uses (Dio over `dart:io`),
  including the response of `/refresh-cookie`.
- **Login-CSRF on every route that sets the cookie.** After D1 and D5 a
  body-sourced call to `/refresh-cookie` or `/refresh` sets a cookie, which it
  never does today, and `/mobile` sets one too. An attacker holding a refresh
  token of their own could then try to plant their session in a victim's
  browser. Today the exact `application/json` check forces a CORS preflight,
  which the allowed-origins list refuses; a cross-site `text/plain` form post
  is a top-level navigation, on whose response a browser stores a
  `SameSite=Lax` cookie. The 0.14.0 change must be tested against both shapes
  before release, and it is the precondition of the possibility noted at the
  end of Consequences.
- The Fetch Standard sentence that filters forbidden response-header names out
  of the responses scripts see was read through MDN's statement above, not in
  the Standard's own text.

**2026-12-20, login-CSRF verified.** Both shapes are refused: the real CORS
middleware answers a foreign-origin preflight without
`Access-Control-Allow-Origin`, and a cross-site form (text/plain, urlencoded,
multipart) rotates nothing, consumes nothing and sets no cookie on
`/refresh-cookie`, `/refresh` and `/mobile`. The check found a third shape: a
Huma route reads a body with **no** `Content-Type` as JSON, which a cross-site
no-cors fetch with an untyped body can send, so `/mobile` — like `/login`,
`/login/pin`, the second-factor finishes and `/v1/setup/admin` — answered it
with the refresh cookie, and only the browser's `SameSite=Lax` rule kept it
from being stored (not at all for a same-site page on a sibling subdomain).
Maintainer decision, 2026-12-20: the server refuses it. The Huma sign-in
routes that set the refresh cookie (password, PIN, `/{google,apple}/mobile`,
`mfa/login/verify`, `mfa/webauthn/login/finish`, `/v1/setup/admin`) answer
`415` before reading a body whose parsed media type is not
`application/json`, by the D2 rule (`internal/shared/jsonbody`). The raw
refresh routes keep D2 as written (the body is left unread, `401`), and the
web OAuth callbacks (GET, or Apple's `form_post` from the identity provider)
rely on the signed state and the state-cookie binding instead. No `Sec-Fetch-Site` check is added.

## Decided on acceptance

Accepted on 2026-12-19 by @salvatore.balestrino (BDFL), with these answers to
the questions the proposal left open:

1. D5: `/refresh` is removed in the minor release after 0.14.0; it is not kept
   corrected.
2. D4: `NativeClient` is removed in 0.14.0.
3. Accepting the web client ID as an audience on `/mobile` after 0.14.0 is not
   adopted now. It may come back in an ADR of its own when an app needs it,
   after the login-CSRF check above.
4. The 0.13.2 fix does not refuse an Android client ID configured for Sign in
   with Apple: that case stays documented as unsupported on the mobile route.
