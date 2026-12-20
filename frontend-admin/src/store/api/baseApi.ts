import {
  createApi,
  fetchBaseQuery,
  BaseQueryFn,
  FetchArgs,
  FetchBaseQueryError,
  FetchBaseQueryMeta
} from '@reduxjs/toolkit/query/react';
import { toast } from 'react-toastify';
import type { RootState } from '../index';
import { setAccessToken, clearAccessToken } from '../slices/authSlice';
import { setMemberships, type Membership } from '../slices/tenantSlice';
import i18n from '../../i18n';
import { requestStepUp } from '../stepUp';
import { requestPasswordConfirm } from '../passwordConfirm';
import { DEFAULT_POST_LOGIN, sanitizeReturnTo } from 'utils/returnTo';
import runtimeConfig from 'config/environment';
import {
  isAnotherUsersToken,
  leaveForeignSession,
  tabIdentity,
  tokenSubject
} from '../sessionIdentity';

// Navigation helper - will be set by the auth provider
let navigateToLogin: ((location?: string) => void) | null = null;

export const setNavigateToLogin = (fn: (location?: string) => void) => {
  navigateToLogin = fn;
};

// The page the operator is on, as the login flow needs to receive it: pathname
// AND search. One helper because all four navigateToLogin call sites below owe
// the same answer, and three of them used to pass the pathname alone. That was
// invisible for as long as AuthProvider stored `state.from` as a string and
// locationToReturnTo dropped it — every one of these redirects landed on
// DEFAULT_POST_LOGIN regardless. Now that the callback stores a Location and
// the deep link survives, the difference is user-visible: a revoked session
// would return to /admin/modules having silently lost ?tab=addons.
//
// The hash is deliberately absent. It never reaches the server, react-router
// does not use it for routing in this SPA, and sanitizeReturnTo's checks are
// written against path + query — carrying it would add a value no consumer
// reads and one more shape for the sanitiser to reason about.
const currentPath = (): string =>
  window.location.pathname + window.location.search;

// Endpoints for which a 401 must NOT trigger a silent refresh attempt —
// either because they *are* the refresh/login/logout endpoints (retrying
// would loop) or because a 401 here already means "user is not signed in"
// and the correct UX is to fall through to the caller. ADR-0003 PR-D D-8
// dropped the legacy un-prefixed paths; this dashboard targets the
// operator tier, so all entries are mounted under /v1/auth/operator.
//
// This list is load-bearing for the 401 branch's proof (b) below, and not
// only for loop avoidance: proof (b) reasons that a bearer-less request was
// rejected by RequireAuth before dispatch, which holds for PROTECTED routes
// and says nothing about the PUBLIC ones — those run their handler with no
// bearer at all, by design, and some of them answer 401 as a verdict on the
// request. Every public route this SPA calls that can answer 401 therefore
// belongs here. The passkey login pair is the one that was missed: it is
// mounted by WebAuthnHandler.RegisterPublicRoutes, the store holds no access
// token during a paused login, and LoginFinish calls IncrementAttempts
// BEFORE returning its 401 — so a replay spends two of MFAMaxAttempts (5)
// per typo. Its TOTP twin (mfa/login/verify) was already here. One entry
// covers both halves of the ceremony: the match is a substring test.
const AUTH_ENDPOINT_PATHS = [
  'v1/auth/operator/login',
  'v1/auth/operator/logout',
  'v1/auth/operator/refresh',
  'v1/auth/operator/refresh-cookie',
  'v1/auth/operator/register',
  'v1/auth/operator/mfa/login/verify',
  'v1/auth/operator/mfa/webauthn/login/' // begin + finish
];

function isAuthEndpoint(url: string): boolean {
  return AUTH_ENDPOINT_PATHS.some(p => url.includes(p));
}

// Shared in-flight refresh promise. Any 401 arriving while a refresh is
// already in progress awaits the same promise instead of firing N parallel
// refresh requests that would rotate the refresh token N times and trip
// the backend's family-replay guard.
//
// This guard is per-TAB — a module-level variable in one JS context. It
// says nothing about the other tabs the operator has open, and those are
// the ones that hurt: every tab shares a login, so their access tokens
// expire at the same instant, each takes its own 401, and each posts the
// same refresh cookie. Exactly one wins the backend's rotation CAS; the
// losers used to be answered with refresh_token_replay, which revokes the
// whole family — the winner's brand-new token included — and forced a full
// re-login roughly once per access-token lifetime. REFRESH_LOCK_NAME
// serialises the rotation across tabs so only one is ever in flight for
// the origin; the others then rotate in turn, each with the cookie its
// predecessor left behind.
//
// `retry` is NOT the same answer as a bare `ok: false`, and which one an
// attempt produces is decided by an ALLOWLIST in refreshOnce below: a bare
// `ok: false` means the refresh cookie itself was REFUSED (a 401, and only a
// 401), and it is the one outcome that ends the session. `retry` is
// everything else — a 503, a 429, any other 4xx or 5xx, a transport failure,
// the timeout, a twice-raced 409, and a 2xx whose body is unreadable or
// carries no token. ADR-0017 gives the 503 its own status precisely so a
// client does not treat it as a sign-out: an outage "would train clients to
// discard a session that is still perfectly valid." That reasoning is not
// specific to 503 — it holds for every answer that describes the server
// rather than the credential, which is why the rule is an allowlist and not
// a list of transient statuses to remember to extend.
type RefreshResult =
  | { ok: true; accessToken: string; expiresIn: number }
  | { ok: false; retry?: boolean; raced?: boolean };
// The rotation in flight, and the session that started it. Only a caller
// of that same session joins it: refreshOnce's fetch has its own abort, so
// a sign-out does not stop it, and its answer is the token of the user who
// left. A caller of the next session that joined it would pass its own
// session check and store that token. endWorkspaceSession detaches it.
let inFlightRefresh: {
  session: number;
  result: Promise<RefreshResult>;
} | null = null;

const REFRESH_LOCK_NAME = 'orkestra:auth-refresh';

// How long refreshOnce waits for /refresh-cookie to answer before treating
// the attempt as failed rather than letting the caller hang. Since #317's
// proactive rotation (PROACTIVE_REFRESH_SKEW_MS below) this fetch's await
// sits on the OUTBOUND path of every request whose token is inside the skew
// window, so a connection that accepts and never answers no longer just
// delays an eventual error — it stalls the request itself, indefinitely.
// 10s is generous for a same-origin POST under normal load, and short
// enough that a stalled connection doesn't hold up requests for longer than
// an operator will wait before assuming the app is broken. See the `catch`
// below for why timing out must NOT be treated as a negative answer.
export const REFRESH_FETCH_TIMEOUT_MS = 10_000;

// The bound refreshOnce actually applies. Production never changes it; the
// setter below is the ONLY writer, and it exists so the timeout tests can
// exercise the real abort path in 25 ms of wall clock.
let refreshFetchTimeoutMs: number = REFRESH_FETCH_TIMEOUT_MS;

// TEST-ONLY, and not part of this module's production surface — nothing
// outside `baseApi.*.test.ts` may call it. It replaces the two
// `vi.spyOn(AbortSignal, 'timeout')` monkey-patches those suites used to
// carry: an AbortController's timer is an ordinary `setTimeout`, so nothing
// needs patching, but fake timers are still not an option here —
// performRefresh schedules its own `setTimeout(…, 0)` and every suite drains
// it on a real timer in `afterEach`, which a file-wide `vi.useFakeTimers()`
// would hang. Called with no argument it restores the production value,
// which is what those `afterEach` hooks do.
export function __setRefreshTimeoutForTests(
  ms: number = REFRESH_FETCH_TIMEOUT_MS
): void {
  refreshFetchTimeoutMs = ms;
}

