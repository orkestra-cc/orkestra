import { describe, it, expect, vi } from 'vitest';
import { act, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { useLocation } from 'react-router';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import { locationToReturnTo, sanitizeReturnTo } from 'utils/returnTo';
import AuthProvider from './AuthProvider';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// The callback AuthProvider registers with baseApi, captured as registered.
const captured = vi.hoisted(() => ({
  navigateToLogin: null as ((path?: string) => void) | null
}));
vi.mock('store/api/baseApi', async importOriginal => {
  const actual = await importOriginal<typeof import('store/api/baseApi')>();
  return {
    ...actual,
    setNavigateToLogin: (fn: (path?: string) => void) => {
      captured.navigateToLogin = fn;
      actual.setNavigateToLogin(fn);
    }
  };
});

const LocationProbe = () => {
  const location = useLocation();
  return (
    <>
      <span data-testid="path">{location.pathname}</span>
      <span data-testid="from">
        {JSON.stringify(
          (location.state as { from?: unknown } | null)?.from ?? null
        )}
      </span>
    </>
  );
};

// A session that ends (session_revoked) signs out; the sign-out cleanup
// resets the API cache, so the session check runs again and meets the
// same coded 401 — and baseApi calls navigateToLogin a second time, now
// with the page the browser is on: /login. That second call used to
// replace the deep link saved by the first with "/login", which the login
// form then dropped for the dashboard.
describe('AuthProvider — a second redirect keeps the first deep link', () => {
  it('does not navigate again from the login page', async () => {
    server.use(
      http.get('*/v1/auth/session', () => HttpResponse.json({ user: null }))
    );
    window.history.pushState({}, '', '/admin/modules?tab=addons');
    renderWithProviders(
      <AuthProvider>
        <LocationProbe />
      </AuthProvider>,
      { routerEntries: ['/admin/modules?tab=addons'] }
    );
    await waitFor(() => expect(captured.navigateToLogin).not.toBeNull());

    act(() => captured.navigateToLogin?.('/admin/modules?tab=addons'));
    await waitFor(() =>
      expect(screen.getByTestId('path')).toHaveTextContent('/login')
    );
    // The browser is on the login page when the second call comes.
    window.history.replaceState({}, '', '/login');
    act(() => captured.navigateToLogin?.('/login'));

    const from = JSON.parse(screen.getByTestId('from').textContent ?? 'null');
    expect(sanitizeReturnTo(locationToReturnTo(from))).toBe(
      '/admin/modules?tab=addons'
    );
    window.history.replaceState({}, '', '/');
  });
});
