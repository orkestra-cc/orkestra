import { describe, it, expect, beforeEach } from 'vitest';
import { act, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { setUserFromApiResponse, setAccessToken } from 'store/slices/authSlice';
import tenantReducer, {
  setCurrentOrg,
  startImpersonation,
  stopImpersonation,
  selectTenantPermissionsResolved
} from 'store/slices/tenantSlice';
import { baseApi, getTenantScopedTags } from 'store/api/baseApi';
import type { RootState } from 'store/index';
import { useTenantBootstrap } from './useTenantBootstrap';

const STORAGE_KEY = 'orkestra.currentOrgId';
const IMPERSONATION_KEY = 'orkestra.impersonatedTenant';

// Side-effect-only hook — mount it through a probe component (same
// pattern as useLanguageSync.test.tsx).
const Probe = () => {
  useTenantBootstrap();
  return null;
};

// Auth state as it looks on a fresh page load: the session check is in
// flight, so we are not authenticated *yet* — but not logged out either.
const loadingAuth = {
  user: null,
  isAuthenticated: false,
  isLoading: true,
  error: null,
  sessionExpiry: null,
  permissions: [],
  preferences: {
    theme: 'light' as const,
    language: 'en',
    notifications: true
  },
  _isLoggingOut: false,
  accessToken: null,
  tokenExpiry: null
};

const user = {
  id: 'u1',
  email: 'a@b.test',
  username: 'a',
  fullName: 'A',
  role: 'administrator',
  isActive: true,
  emailVerified: true,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z'
};

// Two memberships: the fallback pick (first owned org) is org-a, so a
// restore that actually honours the stored selection must land on org-b.
const memberships = [
  {
    tenantId: 'org-a',
    name: 'Default',
    slug: 'default',
    plan: 'free',
    kind: 'internal',
    roles: ['org_owner'],
    isOwner: true
  },
  {
    tenantId: 'org-b',
    name: 'Second',
    slug: 'second',
    plan: 'free',
    kind: 'internal',
    roles: ['org_owner'],
    isOwner: false
  }
];

const stubTenantEndpoints = () => {
  server.use(
    http.get('*/v1/tenants', () => HttpResponse.json({ memberships })),
    http.get('*/v1/tenants/:id/authz/me', ({ params }) =>
      // Deliberately constant payload: a refetch must produce a response
      // deep-equal to the cached one so structural sharing kicks in.
      HttpResponse.json({
        tenantId: params.id,
        permissions: ['*'],
        systemRole: 'super_admin'
      })
    ),
    http.get('*/v1/tenants/:id', ({ params }) =>
      HttpResponse.json({ id: params.id, features: [] })
    )
  );
};

beforeEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('useTenantBootstrap', () => {
  it('keeps the stored workspace while the session check is still in flight', () => {
    window.localStorage.setItem(STORAGE_KEY, 'org-b');
    window.sessionStorage.setItem(
      IMPERSONATION_KEY,
      JSON.stringify({ tenantId: 't-x', tenantName: 'X' })
    );

    renderWithProviders(<Probe />, { preloadedState: { auth: loadingAuth } });

    // isAuthenticated=false + isLoading=true means "not known yet", not
    // "logged out" — the stored selection must survive the boot window.
    expect(window.localStorage.getItem(STORAGE_KEY)).toBe('org-b');
    expect(window.sessionStorage.getItem(IMPERSONATION_KEY)).not.toBeNull();
  });

  it('clears tenant state once the auth check concludes unauthenticated', () => {
    window.localStorage.setItem(STORAGE_KEY, 'org-b');

    renderWithProviders(<Probe />, {
      preloadedState: { auth: { ...loadingAuth, isLoading: false } }
    });

    expect(window.localStorage.getItem(STORAGE_KEY)).toBeNull();
  });

  it('restores the stored workspace after the session check completes', async () => {
    stubTenantEndpoints();
    window.localStorage.setItem(STORAGE_KEY, 'org-b');

    // Mount during the in-flight window (the real refresh sequence), then
    // let the session check conclude authenticated.
    const { store } = renderWithProviders(<Probe />, {
      preloadedState: { auth: loadingAuth }
    });
    act(() => {
      store.dispatch(setUserFromApiResponse(user));
      store.dispatch(setAccessToken({ accessToken: 'tok', expiresIn: 900 }));
    });

    await waitFor(() =>
      expect(store.getState().tenant.currentOrgId).toBe('org-b')
    );
    expect(window.localStorage.getItem(STORAGE_KEY)).toBe('org-b');
  });

  // Both bootstrap queries take the org id in the PATH, and the backend's
  // assertTenantScope (tenant/handlers/handler.go, authz/handlers/handler.go)
  // 404s unless that path id equals the tenant the auth middleware resolved
  // for the request. The middleware resolves it from X-Tenant-ID, and
  // baseApi only stamps that header from a membership-VALIDATED
  // `currentOrgId` — deliberately null until GET /v1/tenants lands.
  //
  // Firing these two off an optimistic localStorage hint therefore sends a
  // path id the header cannot yet vouch for: the backend falls back to the
  // token's acting tenant (the platform default), that differs from the
  // operator's selected workspace, and both requests 404. Nothing retries
  // them — the RTK Query cache key is the org id, which does not change when
  // currentOrgId later settles on the same value, and the header is not part
  // of the key — so tenant.permissions and tenant.features stay empty for the
  // whole session. On this fork that silently hid the assistant launcher and
  // the workspace switcher from every non-super_admin operator (super_admins
  // are masked by the client-side '*' merge in useAuthRTK).
  it('never sends a bootstrap request the tenant header cannot vouch for', async () => {
    const scopedCalls: Array<{ path: string; tenant: string | null }> = [];
    server.use(
      http.get('*/v1/tenants', () => HttpResponse.json({ memberships })),
      http.get('*/v1/tenants/:id/authz/me', ({ request, params }) => {
        scopedCalls.push({
          path: `authz/me:${params.id}`,
          tenant: request.headers.get('X-Tenant-ID')
        });
        return HttpResponse.json({
          tenantId: params.id,
          permissions: ['*'],
          systemRole: 'super_admin'
        });
      }),
      http.get('*/v1/tenants/:id', ({ request, params }) => {
        scopedCalls.push({
          path: `org:${params.id}`,
          tenant: request.headers.get('X-Tenant-ID')
        });
        return HttpResponse.json({ id: params.id, features: [] });
      })
    );
    window.localStorage.setItem(STORAGE_KEY, 'org-b');

    const { store } = renderWithProviders(<Probe />, {
      preloadedState: {
        auth: {
          ...loadingAuth,
          user,
          isAuthenticated: true,
          isLoading: false,
          accessToken: 'tok'
        }
      }
    });

    await waitFor(() =>
      expect(store.getState().tenant.permissions).toEqual(['*'])
    );
    await waitFor(() => expect(scopedCalls.length).toBeGreaterThanOrEqual(2));

    // Every scoped call carried the header, and it named the same org as the
    // path — the only combination assertTenantScope answers with a 200.
    expect(scopedCalls.filter(c => c.tenant === null)).toEqual([]);
    expect(scopedCalls.every(c => c.path.endsWith(c.tenant as string))).toBe(
      true
    );
  });

  it('restores permissions after re-picking the current workspace', async () => {
    // The NineDotMenu pick sequence: stopImpersonation + setCurrentOrg +
    // invalidateTags. setCurrentOrg clears org-scoped permissions; the
    // invalidated authz/me refetch returns a payload deep-equal to the
    // cached one, so RTK Query's structural sharing keeps the same object
    // reference — the mirror effect must still re-dispatch it, otherwise
    // permissions stay empty forever and every hasPermission gate (e.g.
    // the NineDotMenu itself for single-membership admins) goes dark
    // until a full page reload.
    stubTenantEndpoints();
    window.localStorage.setItem(STORAGE_KEY, 'org-a');

    const { store } = renderWithProviders(<Probe />, {
      preloadedState: {
        auth: {
          ...loadingAuth,
          user,
          isAuthenticated: true,
          isLoading: false,
          accessToken: 'tok'
        }
      }
    });

    await waitFor(() =>
      expect(store.getState().tenant.permissions).toEqual(['*'])
    );

    act(() => {
      store.dispatch(stopImpersonation());
      store.dispatch(setCurrentOrg('org-a'));
      store.dispatch(baseApi.util.invalidateTags(getTenantScopedTags()));
    });

    await waitFor(() =>
      expect(store.getState().tenant.permissions).toEqual(['*'])
    );
  });

  // ProtectedRoute waits for selectTenantPermissionsResolved before it
  // refuses a page: a request that fails must still end the wait, or every
  // guarded page would spin forever.
  const resolved = (store: ReturnType<typeof renderWithProviders>['store']) =>
    selectTenantPermissionsResolved(store.getState() as unknown as RootState);
  const signIn = (store: ReturnType<typeof renderWithProviders>['store']) =>
    act(() => {
      store.dispatch(setUserFromApiResponse(user));
      store.dispatch(setAccessToken({ accessToken: 'tok', expiresIn: 900 }));
    });

  it('resolves the tenant permissions once authz/me answers', async () => {
    stubTenantEndpoints();
    const { store } = renderWithProviders(<Probe />, {
      preloadedState: { auth: loadingAuth }
    });
    expect(resolved(store)).toBe(false);
    signIn(store);
    await waitFor(() => expect(resolved(store)).toBe(true));
    expect(store.getState().tenant.permissions).toEqual(['*']);
  });

  it('resolves the tenant permissions when authz/me fails', async () => {
    stubTenantEndpoints();
    server.use(
      http.get('*/v1/tenants/:id/authz/me', () =>
        HttpResponse.json({ title: 'boom' }, { status: 500 })
      )
    );
    const { store } = renderWithProviders(<Probe />, {
      preloadedState: { auth: loadingAuth }
    });
    signIn(store);
    await waitFor(() => expect(resolved(store)).toBe(true));
    expect(store.getState().tenant.permissions).toEqual([]);
  });

  it('resolves the tenant permissions when the memberships fail', async () => {
    stubTenantEndpoints();
    server.use(
      http.get('*/v1/tenants', () =>
        HttpResponse.json({ title: 'boom' }, { status: 500 })
      )
    );
    const { store } = renderWithProviders(<Probe />, {
      preloadedState: { auth: loadingAuth }
    });
    signIn(store);
    await waitFor(() => expect(resolved(store)).toBe(true));
    expect(store.getState().tenant.currentOrgId).toBeNull();
  });

  // The backend answers {"memberships": null} — not [] — for an operator who
  // belongs to no org: that is an answer too, and must end the wait.
  it('resolves the tenant permissions for a user with no org (null list)', async () => {
    stubTenantEndpoints();
    server.use(
      http.get('*/v1/tenants', () => HttpResponse.json({ memberships: null }))
    );
    const { store } = renderWithProviders(<Probe />, {
      preloadedState: { auth: loadingAuth }
    });
    signIn(store);
    await waitFor(() => expect(resolved(store)).toBe(true));
    expect(store.getState().tenant.currentOrgId).toBeNull();
  });

  // During an impersonation baseApi sends the impersonated tenant in
  // X-Tenant-ID, and the backend resolves THAT tenant. The bootstrap must
  // ask authz/me (and the org) of the same tenant — asking the home one
  // 404s, and the console kept the home tenant's permissions and menu while
  // the banner said it was elsewhere. Leaving the impersonation brings the
  // home tenant's permissions back.
  describe('during an impersonation', () => {
    const permsByTenant: Record<string, string[]> = {
      'org-a': ['crm.person.read', 'system.tenants.admin'],
      't-x': ['system.tenants.admin']
    };
    const calls: Array<{ path: string; tenant: string | null }> = [];
    const stubPerTenant = (list: unknown = memberships) => {
      calls.length = 0;
      server.use(
        http.get('*/v1/tenants', () =>
          HttpResponse.json({ memberships: list })
        ),
        http.get('*/v1/tenants/:id/authz/me', ({ request, params }) => {
          calls.push({
            path: `authz/me:${params.id}`,
            tenant: request.headers.get('X-Tenant-ID')
          });
          return HttpResponse.json({
            tenantId: params.id,
            permissions: permsByTenant[params.id as string] ?? [],
            systemRole: 'administrator'
          });
        }),
        http.get('*/v1/tenants/:id', ({ request, params }) => {
          calls.push({
            path: `org:${params.id}`,
            tenant: request.headers.get('X-Tenant-ID')
          });
          return HttpResponse.json({ id: params.id, features: [] });
        })
      );
    };
    // A page reload during an impersonation: the slice rehydrates it from
    // sessionStorage when it is created, so the preloaded state carries it.
    const impersonating = {
      ...tenantReducer(undefined, { type: 'init' }),
      impersonatedTenantId: 't-x',
      impersonatedTenantName: 'X'
    };
    const signedIn = {
      auth: {
        ...loadingAuth,
        user,
        isAuthenticated: true,
        isLoading: false,
        accessToken: 'tok'
      }
    };

    it('asks the impersonated tenant and comes back home on exit', async () => {
      stubPerTenant();
      window.localStorage.setItem(STORAGE_KEY, 'org-a');
      const { store } = renderWithProviders(<Probe />, {
        preloadedState: signedIn
      });
      await waitFor(() =>
        expect(store.getState().tenant.permissions).toEqual(
          permsByTenant['org-a']
        )
      );

      act(() => {
        store.dispatch(
          startImpersonation({ tenantId: 't-x', tenantName: 'X' })
        );
        store.dispatch(baseApi.util.invalidateTags(getTenantScopedTags()));
      });
      await waitFor(() =>
        expect(store.getState().tenant.permissions).toEqual(
          permsByTenant['t-x']
        )
      );
      expect(resolved(store)).toBe(true);
      expect(calls).toContainEqual({ path: 'authz/me:t-x', tenant: 't-x' });
      expect(calls).toContainEqual({ path: 'org:t-x', tenant: 't-x' });

      act(() => {
        store.dispatch(stopImpersonation());
        store.dispatch(baseApi.util.invalidateTags(getTenantScopedTags()));
      });
      await waitFor(() =>
        expect(store.getState().tenant.permissions).toEqual(
          permsByTenant['org-a']
        )
      );
      expect(resolved(store)).toBe(true);
    });

    it('asks the impersonated tenant after a page reload', async () => {
      stubPerTenant();
      window.localStorage.setItem(STORAGE_KEY, 'org-a');
      const { store } = renderWithProviders(<Probe />, {
        preloadedState: { ...signedIn, tenant: impersonating }
      });
      await waitFor(() =>
        expect(store.getState().tenant.permissions).toEqual(
          permsByTenant['t-x']
        )
      );
      expect(resolved(store)).toBe(true);
      expect(calls.map(c => c.path)).not.toContain('authz/me:org-a');
    });

    it('gives an administrator with no memberships the impersonated permissions', async () => {
      stubPerTenant(null);
      const { store } = renderWithProviders(<Probe />, {
        preloadedState: { ...signedIn, tenant: impersonating }
      });
      await waitFor(() =>
        expect(store.getState().tenant.permissions).toEqual(
          permsByTenant['t-x']
        )
      );
      expect(resolved(store)).toBe(true);
      expect(store.getState().tenant.currentOrgId).toBeNull();
    });
  });
});