// Web Locks is the only cross-tab primitive that releases automatically
// when the holder navigates away or crashes, which a localStorage mutex
// cannot promise. Where it is missing (non-secure context, jsdom under
// test) we fall back to running unguarded: the backend's rotation grace
// window still keeps a lost race from ending the session.
//
// NOT bounded with a timeout signal (unlike refreshOnce's fetch below): Web
// Locks only supports that via the 3-argument overload
// `request(name, { signal }, callback)`, and the transitive bound is
// refreshOnce's own abort, which now covers the body read too. The
// two-argument shape here is pinned by `takes the cross-tab lock when Web
// Locks is available` in baseApi.rotationRace.test.ts — it asserts arity 2
// and that the second argument is the run callback, because a 3-arg call
// would otherwise bind that mock's `cb` to the options object and have the
// resulting throw swallowed by performRefresh's `.catch`.
async function withRefreshLock<T>(run: () => Promise<T>): Promise<T> {
  const locks = typeof navigator !== 'undefined' ? navigator.locks : undefined;
  if (!locks?.request) return run();
  // LockGrantedCallback<T> is declared as returning T, so T infers here as
  // Promise<RefreshResult>; the await unwraps both layers.
  return await locks.request(REFRESH_LOCK_NAME, run);
}

// The console's requests whose answer writes or clears the shared refresh
// cookie, besides the rotation itself. They take the rotation's cross-tab
// lock: a rotation another tab started for the user who signed out
// would otherwise answer after the next user's sign-in, and its Set-Cookie —
// that user's rotated cookie, or the clearing of a session that is over —
// replaced the new user's cookie, sending them back to the login page. Under
// the lock the sign-in waits for the rotation to land (at most
// REFRESH_FETCH_TIMEOUT_MS per attempt), and its own cookie comes last. The
// sign-out waits too, so it revokes the session with the cookie the rotation
// left, and the session check cannot clear a cookie written meanwhile.
// /refresh is deprecated (ADR-0025 D5) and the console never calls it. The
// OAuth callback writes the cookie on a browser redirect, out of reach.
const REFRESH_COOKIE_WRITERS = [
  'v1/auth/operator/login',
  'v1/auth/operator/logout',
  'v1/auth/operator/mfa/login/verify',
  'v1/auth/operator/mfa/webauthn/login/finish',
  'v1/auth/session'
];

function writesRefreshCookie(url: string): boolean {
  return REFRESH_COOKIE_WRITERS.some(p => url.includes(p));
}

// Sends a cookie writer under the rotation lock, sent exactly once. The
// lock is held at most REFRESH_FETCH_TIMEOUT_MS, as a rotation holds it:
// a sign-in or a session check that stalls must not hold every tab's
// rotations — and with them their requests — for as long as it stalls. Past
// that the request goes on outside the lock. A lock that fails sends it
// without one, unless it was already sent.
async function underRefreshLock<T>(send: () => Promise<T>): Promise<T> {
  let sent: Promise<T> | null = null;
  const fire = () => {
    if (!sent) sent = send();
    return sent;
  };
  try {
    await withRefreshLock(async () => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      const outlived = new Promise<void>(resolve => {
        timer = setTimeout(resolve, refreshFetchTimeoutMs);
      });
      try {
        await Promise.race([fire().then(() => undefined), outlived]);
      } finally {
        clearTimeout(timer);
      }
    });
  } catch {
    // The lock itself failed: says nothing about the request.
  }
  return fire();
}

// The sign-out sends the refresh cookie, and the backend (LogoutHTTP) acts
// on the cookie's user ahead of the bearer and clears the cookie. The cookie
// is whoever signed in last, in any tab: when B signs in while A's Logout
// waits for the lock — or before it, and B's announcement has not reached
// A's tab yet — A's sign-out would end B's session and clear B's cookie.
// So the sign-out asks, under the lock it is sent under, whose cookie it is:
// GET /v1/auth/session reads it without rotating it. Someone else's: the
// sign-out goes without cookies (`credentials: 'omit'`, so the clearing
// Set-Cookie of its answer is ignored as well) and with the tab's bearer
// only, which ends the tab's own session on the server (the bearer path of
// LogoutHTTP). The token the check mints is only read for its subject.
//
// The check has half the lock's bound, so the answer and the sign-out sent
// on it both fall inside the lock. No answer (a timeout, an error, a check
// that names nobody) sends the sign-out as before: at worst it ends the next
// user's session, never keeps the previous one's. Without Web Locks the
// check and the sign-out are not atomic, and a sign-in that lands between
// the two still loses its cookie.
type CookieOwner = string | null | undefined; // undefined = not known
async function refreshCookieOwner(baseUrl: string): Promise<CookieOwner> {
  const ctrl = new AbortController();
  const timer = setTimeout(
    () => ctrl.abort(),
    Math.floor(refreshFetchTimeoutMs / 2)
  );
  try {
    const res = await fetch(`${baseUrl}/v1/auth/session`, {
      method: 'GET',
      credentials: 'include',
      headers: { Accept: 'application/json' },
      signal: ctrl.signal
    });
    if (!res.ok) return undefined;
    const body = (await Promise.race([
      res.json(),
      rejectOnAbort(ctrl.signal)
    ])) as { accessToken?: string; authenticated?: boolean };
    if (body.accessToken) return tokenSubject(body.accessToken) ?? undefined;
    return body.authenticated === false ? null : undefined;
  } catch {
    return undefined;
  } finally {
    clearTimeout(timer);
  }
}

const LOGOUT_PATH = 'v1/auth/operator/logout';

// `session` and `signedInAs` are the tab's when the sign-out was issued, and
// they are checked when the lock is granted: a tab that left meanwhile (B's
// announcement ended its session, and the cleanup's resetApiState aborted
// the mutation) sends neither the check nor the sign-out.
async function sendLogout(
  args: string | FetchArgs,
  api: Parameters<typeof baseQuery>[1],
  extraOptions: Parameters<typeof baseQuery>[2],
  session: number,
  signedInAs: string | null
) {
  if (session !== workspaceSession || api.signal.aborted) {
    return sessionEndedLocally();
  }
  const owner =
    signedInAs === null
      ? undefined
      : await refreshCookieOwner(runtimeConfig.apiUrl);
  if (typeof owner !== 'string' || owner === signedInAs) {
    return baseQuery(args, api, extraOptions);
  }
  const fetchArgs: FetchArgs = typeof args === 'string' ? { url: args } : args;
  return baseQuery({ ...fetchArgs, credentials: 'omit' }, api, extraOptions);
}

// models.TokenResponse, as far as this module cares about it.
type RefreshBody = { accessToken?: string; expiresIn?: number };

// A promise that rejects when the signal aborts and never resolves otherwise.
// `fetch` resolves on HEADERS, and the body stream of a mocked or proxied
// response does not always observe the request's abort signal, so the body
// read is raced against the signal EXPLICITLY. The transitive bound on the
// Web Lock must not depend on the platform propagating an abort into the
// body: a server that sends headers and then stalls would otherwise hold the
// lock — and the in-flight promise every other tab is awaiting — for as long
// as it stalls. Nothing inspects the rejection value; it only unblocks the
// race. The listener is per-attempt (a fresh controller each time) and
// `once`, so nothing accumulates.
function rejectOnAbort(signal: AbortSignal): Promise<never> {
  return new Promise<never>((_, reject) => {
    const fail = () => reject(new Error('refresh aborted'));
    if (signal.aborted) {
      fail();
      return;
    }
    signal.addEventListener('abort', fail, { once: true });
  });
}

