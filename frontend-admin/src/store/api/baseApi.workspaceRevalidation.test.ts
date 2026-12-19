import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { toast } from 'react-toastify';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import {
  baseApi,
  PROACTIVE_REFRESH_SKEW_MS,
  setNavigateToLogin,
  __resetWorkspaceCheckForTests,
  __setWorkspaceCheckTimeoutForTests
} from './baseApi';
import { setupApi } from './setupApi';
import { authApi } from './authApi';
import { login, logout, setAccessToken } from 'store/slices/authSlice';
import {
  setCurrentOrg,
  setMemberships,
  stopImpersonation,
  type Membership
} from 'store/slices/tenantSlice';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// A console left open keeps sending the workspace it picked at load in
// X-Tenant-ID. When the user is removed from that tenant and the access
// token rotates without a reload, the header names a tenant the token no
// longer lists. After every rotation the console re-checks its workspace
// against GET /v1/tenants and, when it is gone, falls back to the one a
// reload would pick and says so — and the request that was about to go out
// with the lost tenant is never sent with it.

const probeApi = baseApi.injectEndpoints({
  endpoints: builder => ({
    workspaceProbe: builder.query<unknown, string>({
      query: url => ({ url, method: 'GET' })
    }),
    workspaceWrite: builder.mutation<unknown, string>({
      query: url => ({ url, method: 'POST', body: {} })
    })
  }),
  overrideExisting: true
});

const A = 'tenant-a';
const B = 'tenant-b';
const T = 'tenant-t';
const member = (
  tenantId: string,
  name: string,
  isOwner = false
): Membership => ({
  tenantId,
  name,
  slug: name.toLowerCase(),
  plan: 'free',
  kind: 'internal',
  roles: [isOwner ? 'org_owner' : 'org_member'],
  isOwner
});
const BOTH = [member(A, 'Alpha', true), member(B, 'Beta')];

const inMs = (ms: number) => new Date(Date.now() + ms).toISOString();

