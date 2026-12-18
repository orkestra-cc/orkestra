import { describe, it, expect, vi } from 'vitest';
import { toast } from 'react-toastify';
import { http, HttpResponse } from 'msw';
import { Routes, Route, useLocation } from 'react-router';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import LoginMfaVerify from './LoginMfaVerify';
import { DEFAULT_POST_LOGIN } from 'utils/returnTo';

vi.mock('react-toastify', async importOriginal => {
  const actual = await importOriginal<typeof import('react-toastify')>();
  return {
    ...actual,
    toast: Object.assign(vi.fn(), {
      ...actual.toast,
      success: vi.fn(),
      error: vi.fn(),
      warning: vi.fn(),
      info: vi.fn()
    })
  };
});

const Probe = ({ label }: { label: string }) => {
  const location = useLocation();
  return <div data-testid={`${label}-pathname`}>{location.pathname}</div>;
};

const okVerify = http.post('*/v1/auth/operator/mfa/login/verify', () =>
  HttpResponse.json({
    success: true,
    user: {
      id: 'u-1',
      email: 'op@example.com',
      fullName: 'Op User',
      isActive: true,
      roles: ['operator'],
      createdAt: '2026-01-01T00:00:00Z',
      updatedAt: '2026-01-01T00:00:00Z'
    }
  })
);

const renderMfa = (state: Record<string, unknown>) =>
  renderWithProviders(
    <Routes>
      <Route path="/mfa/verify" element={<LoginMfaVerify />} />
      <Route path={DEFAULT_POST_LOGIN} element={<Probe label="dashboard" />} />
      <Route path="/admin/modules" element={<Probe label="deeplink" />} />
      <Route path="/login" element={<Probe label="login" />} />
    </Routes>,
    { routerEntries: [{ pathname: '/mfa/verify', state }] }
  );

const submitCode = async () => {
  const user = userEvent.setup();
  await user.type(screen.getByRole('textbox'), '123456');
  await user.click(screen.getByRole('button', { name: /verify and sign in/i }));
};

describe('LoginMfaVerify', () => {
  it('lands on the forwarded returnTo after a successful TOTP verify', async () => {
    server.use(okVerify);

    renderMfa({ challengeId: 'challenge-abc', returnTo: '/admin/modules' });
    await submitCode();

    expect(await screen.findByTestId('deeplink-pathname')).toHaveTextContent(
      '/admin/modules'
    );
  });

  it('falls back to the dashboard when no returnTo was forwarded', async () => {
    server.use(okVerify);

    renderMfa({ challengeId: 'challenge-abc' });
    await submitCode();

    expect(await screen.findByTestId('dashboard-pathname')).toHaveTextContent(
      DEFAULT_POST_LOGIN
    );
  });

  it('ignores an off-site returnTo and uses the dashboard', async () => {
    server.use(okVerify);

    renderMfa({ challengeId: 'challenge-abc', returnTo: '//evil.com' });
    await submitCode();

    expect(await screen.findByTestId('dashboard-pathname')).toHaveTextContent(
      DEFAULT_POST_LOGIN
    );
  });

  it('refuses an empty code client-side without calling the backend', async () => {
    let calls = 0;
    server.use(
      http.post('*/v1/auth/operator/mfa/login/verify', () => {
        calls++;
        return HttpResponse.json({
          success: true,
          user: {
            id: 'u-1',
            email: 'op@example.com',
            fullName: 'Op',
            isActive: true,
            roles: ['operator'],
            createdAt: '2026-01-01T00:00:00Z',
            updatedAt: '2026-01-01T00:00:00Z'
          }
        });
      })
    );
    renderMfa({ challengeId: 'challenge-abc' });
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: /verify and sign in/i }));
    expect(
      await screen.findByText(/enter the code shown in your authenticator app/i)
    ).toBeInTheDocument();
    expect(calls).toBe(0);
  });

  // A wrong code is a verdict on the code, not on the session. The backend
  // keeps the challenge open (five attempts), so the page must too: the
  // message sits under the field and the next code goes to the same
  // challenge, without typing the password again.
  it('keeps the challenge open after a wrong code and says so under the field', async () => {
    const challenges: string[] = [];
    let attempt = 0;
    server.use(
      http.post('*/v1/auth/operator/mfa/login/verify', async ({ request }) => {
        const body = (await request.json()) as { challengeId: string };
        challenges.push(body.challengeId);
        attempt += 1;
        if (attempt === 1) {
          return HttpResponse.json(
            { code: 'auth.mfa_code_invalid', detail: 'invalid code' },
            { status: 401 }
          );
        }
        return HttpResponse.json({
          success: true,
          user: {
            id: 'u-1',
            email: 'op@example.com',
            fullName: 'Op',
            isActive: true,
            roles: ['operator'],
            createdAt: '2026-01-01T00:00:00Z',
            updatedAt: '2026-01-01T00:00:00Z'
          }
        });
      })
    );
    renderMfa({ challengeId: 'challenge-abc', returnTo: '/admin/modules' });
    const user = userEvent.setup();

    await submitCode();

    const field = screen.getByRole('textbox');
    expect(
      await screen.findByText('Incorrect code. Please try again.')
    ).toHaveClass('invalid-feedback');
    expect(field).toHaveAttribute('aria-invalid', 'true');
    expect(screen.queryByTestId('login-pathname')).toBeNull();

    await user.clear(field);
    await user.type(field, '654321');
    await user.click(
      screen.getByRole('button', { name: /verify and sign in/i })
    );

    expect(await screen.findByTestId('deeplink-pathname')).toHaveTextContent(
      '/admin/modules'
    );
    expect(challenges).toEqual(['challenge-abc', 'challenge-abc']);
  });

  // A challenge that is over — expired (5 minutes), spent, or past its
  // budget (a 401 with no code), or the attempts lock (429) — cannot take
  // another code: back to the login page, saying why, with the page the
  // user was going to kept.
  it.each([
    [
      'an expired challenge',
      401,
      { detail: 'invalid or expired challenge' },
      'This sign-in has expired. Sign in again.'
    ],
    [
      'the attempts lock',
      429,
      { detail: 'too many attempts' },
      'Too many attempts. Sign in again from the login page.'
    ]
  ])(
    '%s sends back to the login page with its message',
    async (_, status, body, message) => {
      vi.mocked(toast.error).mockClear();
      server.use(
        http.post('*/v1/auth/operator/mfa/login/verify', () =>
          HttpResponse.json(body, { status })
        )
      );
      renderMfa({ challengeId: 'challenge-abc', returnTo: '/admin/modules' });

      await submitCode();

      expect(await screen.findByTestId('login-pathname')).toHaveTextContent(
        '/login'
      );
      expect(toast.error).toHaveBeenCalledWith(message, expect.anything());
    }
  );
});