async function refreshOnce(baseUrl: string): Promise<RefreshResult> {
  // AbortController + setTimeout, NOT AbortSignal.timeout: the latter runs on
  // an internal timer nothing in the test suite can shorten without patching
  // a platform object, and it cannot be cancelled either, so every refresh
  // left a live 10s timer behind it.
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), refreshFetchTimeoutMs);
  try {
    const res = await fetch(`${baseUrl}/v1/auth/operator/refresh-cookie`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      signal: ctrl.signal
    });
    // The outcome rule is an ALLOWLIST, and the order below is the rule.
    //
    // 401 is the ONLY status that means "the credential I presented was
    // refused" — the refresh cookie is gone, revoked, or was never valid, and
    // that is the session's own death. Everything else that is not a usable
    // 2xx says something about the SERVER and nothing about the session.
    //
    // A denylist is what this used to be, and it was wrong in a way no test
    // caught: only 503 and 409 were transient, so 429, 408, 500, 502 and 504
    // all fell through to the bare `{ ok: false }` the 401 branch reads as a
    // real rejection. /refresh-cookie sits under the router's GLOBAL rate
    // limiter, so 429 is reachable on every refresh and a burst of tabs is
    // exactly what trips it — and once the #14 arm started rotating on
    // verdict 401s, a mistyped password whose rotation met a rate limit could
    // end a session that a mistyped password could never end before.
    if (res.status === 401) return { ok: false } as const;
    // 409 refresh_rotation_raced: a sibling rotated first and the family
    // is intact. Our cookie jar already holds its successor.
    if (res.status === 409) return { ok: false, raced: true } as const;
    // 503 session_enforcement_unavailable, 429, 408, any other 4xx or 5xx.
    if (!res.ok) return { ok: false, retry: true } as const;
    // The parse is settled into a DISCRIMINATED result before the race — a
    // wrapper on success, `null` on any parse failure — so that whichever
    // promise loses cannot surface later as an unhandled rejection AND an
    // unreadable body stays distinguishable from an empty one. Racing it
    // against the signal is what makes the timer bound the READ as well as
    // the headers.
    const parsed: Promise<{ body: RefreshBody } | null> = res.json().then(
      (body: RefreshBody) => ({ body }),
      () => null
    );
    const raced = await Promise.race([parsed, rejectOnAbort(ctrl.signal)]);
    // Two ways to have no answer, and neither is a rejection. The abort may
    // have fired (the racers can then settle in either order, so the signal
    // is read directly rather than inferred from who won); or the body was
    // unreadable — a connection dropped mid-read, an empty 200, a captive
    // portal's HTML, a proxy error page served as 200. Both throw into the
    // `catch` below and come back transient. No timer can fire between the
    // await and this line — a macrotask cannot preempt a running microtask —
    // so a body that arrived in time is never discarded here.
    if (ctrl.signal.aborted || raced === null) {
      throw new Error('refresh answer not readable');
    }
    const body = raced.body;
    // A 2xx with no token is a BROKEN RESPONSE, which is the reason not to
    // act on it: it has told us nothing about the session either.
    if (!body.accessToken || !body.expiresIn)
      return { ok: false, retry: true } as const;
    return {
      ok: true,
      accessToken: body.accessToken,
      expiresIn: body.expiresIn
    } as const;
  } catch {
    // Nothing here distinguishes WHY the attempt threw — the abort firing
    // (on the headers OR on the body read), an unreadable body, a DNS
    // failure, the tab going offline, a rejected promise from the network
    // stack. What matters is that we never got an answer at all. The naive
    // "just add a timeout" fix lands here and falls through to a bare
    // `{ ok: false }`, which the 401 branch in baseQueryWithRetry reads as a
    // REAL negative answer and signs the user out (clearAccessToken +
    // navigateToLogin) — turning "the network is slow" into "you are logged
    // out", a worse bug than the hang it replaces. No answer is not the same
    // as "no", so this returns the transient outcome, exactly as every
    // non-401 status above does. Do not "simplify" this back to a bare
    // `{ ok: false }` — that is the one outcome reserved for a refused
    // credential.
    return { ok: false, retry: true } as const;
  } finally {
    clearTimeout(timer);
  }
}

// `session` is the caller's: a rotation is joined, and tagged, by the
// session of the request that needs it, never by the counter at the time of
// the call, which may already have moved on.
async function performRefresh(
  baseUrl: string,
  session: number
): Promise<RefreshResult> {
  if (inFlightRefresh && inFlightRefresh.session === session)
    return inFlightRefresh.result;
  let entry: typeof inFlightRefresh = null;
  const result = (async (): Promise<RefreshResult> => {
    try {
      // refreshOnce never throws, but the lock itself can (an aborted or
      // rejected request). Keep the original contract that performRefresh
      // always RESOLVES: a lock failure says nothing about the session, so
      // it must not be reported as a sign-out.
      return await withRefreshLock(async () => {
        const first = await refreshOnce(baseUrl);
        if (!first.ok && first.raced) {
          // Someone rotated between our 401 and our turn at the lock.
          // Exactly one retry: the successor cookie is already in the jar,
          // so a second attempt lands. A race that survives two attempts
          // is reported as transient rather than as a sign-out — the
          // session is far more likely alive than gone, and guessing
          // "gone" is the failure this whole change exists to remove.
          const second = await refreshOnce(baseUrl);
          if (!second.ok && second.raced)
            return { ok: false, retry: true } as const;
          return second;
        }
        return first;
      }).catch(() => ({ ok: false, retry: true }) as const);
    } finally {
      // Clear after the current microtask so concurrent awaiters all see
      // the same result, but a future 401 can kick off a fresh attempt.
      // Only this rotation's own entry: after a sign-out the slot may
      // already hold the next session's.
      setTimeout(() => {
        if (inFlightRefresh === entry) inFlightRefresh = null;
      }, 0);
    }
  })();
  entry = { session, result };
  inFlightRefresh = entry;
  return result;
}

// Access tokens are rotated BEFORE they expire, not after. The backend's
// RequireAuth is bearer-only (ADR-0020, #317): a request that arrives with
// an expired — or, per prepareHeaders, withheld — bearer is a plain 401,
// and the only way back to a valid token is /refresh-cookie. Doing that
// rotation ahead of any request whose token is inside this window means
// expiry almost never lands on a burst of parallel requests; when it does,
// every request in the burst awaits the one in-flight performRefresh and
// goes out with the fresh bearer instead of taking a 401 each.
//
// INVARIANT: strictly below the backend's MinAccessTokenTTL (60 s,
// backend/internal/core/auth/services/auth_duration_bounds.go). At or above
// the floor, a token minted at the minimum TTL is already inside this
// window the moment it arrives, so every request would rotate again — a
// refresh loop. 30 s leaves a floor-length token half its life of quiet.
// Pinned by baseApi.proactiveRefresh.test.ts ("does not loop …").
export const PROACTIVE_REFRESH_SKEW_MS = 30_000;

function tokenNeedsRefresh(state: RootState): boolean {
  const accessToken = state.auth?.accessToken;
  const tokenExpiry = state.auth?.tokenExpiry;
  if (!accessToken || !tokenExpiry) return false;
  return (
    new Date(tokenExpiry).getTime() - Date.now() < PROACTIVE_REFRESH_SKEW_MS
  );
}

// Endpoints that must NOT carry X-Tenant-ID because they run before the
// current tenant is known (login, refresh, tenant listing, tenant creation,
// invite accept), or because they are platform-level (module admin,
// first-install setup) and the backend's tenant-resolution middleware would
// reject a stray header.
const TENANT_AGNOSTIC_PATHS = [
  '/v1/auth/',
  '/v1/tenants', // GET list, POST create
  '/v1/tenants/accept-invite',
  '/v1/notifications/preferences',
  '/v1/admin/modules', // platform-level module admin, not per-tenant
  '/v1/admin/service-accounts', // platform-level admin surface, not per-tenant
  '/v1/admin/tenants', // platform-level tenant admin, not per-tenant
  '/v1/admin/audit-events', // platform-level audit read, not per-tenant
  '/v1/admin/compliance', // platform-level compliance (SOC2 evidence, …)
  '/v1/me/dsr', // DSR endpoints operate on the caller's own subject
  '/v1/setup' // first-install wizard endpoints
];

function isTenantAgnostic(rawUrl: string): boolean {
  // The endpoints spell their URL with or without the leading slash
  // (authApi, mfaApi, pinApi and deviceTrustApi write 'v1/auth/…'), and
  // the prefixes below carry it: unnormalised, every auth call was stamped
  // with X-Tenant-ID and held by the workspace re-check — Logout included.
  const url = rawUrl.startsWith('/') ? rawUrl : `/${rawUrl}`;
  // Exact-match /v1/tenants (listing/creation) but pass through for
  // /v1/tenants/{tenantId}/...
  if (url === '/v1/tenants' || url.startsWith('/v1/tenants?')) return true;
  if (url === '/v1/tenants/accept-invite') return true;
  return TENANT_AGNOSTIC_PATHS.some(
    p => p !== '/v1/tenants' && url.startsWith(p)
  );
}