const seededStore = async (opts: {
  currentOrgId: string;
  tokenExpiry: string;
  impersonated?: { id: string; name: string };
}) => {
  window.localStorage.setItem('orkestra.currentOrgId', opts.currentOrgId);
  const store = setupStore({
    auth: {
      user: null,
      isAuthenticated: true,
      isLoading: false,
      error: null,
      sessionExpiry: null,
      permissions: [],
      preferences: { theme: 'light', language: 'en', notifications: true },
      _isLoggingOut: false,
      accessToken: 'seed-access-token',
      tokenExpiry: opts.tokenExpiry
    },
    tenant: {
      memberships: BOTH,
      currentOrgId: opts.currentOrgId,
      permissions: [],
      features: [],
      systemRole: '',
      membershipsLoaded: true,
      permissionsOrgId: null,
      loading: false,
      error: null,
      impersonatedTenantId: opts.impersonated?.id ?? null,
      impersonatedTenantName: opts.impersonated?.name ?? null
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

// `tenantsNow` is what GET /v1/tenants answers (the memberships after the
// removal); `resource` is what the probed tenant-scoped route answers.
const arm = (
  tenantsNow: Membership[],
  resource: () => Response = () => HttpResponse.json({ ok: true })
) => {
  const sent: Array<string | null> = [];
  const counters = { tenants: 0, refresh: 0 };
  server.use(
    http.get('*/v1/tenants', () => {
      counters.tenants += 1;
      return HttpResponse.json({ memberships: tenantsNow });
    }),
    http.post('*/refresh-cookie', () => {
      counters.refresh += 1;
      return HttpResponse.json({ accessToken: 'fresh-token', expiresIn: 900 });
    }),
    http.get('*/v1/crm/:what', ({ request }) => {
      sent.push(request.headers.get('X-Tenant-ID'));
      return resource();
    })
  );
  return { sent, counters };
};

const notMember = () =>
  HttpResponse.json(
    {
      status: 403,
      title: 'not a member of requested tenant',
      detail: 'not a member of requested tenant',
      code: 'tenant.not_member'
    },
    { status: 403 }
  );

describe('workspace re-check after a token rotation', () => {
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.warn).mockClear();
    window.localStorage.clear();
  });
  afterEach(async () => {
    await new Promise(resolve => setTimeout(resolve, 0));
  });

  it('never sends a lost workspace after a rotation: falls back to the owned one and warns', async () => {
    const { sent, counters } = arm([member(A, 'Alpha', true)]);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const result = await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(counters.refresh).toBe(1);
    expect(counters.tenants).toBe(1);
    expect(sent).not.toContain(B);
    expect(store.getState().tenant.currentOrgId).toBe(A);
    expect(store.getState().tenant.memberships.map(m => m.tenantId)).toEqual([
      A
    ]);
    expect((result.error as { data?: { code?: string } }).data?.code).toBe(
      'tenant.not_member'
    );
    expect(toast.warn).toHaveBeenCalledTimes(1);
  });

  it('keeps the workspace, and sends it, when it is still among the user tenants', async () => {
    const { sent, counters } = arm(BOTH);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const result = await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(result.error).toBeUndefined();
    expect(counters.tenants).toBe(1);
    expect(sent).toEqual([B]);
    expect(store.getState().tenant.currentOrgId).toBe(B);
    expect(toast.warn).not.toHaveBeenCalled();
  });

  it('checks once per rotation, not once per request', async () => {
    const { sent, counters } = arm(BOTH);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    await Promise.all(
      ['/v1/crm/persons', '/v1/crm/tags', '/v1/crm/segments'].map(u =>
        store.dispatch(probeApi.endpoints.workspaceProbe.initiate(u))
      )
    );

    expect(counters.tenants).toBe(1);
    expect(sent).toEqual([B, B, B]);
  });

  it('re-checks after the 401 rotation too, before replaying the request', async () => {
    let first = true;
    const { sent, counters } = arm([member(A, 'Alpha', true)], () => {
      if (first) {
        first = false;
        return HttpResponse.json(
          { code: 'access_token_expired' },
          { status: 401 }
        );
      }
      return HttpResponse.json({ ok: true });
    });
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(10 * 60 * 1000)
    });

    const result = await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(counters.refresh).toBe(1);
    expect(counters.tenants).toBe(1);
    // The first attempt carried B and was refused before its handler ran;
    // the replay must not carry B again.
    expect(sent).toEqual([B]);
    expect(store.getState().tenant.currentOrgId).toBe(A);
    expect((result.error as { data?: { code?: string } }).data?.code).toBe(
      'tenant.not_member'
    );
  });

  it('re-checks after the rotate-without-replay arm of a codeless 401 too', async () => {
    const { sent, counters } = arm([member(A, 'Alpha', true)], () =>
      HttpResponse.json({ detail: 'invalid token' }, { status: 401 })
    );
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(10 * 60 * 1000)
    });

    await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    // The request is never replayed (verdict 401), but the rotation it
    // caused re-read the memberships: the workspace is re-checked.
    expect(sent).toEqual([B]);
    expect(counters.refresh).toBe(1);
    expect(counters.tenants).toBe(1);
    expect(store.getState().tenant.currentOrgId).toBe(A);
  });

  it('leaves a chosen impersonation alone across a rotation: same header, no warning', async () => {
    const { sent } = arm([member(A, 'Alpha', true)]);
    const store = await seededStore({
      currentOrgId: A,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2),
      impersonated: { id: T, name: 'Target' }
    });

    const result = await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(result.error).toBeUndefined();
    expect(sent).toEqual([T]);
    expect(store.getState().tenant.impersonatedTenantId).toBe(T);
    expect(toast.warn).not.toHaveBeenCalled();
  });
});

describe('403 tenant.not_member', () => {
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.warn).mockClear();
    window.localStorage.clear();
  });

  it('re-checks the workspace and falls back to a valid one', async () => {
    const { counters } = arm([member(A, 'Alpha', true)], notMember);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(10 * 60 * 1000)
    });

    await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(counters.refresh).toBe(0);
    expect(counters.tenants).toBe(1);
    expect(store.getState().tenant.currentOrgId).toBe(A);
    expect(toast.warn).toHaveBeenCalledTimes(1);
  });

  it('re-checks only once for the same token, so a list that still names the tenant cannot loop', async () => {
    const { counters } = arm(BOTH, notMember);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(10 * 60 * 1000)
    });

    for (const u of ['/v1/crm/persons', '/v1/crm/tags', '/v1/crm/segments']) {
      await store.dispatch(probeApi.endpoints.workspaceProbe.initiate(u));
    }

    expect(counters.tenants).toBe(1);
    expect(store.getState().tenant.currentOrgId).toBe(B);
  });
});

