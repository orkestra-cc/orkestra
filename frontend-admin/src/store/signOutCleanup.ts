import { createListenerMiddleware } from '@reduxjs/toolkit';
import { baseApi, endWorkspaceSession } from './api/baseApi';
import { resetTenantState } from './slices/tenantSlice';
import { completeStepUp } from './stepUp';
import { completePasswordConfirm } from './passwordConfirm';

/**
 * Whatever ends a session — the avatar menu's Logout, a refresh the server
 * refused (baseApi → navigateToLogin), a session check that finds no user —
 * the next person to sign in in this tab may be someone else. Nothing of the
 * console of the user who left may reach them:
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
 *  - a step-up or password-confirm prompt still waiting: its modal leaves
 *    with the signed-in layout, and the next user's first step-up would
 *    join the old promise, which nothing resolves any more. It is closed
 *    as cancelled, so the requests it held are answered and dropped.
 *
 * It reacts to the transition signed in → signed out of the auth slice, the
 * single place every one of those paths goes through, so a new path to a
 * sign-out cannot forget it. A store that was never signed in is left to the
 * bootstrap (useTenantBootstrap).
 */
export const signOutCleanup = createListenerMiddleware();

signOutCleanup.startListening({
  predicate: (_action, current, previous) => {
    const before = (previous as { auth?: { isAuthenticated?: boolean } }).auth;
    const after = (current as { auth?: { isAuthenticated?: boolean } }).auth;
    return before?.isAuthenticated === true && after?.isAuthenticated !== true;
  },
  effect: (_action, api) => {
    endWorkspaceSession();
    completeStepUp(false);
    completePasswordConfirm(false);
    api.dispatch(resetTenantState());
    api.dispatch(baseApi.util.resetApiState());
  }
});
