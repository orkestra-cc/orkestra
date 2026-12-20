# Orkestra Mobile

Flutter cross-platform client for [Orkestra](https://github.com/orkestra-cc/orkestra). Early-stage — the app currently boots, picks an environment, and renders the active backend URL. Real product surfaces are in active development.

> AI assistants: see [`AGENTS.md`](AGENTS.md) for module-specific conventions.

## Status

| Platform | Scaffolded | Builds in CI |
| --- | --- | --- |
| Android | ✅ | ✅ `flutter build apk` |
| iOS | ❌ | ❌ (run `flutter create --platforms=ios .` to add) |
| Web | ❌ | ❌ |
| macOS / Linux / Windows desktop | ❌ | ❌ |

Release builds sign with the debug keystore — fine for CI artifacts, **not** acceptable for any APK that ships to users. Wire a real signing config before publishing.

## Forking — point the app at your own backend

If you've forked Orkestra and your backend runs at a different URL than the canonical orkestra.cc instance, override the API + WebSocket URLs via `--dart-define-from-file`.

1. **Install Flutter 3.44+** — [official guide](https://docs.flutter.dev/get-started/install). `mise install` from the repo root also provisions the pinned version (see `.mise.toml`).

2. **Bootstrap the backend on your fork.** Follow [I just forked Orkestra](https://docs.orkestra.cc/getting-started/forking) — `make init && docker compose up -d` gets you a backend on `localhost:3000`.

3. **Pick the right host from the mobile device's perspective:**

   | Where the app runs | API hostname to use |
   | --- | --- |
   | iOS simulator | `http://localhost:3000` (default — no override needed) |
   | Android emulator | `http://10.0.2.2:3000` (the emulator's host loopback) |
   | Physical device on the same LAN | `http://<your-machine-ip>:3000` |

4. **Copy the dart-define template and edit:**

   ```bash
   cd mobile
   cp dart_define/example.json dart_define/dev.json
   # Edit dart_define/dev.json — set ORKESTRA_API_URL / ORKESTRA_WS_URL
   ```

   `dart_define/*.json` (except `example.json`) is gitignored.

5. **Run:**

   ```bash
   flutter pub get
   flutter run \
     -t lib/main_development.dart \
     --dart-define-from-file=dart_define/dev.json
   ```

   The home screen displays the active `Environment`, `API URL`, and `Debug` flag — confirms the override is taking effect.

For staging / production, repeat with `dart_define/staging.json` / `dart_define/production.json` and the matching `-t lib/main_staging.dart` / `-t lib/main_production.dart` entry point.

## Environment entry points

| Entry point | Default API URL | Override |
| --- | --- | --- |
| `lib/main_development.dart` | `http://localhost:3000` | `--dart-define=ORKESTRA_API_URL=http://10.0.2.2:3000` |
| `lib/main_staging.dart` | `https://staging-api.orkestra.cc` | `--dart-define=ORKESTRA_API_URL=https://staging-api.your-org.com` |
| `lib/main_production.dart` | `https://api.orkestra.cc` | `--dart-define=ORKESTRA_API_URL=https://api.your-org.com` |

Each entry point picks a different `EnvironmentConfig` from [`lib/config/environment.dart`](lib/config/environment.dart). The const constructors use `String.fromEnvironment` so `--dart-define` overrides at build time.

## Available `--dart-define` keys

| Key | Default | Purpose |
| --- | --- | --- |
| `ORKESTRA_API_URL` | per-env (see above) | Backend HTTP base URL |
| `ORKESTRA_WS_URL` | per-env (mirror of `ORKESTRA_API_URL` with `ws:`/`wss:`) | Backend WebSocket base URL |

OAuth client IDs / Stripe keys are not yet wired into the mobile app — the SDK dependencies aren't in `pubspec.yaml` yet. As those features land, add the matching keys here.

## Social sign-in contract (backend)

The backend's mobile sign-in is a two-step flow (auth spec §4.10 D35). The in-tree app does not call it yet (`lib/` has no OAuth code); an app that does must target a backend at this release or later.

1. Generate a PKCE verifier (43–128 chars from `A-Z a-z 0-9 - . _ ~`) and keep it. `POST /v1/auth/{tier}/{google|apple}/mobile/begin` with `{"code_challenge": base64url(sha256(verifier))}` → `{"nonce"}`.
2. Hand the nonce to the platform SDK: Google Sign-In takes it as is; Sign in with Apple takes `hex(sha256(nonce))`. The SDK returns an ID token carrying it.
3. `POST /v1/auth/{tier}/{google|apple}/mobile` with `{"id_token", "code_verifier"}` and the header `X-Platform: ios` or `X-Platform: android` → the access token in the body and the refresh token in the `Set-Cookie` header (see the native-client contract below). A user who holds a second factor gets `requires_mfa` and `mfa_token` instead, and no token: complete the sign-in on `/v1/auth/{tier}/mfa/login/verify` (or the passkey login routes), whose answer carries the tokens the same way.

The nonce is single-use and lives ten minutes. Any failure at step 3 — expired, replayed, wrong verifier, token from another app — is the same `401`: start again from step 1. A wrong verifier, provider or tier burns the nonce; a refused token or a missing verifier leaves it to expire. Do not send an `access_token`; the field is gone.

The ID token's audience must be the **native** client ID of that platform, configured on the backend (`googleIOSClientId` / `googleAndroidClientId`, `appleIOSClientId` / `appleAndroidClientId`, distinct from the web client IDs). A token minted for the web client ID is refused, whatever platform you declare. So **Google Sign-In on Android is not supported by this route**: the Android SDK mints its ID token for the web (server) client ID. The same goes for Google Sign-In on iOS with `GIDServerClientID` set, and for Sign in with Apple on Android, which is a web flow under a Services ID. Since the refresh token left every response body (0.14.0, [ADR-0025](../docs/adr/0025-refresh-token-cookie-only.md)) accepting that audience would give a page nothing the web sign-in does not, but it is not adopted: it needs an ADR of its own.

## Native-client contract (0.14.0, ADR-0025)

From 0.14.0 the server sends a refresh token **only** in an HttpOnly `Set-Cookie` header, on every route and for every client: password, PIN, Google and Apple sign-in, the second-factor finishes (`mfa/login/verify`, `mfa/webauthn/login/finish`) and renewal. No response body carries one, and no `platform` value or header changes that. A native app:

1. **Reads** the `Set-Cookie` header of the response whose cookie name is the installation's refresh cookie name (`COOKIE_NAME_REFRESH`; by default `COOKIE_NAME_PREFIX` + `cookie`, i.e. `orkestra_cookie`, the same for both tiers). Each response that issues a token sets exactly one non-empty refresh cookie; a response may also carry empty ones (`Max-Age=0`) that evict stale copies, which you ignore. With `dart:io` (and Dio over it) read `HttpClientResponse.cookies` or the raw `set-cookie` header.
2. **Keeps** the value in the platform's secure storage (Keychain, Android Keystore through `flutter_secure_storage` or equivalent), not in a general cookie jar: a jar may drop the cookie, which is `Secure`, over plain `http` in development.
3. **Renews** with `POST /v1/auth/{tier}/refresh-cookie`, body `{"refreshToken": "<value>"}`, a JSON media type (`Content-Type: application/json`, with or without parameters such as `; charset=utf-8`) and **no** cookie, then takes the successor from that response's `Set-Cookie` and replaces the value it held. The access token is in the body (`accessToken`, `expiresIn`). A missing `Content-Type`, `text/plain` or a form encoding leaves the body unread and the answer is `401`. Every sign-in request (password, PIN, `/mobile`, the second-factor finishes) must also carry a JSON `Content-Type`: without it the answer is `415`.
4. **Ends the session on any `401`** from the refresh endpoint and deletes the stored token, whether or not the response carries an empty refresh cookie: the server clears the cookie only on some terminal errors (a session past its cap or inactive), not on an expired, revoked or replayed token. A failure worth retrying answers `503`, never `401`. `409 refresh_rotation_raced` means another renewal with the same token won a moment earlier: keep the successor from that renewal's `Set-Cookie`. Logout (`POST /v1/auth/{tier}/logout`) clears the cookie too.

**Order of upgrade.** An app that reads the refresh token from a response body must ship the update that prefers `Set-Cookie` (falling back to the body while the server is older) **before** its server moves to 0.14.0. An app that is not updated finds no successor at its first renewal, and its next attempt with the old token is a replay: the server revokes the family, ends the session and records a `refresh_token_replay` security event. On `/mobile`, which set no cookie before 0.14.0, only the body exists until then.

A Flutter build that runs in a browser (Flutter web) is a page: it cannot read `Set-Cookie`, and it uses the browser cookie with credentials, as the web consoles do.

Do not use `POST /v1/auth/{tier}/refresh`: it is deprecated in 0.14.0 and removed in the next minor release; `/refresh-cookie` does everything it does.

## Common commands

```bash
flutter pub get             # fetch dependencies
flutter analyze             # lint + type-check
flutter test                # widget tests
flutter run -t lib/main_development.dart --dart-define-from-file=dart_define/dev.json

# Release builds
flutter build apk     -t lib/main_production.dart --release \
  --dart-define-from-file=dart_define/production.json
flutter build ios     -t lib/main_production.dart --release \
  --dart-define-from-file=dart_define/production.json
flutter build appbundle -t lib/main_production.dart --release \
  --dart-define-from-file=dart_define/production.json
```

`flutter clean && flutter pub get` if you hit weird build-cache issues after switching environments.

## Deploying to your store

This README intentionally does **not** cover store-deploy procedure — Play Store + App Store onboarding is its own discipline and changes too often for a README to track. Start here:

- [Flutter: Build and release an Android app](https://docs.flutter.dev/deployment/android)
- [Flutter: Build and release an iOS app](https://docs.flutter.dev/deployment/ios)
- [Codemagic](https://codemagic.io/) / [Bitrise](https://www.bitrise.io/) / GitHub Actions for CI-driven release pipelines

Before your first store submission you'll need at minimum:

- A real Android signing keystore (NOT the debug keystore).
- An iOS scaffold (`flutter create --platforms=ios .`) plus an Apple Developer account.
- App icons, splash screens, store listings — all out of scope here.

## See also

- [`mobile/AGENTS.md`](AGENTS.md) — AI-assistant module guide
- [I just forked Orkestra](https://docs.orkestra.cc/getting-started/forking) — backend bootstrap on a fork
- [Mobile app — operator docs](https://docs.orkestra.cc/operating/mobile-app) — Tier-1 deployment view
- [Flutter documentation](https://docs.flutter.dev/)