describe('a re-check that could not answer is not remembered', () => {
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.warn).mockClear();
    window.localStorage.clear();
  });
  afterEach(async () => {
    await new Promise(resolve => setTimeout(resolve, 0));
  });

  it('retries on the next 403 after a failed GET /v1/tenants, and then falls back', async () => {
    let tenantsCalls = 0;
    const sent: Array<string | null> = [];
    server.use(
      http.get('*/v1/tenants', () => {
        tenantsCalls += 1;
        if (tenantsCalls === 1) {
          return HttpResponse.json({ detail: 'boom' }, { status: 500 });
        }
        return HttpResponse.json({ memberships: [member(A, 'Alpha', true)] });
      }),
      http.post('*/refresh-cookie', () =>
        HttpResponse.json({ accessToken: 'fresh-token', expiresIn: 900 })
      ),
      http.get('*/v1/crm/:what', ({ request }) => {
        const tenant = request.headers.get('X-Tenant-ID');
        sent.push(tenant);
        return tenant === B ? notMember() : HttpResponse.json({ ok: true });
      })
    );
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    // Rotation → the re-check fails (500) → the request goes out with B and
    // the backend refuses it → the 403 must re-check again, not reuse the
    // failed answer for the rest of the token's life.
    await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    expect(tenantsCalls).toBe(2);
    expect(store.getState().tenant.currentOrgId).toBe(A);
    expect(toast.warn).toHaveBeenCalledTimes(1);
  });

  // A request issued while the re-check is in flight is held, and the
  // tenant it was issued for is fixed BEFORE the wait: when the re-check
  // finds that tenant gone, the request is refused, not re-stamped with the
  // workspace the console fell back to. Re-stamped, a write the user meant
  // for B (say, an LLM credential) was created in A.
  const armHeld = (tenantsAfter: Membership[]) => {
    let releaseTenants: () => void = () => {};
    const tenantsGate = new Promise<void>(resolve => {
      releaseTenants = resolve;
    });
    const calls = { tenants: 0 };
    const sent: Array<{ method: string; tenant: string | null }> = [];
    server.use(
      http.get('*/v1/tenants', async () => {
        calls.tenants += 1;
        await tenantsGate;
        return HttpResponse.json({ memberships: tenantsAfter });
      }),
      http.post('*/refresh-cookie', () =>
        HttpResponse.json({ accessToken: 'fresh-token', expiresIn: 900 })
      ),
      http.all('*/v1/crm/:what', ({ request }) => {
        sent.push({
          method: request.method,
          tenant: request.headers.get('X-Tenant-ID')
        });
        return HttpResponse.json({ ok: true });
      })
    );
    return { calls, sent, release: () => releaseTenants() };
  };

  it('refuses a write issued while the re-check is in flight when its tenant is lost, instead of sending it to the fallback', async () => {
    const held = armHeld([member(A, 'Alpha', true)]);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    // Wait until the rotation is done and the re-check is in flight.
    await vi.waitFor(() => expect(held.calls.tenants).toBe(1));
    expect(store.getState().auth.accessToken).toBe('fresh-token');

    // Issued now, for B: the token is fresh (no rotation of its own).
    const write = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );
    held.release();
    const [, written] = await Promise.all([first, write]);

    expect(held.sent).toEqual([]);
    expect(
      (written as { error?: { data?: { code?: string } } }).error?.data?.code
    ).toBe('tenant.not_member');
    expect(store.getState().tenant.currentOrgId).toBe(A);
  });

  it('sends a held request with the tenant it was issued for, even when the user switched workspace meanwhile', async () => {
    const held = armHeld(BOTH);
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(held.calls.tenants).toBe(1));

    const write = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );
    // The user picks A while the write waits: the write was meant for B.
    store.dispatch(setCurrentOrg(A));
    held.release();
    await Promise.all([first, write]);

    expect(held.sent).toContainEqual({ method: 'POST', tenant: B });
    expect(held.sent).not.toContainEqual({ method: 'POST', tenant: A });
  });
  it('refuses a held write issued during an impersonation that ended while it waited', async () => {
    const held = armHeld([member(A, 'Alpha', true)]);
    const store = await seededStore({
      currentOrgId: A,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2),
      impersonated: { id: T, name: 'Target' }
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(held.calls.tenants).toBe(1));
    const write = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );
    // The banner's "stop" while the write waits: it was meant for T.
    store.dispatch(stopImpersonation());
    held.release();
    const [, written] = await Promise.all([first, write]);

    expect(held.sent.filter(r => r.method === 'POST')).toEqual([]);
    expect(
      (written as { error?: { data?: { code?: string } } }).error?.data?.code
    ).toBe('tenant.not_member');
  });
});

