import { logout } from './slices/authSlice';
import { DEFAULT_POST_LOGIN } from 'utils/returnTo';

/**
 * Who the console of this tab belongs to, and what happens when that changes
 * somewhere this tab did not see. The model is in frontend-admin/AGENTS.md,
 * "Session identity".
 *
 * Every tab of the browser shares one refresh cookie, so the cookie jar
 * changes user whenever any tab signs out and someone signs in. A tab that
 * keeps running still holds the previous user's page, cache and workspace,
 * and its next rotation returns the token of the user who signed in since:
 * it then shows A's data while sending B's bearer. Two signals tell a
 * tab that its user is gone:
 *
 *  - the token a rotation returns names another user (`sub` ≠ the user this
 *    tab signed in as). Always available, but only at the next rotation;
 *  - another tab announces the user it signed in as, or an explicit
 *    sign-out, on a BroadcastChannel. Immediate, where the channel exists.
 *
 * Either way the tab ends its session locally, without announcing it (it is
 * not this tab's sign-out), and reloads on the dashboard: the reload drops
 * every bit of in-memory state, the forms and uploads of the user who left
 * included, and boots as whoever the cookie now names (or the login page).
 */

const CHANNEL_NAME = 'orkestra:session-identity';

// `userId` is the user the tab signed in as, null for an explicit sign-out;
// `signedOut` names who signed out. A message without it (an older bundle
// still open) is read as before: every tab with a user leaves.
type IdentityMessage = { userId: string | null; signedOut?: string };

interface AuthView {
  auth?: { isAuthenticated?: boolean; user?: { id?: string } | null };
}

/** The user this tab's console belongs to, or null when nobody is in. */
export const tabIdentity = (state: unknown): string | null => {
  const auth = (state as AuthView).auth;
  if (!auth?.isAuthenticated) return null;
  return auth.user?.id || null;
};

/**
 * The `sub` of an access token, read without verifying it: the backend
 * verifies every token it receives, and this only compares two user ids
 * the console already holds. Null when the token is not a JWT.
 */
export const tokenSubject = (token: string): string | null => {
  const payload = token.split('.')[1];
  if (!payload) return null;
  try {
    const json = atob(
      payload
        .replace(/-/g, '+')
        .replace(/_/g, '/')
        .padEnd(Math.ceil(payload.length / 4) * 4, '=')
    );
    const sub = (JSON.parse(json) as { sub?: unknown }).sub;
    return typeof sub === 'string' && sub ? sub : null;
  } catch {
    return null;
  }
};

/**
 * A rotated token that belongs to someone else than the user of this tab.
 * Unknown on either side (no user loaded yet, a token that is not a JWT)
 * is not a mismatch: nothing says the user changed.
 */
export const isAnotherUsersToken = (state: unknown, token: string): boolean => {
  const mine = tabIdentity(state);
  const theirs = tokenSubject(token);
  return mine !== null && theirs !== null && mine !== theirs;
};

const reloadOnDashboard = () => {
  window.location.replace(DEFAULT_POST_LOGIN);
};
let onForeignSession: () => void = reloadOnDashboard;

// TEST-ONLY: no argument restores the reload.
export function __setForeignSessionHandlerForTests(
  handler: () => void = reloadOnDashboard
): void {
  onForeignSession = handler;
}

/**
 * The user of this tab is gone: end the session here (the sign-out cleanup
 * runs on it) without announcing it, then reload.
 */
export const leaveForeignSession = (dispatch: (action: unknown) => unknown) => {
  // The sign-out cleanup drops the stored workspace, which is shared by
  // every tab: here it is the choice of the user who is in now, not ours.
  const workspace = readSharedWorkspace();
  dispatch(logout());
  restoreSharedWorkspace(workspace);
  onForeignSession();
};

const WORKSPACE_KEY = 'orkestra.currentOrgId';
const readSharedWorkspace = (): string | null => {
  try {
    return window.localStorage.getItem(WORKSPACE_KEY);
  } catch {
    return null;
  }
};
const restoreSharedWorkspace = (value: string | null) => {
  if (value === null) return;
  try {
    window.localStorage.setItem(WORKSPACE_KEY, value);
  } catch {
    // Storage unavailable: nothing was lost either.
  }
};

let channel: BroadcastChannel | null = null;

/**
 * Tell the other tabs who this tab signed in as, or (null) that `signedOut`
 * signed out.
 */
export const announceIdentity = (
  userId: string | null,
  signedOut?: string | null
): void => {
  const message: IdentityMessage = signedOut
    ? { userId, signedOut }
    : { userId };
  try {
    channel?.postMessage(message);
  } catch {
    // A closed channel has nobody to tell.
  }
};

interface WatchedStore {
  getState: () => unknown;
  dispatch: (action: unknown) => unknown;
}

/**
 * Listen to the other tabs. Called once for the application store; a store
 * that is not watched (most tests) announces nothing either. Returns the
 * function that stops it.
 */
export const watchIdentityAcrossTabs = (store: WatchedStore): (() => void) => {
  const Channel = globalThis.BroadcastChannel;
  if (typeof Channel !== 'function') return () => {};
  const own = new Channel(CHANNEL_NAME);
  // Node (the test runner) keeps the process alive for an open channel.
  (own as unknown as { unref?: () => void }).unref?.();
  own.onmessage = (event: MessageEvent<IdentityMessage>) => {
    const theirs = event.data?.userId ?? null;
    const left = event.data?.signedOut ?? null;
    const mine = tabIdentity(store.getState());
    // A tab nobody is signed in to has nothing to lose; the same user
    // signing in elsewhere changes nothing here.
    if (mine === null || mine === theirs) return;
    // Another user's sign-out: this tab's session, and the cookie, are not
    // the ones that ended (a Logout of A that found B's cookie leaves it to
    // B, baseApi's sendLogout). Reloading would only lose B's unsaved work.
    if (theirs === null && left !== null && left !== mine) return;
    leaveForeignSession(store.dispatch);
  };
  channel = own;
  return () => {
    if (channel === own) channel = null;
    own.close();
  };
};
