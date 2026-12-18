import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { authApi, __setSessionRetryDelaysForTests } from './authApi';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// GET /v1/auth/session is the one call that decides, on every page load,
// whether the console shows the operator's workspace or the login form. A
// TRANSIENT failure there — a 503 the backend sends precisely so clients
// retry, a 502/522 from the edge during a deploy, a network blip — says
// nothing about the session, yet it used to leave the query in error,
// `isAuthenticated` false, and ProtectedRoute redirecting a signed-in
// operator to /login. Only a 401/403 is a verdict.
const sessionBody = {
  accessToken: 'fresh-access',
  tokenType: 'Bearer',
  expiresIn: 900,
  authenticated: true,
  success: true,
  user: { id: 'u-1', email: 'op@example.test', isActive: true }
};

const answerSequence = (answers: Array<() => Response>) => {
  let calls = 0;
  server.use(
    http.get('*/v1/auth/session', () => {
      const answer = answers[Math.min(calls, answers.length - 1)];
      calls += 1;
      return answer();
    })
  );
  return () => calls;
};

describe('getSession bootstrap retries transient failures', () => {
  beforeEach(() => {
    __setSessionRetryDelaysForTests([5, 5, 5]);
  });
  afterEach(() => {
    __setSessionRetryDelaysForTests();
  });

  it.each([
    [
      '503',
      () =>
        HttpResponse.json(
          { code: 'refresh_lookup_unavailable' },
          { status: 503 }
        )
    ],
    [
      '502 from the edge',
      () => new HttpResponse('<html>Bad gateway</html>', { status: 502 })
    ],
    ['a network error', () => HttpResponse.error()]
  ])(
    'recovers from %s and keeps the operator signed in',
    async (_name, failure) => {
      const calls = answerSequence([
        failure,
        failure,
        () => HttpResponse.json(sessionBody)
      ]);
      const store = setupStore();

      const result = await store.dispatch(
        authApi.endpoints.getSession.initiate()
      );

      expect(calls()).toBe(3);
      expect(result.data?.user?.isActive).toBe(true);
      expect(store.getState().auth.accessToken).toBe('fresh-access');
    }
  );

  it('treats a 401 as signed out at once, without retrying', async () => {
    const calls = answerSequence([
      () =>
        HttpResponse.json({ detail: 'Invalid refresh token' }, { status: 401 })
    ]);
    const store = setupStore();

    const result = await store.dispatch(
      authApi.endpoints.getSession.initiate()
    );

    expect(calls()).toBe(1);
    expect(result.data).toBeNull();
  });

  it('stops retrying once the overall deadline has passed', async () => {
    // An edge 524 arrives only after the edge's own timeout (~100 s), so
    // the number of attempts alone does not bound how long the operator
    // watches the loader: the deadline does.
    __setSessionRetryDelaysForTests([20, 20, 20], 1);
    const calls = answerSequence([
      () =>
        HttpResponse.json(
          { code: 'refresh_lookup_unavailable' },
          { status: 503 }
        )
    ]);
    const store = setupStore();

    const result = await store.dispatch(
      authApi.endpoints.getSession.initiate()
    );

    expect(calls()).toBe(1);
    expect(result.error).toBeDefined();
  });

  it('gives up after the last retry and reports the error', async () => {
    const calls = answerSequence([
      () =>
        HttpResponse.json(
          { code: 'refresh_lookup_unavailable' },
          { status: 503 }
        )
    ]);
    const store = setupStore();

    const result = await store.dispatch(
      authApi.endpoints.getSession.initiate()
    );

    expect(calls()).toBe(4);
    expect(result.error).toBeDefined();
  });
});