// A re-check is bound to the session that started it. Its answer, landing
// after a sign-out, must not put back the memberships of the user who left
// (or overwrite those of the user who signed in since), and a request held
// across the sign-out does not go out at all.
describe('a re-check that outlives its session is dropped', () => {
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.warn).mockClear();
    window.localStorage.clear();
  });
  afterEach(async () => {
    await new Promise(resolve => setTimeout(resolve, 0));
  });

  const armLate = () => {
    let releaseTenants: () => void = () => {};
    const tenantsGate = new Promise<void>(resolve => {
      releaseTenants = resolve;
    });
    const calls = { tenants: 0 };
    const sent: Array<string | null> = [];
    server.use(
      http.get('*/v1/tenants', async () => {
        calls.tenants += 1;
        await tenantsGate;
        // The previous user's memberships, without B.
        return HttpResponse.json({ memberships: [member(A, 'Alpha', true)] });
      }),
      http.post('*/refresh-cookie', () =>
        HttpResponse.json({ accessToken: 'fresh-token', expiresIn: 900 })
      ),
      http.all('*/v1/crm/:what', ({ request }) => {
        sent.push(request.headers.get('X-Tenant-ID'));
        return HttpResponse.json({ ok: true });
      })
    );
    return { calls, sent, release: () => releaseTenants() };
  };
  // The sign-out resets the API state, which settles the held requests'
  // promises at once; the re-check's own GET keeps running. Give its late
  // answer the time to land before asserting it changed nothing.
  const lateAnswerLanded = () => new Promise(r => setTimeout(r, 50));

  it('does not restore the memberships of a user who signed out', async () => {
    const late = armLate();
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(late.calls.tenants).toBe(1));
    const held = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );

    store.dispatch(logout({ explicit: true }));
    expect(store.getState().tenant.membershipsLoaded).toBe(false);
    late.release();
    await Promise.all([first, held]);
    await lateAnswerLanded();

    const tenant = store.getState().tenant;
    expect(tenant.memberships).toEqual([]);
    expect(tenant.membershipsLoaded).toBe(false);
    expect(tenant.currentOrgId).toBeNull();
    expect(toast.warn).not.toHaveBeenCalled();
    expect(late.sent).toEqual([]);
  });

  it('does not overwrite the memberships of the user who signed in since', async () => {
    const late = armLate();
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(late.calls.tenants).toBe(1));

    store.dispatch(logout({ explicit: true }));
    // The next user signs in, with B among their tenants.
    const next = [member(B, 'Beta', true)];
    store.dispatch(setMemberships(next));
    late.release();
    await first;
    await lateAnswerLanded();

    expect(store.getState().tenant.memberships).toEqual(next);
    expect(store.getState().tenant.currentOrgId).toBe(B);
    expect(toast.warn).not.toHaveBeenCalled();
  });

  it('drops a rotation that lands after the sign-out: the next user keeps their token and memberships', async () => {
    let releaseRefresh: () => void = () => {};
    const refreshGate = new Promise<void>(resolve => {
      releaseRefresh = resolve;
    });
    const calls = { refresh: 0, tenants: 0 };
    const sent: Array<string | null> = [];
    server.use(
      http.post('*/refresh-cookie', async () => {
        calls.refresh += 1;
        await refreshGate;
        return HttpResponse.json({
          accessToken: 'previous-user-token',
          expiresIn: 900
        });
      }),
      http.get('*/v1/tenants', () => {
        calls.tenants += 1;
        return HttpResponse.json({ memberships: [member(A, 'Alpha', true)] });
      }),
      http.all('*/v1/crm/:what', ({ request }) => {
        sent.push(request.headers.get('X-Tenant-ID'));
        return HttpResponse.json({ ok: true });
      })
    );
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(calls.refresh).toBe(1));

    store.dispatch(logout({ explicit: true }));
    // The next user signs in, with B among their tenants.
    store.dispatch(
      setAccessToken({ accessToken: 'next-user-token', expiresIn: 900 })
    );
    const next = [member(B, 'Beta', true)];
    store.dispatch(setMemberships(next));
    releaseRefresh();
    await first;
    await lateAnswerLanded();

    expect(store.getState().auth.accessToken).toBe('next-user-token');
    expect(calls.tenants).toBe(0);
    expect(store.getState().tenant.memberships).toEqual(next);
    expect(sent).toEqual([]);
  });

  it("never hands the previous user's rotation to the next user: a request of the new session rotates on its own", async () => {
    let releaseRefresh: () => void = () => {};
    const refreshGate = new Promise<void>(resolve => {
      releaseRefresh = resolve;
    });
    const calls = { refresh: 0 };
    const sent: Array<string | null> = [];
    server.use(
      http.post('*/refresh-cookie', async () => {
        calls.refresh += 1;
        if (calls.refresh === 1) {
          // The previous user's rotation: it answers late, with their token.
          await refreshGate;
          return HttpResponse.json({
            accessToken: 'previous-user-token',
            expiresIn: 900
          });
        }
        return HttpResponse.json({
          accessToken: 'next-user-rotated',
          expiresIn: 900
        });
      }),
      http.get('*/v1/tenants', () =>
        HttpResponse.json({ memberships: [member(B, 'Beta', true)] })
      ),
      http.all('*/v1/crm/:what', ({ request }) => {
        sent.push(request.headers.get('X-Tenant-ID'));
        return HttpResponse.json({ ok: true });
      })
    );
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(calls.refresh).toBe(1));

    store.dispatch(logout({ explicit: true }));
    store.dispatch(
      login({
        userData: { uuid: 'next-user', email: 'next@example.com' }
      } as never)
    );
    // The next user's token is already inside the rotation window, so their
    // first request rotates while the previous user's rotation is in flight.
    store.dispatch(
      setAccessToken({
        accessToken: 'next-user-token',
        expiresIn: PROACTIVE_REFRESH_SKEW_MS / 2000
      })
    );
    store.dispatch(setMemberships([member(B, 'Beta', true)]));
    const second = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/notes')
    );
    await vi.waitFor(() => expect(calls.refresh).toBe(2));
    await second;
    releaseRefresh();
    await first;
    await lateAnswerLanded();

    expect(store.getState().auth.accessToken).toBe('next-user-rotated');
    expect(sent).toEqual([B]);
  });
});