// The one predicate that decides whether a request carries a bearer, and
// therefore the one that says whether it could have reached its handler.
// prepareHeaders below withholds the Authorization header once the console's
// own recorded expiry has passed — RequireAuth is bearer-only (ADR-0020), so
// a token we already know is dead buys nothing — and the 401 branch in
// baseQueryWithRetry has to know exactly that fact to tell a rejected-before-
// dispatch 401 from an endpoint's own verdict. Two copies of the rule could
// drift apart and turn the replay guard into a fiction, so there is one
// function and both call sites use it. Distinct from tokenNeedsRefresh
// above: that one asks "will it expire soon" (with a skew), this one asks
// "is it alive right now" (no margin), which is the only question
// prepareHeaders and the 401 branch ever ask.
//
// null also covers "no token at all", deliberately: a request that carries
// no bearer is rejected by RequireAuth before dispatch exactly as an expired
// one is, so on a PROTECTED route the handler provably never ran either way.
// That argument stops at the route: a PUBLIC route runs its handler without
// any bearer, so "no bearer sent" proves nothing there. Those routes are
// excluded from the 401 branch by AUTH_ENDPOINT_PATHS above, which is what
// keeps this reading of null sound — the two are one mechanism, not two.
function liveBearer(state: RootState): string | null {
  const accessToken = state.auth?.accessToken;
  const tokenExpiry = state.auth?.tokenExpiry;
  if (!accessToken || !tokenExpiry) return null;
  return new Date(tokenExpiry) > new Date() ? accessToken : null;
}

// Base fetch with cookies + Bearer token. Tenant context (X-Tenant-ID) is
// injected by baseQueryWithRetry below, where we have access to the request
// args and can decide whether the endpoint is tenant-scoped.
//
// ADR-0003 PR-C: the operator dashboard targets the operator host
// (`console.*` in staging/prod). In development it targets `localhost:3000`,
// which the host mux's dev fallthrough serves off the operator mux — the
// console's own origin is `localhost:8080`, and this request carries
// `credentials: 'include'` against a `SameSite=Lax` refresh cookie, so the
// two must be one site (spec §8 follow-up #13). Put the console on
// `console.localhost` end to end if you prefer, but never one of each.
const baseQuery = fetchBaseQuery({
  baseUrl: runtimeConfig.apiUrl,
  credentials: 'include',
  prepareHeaders: (headers, { getState }) => {
    headers.set('Content-Type', 'application/json');

    const bearer = liveBearer(getState() as RootState);
    if (bearer) {
      headers.set('Authorization', `Bearer ${bearer}`);
    }

    return headers;
  }
});

// ── Workspace re-check ─────────────────────────────────────────────
//
// The tenant memberships the backend honours live in the access token, and
// the console's own list (GET /v1/tenants) is read when the page loads. A
// console left open keeps sending the workspace it picked then in
// X-Tenant-ID: when the user is removed from that tenant and the token
// rotates without a reload, the header names a tenant the new token no
// longer lists. The backend refuses it (403 tenant.not_member) — or, before
// impersonation needed an explicit opt-in, turned it into an impersonation
// nobody chose.
//
// The rule: the console never sends X-Tenant-ID for a tenant that is not
// among the user's own, except a chosen impersonation. So after every
// rotation this function asks GET /v1/tenants again; when the workspace is
// gone it moves to the one a reload would pick (setMemberships' own rule),
// says so, and purges the per-tenant caches the way the workspace switcher
// does. A 403 tenant.not_member runs the same check.
//
// Once per access token: every request of a burst that awaited the same
// rotation shares one GET /v1/tenants, and a 403 under a token already
// checked cannot start another one — a list that still names the tenant
// (the token and the database disagree until the next rotation) can never
// loop. Only an ANSWER is remembered: a check that could not run (the GET
// failed, the memberships were not loaded yet) is forgotten as soon as it
// settles, so the next 403 tries again instead of the whole token's life
// running on "unknown". Resolves to the tenant id that was lost, or null.
let workspaceCheck: {
  token: string;
  result: Promise<string | null>;
  settled: boolean;
} | null = null;

// The session the console is in, counted from the sign-outs: a re-check and
// a request belong to the session that started them. A re-check whose
// answer lands after a sign-out would otherwise put back the memberships of
// the user who left, or overwrite those of the user who signed in since;
// and a request held across the sign-out would go out with the new user's
// bearer and the previous user's X-Tenant-ID. endWorkspaceSession is
// called by the sign-out cleanup (store/signOutCleanup.ts), the one place
// every sign-out goes through.
let workspaceSession = 0;

// Aborted when the session ends: the signal of bindToSession below.
let sessionAbort = new AbortController();

export const endWorkspaceSession = (): void => {
  workspaceSession += 1;
  workspaceCheck = null;
  inFlightRefresh = null;
  sessionAbort.abort();
  sessionAbort = new AbortController();
};

/**
 * A flow that spans awaits of its own — presign, a PUT straight to the
 * object store, then a commit — belongs to the session it started in, like
 * a request does. baseQueryWithRetry can only fix the session of each
 * request when it is issued, and the commit is issued after the PUT: when
 * the user signed out during the PUT and someone else signed in, it went out
 * with the next user's bearer and the previous user's ids. So the flow takes
 * its binding first, passes `signal` to the requests RTK Query does not
 * send (the PUT), and asks `ended()` before each step it issues; once the
 * session is over it stops, silently: the user who asked is gone.
 */
export interface SessionBinding {
  signal: AbortSignal;
  ended: () => boolean;
}

/**
 * What `unwrap()` throws for a request dropped because its session ended;
 * a session-bound flow that stops throws the same, so its callers see one
 * shape whichever step noticed.
 */
export const sessionEndedError = (): FetchBaseQueryError => ({
  status: 'CUSTOM_ERROR',
  error: 'session ended'
});

export const bindToSession = (): SessionBinding => {
  const session = workspaceSession;
  return {
    signal: sessionAbort.signal,
    ended: () => session !== workspaceSession
  };
};

export const __resetWorkspaceCheckForTests = (): void => {
  workspaceCheck = null;
};

// The re-check's own deadline. It is shared by every request of the burst
// (its signal belongs to none of them), so without one a GET /v1/tenants
// that never answered held every tenant-scoped request for good. Running
// out is "no answer", like a failed GET: the workspace is kept and the
// next 403 tries again.
export const WORKSPACE_CHECK_TIMEOUT_MS = 10_000;
let workspaceCheckTimeoutMs: number = WORKSPACE_CHECK_TIMEOUT_MS;

// TEST-ONLY, like __setRefreshTimeoutForTests: no argument restores the
// production value.
export function __setWorkspaceCheckTimeoutForTests(
  ms: number = WORKSPACE_CHECK_TIMEOUT_MS
): void {
  workspaceCheckTimeoutMs = ms;
}

// undefined = no answer (nothing to remember); null = still a member;
// a string = the tenant id that was lost.
async function revalidateWorkspace(
  api: Parameters<BaseQueryFn>[1]
): Promise<string | null | undefined> {
  const session = workspaceSession;
  const tenant = (api.getState() as RootState).tenant;
  const before = tenant?.currentOrgId;
  if (!tenant?.membershipsLoaded) return undefined;
  if (!before) return null;
  // /v1/tenants is tenant-agnostic: no X-Tenant-ID, by baseQuery directly.
  // Its own signal: the check is shared by every request of the burst, so
  // the one that happened to start it must not be able to abort it. Its
  // own deadline too (WORKSPACE_CHECK_TIMEOUT_MS), raced explicitly as in
  // refreshOnce: a body that stalls after the headers must not outlive it.
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), workspaceCheckTimeoutMs);
  let res: Awaited<ReturnType<typeof baseQuery>>;
  try {
    res = await Promise.race([
      baseQuery(
        { url: '/v1/tenants', method: 'GET' },
        { ...api, signal: ctrl.signal },
        {}
      ),
      rejectOnAbort(ctrl.signal)
    ]);
  } catch {
    return undefined;
  } finally {
    clearTimeout(timer);
  }
  // The session that asked has ended: the answer is about a user who left,
  // and nothing of it may reach the store.
  if (session !== workspaceSession) return undefined;
  // No answer says nothing about the membership: keep what we have.
  if (res.error) return undefined;
  const list =
    (res.data as { memberships?: Membership[] | null } | undefined)
      ?.memberships ?? [];
  if (list.some(m => m.tenantId === before)) return null;

  const lostName =
    tenant.memberships.find(m => m.tenantId === before)?.name ?? before;
  api.dispatch(setMemberships(list));
  const after = (api.getState() as RootState).tenant;
  // A chosen impersonation is untouched (it is the tenant the console acts
  // in, under its banner); only the user's own workspace moved.
  if (!after.impersonatedTenantId) {
    const current = after.memberships.find(
      m => m.tenantId === after.currentOrgId
    )?.name;
    toast.warn(
      current
        ? i18n.t('nav.nineDots.workspaceLost', { lost: lostName, current })
        : i18n.t('nav.nineDots.workspaceLostNone', { lost: lostName }),
      { toastId: 'workspace-lost', autoClose: 8000 }
    );
  }
  api.dispatch(baseApi.util.invalidateTags(getTenantScopedTags()));
  return before;
}

