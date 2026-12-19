import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { authApi } from 'store/api/authApi';
import { baseApi, bindToSession } from 'store/api/baseApi';
import { setupApi } from 'store/api/setupApi';
import { logout, setUserFromApiResponse } from 'store/slices/authSlice';
import { startImpersonation } from 'store/slices/tenantSlice';
import type { Membership } from 'store/slices/tenantSlice';
import {
  __setForeignSessionHandlerForTests,
  tokenSubject,
  watchIdentityAcrossTabs
} from './sessionIdentity';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// The session-identity model (frontend-admin/AGENTS.md, "Session identity"):
// the console of a tab belongs to the user it signed in as. User A leaves —
// in this tab or another one — and user B signs in, in the same browser:
// nothing of A may reach B, and nothing B does may go out as A (or the other
// way round).

const A = 'user-a';
const B = 'user-b';
const CHANNEL = 'orkestra:session-identity';

const b64url = (s: string) =>
  btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const jwtOf = (sub: string) =>
  `${b64url('{"alg":"RS256"}')}.${b64url(JSON.stringify({ sub, exp: 1 }))}.sig`;

const user = (id: string) =>
  ({ id, email: `${id}@example.com`, isActive: true }) as never;

const memberOfX: Membership = {
  tenantId: 'tenant-of-a',
  name: 'Alpha of A',
  slug: 'alpha',
  plan: 'free',
  kind: 'internal',
  roles: ['org_owner'],
  isOwner: true
};

const inMs = (ms: number) => new Date(Date.now() + ms).toISOString();

const storeOf = async (
  id: string,
  { tokenExpiry = inMs(600_000), impersonating = false } = {}
) => {
  const store = setupStore({
    auth: {
      user: user(id),
      isAuthenticated: true,
      isLoading: false,
      error: null,
      sessionExpiry: null,
      permissions: [],
      preferences: { theme: 'light', language: 'en', notifications: true },
      _isLoggingOut: false,
      accessToken: jwtOf(id),
      tokenExpiry,
      signedOut: false
    },
    tenant: {
      memberships: [memberOfX],
      currentOrgId: memberOfX.tenantId,
      permissions: ['crm.contact.read'],
      features: ['crm'],
      systemRole: 'operator',
      membershipsLoaded: true,
      permissionsOrgId: memberOfX.tenantId,
      loading: false,
      error: null,
      impersonatedTenantId: impersonating ? 'tenant-t' : null,
      impersonatedTenantName: impersonating ? 'Tango' : null
    }
  } as never);
  await store.dispatch(
    setupApi.util.upsertQueryData('getSetupStatus', undefined, {
      setupCompleted: true,
      phase: 'complete',
      smtpConfigured: true
    })
  );
  return store;
};

const probeApi = baseApi.injectEndpoints({
  endpoints: builder => ({
    identityProbe: builder.query<unknown, string>({
      query: url => ({ url, method: 'GET' })
    }),
    identityWriteProbe: builder.mutation<unknown, string>({
      query: url => ({ url, method: 'POST' })
    })
  }),
  overrideExisting: true
});

const flush = () => new Promise(resolve => setTimeout(resolve, 0));

