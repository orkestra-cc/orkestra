import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { toast } from 'react-toastify';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import {
  baseApi,
  PROACTIVE_REFRESH_SKEW_MS,
  __resetWorkspaceCheckForTests
} from './baseApi';
import { setupApi } from './setupApi';
import { setCurrentOrg, type Membership } from 'store/slices/tenantSlice';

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
});