function revalidateWorkspaceOnce(
  api: Parameters<BaseQueryFn>[1],
  token: string | null | undefined
): Promise<string | null> {
  if (!token) return Promise.resolve(null);
  if (workspaceCheck?.token === token) return workspaceCheck.result;
  const entry = {
    token,
    settled: false,
    result: Promise.resolve<string | null>(null)
  };
  entry.result = revalidateWorkspace(api)
    .catch(() => undefined)
    .then(answer => {
      entry.settled = true;
      if (answer === undefined) {
        if (workspaceCheck === entry) workspaceCheck = null;
        return null;
      }
      return answer;
    });
  workspaceCheck = entry;
  return entry.result;
}

// A re-check in flight for the token this request will carry: wait for it
// before stamping X-Tenant-ID, so a request issued between a rotation and
// its re-check does not go out with the tenant the re-check is about to
// find gone.
async function awaitPendingWorkspaceCheck(
  api: Parameters<BaseQueryFn>[1]
): Promise<void> {
  const token = (api.getState() as RootState).auth?.accessToken;
  const pending = workspaceCheck;
  if (pending && !pending.settled && pending.token === token) {
    await pending.result;
  }
}

// The X-Tenant-ID a request was stamped with names a tenant that is no
// longer the user's (the re-check above just found it gone) and is not the
// chosen impersonation: the request must not go out with it. It is failed
// here, without a round trip, with the code the backend would answer — the
// per-tenant caches were purged, so queries refetch in the new workspace,
// and a write the user meant for the lost tenant is not silently sent to
// another one.
function lostWorkspace(
  api: Parameters<BaseQueryFn>[1],
  stamped: string | null
): boolean {
  if (!stamped) return false;
  const tenant = (api.getState() as RootState).tenant;
  if (!tenant?.membershipsLoaded) return false;
  if (stamped === tenant.impersonatedTenantId) return false;
  return !tenant.memberships.some(m => m.tenantId === stamped);
}

const TENANT_NOT_MEMBER = 'tenant.not_member';

// The permission gate (RequirePermission, shared/middleware/auth.go)
// refuses with a 403 that carries no top-level `code`, its English message
// in `detail`/`title`/`errors[0].message` and INSUFFICIENT_PERMISSIONS in
// `errors[0].value` — the value is the same for both of its messages, so
// the message tells them apart. Pages show `detail` as it comes; the
// console puts its own sentence there, in the user's language, so every
// page that reads the refusal reads it translated. A coded 403 keeps its
// own translation (errors.<code>), and anything else is left untouched.
const GATE_REFUSALS = new Map<string, string>([
  ['insufficient permissions', 'errors.insufficient_permissions'],
  ['tenant context required', 'errors.tenant_context_required']
]);

interface GateRefusalBody {
  code?: string;
  detail?: string;
  title?: string;
  errors?: Array<{ message?: string; value?: string }>;
}

function localizeGateRefusal(error: FetchBaseQueryError): FetchBaseQueryError {
  if (error.status !== 403) return error;
  const body = error.data as GateRefusalBody | undefined;
  if (!body || typeof body !== 'object' || body.code) return error;
  if (body.errors?.[0]?.value !== 'INSUFFICIENT_PERMISSIONS') return error;
  const key = body.detail ? GATE_REFUSALS.get(body.detail) : undefined;
  if (!key) return error;
  const message = i18n.t(key);
  return {
    ...error,
    data: {
      ...body,
      detail: message,
      title: message,
      errors: body.errors.map((e, i) => (i === 0 ? { ...e, message } : e))
    }
  };
}
// The session that issued the request ended while it waited (a sign-out,
// and maybe a sign-in since): it is dropped without a round trip. Not an
// HTTP status, so no toast — the user who asked for it is gone.
const sessionEndedLocally = (): { error: FetchBaseQueryError } => ({
  error: sessionEndedError()
});

const notMemberLocally = (): { error: FetchBaseQueryError } => ({
  error: {
    status: 'CUSTOM_ERROR',
    error: 'not a member of requested tenant',
    data: {
      code: TENANT_NOT_MEMBER,
      detail: 'not a member of requested tenant'
    }
  }
});

// Enhanced base query with automatic retry, error handling, and tenant context.
// The explicit 5th (Meta) generic matters: BaseQueryFn defaults it to {},
// which is what every endpoint's transformResponse/transformErrorResponse
// would see as the `meta` type otherwise — even though the underlying
// fetchBaseQuery call below always resolves a real FetchBaseQueryMeta
// (request/response). Declaring it lets endpoints (e.g. setupApi's
// getSetupStatus) read response headers via `meta.response.headers`.
const baseQueryWithRetry: BaseQueryFn<
  string | FetchArgs,
  unknown,
  FetchBaseQueryError,
  { suppressErrorToast?: boolean },
  FetchBaseQueryMeta
