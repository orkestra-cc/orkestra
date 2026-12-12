import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { baseApi, setNavigateToLogin } from './baseApi';
import { setupApi } from './setupApi';
import { logout } from 'store/slices/authSlice';

const toastError = vi.hoisted(() => vi.fn());
vi.mock('react-toastify', () => ({
  toast: { error: toastError, success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// A 401 from a sign-in route is the verdict on what the user typed — a
// wrong password, a wrong MFA code — not a session that ended. The
// console used to answer it with the "Session expired" toast and a
// redirect to /login, which threw away an MFA challenge the backend still
// held open and made the user type the password again for every typo.

const probeApi = baseApi.injectEndpoints({
  endpoints: builder => ({
    loginVerdictProbe: builder.mutation<unknown, { url: string; body: object }>(
      {
        query: ({ url, body }) => ({ url, method: 'POST', body })
      }
    ),
    loginVerdictGet: builder.query<unknown, string>({
      query: url => ({ url, method: 'GET' })
    })
  }),
  overrideExisting: true
});

// On the login page: nobody signed in, setup complete (so the first-install
// gate cannot be what keeps the redirect away).
const loginPageStore = async () => {
  const store = setupStore();
  await store.dispatch(
    setupApi.util.upsertQueryData('getSetupStatus', undefined, {
      setupCompleted: true,
      phase: 'complete',
      smtpConfigured: true
    })
  );
  return store;
};

describe('a 401 from a sign-in route is not a session that ended', () => {
  const navigateToLogin = vi.fn();
  beforeEach(() => {
    toastError.mockClear();
    navigateToLogin.mockClear();
    setNavigateToLogin(navigateToLogin);
  });
  afterEach(() => setNavigateToLogin(() => {}));

  it.each([
    ['password login', 'v1/auth/operator/login', 'auth.invalid_credentials'],
    [
      'MFA verify at login',
      'v1/auth/operator/mfa/login/verify',
      'auth.mfa_code_invalid'
    ],
    [
      'passkey at login',
      'v1/auth/operator/mfa/webauthn/login/finish',
      'auth.webauthn_failed'
    ]
  ])(
    '%s: no toast, no redirect, the 401 reaches the form',
    async (_, url, code) => {
      server.use(
        http.post(`*/${url}`, () =>
          HttpResponse.json({ code, detail: 'nope' }, { status: 401 })
        )
      );
      const store = await loginPageStore();

      const res = await store.dispatch(
        probeApi.endpoints.loginVerdictProbe.initiate({ url, body: {} })
      );

      expect((res as { error?: { status?: number } }).error?.status).toBe(401);
      expect(toastError).not.toHaveBeenCalled();
      expect(navigateToLogin).not.toHaveBeenCalled();
    }
  );

  it('a protected route whose session cannot be refreshed still signs out, with a translated toast', async () => {
    server.use(
      http.get('*/v1/some/resource', () =>
        HttpResponse.json({ code: 'access_token_expired' }, { status: 401 })
      ),
      http.post('*/refresh-cookie', () =>
        HttpResponse.json({}, { status: 401 })
      )
    );
    const store = await loginPageStore();

    await store.dispatch(
      probeApi.endpoints.loginVerdictGet.initiate('/v1/some/resource')
    );

    expect(navigateToLogin).toHaveBeenCalledTimes(1);
    expect(toastError).toHaveBeenCalledWith(
      'Your session has expired. Please sign in again.',
      expect.objectContaining({ toastId: 'auth-expired' })
    );
  });
});

// After the user's own Logout the API cache is reset, and a query still
// mounted for a moment goes out again with the revoked token. Its 401
// session_revoked used to toast "Your session has been revoked" and
// redirect to /login with the page of the user who left as the return path
// — the next user landed on it. Nobody is signed in any more: there is no
// session to lose, and nothing to say about it.
describe('a 401 after the user signed out', () => {
  const navigateToLogin = vi.fn();
  beforeEach(() => {
    toastError.mockClear();
    navigateToLogin.mockClear();
    setNavigateToLogin(navigateToLogin);
  });
  afterEach(() => setNavigateToLogin(() => {}));

  it('neither toasts nor redirects', async () => {
    server.use(
      http.get('*/v1/admin/modules', () =>
        HttpResponse.json({ code: 'session_revoked' }, { status: 401 })
      )
    );
    const store = await loginPageStore();
    store.dispatch(logout({ explicit: true }));

    await store.dispatch(
      probeApi.endpoints.loginVerdictGet.initiate('/v1/admin/modules')
    );

    expect(toastError).not.toHaveBeenCalled();
    expect(navigateToLogin).not.toHaveBeenCalled();
  });
});