describe('session identity', () => {
  let foreign: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    foreign = vi.fn();
    __setForeignSessionHandlerForTests(foreign as () => void);
  });

  afterEach(async () => {
    __setForeignSessionHandlerForTests();
    Reflect.deleteProperty(navigator, 'locks');
    await flush();
  });

  it('reads the subject of an access token, and nothing from what is not one', () => {
    expect(tokenSubject(jwtOf(A))).toBe(A);
    expect(tokenSubject('seed-access-token')).toBeNull();
    expect(tokenSubject('a.%%%.c')).toBeNull();
  });

  describe('B2 — a sign-in over a live session in the same tab', () => {
    it('drops the workspace, the impersonation and the cache of the user who was in', async () => {
      window.sessionStorage.setItem(
        'orkestra.impersonatedTenant',
        JSON.stringify({ tenantId: 'tenant-t', tenantName: 'Tango', userId: A })
      );
      window.localStorage.setItem('orkestra.currentOrgId', 'tenant-of-a');
      const store = await storeOf(A, { impersonating: true });
      await store.dispatch(
        authApi.util.upsertQueryData('getCurrentUser', undefined, user(A))
      );

      // /login of the avatar menu, and B signs in: the auth slice goes from
      // A to B without passing through "signed out".
      store.dispatch(setUserFromApiResponse(user(B)));

      const { tenant, api } = store.getState();
      expect(tenant.impersonatedTenantId).toBeNull();
      expect(tenant.memberships).toEqual([]);
      expect(tenant.currentOrgId).toBeNull();
      expect(
        window.sessionStorage.getItem('orkestra.impersonatedTenant')
      ).toBeNull();
      expect(window.localStorage.getItem('orkestra.currentOrgId')).toBeNull();
      expect(api.queries.getCurrentUser).toBeUndefined();
    });

    it('a request of A held across the switch does not go out with B', async () => {
      const store = await storeOf(A);
      const session = bindToSession();
      store.dispatch(setUserFromApiResponse(user(B)));
      expect(session.ended()).toBe(true);
      expect(session.signal.aborted).toBe(true);
    });

    it('signing in again as the same user changes nothing', async () => {
      const store = await storeOf(A, { impersonating: true });
      const session = bindToSession();
      store.dispatch(setUserFromApiResponse(user(A)));
      expect(store.getState().tenant.impersonatedTenantId).toBe('tenant-t');
      expect(session.ended()).toBe(false);
    });
  });

  describe('an impersonation rehydrated from sessionStorage after a reload', () => {
    const freshStoreWithStoredImpersonation = (owner?: string) => {
      window.sessionStorage.setItem(
        'orkestra.impersonatedTenant',
        JSON.stringify({
          tenantId: 'tenant-t',
          tenantName: 'Tango',
          ...(owner ? { userId: owner } : {})
        })
      );
      // A fresh store rehydrates it, as a page load does, before anyone is
      // known to be signed in.
      return setupStore({
        tenant: {
          memberships: [],
          currentOrgId: null,
          permissions: [],
          features: [],
          systemRole: '',
          membershipsLoaded: false,
          permissionsOrgId: null,
          loading: false,
          error: null,
          impersonatedTenantId: 'tenant-t',
          impersonatedTenantName: 'Tango'
        }
      } as never);
    };

    it('is dropped when the session check finds another user', () => {
      const store = freshStoreWithStoredImpersonation(A);
      store.dispatch(setUserFromApiResponse(user(B)));
      expect(store.getState().tenant.impersonatedTenantId).toBeNull();
      expect(
        window.sessionStorage.getItem('orkestra.impersonatedTenant')
      ).toBeNull();
    });

    it('is dropped when it names no owner', () => {
      const store = freshStoreWithStoredImpersonation();
      store.dispatch(setUserFromApiResponse(user(B)));
      expect(store.getState().tenant.impersonatedTenantId).toBeNull();
    });

    it('is kept for the user who chose it', () => {
      const store = freshStoreWithStoredImpersonation(A);
      store.dispatch(setUserFromApiResponse(user(A)));
      expect(store.getState().tenant.impersonatedTenantId).toBe('tenant-t');
    });

    it('starting one records who chose it', async () => {
      const store = await storeOf(A);
      store.dispatch(
        startImpersonation({ tenantId: 'tenant-t', tenantName: 'Tango' })
      );
      expect(
        JSON.parse(
          window.sessionStorage.getItem('orkestra.impersonatedTenant') ?? '{}'
        )
      ).toEqual({ tenantId: 'tenant-t', tenantName: 'Tango', userId: A });
    });
  });

  describe('B1 — the shared cookie now names another user', () => {
    const arm = (tokenFor: string) => {
      const seenAuth: Array<string | null> = [];
      server.use(
        http.get('*/v1/some/resource', ({ request }) => {
          seenAuth.push(request.headers.get('Authorization'));
          return HttpResponse.json({ ok: true });
        }),
        http.post('*/v1/auth/operator/refresh-cookie', () =>
          HttpResponse.json({ accessToken: jwtOf(tokenFor), expiresIn: 900 })
        )
      );
      return seenAuth;
    };

    it("a proactive rotation that returns B's token: not stored, nothing sent, the tab leaves", async () => {
      const seenAuth = arm(B);
      const store = await storeOf(A, { tokenExpiry: inMs(5_000) });

      await store.dispatch(
        probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
      );

      expect(seenAuth).toEqual([]);
      expect(store.getState().auth.accessToken).toBeNull();
      expect(store.getState().auth.user).toBeNull();
      expect(foreign).toHaveBeenCalledTimes(1);
    });

    it("a reactive rotation (expired bearer) that returns B's token: no replay as B", async () => {
      const seenAuth: Array<string | null> = [];
      server.use(
        http.get('*/v1/some/resource', ({ request }) => {
          seenAuth.push(request.headers.get('Authorization'));
          return HttpResponse.json(
            { code: 'access_token_expired' },
            { status: 401 }
          );
        }),
        http.post('*/v1/auth/operator/refresh-cookie', () =>
          HttpResponse.json({ accessToken: jwtOf(B), expiresIn: 900 })
        )
      );
      const store = await storeOf(A);

      await store.dispatch(
        probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
      );

      expect(seenAuth).toEqual([`Bearer ${jwtOf(A)}`]);
      expect(store.getState().auth.accessToken).toBeNull();
      expect(foreign).toHaveBeenCalledTimes(1);
    });

    it("a rotation that returns the same user's token is stored as before", async () => {
      const seenAuth = arm(A);
      const store = await storeOf(A, { tokenExpiry: inMs(5_000) });

      await store.dispatch(
        probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
      );

      expect(seenAuth).toEqual([`Bearer ${jwtOf(A)}`]);
      expect(store.getState().auth.user).not.toBeNull();
      expect(foreign).not.toHaveBeenCalled();
    });
  });

  describe('B1 — the other tabs', () => {
    let stop: () => void = () => {};
    let otherTab: BroadcastChannel;
    let heard: unknown[];

    beforeEach(() => {
      heard = [];
      otherTab = new BroadcastChannel(CHANNEL);
      otherTab.onmessage = e => heard.push(e.data);
    });

    afterEach(() => {
      stop();
      otherTab.close();
    });

    const until = async (check: () => boolean) => {
      for (let i = 0; i < 50 && !check(); i++) await flush();
    };

    it('a tab of A leaves when another tab signs in as B', async () => {
      const store = await storeOf(A);
      stop = watchIdentityAcrossTabs(store);

      otherTab.postMessage({ userId: B });
      await until(() => foreign.mock.calls.length > 0);

      expect(foreign).toHaveBeenCalledTimes(1);
      expect(store.getState().auth.user).toBeNull();
      expect(store.getState().tenant.memberships).toEqual([]);
    });

    it('a tab of A leaves when A signs out in another tab', async () => {
      const store = await storeOf(A);
      stop = watchIdentityAcrossTabs(store);

      otherTab.postMessage({ userId: null });
      await until(() => foreign.mock.calls.length > 0);

      expect(foreign).toHaveBeenCalledTimes(1);
    });

    it('a tab of A stays when A signs in again elsewhere, and a tab nobody is in stays', async () => {
      const store = await storeOf(A);
      stop = watchIdentityAcrossTabs(store);
      const nobody = setupStore();
      const stopNobody = watchIdentityAcrossTabs(nobody);

      otherTab.postMessage({ userId: A });
      await flush();
      await flush();

      expect(foreign).not.toHaveBeenCalled();
      stopNobody();
    });

    it('announces a sign-in and the explicit sign-out, never a session that merely ended', async () => {
      const store = setupStore();
      stop = watchIdentityAcrossTabs(store);

      store.dispatch(setUserFromApiResponse(user(A)));
      await until(() => heard.length >= 1);
      expect(heard).toEqual([{ userId: A }]);

      // Ended here (a refused rotation, another tab's user): not announced.
      store.dispatch(logout());
      store.dispatch(setUserFromApiResponse(user(A)));
      await until(() => heard.length >= 2);
      store.dispatch(logout({ explicit: true }));
      await until(() => heard.length >= 3);
      expect(heard).toEqual([{ userId: A }, { userId: A }, { userId: null }]);
    });
  });

  describe("B3 — a late rotation of A must not replace B's cookie", () => {
    // A FIFO lock with the Web Locks call shape baseApi uses.
    const installLocks = () => {
      let tail: Promise<unknown> = Promise.resolve();
      const request = vi.fn((_name: string, cb: () => Promise<unknown>) => {
        const run = tail.then(() => cb());
        tail = run.catch(() => undefined);
        return run;
      });
      Object.defineProperty(navigator, 'locks', {
        value: { request },
        configurable: true
      });
      return request;
    };

    it.each([
      ['the sign-in', 'v1/auth/operator/login', 'post'],
      ['the sign-out', 'v1/auth/operator/logout', 'post'],
      ['the TOTP sign-in', 'v1/auth/operator/mfa/login/verify', 'post'],
      ['the session check', 'v1/auth/session', 'get']
    ] as const)(
      '%s waits for a rotation in flight',
      async (_label, path, method) => {
        installLocks();
        const order: string[] = [];
        let releaseRotation: () => void = () => {};
        const rotationStalled = new Promise<void>(r => {
          releaseRotation = r;
        });
        server.use(
          http.get('*/v1/some/resource', () => HttpResponse.json({ ok: true })),
          http.post('*/v1/auth/operator/refresh-cookie', async () => {
            order.push('rotation:received');
            await rotationStalled;
            order.push('rotation:answered');
            return HttpResponse.json({
              accessToken: jwtOf(A),
              expiresIn: 900
            });
          }),
          http[method](`*/${path}`, () => {
            order.push('cookie-writer:received');
            return HttpResponse.json({ success: true });
          })
        );
        const store = await storeOf(A, { tokenExpiry: inMs(5_000) });

        const rotating = store.dispatch(
          probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
        );
        for (let i = 0; i < 20 && order.length === 0; i++) await flush();
        expect(order).toEqual(['rotation:received']);

        const writer =
          method === 'post'
            ? store.dispatch(
                probeApi.endpoints.identityWriteProbe.initiate(path)
              )
            : store.dispatch(probeApi.endpoints.identityProbe.initiate(path));
        for (let i = 0; i < 10; i++) await flush();
        expect(order).toEqual(['rotation:received']);

        releaseRotation();
        await rotating;
        await writer;
        expect(order).toEqual([
          'rotation:received',
          'rotation:answered',
          'cookie-writer:received'
        ]);
      }
    );

    it('any other request does not wait for the lock', async () => {
      const request = installLocks();
      server.use(
        http.get('*/v1/some/resource', () => HttpResponse.json({ ok: true }))
      );
      const store = await storeOf(A);
      await store.dispatch(
        probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
      );
      expect(request).not.toHaveBeenCalled();
    });
  });

  describe('B4 — a flow bound to the session', () => {
    it('is aborted and ended by a sign-out, and the next session is a new one', async () => {
      const store = await storeOf(A);
      const first = bindToSession();
      expect(first.ended()).toBe(false);

      store.dispatch(logout({ explicit: true }));
      expect(first.signal.aborted).toBe(true);
      expect(first.ended()).toBe(true);

      const second = bindToSession();
      expect(second.signal.aborted).toBe(false);
      expect(second.ended()).toBe(false);
    });
  });
});