> = async (args, api, extraOptions) => {
  // Inject X-Tenant-ID for every tenant-scoped request. Impersonation (set
  // by NineDotMenu / ImpersonateButton for system.tenants.admin holders)
  // takes precedence over the user's own currentOrgId and adds the
  // X-Impersonate-Tenant-ID opt-in — the backend impersonates only with it,
  // only for admin callers, and 403s (tenant.not_member) everything else.
  //
  // The tenant is the one the request was ISSUED for, read before the wait
  // for a re-check in flight. Read after it, a request issued for B
  // went out with whatever workspace the re-check fell back to — a write
  // meant for B landed in A. So it is fixed first, and after the wait the
  // request goes out with it or not at all: refused here when that tenant
  // is no longer the user's (lostWorkspace), and sent to it even when the
  // user picked another workspace meanwhile. The session is fixed the same
  // way: a request held across a sign-out does not go out.
  const session = workspaceSession;
  const issued = api.getState() as RootState;
  const effectiveTenantId =
    issued.tenant?.impersonatedTenantId ?? issued.tenant?.currentOrgId;
  // Only a request that carries a tenant waits: one that does not (the
  // auth routes, Logout among them, the tenant list, platform admin
  // routes) has nothing the re-check can change, and holding it let a
  // stuck re-check block the Logout. (A request that rotates the token
  // itself still waits for the re-check its rotation starts, below, within
  // WORKSPACE_CHECK_TIMEOUT_MS.)
  const issuedUrl = typeof args === 'string' ? args : args.url;
  if (effectiveTenantId && !isTenantAgnostic(issuedUrl)) {
    await awaitPendingWorkspaceCheck(api);
  }
  if (session !== workspaceSession) return sessionEndedLocally();
  const state = api.getState() as RootState;
  // The tenant this request was issued for, if it carries one.
  let stampedTenant: string | null = null;
  if (effectiveTenantId) {
    const url = typeof args === 'string' ? args : args.url;
    if (!isTenantAgnostic(url)) {
      stampedTenant = effectiveTenantId;
      if (lostWorkspace(api, stampedTenant)) return notMemberLocally();
      // The backend impersonates a tenant the user is not a member of only
      // on this explicit opt-in, naming the same tenant. It goes out exactly
      // while that impersonation is chosen — while the banner shows — so the
      // user's own workspace, stale or not, is never impersonated.
      const tenantHeaders: Record<string, string> = {
        'X-Tenant-ID': effectiveTenantId
      };
      if (
        state.tenant?.impersonatedTenantId &&
        state.tenant.impersonatedTenantId === effectiveTenantId
      ) {
        tenantHeaders['X-Impersonate-Tenant-ID'] = effectiveTenantId;
      }
      const merged: FetchArgs =
        typeof args === 'string'
          ? { url: args, headers: tenantHeaders }
          : {
              ...args,
              headers: {
                ...(args.headers as Record<string, string> | undefined),
                ...tenantHeaders
              }
            };
      args = merged;
    }
  }

  // Proactive rotation (see PROACTIVE_REFRESH_SKEW_MS). Auth endpoints are
  // excluded for the same reason they skip the 401 retry: /session mints on
  // its own, and refreshing ahead of /refresh-cookie is redundant by
  // construction — refreshOnce hits that endpoint with a raw fetch,
  // bypassing this function entirely, so there is no call stack to recurse
  // into. The exclusion stays as defence-in-depth, in case a future refresh
  // path is ever routed through baseQueryWithRetry instead. Any outcome
  // other than `ok` falls through untouched — the request goes out as-is
  // and the 401 branch below stays the single owner of the sign-out
  // decision (a dead session costs one extra refresh-cookie round-trip).
  const preflightUrl = typeof args === 'string' ? args : args.url;
  if (
    !isAuthEndpoint(preflightUrl) &&
    !preflightUrl.includes('v1/auth/session') &&
    tokenNeedsRefresh(api.getState() as RootState)
  ) {
    const refreshed = await performRefresh(runtimeConfig.apiUrl, session);
    // Signed out while the rotation ran: its token belongs to the user who
    // left. Stored, it would replace the next user's bearer, and the
    // re-check it starts would read the new session's counter and pass the
    // guard in revalidateWorkspace. So it is dropped before anything.
    if (session !== workspaceSession) return sessionEndedLocally();
    // The shared cookie now names another user: someone signed in in
    // another tab after this tab's user left. Nothing of theirs is
    // stored here; this tab leaves (sessionIdentity.ts).
    if (
      refreshed.ok &&
      isAnotherUsersToken(api.getState(), refreshed.accessToken)
    ) {
      leaveForeignSession(api.dispatch);
      return sessionEndedLocally();
    }
    if (refreshed.ok) {
      api.dispatch(
        setAccessToken({
          accessToken: refreshed.accessToken,
          expiresIn: refreshed.expiresIn
        })
      );
      // A rotation re-reads the memberships into the token: re-check the
      // workspace before anything goes out under it.
      await revalidateWorkspaceOnce(api, refreshed.accessToken);
      if (lostWorkspace(api, stampedTenant)) return notMemberLocally();
    }
  }

  // Captured BEFORE the fetch, because the 401 branch below asks a question
  // about the request that actually went out: did it carry a live bearer?
  // Reading the store back after the 401 answers a different question — a
  // sibling tab may have rotated or signed out in the meantime, and either
  // way the answer would no longer describe the request the server saw.
  // This is the same state prepareHeaders reads (no await between here and
  // the fetch), so the two cannot disagree.
  //
  // The proactive rotation above awaited: a sign-out in between ends the
  // request here, as after the wait for the re-check.
  if (session !== workspaceSession) return sessionEndedLocally();
  const sentBearer = liveBearer(api.getState() as RootState);

  const sentUrl = typeof args === 'string' ? args : args.url;
  const signedInAs = tabIdentity(issued);
  let result = sentUrl.includes(LOGOUT_PATH)
    ? await underRefreshLock(async () =>
        sendLogout(args, api, extraOptions, session, signedInAs)
      )
    : writesRefreshCookie(sentUrl)
      ? await underRefreshLock(async () => baseQuery(args, api, extraOptions))
      : await baseQuery(args, api, extraOptions);

  // Handle authentication errors
  if (result.error && result.error.status === 401) {
    // The user signed out on purpose (authSlice signedOut): there is no
    // session to lose. A query still mounted for a moment after the Logout
    // goes out again with the revoked token; its 401 must neither toast
    // "session revoked/expired" nor redirect with the page of the user who
    // left as the next user's return path.
    if ((api.getState() as RootState).auth?.signedOut) {
      return result;
    }
    // Note: No localStorage cleanup needed - using HttpOnly cookies only

    const requestUrl = typeof args === 'string' ? args : args.url;
    const isSessionEndpoint = requestUrl.includes('v1/auth/session');
    const isAuthCheck =
      requestUrl.includes('v1/auth/operator/me') ||
      requestUrl.includes('v1/auth/session');

    // Server-side session termination sets a code on the 401 body. Skip the
    // silent-refresh retry in both cases — a new access token minted from
    // the same refresh cookie would carry the same dead sid and just fail
    // again. The two codes share the logic and differ only in the message:
    // "revoked" is inaccurate for a session that simply reached its maximum
    // age, and the distinction matters to whoever reads the support ticket.
    const errorData = (result.error as { data?: { code?: string } }).data;
    const sessionEndedMessages: Record<string, string> = {
      session_revoked: 'Your session has been revoked. Please sign in again.',
      session_max_age_reached:
        'Your session reached its maximum age. Please sign in again.'
    };
    const sessionEndedMessage = errorData?.code
      ? sessionEndedMessages[errorData.code]
      : undefined;
    if (sessionEndedMessage) {
      api.dispatch(clearAccessToken());
      // `isAuthCheck` suppresses the toast because a 401 from /me or
      // /v1/auth/session on a cold load usually means "never signed in", and
      // telling an anonymous visitor their session expired is noise.
      //
      // A server-side TERMINATION is a different event and must not inherit
      // that suppression. `session_max_age_reached` in particular is only
      // ever emitted for a session that existed and was ended by policy —
      // /v1/auth/session is one of the two endpoints that emit it, so
      // suppressing it there made the message unreachable on that path.
      // ADR-0017 D4 gives the cap its own wording specifically so the user
      // (and whoever reads their support ticket) is told what happened.
      const isServerSideTermination =
        errorData!.code === 'session_max_age_reached';
      if (!isAuthCheck || isServerSideTermination) {
        toast.error(sessionEndedMessage, {
          toastId: errorData!.code,
          autoClose: 5000
        });
      }
      if (navigateToLogin) {
        navigateToLogin(currentPath());
      }
      return result;
    }

    // Step-up MFA required. Pause the original request, open the global
    // StepUpModal via requestStepUp(), and replay once the user completes
    // /v1/auth/operator/mfa/verify — the mutation dispatches a refreshed access
    // token into Redux so the replay carries fresh AMR + last_otp_at.
    // Auth endpoints themselves are excluded so we don't recurse on
    // /mfa/verify's own 401s.
    if (
      result.error.status === 401 &&
      errorData?.code === 'step_up_required' &&
      !isAuthEndpoint(requestUrl)
    ) {
      const verified = await requestStepUp();
      if (verified) {
        // The modal waited on the user: the session or the tenant the
        // request was issued for may be gone by now.
        if (session !== workspaceSession) return sessionEndedLocally();
        if (lostWorkspace(api, stampedTenant)) return notMemberLocally();
        return await baseQuery(args, api, extraOptions);
      }
      return result;
    }

    // Password reconfirm required — the no-MFA-factor fallback path of
    // RequireStepUp. The backend emits this 401 when the user has no
    // TOTP / passkey enrolled and the policy doesn't require them to;
    // asking for an MFA code in StepUpModal would be a dead-end. We
    // open PasswordConfirmModal instead, which posts to
    // /me/password-confirm and replays the original request with the
    // amr=[…,"reauth"] bearer dispatched by the mutation.
    if (
      result.error.status === 401 &&
      errorData?.code === 'password_confirm_required' &&
      !isAuthEndpoint(requestUrl)
    ) {
      const verified = await requestPasswordConfirm();
      if (verified) {
        // The modal waited on the user: the session or the tenant the
        // request was issued for may be gone by now.
        if (session !== workspaceSession) return sessionEndedLocally();
        if (lostWorkspace(api, stampedTenant)) return notMemberLocally();
        return await baseQuery(args, api, extraOptions);
      }
      return result;
    }

    // Reauthentication required — the no-factor branch of the backend's
    // RequireEnrolmentProof gate (spec §4.2 D14), emitted when a session is
    // too old to add a *first* second factor.
    //
    // It is the third gate answer and the only one with no modal: a step-up
    // needs a factor the caller does not have, and a password reconfirm is
    // wrong for both an OAuth-only account (no password to reconfirm) and an
    // MFA-obligated one inside its grace window (the reconfirm endpoint
    // refuses those outright). A fresh sign-in is the one answer every
    // population can give, so clear the session and send the operator to the
    // login form with the page they were on.
    //
    // No `!isAuthEndpoint(requestUrl)` guard, unlike the two branches above.
    // Theirs is not politeness: the modal they open calls an auth route, so
    // that route's own 401 would re-open the modal. This branch opens
    // nothing, issues no request and replays nothing — there is no loop to
    // avoid, and an auth route that ever answered this code would want the
    // same redirect anyway.
    //
    // The path is sanitised before it leaves. `window.location` is
    // attacker-influenceable within the origin (history.pushState keeps the
    // origin but not the shape), so without this the branch would hand a
    // crafted destination to the login flow on every stale enrolment
    // attempt. A rejected path degrades to DEFAULT_POST_LOGIN rather than to
    // `undefined`, which AuthProvider would fill back in from
    // `location.pathname` — the very value that was just rejected.
    if (errorData?.code === 'reauthentication_required') {
      api.dispatch(clearAccessToken());
      if (navigateToLogin) {
        navigateToLogin(sanitizeReturnTo(currentPath()) ?? DEFAULT_POST_LOGIN);
      }
      return result;
    }

    // On a fresh install the session endpoint legitimately returns 401
    // because no user exists yet. The SetupGate should be steering the
    // browser to /setup, not /login. Suppress the forced login redirect
    // and the toast while the setup wizard is active or while we have
    // not yet confirmed setupCompleted === true.
    const isOnSetupPath =
      typeof window !== 'undefined' &&
      window.location.pathname.startsWith('/setup');
    const apiState = (
      api.getState() as { api?: { queries?: Record<string, unknown> } }
    ).api;
    const setupQueryEntry = Object.values(apiState?.queries ?? {}).find(q => {
      return (
        (q as { endpointName?: string } | null)?.endpointName ===
        'getSetupStatus'
      );
    }) as { data?: { setupCompleted?: boolean } } | undefined;
    const setupCompleted = setupQueryEntry?.data?.setupCompleted === true;

    if (isOnSetupPath || !setupCompleted) {
      // First-install mode: never interrupt with a login redirect.
      // Return the 401 as-is so callers can still handle it (SetupGate's
      // setup-status query path itself is unauthenticated and returns 200).
      return result;
    }

    // Silent refresh: if the failing call was a normal protected endpoint,
    // try to rotate the refresh cookie and retry once. The refresh cookie
    // is HttpOnly and its TTL is independent of the access-token TTL, so
    // the user stays signed in for as long as the refresh token is valid
    // instead of being kicked out every access-token window.
    if (!isAuthEndpoint(requestUrl) && !isSessionEndpoint) {
      // …but ONLY on proof the request never reached its handler, because
      // the retry re-sends it and a request that ran once may have consumed
      // something. Four console routes answer 401 as a verdict on the
      // REQUEST and none of them is in AUTH_ENDPOINT_PATHS (that
      // hand-maintained allowlist is what failed open here): a wrong
      // current password on change-password, or on /me/password-confirm,
      // where the replay double-counts the lockout budget because the
      // service records the failure under both the IP and the email key; a
      // wrong code on mfa/verify or mfa/enroll/confirm, which burns the TOTP
      // replay guard, consumes a backup code, or spends one of five
      // enrolment attempts.
      //
      // Two independent proofs, either sufficient on its own:
      //  (a) the server says it rejected an EXPIRED bearer before dispatch
      //      (access_token_expired — the strongest proof, and the only one
      //      that covers a token which was live when it left and expired in
      //      flight);
      //  (b) no live bearer went out at all, by prepareHeaders' own
      //      predicate. On a protected route RequireAuth rejects that
      //      before dispatch too — and only the protected ones reach here,
      //      because AUTH_ENDPOINT_PATHS excludes the public auth routes,
      //      which run their handler bearer-less by design. This is the
      //      fallback ADR-0020 D3 assigns to this path — the proactive
      //      rotation failed, so the dead bearer was withheld — and it is
      //      what keeps the console recovering against a backend that does
      //      not yet send (a): a missing-bearer 401 is codeless.
      //
      // Neither proof: no replay. The request may have run, so re-sending it
      // is the hazard this whole gate exists to remove — and a mistyped
      // password is not a dead session, so there is no sign-out either.
      const handlerNeverRan =
        errorData?.code === 'access_token_expired' || sentBearer === null;

      // …but "no replay" is not the same as "do nothing", and for ONE input
      // in this shape doing nothing is wrong. A live bearer was sent and the
      // 401 carries no top-level code at all: almost always the handler's own
      // verdict, and also exactly what a JWT signing-key rotation (or a
      // restart with new key material) produces — every unexpired bearer then
      // validates as plain "invalid" and RequireAuth answers a CODELESS 401
      // (shared/middleware/auth.go). Against that the console used to do
      // nothing whatsoever: no refresh, no toast, no sign-out, every request
      // failing silently until the proactive check fired at
      // `expiry − PROACTIVE_REFRESH_SKEW_MS` — up to TTL − 30 s, ≈14.5 min at
      // the 15-minute default. So rotate ONCE and return the ORIGINAL 401
      // untouched: the next request carries the fresh bearer, which collapses
      // the window to a single request, and a genuinely dead session reaches
      // the sign-out branch below instead of failing quietly for a quarter of
      // an hour. The cost is one serialised rotation per verdict 401 — a
      // wrong password now rotates the refresh cookie.
      //
      // ⚠️ That cost was originally written down as "harmless: the family is
      // untouched, and performRefresh coalesces, so a burst costs one
      // rotation and not one each". Staging falsified the second half on
      // 2026-09-04: performRefresh SERIALISES rotations, it does not collapse
      // them, so 26 mistyped MFA codes in 13 seconds produced 26 codeless
      // 401s, 44 `409 refresh_rotation_raced` answers, 8 rotations, and then
      // reuse detection killed the session. The per-rotation claim is true
      // and beside the point — the races are the harm. The real fix was on
      // the backend: every verdict 401 now carries a code
      // (backend/internal/shared/errcode/codes.go), so those routes take the
      // coded branch above and never reach this one. This arm remains for
      // what it was written for, the signing-key rotation.
      //
      // CODELESS, not "anything but access_token_expired". A 401 that names
      // itself has been explained by the server, and a token minted from the
      // same cookie cannot change the answer — `audience_mismatch` is the
      // live example, emitted by RequireAudience, unhandled by every branch
      // ahead of this one, and identical after any rotation.
      const rotateWithoutReplay =
        !handlerNeverRan && errorData?.code === undefined;
      if (!handlerNeverRan && !rotateWithoutReplay) {
        return result;
      }
      const refreshResult = await performRefresh(runtimeConfig.apiUrl, session);
      // As after the proactive rotation: a token minted for a session that
      // ended meanwhile is dropped, never stored or re-checked.
      if (session !== workspaceSession) return sessionEndedLocally();
      // As after the proactive rotation: another user's token.
      if (
        refreshResult.ok &&
        isAnotherUsersToken(api.getState(), refreshResult.accessToken)
      ) {
        leaveForeignSession(api.dispatch);
        return sessionEndedLocally();
      }
      if (refreshResult.ok) {
        api.dispatch(
          setAccessToken({
            accessToken: refreshResult.accessToken,
            expiresIn: refreshResult.expiresIn
          })
        );
        if (rotateWithoutReplay) {
          // The state is updated and that is the whole mitigation. The
          // request that earned this 401 is never sent twice. The rotation
          // still re-reads the memberships, so re-check the workspace.
          await revalidateWorkspaceOnce(api, refreshResult.accessToken);
          return result;
        }
        // Same re-check as after the proactive rotation, before the replay
        // can carry a workspace the new token no longer lists.
        await revalidateWorkspaceOnce(api, refreshResult.accessToken);
        if (session !== workspaceSession) return sessionEndedLocally();
        if (lostWorkspace(api, stampedTenant)) return notMemberLocally();
        result = await baseQuery(args, api, extraOptions);
        if (!result.error || result.error.status !== 401) {
          return result;
        }
        // Retry still returned 401 — fall through to the logout branch.
      } else if (refreshResult.retry) {
        // 503, a 409 that survived its retry, or no answer at all: the server
        // could not evaluate the session, which is not the same as the
        // session being over. Surface the original error and keep the token —
        // the next request will try again. Signing the user out here is the
        // behaviour ADR-0017's 503 exists to prevent. (There is no `raced`
        // arm to write: performRefresh retries a 409 once inside the lock and
        // converts a second one to `retry` before returning, so `raced` never
        // escapes it.)
        return result;
      }
      // A bare `{ ok: false }` — the refresh cookie itself was refused, which
      // IS the session's own death. Both arms above share this exit: drop the
      // stale access token before redirecting.
      api.dispatch(clearAccessToken());
    }

    // If session endpoint returns 401, redirect to login immediately
    if (isSessionEndpoint && navigateToLogin) {
      console.log('🔐 Session endpoint returned 401 - redirecting to login');
      navigateToLogin(currentPath());
      return result; // Return early to avoid showing toast
    }

    // A sign-in route (password, MFA or passkey at login, register…)
    // answers 401 as its verdict on what the user typed, with no session to
    // lose: the form that sent it shows the message. Treating it as an
    // expired session toasted "Session expired" over "Invalid email or
    // password" and sent the user back to /login after a mistyped MFA code,
    // throwing away a challenge the backend still held open.
    if (isAuthEndpoint(requestUrl)) {
      return result;
    }

    // Don't show error toast for auth failures during normal auth checks
    if (!isAuthCheck) {
      toast.error(i18n.t('auth.errors.sessionExpired'), {
        toastId: 'auth-expired',
        autoClose: 5000
      });
      if (navigateToLogin) {
        navigateToLogin(currentPath());
      }
    }
  }

  // 403 tenant.not_member: the X-Tenant-ID we sent is not among the tenants
  // of the token. Re-check the workspace (once per token, so no loop); a
  // chosen impersonation is not ours to correct here.
  if (
    result.error?.status === 403 &&
    (result.error as { data?: { code?: string } }).data?.code ===
      TENANT_NOT_MEMBER &&
    stampedTenant &&
    stampedTenant !== (api.getState() as RootState).tenant?.impersonatedTenantId
  ) {
    await revalidateWorkspaceOnce(
      api,
      (api.getState() as RootState).auth?.accessToken
    );
  }

  if (result.error) {
    result = { ...result, error: localizeGateRefusal(result.error) };
  }

  // Skip toast for other 4xx client errors (except 401 which is handled above)
  if (
    result.error &&
    Number(result.error.status) >= 400 &&
    Number(result.error.status) < 500
  ) {
    // Don't show toasts for client errors (400-499) - these should be handled by the UI
    // This includes 400 Bad Request, 403 Forbidden, 404 Not Found, etc.
    // Note: 401 is already handled above with specific logic
    return result;
  }

  // Handle server errors with user-friendly messages
  if (
    result.error &&
    Number(result.error.status) >= 500 &&
    !extraOptions?.suppressErrorToast
  ) {
    toast.error('Server error. Please try again later.', {
      toastId: 'server-error',
      autoClose: 5000
    });
  }

  return result;
};

