import { createListenerMiddleware } from '@reduxjs/toolkit';
import { baseApi, endWorkspaceSession } from './api/baseApi';
import { authApi, type SessionResponse } from './api/authApi';
import {
  impersonationOwner,
  markImpersonationOwner,
  resetTenantState,
  startImpersonation,
  stopImpersonation
} from './slices/tenantSlice';
import { completeStepUp } from './stepUp';
import { completePasswordConfirm } from './passwordConfirm';
import { announceIdentity, tabIdentity, tokenSubject } from './sessionIdentity';

interface AuthView {
  auth?: {
    isAuthenticated?: boolean;
    signedOut?: boolean;
    user?: { id?: string } | null;
  };
}

const authOf = (state: unknown) => (state as AuthView).auth;

interface AuthState {
  accessToken?: string | null;
  tokenExpiry?: string | null;
  user?: SessionResponse['user'] | null;
}

/**
 * Whatever ends a session — the avatar menu's Logout, a refresh the server
 * refused (baseApi → navigateToLogin), a session check that finds no user —
 * or replaces its user with another one without passing through a sign-out
 * (a sign-in on /login over a live session), the next person in this tab
 * may be someone else. Nothing of the console of the user who left may reach
 * them. The model is in frontend-admin/AGENTS.md, "Session identity":
 *
 *  - the tenant state: the workspace they picked, their memberships and
 *    permissions, an impersonation, and the stored choices
 *    (`orkestra.currentOrgId`, `orkestra.impersonatedTenant`). Otherwise the
 *    next user's first requests carry X-Tenant-ID of a tenant that is not
 *    theirs, and the console "loses" it with a toast naming it;
 *  - the RTK Query cache, kept 300 s after a page unmounts: the tenant list,
 *    the effective permissions, the menu and page data fetched under the
 *    previous token would be served to the next user from cache;
 *  - the workspace re-check in flight and the requests it holds
 *    (baseApi's endWorkspaceSession): a late answer would put back the
 *    memberships of the user who left, and a held request would go out
 *    with the next user's bearer and the previous user's X-Tenant-ID;
 *  - the token rotation in flight (baseApi's endWorkspaceSession detaches
 *    it): its answer is the previous user's token, and a request of the
 *    next session that joined it would store it;
 *  - the flows bound to the session (baseApi's bindToSession): an upload
 *    whose PUT is still running is aborted, and its commit never goes out
 *    with the next user's bearer and the previous user's ids;
 *  - a step-up or password-confirm prompt still waiting: its modal leaves
 *    with the signed-in layout, and the next user's first step-up would
 *    join the old promise, which nothing resolves any more. It is closed
 *    as cancelled, so the requests it held are answered and dropped.
 *
 * It reacts to the auth slice, the single place every one of those paths
 * goes through, so a new path to a sign-out cannot forget it: the user it
 * was signed in as is no longer the one it is signed in as. A store that was
 * never signed in is left to the bootstrap (useTenantBootstrap).
 */
export const signOutCleanup = createListenerMiddleware();

signOutCleanup.startListening({
  predicate: (_action, current, previous) => {
    const before = authOf(previous);
    const after = authOf(current);
    if (before?.isAuthenticated !== true) return false;
    if (after?.isAuthenticated !== true) return true;
    // Still signed in, as someone else.
    const was = before.user?.id;
    const is = after.user?.id;
    return Boolean(was && is && was !== is);
  },
  effect: (_action, api) => {
    endWorkspaceSession();
    completeStepUp(false);
    completePasswordConfirm(false);
    api.dispatch(resetTenantState());
    // Replaced by B rather than signed out: the session query must not
    // render once with no data, which sends B to /login (see
    // TENANT_SCOPED_TAGS in baseApi.ts), nor refetch and rotate the cookie
    // the sign-in just set. Its entry is put back in the same tick: the
    // one the sign-in seeded when it names B, otherwise one made of what
    // the auth slice holds — the sign-in's seeding can land after this
    // listener (it runs in the mutation's lifecycle, the user is set
    // after its unwrap) — and only when the token there is B's own.
    const is = tabIdentity(api.getState());
    const seeded = authApi.endpoints.getSession.select()(
      api.getState() as never
    ).data;
    const auth = authOf(api.getState()) as AuthState | undefined;
    api.dispatch(baseApi.util.resetApiState());
    if (is === null) return;
    let entry: SessionResponse | null = null;
    if (seeded?.user?.id === is) {
      entry = seeded;
    } else if (
      auth?.accessToken &&
      auth.tokenExpiry &&
      auth.user &&
      tokenSubject(auth.accessToken) === is
    ) {
      entry = {
        accessToken: auth.accessToken,
        tokenType: 'Bearer',
        expiresIn: Math.max(
          1,
          Math.floor((new Date(auth.tokenExpiry).getTime() - Date.now()) / 1000)
        ),
        user: auth.user,
        success: true
      } as SessionResponse;
    }
    if (entry) {
      (api.dispatch as (action: unknown) => unknown)(
        authApi.util.upsertQueryData('getSession', undefined, entry)
      );
    }
  }
});

// A user is signed in in this tab (a sign-in, or the session check of a page
// load). Two things follow:
//  - the other tabs are told, so one still showing another user leaves it
//    (sessionIdentity.ts);
//  - an impersonation rehydrated from sessionStorage is kept only if it was
//    chosen by this user. sessionStorage outlives a reload, and a reload is
//    also how a tab picks up a user who signed in in another tab: without
//    the owner, the next user inherited the previous one's impersonation.
signOutCleanup.startListening({
  predicate: (_action, current, previous) => {
    const is = tabIdentity(current);
    return is !== null && is !== tabIdentity(previous);
  },
  effect: (_action, api) => {
    const is = tabIdentity(api.getState());
    if (is === null) return;
    announceIdentity(is);
    const tenant = (
      api.getState() as { tenant?: { impersonatedTenantId?: string | null } }
    ).tenant;
    if (tenant?.impersonatedTenantId && impersonationOwner() !== is) {
      api.dispatch(stopImpersonation());
    }
  }
});

// The user's own Logout: the other tabs leave too. When the Logout left the
// cookie to someone who signed in since (it went out without cookies,
// baseApi's sendLogout), it names who signed out and only that user's tabs
// leave: the other user's session is intact. Any other Logout cleared the
// cookie, whoever it belonged to, and every tab with a user leaves. A
// session that merely ended here (a refused rotation, another tab's user)
// is not announced — the tab that ended it is not the one that decides.
signOutCleanup.startListening({
  predicate: (_action, current, previous) =>
    authOf(previous)?.isAuthenticated === true &&
    authOf(current)?.isAuthenticated !== true &&
    authOf(current)?.signedOut === true,
  effect: (action, api) => {
    const ownSessionOnly =
      (action as { payload?: { ownSessionOnly?: boolean } }).payload
        ?.ownSessionOnly === true;
    announceIdentity(
      null,
      ownSessionOnly ? tabIdentity(api.getOriginalState()) : null
    );
  }
});

// Who chose the impersonation, stored next to it (see above).
signOutCleanup.startListening({
  actionCreator: startImpersonation,
  effect: (_action, api) => {
    const is = tabIdentity(api.getState());
    if (is !== null) markImpersonationOwner(is);
  }
});
