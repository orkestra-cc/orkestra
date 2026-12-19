import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { authApi } from 'store/api/authApi';
import {
  __setRefreshTimeoutForTests,
  baseApi,
  bindToSession
} from 'store/api/baseApi';
import { setupApi } from 'store/api/setupApi';
import { login, logout, setUserFromApiResponse } from 'store/slices/authSlice';
import { mfaApi } from 'store/api/mfaApi';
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

  describe('a sign-in over a live session in the same tab', () => {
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

  describe('the shared cookie now names another user', () => {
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

  describe('the other tabs', () => {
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

    it.each([
      ['naming A', { userId: null, signedOut: A }],
      ['from an older bundle, naming nobody', { userId: null }]
    ])(
      'a tab of A leaves when A signs out in another tab (%s)',
      async (_label, message) => {
        const store = await storeOf(A);
        stop = watchIdentityAcrossTabs(store);

        otherTab.postMessage(message);
        await until(() => foreign.mock.calls.length > 0);

        expect(foreign).toHaveBeenCalledTimes(1);
      }
    );

    it('a tab of B stays when A signs out in another tab', async () => {
      const store = await storeOf(B);
      stop = watchIdentityAcrossTabs(store);

      otherTab.postMessage({ userId: null, signedOut: A });
      await flush();
      await flush();

      expect(foreign).not.toHaveBeenCalled();
      expect(store.getState().auth.user?.id).toBe(B);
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
      store.dispatch(setUserFromApiResponse(user(A)));
      await until(() => heard.length >= 4);
      store.dispatch(logout({ explicit: true, ownSessionOnly: true }));
      await until(() => heard.length >= 5);
      expect(heard).toEqual([
        { userId: A },
        { userId: A },
        { userId: null },
        { userId: A },
        { userId: null, signedOut: A }
      ]);
    });
  });

  describe("a late rotation of A must not replace B's cookie", () => {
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

  describe('a flow bound to the session', () => {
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

  describe("B5 — A's sign-out ends A's session, not the one B signed in since", () => {
    // One cookie jar for every tab, and a backend that, like LogoutHTTP,
    // acts on the cookie's user ahead of the bearer and clears the cookie.
    // A request sent with `credentials: 'omit'` carries no cookie and the
    // browser ignores the Set-Cookie of its answer.
    let jar: string | null;
    let ended: string[];
    let sessionChecks: number;
    let tail: Promise<unknown>;
    let lockRequests: number;

    const installLocks = () => {
      tail = Promise.resolve();
      lockRequests = 0;
      Object.defineProperty(navigator, 'locks', {
        value: {
          request: (_name: string, cb: () => Promise<unknown>) => {
            lockRequests++;
            const run = tail.then(() => cb());
            tail = run.catch(() => undefined);
            return run;
          }
        },
        configurable: true
      });
    };
    // Another tab's cookie writer, holding the same lock until `done`.
    const anotherTabUnderLock = (done: Promise<void>, then: () => void) =>
      navigator.locks.request('orkestra:auth-refresh', async () => {
        await done;
        then();
      });

    const bearerSubject = (request: Request) => {
      const header = request.headers.get('Authorization');
      return header ? tokenSubject(header.replace(/^Bearer /, '')) : null;
    };

    beforeEach(() => {
      jar = A;
      ended = [];
      sessionChecks = 0;
      server.use(
        http.get('*/v1/auth/session', ({ request }) => {
          sessionChecks++;
          const owner = request.credentials === 'omit' ? null : jar;
          if (!owner)
            return HttpResponse.json({ authenticated: false, success: false });
          return HttpResponse.json({
            accessToken: jwtOf(owner),
            tokenType: 'Bearer',
            expiresIn: 900,
            user: user(owner),
            success: true
          });
        }),
        http.post('*/v1/auth/operator/logout', ({ request }) => {
          const withCookie = request.credentials !== 'omit';
          const who = (withCookie && jar) || bearerSubject(request);
          if (who) ended.push(who);
          if (withCookie) jar = null;
          return HttpResponse.json({ success: true });
        })
      );
    });

    const signOutAsA = (store: Awaited<ReturnType<typeof storeOf>>) =>
      store.dispatch(authApi.endpoints.logout.initiate());

    it('B signs in first, A clicks Logout while that sign-in holds the lock', async () => {
      installLocks();
      let finishSignIn: () => void = () => {};
      const signingIn = new Promise<void>(r => {
        finishSignIn = r;
      });
      const signIn = anotherTabUnderLock(signingIn, () => {
        jar = B;
      });
      const store = await storeOf(A);
      const out = signOutAsA(store);
      for (let i = 0; i < 10; i++) await flush();
      expect(ended).toEqual([]);

      finishSignIn();
      await signIn;
      await out;
      expect(jar).toBe(B);
      expect(ended).toEqual([A]);
      expect(store.getState().auth.isAuthenticated).toBe(false);
    });

    it('B has signed in already, and the announcement has not reached the tab of A', async () => {
      installLocks();
      jar = B;
      const store = await storeOf(A);
      await signOutAsA(store);
      expect(jar).toBe(B);
      expect(ended).toEqual([A]);
      // B's token, read to learn whose cookie it is, is never kept.
      expect(store.getState().auth.accessToken).not.toBe(jwtOf(B));
    });

    it.each([
      [
        "B's cookie, left to B: names A, so B's tabs stay",
        B,
        { userId: null, signedOut: A }
      ],
      [
        "A's own cookie, cleared: names nobody, every tab leaves",
        A,
        { userId: null }
      ]
    ] as const)(
      'the announcement of the sign-out — %s',
      async (_label, owner, expected) => {
        installLocks();
        jar = owner;
        const heard: unknown[] = [];
        const otherTab = new BroadcastChannel(CHANNEL);
        otherTab.onmessage = e => heard.push(e.data);
        const store = await storeOf(A);
        const stop = watchIdentityAcrossTabs(store);
        try {
          await signOutAsA(store);
          for (let i = 0; i < 50 && heard.length === 0; i++) await flush();
          expect(heard).toEqual([expected]);
        } finally {
          stop();
          otherTab.close();
        }
      }
    );

    it('A signs out before B signs in: the cookie is cleared as before', async () => {
      installLocks();
      const store = await storeOf(A);
      await signOutAsA(store);
      expect(jar).toBeNull();
      expect(ended).toEqual([A]);
      expect(sessionChecks).toBe(1);

      let finishSignIn: () => void = () => {};
      const signIn = anotherTabUnderLock(
        new Promise<void>(r => {
          finishSignIn = r;
        }),
        () => {
          jar = B;
        }
      );
      finishSignIn();
      await signIn;
      expect(jar).toBe(B);
      expect(ended).toEqual([A]);
    });

    it('a rotation of B in another tab holds the lock when A clicks Logout', async () => {
      installLocks();
      jar = B;
      let finishRotation: () => void = () => {};
      const rotation = anotherTabUnderLock(
        new Promise<void>(r => {
          finishRotation = r;
        }),
        () => {
          jar = B;
        }
      );
      const store = await storeOf(A);
      const out = signOutAsA(store);
      for (let i = 0; i < 10; i++) await flush();
      expect(sessionChecks).toBe(0);
      finishRotation();
      await rotation;
      await out;
      expect(jar).toBe(B);
      expect(ended).toEqual([A]);
    });

    it('without Web Locks the check still runs: B, already in, keeps the cookie', async () => {
      jar = B;
      const store = await storeOf(A);
      await signOutAsA(store);
      expect(jar).toBe(B);
      expect(ended).toEqual([A]);
    });

    it('a session check that cannot answer: the sign-out goes out as before', async () => {
      installLocks();
      server.use(
        http.get('*/v1/auth/session', () =>
          HttpResponse.json({ code: 'unavailable' }, { status: 503 })
        )
      );
      const store = await storeOf(A);
      await signOutAsA(store);
      expect(jar).toBeNull();
      expect(ended).toEqual([A]);
      expect(store.getState().auth.isAuthenticated).toBe(false);
    });

    it('a session check that stalls: after half the bound the sign-out goes out as before, still under the lock', async () => {
      installLocks();
      __setRefreshTimeoutForTests(300);
      let release: () => void = () => {};
      const stalled = new Promise<void>(r => {
        release = r;
      });
      const order: string[] = [];
      server.use(
        http.get('*/v1/auth/session', async () => {
          await stalled;
          return HttpResponse.json({ authenticated: false, success: false });
        }),
        http.post('*/v1/auth/operator/logout', () => {
          order.push('sign-out');
          jar = null;
          ended.push(A);
          return HttpResponse.json({ success: true });
        })
      );
      try {
        const store = await storeOf(A);
        const out = signOutAsA(store);
        for (let i = 0; i < 20 && lockRequests < 1; i++) await flush();
        expect(lockRequests).toBe(1);
        // Another tab's cookie writer, queued behind the sign-out: it must
        // run after the sign-out went out, i.e. the sign-out did not leave
        // the lock first (the lock is held at most the whole bound).
        const writer = navigator.locks.request(
          'orkestra:auth-refresh',
          async () => {
            order.push('next writer');
          }
        );
        await out;
        await writer;
        expect(order).toEqual(['sign-out', 'next writer']);
        expect(jar).toBeNull();
        expect(ended).toEqual([A]);
      } finally {
        release();
        __setRefreshTimeoutForTests();
      }
    });

    it('a tab that left while its sign-out waited does not send it', async () => {
      installLocks();
      jar = B;
      let finishSignIn: () => void = () => {};
      const signIn = anotherTabUnderLock(
        new Promise<void>(r => {
          finishSignIn = r;
        }),
        () => undefined
      );
      const store = await storeOf(A);
      const out = signOutAsA(store);
      for (let i = 0; i < 20 && lockRequests < 2; i++) await flush();
      expect(lockRequests).toBe(2);
      // B's announcement lands while the sign-out waits for the lock.
      store.dispatch(logout());
      finishSignIn();
      await signIn;
      await out;
      // The aborted mutation answers at once; the lock is granted after.
      await tail;
      for (let i = 0; i < 10; i++) await flush();
      expect(jar).toBe(B);
      expect(ended).toEqual([]);
      expect(sessionChecks).toBe(0);
    });
  });

  describe('found by the review', () => {
    it('a session check whose answer names another user: not stored, the tab leaves', async () => {
      server.use(
        http.get('*/v1/auth/session', () =>
          HttpResponse.json({
            success: true,
            authenticated: true,
            accessToken: jwtOf(B),
            tokenType: 'Bearer',
            expiresIn: 900,
            user: user(B)
          })
        )
      );
      const store = await storeOf(A);
      await store.dispatch(
        authApi.endpoints.getSession.initiate(undefined, { forceRefetch: true })
      );
      expect(store.getState().auth.accessToken).toBeNull();
      expect(store.getState().auth.user).toBeNull();
      expect(foreign).toHaveBeenCalledTimes(1);
    });

    it('the session check drops an impersonation the user did not choose before its answer lands', async () => {
      window.sessionStorage.setItem(
        'orkestra.impersonatedTenant',
        JSON.stringify({ tenantId: 'tenant-t', tenantName: 'Tango', userId: A })
      );
      server.use(
        http.get('*/v1/auth/session', () =>
          HttpResponse.json({
            success: true,
            authenticated: true,
            accessToken: jwtOf(B),
            tokenType: 'Bearer',
            expiresIn: 900,
            user: user(B)
          })
        )
      );
      const store = setupStore({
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
      let seenWithData: string | null | undefined;
      const unsubscribe = store.subscribe(() => {
        const data = authApi.endpoints.getSession.select()(
          store.getState() as never
        ).data;
        if (data && seenWithData === undefined)
          seenWithData = store.getState().tenant.impersonatedTenantId;
      });
      await store.dispatch(authApi.endpoints.getSession.initiate());
      unsubscribe();
      expect(seenWithData).toBeNull();
    });

    it('a sign-in over a live session keeps the session entry of the user who signed in', async () => {
      const store = await storeOf(A);
      await store.dispatch(
        authApi.util.upsertQueryData('getSession', undefined, {
          accessToken: jwtOf(B),
          tokenType: 'Bearer',
          expiresIn: 900,
          user: user(B),
          success: true
        } as never)
      );
      store.dispatch(setUserFromApiResponse(user(B)));
      // Never "uninitialized" in between — that is the render that sent B
      // to /login: pending (a loader) at once, then B's entry back.
      expect(
        authApi.endpoints.getSession.select()(store.getState() as never)
          .isUninitialized
      ).toBe(false);
      await flush();
      const data = authApi.endpoints.getSession.select()(
        store.getState() as never
      ).data;
      expect(data?.user?.id).toBe(B);
    });

    it('a passkey sign-in over a live session keeps the session entry of the user who signed in', async () => {
      server.use(
        http.post('*/v1/auth/operator/mfa/webauthn/login/finish', () =>
          HttpResponse.json({
            success: true,
            accessToken: jwtOf(B),
            tokenType: 'Bearer',
            expiresIn: 900,
            user: user(B)
          })
        )
      );
      const store = await storeOf(A);
      await store
        .dispatch(
          mfaApi.endpoints.webAuthnLoginFinish.initiate({
            loginChallengeId: 'c',
            webauthnChallengeId: 'w',
            assertionResponse: {}
          } as never)
        )
        .unwrap();
      // MfaVerifyPanel signs B in with loginAction.
      store.dispatch(login({ userData: user(B) }));
      expect(
        authApi.endpoints.getSession.select()(store.getState() as never)
          .isUninitialized
      ).toBe(false);
      await flush();
      expect(
        authApi.endpoints.getSession.select()(store.getState() as never).data
          ?.user?.id
      ).toBe(B);
    });

    it('a tab that leaves does not take the shared workspace of the user who is in now', async () => {
      server.use(
        http.post('*/v1/auth/operator/refresh-cookie', () =>
          HttpResponse.json({ accessToken: jwtOf(B), expiresIn: 900 })
        ),
        http.get('*/v1/some/resource', () => HttpResponse.json({ ok: true }))
      );
      const store = await storeOf(A, { tokenExpiry: inMs(5_000) });
      window.localStorage.setItem('orkestra.currentOrgId', 'tenant-of-b');
      await store.dispatch(
        probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
      );
      expect(foreign).toHaveBeenCalledTimes(1);
      expect(window.localStorage.getItem('orkestra.currentOrgId')).toBe(
        'tenant-of-b'
      );
    });

    it('a stalled sign-in releases the lock after the bound, and is sent once', async () => {
      let tail: Promise<unknown> = Promise.resolve();
      Object.defineProperty(navigator, 'locks', {
        value: {
          request: (_name: string, cb: () => Promise<unknown>) => {
            const run = tail.then(() => cb());
            tail = run.catch(() => undefined);
            return run;
          }
        },
        configurable: true
      });
      __setRefreshTimeoutForTests(50);
      let release: () => void = () => {};
      const stalled = new Promise<void>(r => {
        release = r;
      });
      let logins = 0;
      let rotations = 0;
      server.use(
        http.post('*/v1/auth/operator/login', async () => {
          logins++;
          await stalled;
          return HttpResponse.json({ success: true });
        }),
        http.post('*/v1/auth/operator/refresh-cookie', () => {
          rotations++;
          return HttpResponse.json({ accessToken: jwtOf(A), expiresIn: 900 });
        }),
        http.get('*/v1/some/resource', () => HttpResponse.json({ ok: true }))
      );
      try {
        const store = await storeOf(A, { tokenExpiry: inMs(5_000) });
        const login = store.dispatch(
          probeApi.endpoints.identityWriteProbe.initiate(
            'v1/auth/operator/login'
          )
        );
        await new Promise(r => setTimeout(r, 10));
        // A rotation queued behind the stalled sign-in gets the lock once
        // the bound has passed, while the sign-in is still unanswered.
        await store.dispatch(
          probeApi.endpoints.identityProbe.initiate('/v1/some/resource')
        );
        expect(rotations).toBe(1);
        release();
        await login;
        expect(logins).toBe(1);
      } finally {
        release();
        __setRefreshTimeoutForTests();
      }
    });
  });
});