// Main API slice that other API slices will extend
export const baseApi = createApi({
  reducerPath: 'api',
  baseQuery: baseQueryWithRetry,
  // Global tag types for cache invalidation
  tagTypes: [
    'User',
    'UserPreferences',
    'Auth',
    'Navigation',
    'Dashboard',
    'Analytics',
    'Sales',
    'Orders',
    'Projects',
    'Tasks',
    'Events',
    'Chat',
    'Email',
    'Kanban',
    'SupportTicket',
    'Weather',
    'Storage',

    // Admin module management tags
    'Module',
    'ModuleHealth',
    // Service accounts — platform-level admin (ADR-0014 client-credentials)
    'ServiceAccount',
    // First-install onboarding
    'Setup',
    // MFA factors + backup codes
    'MFA',
    // Self-service security center
    'SelfAuthMethods',
    'Sessions',
    'TrustedDevices',
    // PIN sign-in (own and admin views)
    'Pin',
    // Tenant + authz tags
    'Org',
    'Membership',
    'Role',
    'Binding',
    'Permission',
    'EffectivePermissions',
    // Platform-admin tenant management
    'AdminOrg',
    'OrgInvite',
    // Observability — ADR-0005 Phase F runtime log-level mutation
    'LogLevels',
    // Navigation admin — full unfiltered tree + per-parent ordering
    // overrides surfaced at /admin/modules/navigation.
    'NavigationAdmin',
    // OAuth provider availability — the live list /v1/auth/{tier}/providers
    // returns for the unauthenticated login page. Invalidated implicitly by
    // RTK Query's 30s default cache + manual invalidation when the
    // /admin/modules/auth admin tab saves the OAuth Providers toggles.
    'OAuthProviders',
    // Compliance — audit trail + GDPR DSR (ADR-0009)
    'AuditEvent',
    'ErasureRequest',
    'LegalHold',
    'DSRExport',
    'CompliancePolicy',
    'CompliancePolicyAssignment',
    'ComplianceChangeRequest',
    // LLM — core llm module (ADR-0022)
    'LLMCredential',
    'LLMModel',
    'LLMMyModels',
    'LLMUsage',
    'LLMBudget',
    'LLMAccount',
    // Retrieval — core retrieval module admin surface (ADR-0023)
    'RetrievalCorpora',
    'RetrievalTenantIndexing',
    'RetrievalSearchLog',
    // Jobs — core jobs module admin surface (job list + run history)
    'Jobs',
    'JobRuns'
  ],
  // Keep cache for 5 minutes by default
  keepUnusedDataFor: 300,
  endpoints: () => ({})
});