// A request already on the wire at the sign-out would answer after it, maybe
// after the next user signed in (which clears signedOut). Its answer is the
// previous user's: a 401 of theirs must not end the next user's session, nor
// rotate the next user's refresh cookie and replay under it. What drops it
// is the sign-out cleanup (store/signOutCleanup.ts): resetApiState aborts
// every request in flight, so the answer never reaches the 401 branch of
// baseQueryWithRetry. The one await between a 401 and acting on it, the
// rotation, is followed by its own session check. These tests pin that.
describe('an answer that lands after the sign-out is dropped', () => {
  const navigateToLogin = vi.fn();
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.error).mockClear();
    navigateToLogin.mockClear();
    setNavigateToLogin(navigateToLogin);
    window.localStorage.clear();
  });
  afterEach(() => setNavigateToLogin(() => {}));

  const armHeldAnswer = (answer: () => Response) => {
    let release: () => void = () => {};
    const gate = new Promise<void>(resolve => {
      release = resolve;
    });
    const calls = { resource: 0, refresh: 0 };
    server.use(
      http.all('*/v1/crm/:what', async () => {
        calls.resource += 1;
        await gate;
        return answer();
      }),
      http.post('*/refresh-cookie', () => {
        calls.refresh += 1;
        return HttpResponse.json({
          accessToken: 'rotated-token',
          expiresIn: 900
        });
      })
    );
    return { calls, release: () => release() };
  };

  const signOutThenIn = (store: Awaited<ReturnType<typeof seededStore>>) => {
    store.dispatch(logout({ explicit: true }));
    store.dispatch(
      login({
        userData: { uuid: 'next-user', email: 'next@example.com' }
      } as never)
    );
    store.dispatch(
      setAccessToken({ accessToken: 'next-user-token', expiresIn: 900 })
    );
    store.dispatch(setMemberships([member(B, 'Beta', true)]));
  };

  it("a 401 session_revoked of the previous user's request leaves the next user signed in", async () => {
    const held = armHeldAnswer(() =>
      HttpResponse.json(
        { status: 401, code: 'session_revoked', detail: 'revoked' },
        { status: 401 }
      )
    );
    const store = await seededStore({
      currentOrgId: A,
      tokenExpiry: inMs(600_000)
    });

    const request = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );
    await vi.waitFor(() => expect(held.calls.resource).toBe(1));
    signOutThenIn(store);
    expect(store.getState().auth.signedOut).toBe(false);
    held.release();
    await request;
    // The sign-out reset the API state, which aborted the request; give a
    // late answer the time to land before asserting it changed nothing.
    await new Promise(r => setTimeout(r, 50));

    expect(store.getState().auth.accessToken).toBe('next-user-token');
    expect(store.getState().auth.isAuthenticated).toBe(true);
    expect(navigateToLogin).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("a codeless 401 of the previous user's request neither rotates nor replays under the next user", async () => {
    const held = armHeldAnswer(() =>
      HttpResponse.json(
        { status: 401, detail: 'unauthorized' },
        { status: 401 }
      )
    );
    const store = await seededStore({
      currentOrgId: A,
      tokenExpiry: inMs(600_000)
    });

    const request = store.dispatch(
      probeApi.endpoints.workspaceWrite.initiate('/v1/crm/credentials')
    );
    await vi.waitFor(() => expect(held.calls.resource).toBe(1));
    signOutThenIn(store);
    held.release();
    await request;
    await new Promise(r => setTimeout(r, 50));

    expect(held.calls.refresh).toBe(0);
    expect(held.calls.resource).toBe(1);
    expect(store.getState().auth.accessToken).toBe('next-user-token');
    expect(navigateToLogin).not.toHaveBeenCalled();
  });
});

