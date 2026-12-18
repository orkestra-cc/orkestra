import { describe, it, expect } from 'vitest';
import { waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import { emptySelfAuthMethods, url } from 'test/handlers';
import { authApi } from './authApi';
import { mfaApi } from './mfaApi';

// The "Two-factor" tile at the top of /user/security reads
// getSelfAuthMethods. Every mutation that adds or removes a factor must
// refresh it, or the tile keeps saying "Off" after a successful enrolment
// until the page is reloaded.
describe('factor mutations refresh the self auth-methods summary', () => {
  const cases: Array<{
    name: string;
    method: 'post' | 'delete';
    path: string;
    run: (store: ReturnType<typeof setupStore>) => Promise<unknown>;
  }> = [
    {
      name: 'TOTP enrolment confirm',
      method: 'post',
      path: '/v1/auth/operator/mfa/enroll/confirm',
      run: store =>
        store.dispatch(
          mfaApi.endpoints.enrollMfaConfirm.initiate({
            challengeId: 'enr-1',
            code: '123456'
          })
        )
    },
    {
      name: 'factor removal',
      method: 'post',
      path: '/v1/auth/operator/me/mfa/remove',
      run: store => store.dispatch(mfaApi.endpoints.removeMfa.initiate())
    },
    {
      name: 'passkey registration',
      method: 'post',
      path: '/v1/auth/operator/mfa/webauthn/register/finish',
      run: store =>
        store.dispatch(
          mfaApi.endpoints.webAuthnRegisterFinish.initiate({
            challengeId: 'ch-1',
            name: 'Laptop',
            attestationResponse: {}
          } as never)
        )
    },
    {
      name: 'passkey removal',
      method: 'delete',
      path: '/v1/auth/operator/me/mfa/webauthn/credentials/cred-1',
      run: store =>
        store.dispatch(
          mfaApi.endpoints.webAuthnRemove.initiate({ credentialId: 'cred-1' })
        )
    }
  ];

  it.each(cases)('$name refetches the summary', async c => {
    let reads = 0;
    server.use(
      http.get(url('/v1/auth/operator/me/auth-methods'), () => {
        reads++;
        return HttpResponse.json(emptySelfAuthMethods);
      }),
      http[c.method](url(c.path), () =>
        HttpResponse.json({ success: true, backupCodes: [] })
      )
    );
    const store = setupStore();
    const methods = store.dispatch(
      authApi.endpoints.getSelfAuthMethods.initiate()
    );
    try {
      await methods.unwrap();
      expect(reads).toBe(1);
      await c.run(store);
      await waitFor(() => expect(reads).toBe(2));
    } finally {
      methods.unsubscribe();
    }
  });
});
