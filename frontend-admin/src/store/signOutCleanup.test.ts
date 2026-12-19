import { describe, it, expect, beforeEach } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { authApi } from 'store/api/authApi';
import { logout, setUserFromApiResponse } from 'store/slices/authSlice';
import { requestStepUp, subscribeStepUp } from 'store/stepUp';
import {
  requestPasswordConfirm,
  subscribePasswordConfirm
} from 'store/passwordConfirm';
import type { Membership } from 'store/slices/tenantSlice';

// User A signs out — from the avatar menu, or because the session died — and
// user B signs in in the same tab. Nothing of A's console may reach B: not
// the workspace A picked (in memory, in localStorage, nor an impersonation
// in sessionStorage), not A's memberships, not the RTK Query cache filled
// under A's token (A's tenant list, permissions, menu and page data would
// otherwise be served to B from cache).

const X = 'tenant-of-a';
const memberOfX: Membership = {
  tenantId: X,
  name: 'Alpha of A',
  slug: 'alpha',
  plan: 'free',
  kind: 'internal',
  roles: ['org_owner'],
  isOwner: true
};

const signedInStore = () => {
  window.localStorage.setItem('orkestra.currentOrgId', X);
  window.sessionStorage.setItem(
    'orkestra.impersonatedTenant',
    JSON.stringify({ tenantId: 'tenant-t', tenantName: 'Tango' })
  );
  return setupStore({
    auth: {
      user: { id: 'user-a', isActive: true } as never,
      isAuthenticated: true,
      isLoading: false,
      error: null,
      sessionExpiry: null,
      permissions: [],
      preferences: { theme: 'light', language: 'en', notifications: true },
      _isLoggingOut: false,
      accessToken: 'token-of-a',
      tokenExpiry: new Date(Date.now() + 600_000).toISOString(),
      signedOut: false
    },
    tenant: {
      memberships: [memberOfX],
      currentOrgId: X,
      permissions: ['crm.contact.read'],
      features: ['crm'],
      systemRole: 'operator',
      membershipsLoaded: true,
      permissionsOrgId: X,
      loading: false,
      error: null,
      impersonatedTenantId: 'tenant-t',
      impersonatedTenantName: 'Tango'
    }
  } as never);
};

const expectNothingOfA = (store: ReturnType<typeof setupStore>) => {
  const { tenant } = store.getState();
  expect(tenant.memberships).toEqual([]);
  expect(tenant.membershipsLoaded).toBe(false);
  expect(tenant.currentOrgId).toBeNull();
  expect(tenant.permissions).toEqual([]);
  expect(tenant.permissionsOrgId).toBeNull();
  expect(tenant.impersonatedTenantId).toBeNull();
  expect(window.localStorage.getItem('orkestra.currentOrgId')).toBeNull();
  expect(
    window.sessionStorage.getItem('orkestra.impersonatedTenant')
  ).toBeNull();
  expect(store.getState().api.queries).toEqual({});
};

describe('sign-out cleanup', () => {
  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
  });

  const cacheSomethingOfA = async (store: ReturnType<typeof setupStore>) => {
    await store.dispatch(
      authApi.util.upsertQueryData('getCurrentUser', undefined, {
        id: 'user-a'
      } as never)
    );
    expect(Object.keys(store.getState().api.queries)).not.toHaveLength(0);
  };

  it('a session that ends (navigateToLogin → logout) drops the workspace and the cache', async () => {
    const store = signedInStore();
    await cacheSomethingOfA(store);

    store.dispatch(logout());

    expectNothingOfA(store);
    // Not an explicit sign-out: the return path survives.
    expect(store.getState().auth.signedOut).toBe(false);
  });

  it('a session check that finds no user drops the workspace and the cache', async () => {
    const store = signedInStore();
    await cacheSomethingOfA(store);

    store.dispatch(setUserFromApiResponse(null));

    expectNothingOfA(store);
  });

  it('the explicit logout signs out at once and marks it as explicit', async () => {
    server.use(
      http.post('*/v1/auth/operator/logout', () =>
        HttpResponse.json({ success: true })
      ),
      http.get('*/v1/auth/session', () =>
        HttpResponse.json({ authenticated: false })
      )
    );
    const store = signedInStore();

    await store.dispatch(authApi.endpoints.logout.initiate()).unwrap();

    expect(store.getState().auth.isAuthenticated).toBe(false);
    expect(store.getState().auth.signedOut).toBe(true);
    // The token of the user who left goes with them.
    expect(store.getState().auth.accessToken).toBeNull();
    expect(store.getState().auth.tokenExpiry).toBeNull();
    const { tenant } = store.getState();
    expect(tenant.currentOrgId).toBeNull();
    expect(tenant.memberships).toEqual([]);
    expect(window.localStorage.getItem('orkestra.currentOrgId')).toBeNull();
  });

  it('the next sign-in clears the explicit mark', () => {
    const store = signedInStore();
    store.dispatch(logout({ explicit: true }));
    expect(store.getState().auth.signedOut).toBe(true);

    store.dispatch(
      setUserFromApiResponse({ id: 'user-b', isActive: true } as never)
    );

    expect(store.getState().auth.signedOut).toBe(false);
  });

  it('a store that was never signed in is left alone', () => {
    window.localStorage.setItem('orkestra.currentOrgId', X);
    const store = setupStore();

    store.dispatch(setUserFromApiResponse(null));

    // The bootstrap reset (useTenantBootstrap) owns this case; the
    // listener reacts only to a signed-in → signed-out transition.
    expect(window.localStorage.getItem('orkestra.currentOrgId')).toBe(X);
  });

  // The step-up and password-confirm modals live in the signed-in layout,
  // which leaves at the sign-out. A prompt still waiting would otherwise
  // stay pending: the next user's first step-up would join it, and nothing
  // would open the modal or answer them.
  it('closes a step-up or password-confirm prompt that is still waiting, so the next user gets their own', async () => {
    const store = signedInStore();
    const stepUpOpen: boolean[] = [];
    const confirmOpen: boolean[] = [];
    const stopStepUp = subscribeStepUp(open => stepUpOpen.push(open));
    const stopConfirm = subscribePasswordConfirm(open =>
      confirmOpen.push(open)
    );
    const heldStepUp = requestStepUp();
    const heldConfirm = requestPasswordConfirm();

    store.dispatch(logout({ explicit: true }));

    await expect(heldStepUp).resolves.toBe(false);
    await expect(heldConfirm).resolves.toBe(false);
    const nextStepUp = requestStepUp();
    const nextConfirm = requestPasswordConfirm();
    expect(nextStepUp).not.toBe(heldStepUp);
    expect(nextConfirm).not.toBe(heldConfirm);
    expect(stepUpOpen).toEqual([true, false, true]);
    expect(confirmOpen).toEqual([true, false, true]);
    stopStepUp();
    stopConfirm();
  });
});