// Export hooks and utilities
export const {
  util: { getRunningQueriesThunk, getRunningMutationsThunk, invalidateTags }
} = baseApi;

// Helper function to invalidate multiple tags
export const invalidateApiTags = (
  tags: Array<
    | 'User'
    | 'Auth'
    | 'Navigation'
    | 'Dashboard'
    | 'Analytics'
    | 'Sales'
    | 'Orders'
    | 'Projects'
    | 'Tasks'
    | 'Events'
    | 'Chat'
    | 'Email'
    | 'Kanban'
    | 'SupportTicket'
    | 'Weather'
    | 'Storage'
  >
) => {
  return baseApi.util.invalidateTags(tags);
};

// Every cache tag except Auth and Setup. Used by the tenant-impersonation
// switcher + banner to purge per-tenant cached data without blowing away
// the session (Auth) or first-install (Setup) entries. Nuking the session
// cache via baseApi.util.resetApiState() causes a render where sessionData
// is undefined and ProtectedRoute bounces the user to /login before the
// session query has a chance to refetch — see the bug fixed alongside this
// constant.
export const TENANT_SCOPED_TAGS = [
  'User',
  'Navigation',
  'Dashboard',
  'Analytics',
  'Sales',
  'Orders',
  'Projects',
  'Tasks',
  'Events',
  'Chat',
  'Email',
  'Kanban',
  'SupportTicket',
  'Weather',
  'Storage',
  'Module',
  'ModuleHealth',
  'Org',
  'Membership',
  'Role',
  'Binding',
  'Permission',
  'EffectivePermissions',
  'AdminOrg',
  'OrgInvite',
  // llm: every slice is the active org's (credentials, models, grants,
  // usage, budget, linked ChatGPT accounts) and none carries the org in its
  // cache key.
  'LLMCredential',
  'LLMModel',
  'LLMMyModels',
  'LLMUsage',
  'LLMBudget',
  'LLMAccount',
  // retrieval: the tenant's indexing progress and audited searches. The
  // corpus report ('RetrievalCorpora') is installation-wide, so it is not here.
  'RetrievalTenantIndexing',
  'RetrievalSearchLog'
] as const;

// Addon-owned tenant-scoped tags. An addon declares its RTK Query tags in its
// OWN slice (via `baseApi.enhanceEndpoints`) and registers them here so the
// tenant switcher invalidates them on tenant change WITHOUT editing this shared
// file per addon (the addon self-registration seam). Registration fires when
// the addon's slice module is imported. The core-only base registers nothing;
// a fork's slices populate this at import time.
const addonTenantScopedTags = new Set<string>();

export const registerTenantScopedTags = (tags: readonly string[]): void => {
  for (const t of tags) addonTenantScopedTags.add(t);
};

// The exact argument type `baseApi.util.invalidateTags` expects. Addon tags are
// intentionally NOT in baseApi's static TagType union (they live on each addon's
// enhanced api), so we assert the runtime-safe shape here once — RTK ignores
// unknown tags at runtime, and this keeps every call site clean and typed.
type InvalidateArg = Parameters<typeof baseApi.util.invalidateTags>[0];

export const getTenantScopedTags = (): InvalidateArg =>
  [...TENANT_SCOPED_TAGS, ...addonTenantScopedTags] as unknown as InvalidateArg;

export default baseApi;