// GET /v1/tenants that never answers must not hold the console: the re-check
// has its own deadline, and a request that carries no tenant (Logout among
// them) never waits for it.
describe('a re-check that does not answer', () => {
  beforeEach(() => {
    setupStore().dispatch(baseApi.util.resetApiState());
    __resetWorkspaceCheckForTests();
    vi.mocked(toast.warn).mockClear();
    window.localStorage.clear();
  });
  afterEach(async () => {
    __setWorkspaceCheckTimeoutForTests();
    await new Promise(resolve => setTimeout(resolve, 0));
  });

  const armStalled = () => {
    const calls = { tenants: 0, logout: 0 };
    const sent: Array<string | null> = [];
    const logoutTenant: Array<string | null> = [];
    server.use(
      // Never answers.
      http.get('*/v1/tenants', async () => {
        calls.tenants += 1;
        await new Promise(() => {});
        return HttpResponse.json({});
      }),
      http.post('*/refresh-cookie', () =>
        HttpResponse.json({ accessToken: 'fresh-token', expiresIn: 900 })
      ),
      http.post('*/v1/auth/operator/logout', ({ request }) => {
        calls.logout += 1;
        logoutTenant.push(request.headers.get('X-Tenant-ID'));
        return HttpResponse.json({ ok: true });
      }),
      http.all('*/v1/crm/:what', ({ request }) => {
        sent.push(request.headers.get('X-Tenant-ID'));
        return HttpResponse.json({ ok: true });
      })
    );
    return { calls, sent, logoutTenant };
  };

  it('lets a request that carries no tenant through while the re-check is stuck', async () => {
    const stalled = armStalled();
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    void store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );
    await vi.waitFor(() => expect(stalled.calls.tenants).toBe(1));

    // The real Logout, whose URL has no leading slash ('v1/auth/…').
    const out = await store.dispatch(authApi.endpoints.logout.initiate());
    expect(stalled.calls.logout).toBe(1);
    expect((out as { error?: unknown }).error).toBeUndefined();
    // An auth route carries no workspace.
    expect(stalled.logoutTenant).toEqual([null]);
  });

  it('gives up on the re-check at its deadline: the held request goes out with its tenant', async () => {
    __setWorkspaceCheckTimeoutForTests(25);
    const stalled = armStalled();
    const store = await seededStore({
      currentOrgId: B,
      tokenExpiry: inMs(PROACTIVE_REFRESH_SKEW_MS / 2)
    });

    const first = await store.dispatch(
      probeApi.endpoints.workspaceProbe.initiate('/v1/crm/persons')
    );

    // No answer says nothing about the membership: B is kept and sent.
    expect((first as { error?: unknown }).error).toBeUndefined();
    expect(stalled.sent).toEqual([B]);
    expect(store.getState().tenant.currentOrgId).toBe(B);
  });
});
