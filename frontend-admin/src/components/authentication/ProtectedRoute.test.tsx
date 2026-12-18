import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Routes, Route, useLocation } from 'react-router';
import ProtectedRoute from './ProtectedRoute';

// useAuth aggregates several RTK Query calls + tenant slice. ProtectedRoute
// only consumes the resolved shape, so mock the hook directly — we're
// testing the gate's branching, not the auth pipeline.
const mockedUseAuth = vi.fn();
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => mockedUseAuth()
}));

interface AuthState {
  isAuthenticated?: boolean;
  isLoading?: boolean;
  permissions?: string[];
  tenantPermissionsResolved?: boolean;
  signedOut?: boolean;
  hasPermission?: (p: string) => boolean;
  hasAnyPermission?: (p: string[]) => boolean;
}

const setAuth = (state: AuthState) => {
  const permissions = state.permissions ?? [];
  mockedUseAuth.mockReturnValue({
    isAuthenticated: state.isAuthenticated ?? false,
    isLoading: state.isLoading ?? false,
    permissions,
    tenantPermissionsResolved: state.tenantPermissionsResolved ?? true,
    signedOut: state.signedOut ?? false,
    hasPermission:
      state.hasPermission ??
      ((p: string) => permissions.includes('*') || permissions.includes(p)),
    hasAnyPermission:
      state.hasAnyPermission ??
      ((req: string[]) =>
        permissions.includes('*') || req.some(p => permissions.includes(p)))
  });
};

const renderProtected = (
  ui: React.ReactNode,
  { initialEntries = ['/secret'] }: { initialEntries?: string[] } = {}
) =>
  render(
    <MemoryRouter initialEntries={initialEntries}>
      <Routes>
        <Route path="/secret" element={ui} />
        <Route path="/login" element={<div>LOGIN_PAGE</div>} />
        <Route path="/errors/401" element={<div>UNAUTHORIZED_PAGE</div>} />
      </Routes>
    </MemoryRouter>
  );

describe('ProtectedRoute', () => {
  beforeEach(() => {
    mockedUseAuth.mockReset();
    // ProtectedRoute logs intentional debug lines on the deny / still-loading
    // branches; this suite exercises both, so swallow them to keep test
    // stderr readable. Restored automatically between tests by vitest.
    vi.spyOn(console, 'log').mockImplementation(() => {});
    vi.spyOn(console, 'warn').mockImplementation(() => {});
  });

  it('renders a loader while auth state is resolving', () => {
    setAuth({ isLoading: true });
    renderProtected(<ProtectedRoute>SECRET</ProtectedRoute>);
    expect(screen.queryByText('SECRET')).toBeNull();
    expect(screen.queryByText('LOGIN_PAGE')).toBeNull();
  });

  it('redirects unauthenticated users to /login (default fallback)', () => {
    setAuth({ isAuthenticated: false });
    renderProtected(<ProtectedRoute>SECRET</ProtectedRoute>);
    expect(screen.getByText('LOGIN_PAGE')).toBeInTheDocument();
  });

  // The login page sends the next sign-in back to `state.from`. After a
  // session that ended that is the same person, and the deep link is the
  // point. After the user's own Logout the next one may be someone else, for
  // whom the previous user's page may be off limits (or name their data).
  describe('the page handed to the login page', () => {
    const LoginProbe = () => {
      const location = useLocation();
      const from = (location.state as { from?: { pathname?: string } } | null)
        ?.from;
      return <div>LOGIN_PAGE from={from?.pathname ?? 'none'}</div>;
    };
    const renderWithProbe = () =>
      render(
        <MemoryRouter initialEntries={['/secret']}>
          <Routes>
            <Route
              path="/secret"
              element={<ProtectedRoute>SECRET</ProtectedRoute>}
            />
            <Route path="/login" element={<LoginProbe />} />
          </Routes>
        </MemoryRouter>
      );

    it('is the current page when the session ended', () => {
      setAuth({ isAuthenticated: false, signedOut: false });
      renderWithProbe();
      expect(screen.getByText('LOGIN_PAGE from=/secret')).toBeInTheDocument();
    });

    it('is none after the user signed out', () => {
      setAuth({ isAuthenticated: false, signedOut: true });
      renderWithProbe();
      expect(screen.getByText('LOGIN_PAGE from=none')).toBeInTheDocument();
    });
  });

  it('honors a custom fallbackUrl', () => {
    setAuth({ isAuthenticated: false });
    render(
      <MemoryRouter initialEntries={['/secret']}>
        <Routes>
          <Route
            path="/secret"
            element={
              <ProtectedRoute fallbackUrl="/login?reason=custom">
                SECRET
              </ProtectedRoute>
            }
          />
          <Route path="/login" element={<div>LOGIN_PAGE</div>} />
        </Routes>
      </MemoryRouter>
    );
    expect(screen.getByText('LOGIN_PAGE')).toBeInTheDocument();
  });

  it('renders children when authenticated and no permissions are required', () => {
    setAuth({ isAuthenticated: true, permissions: [] });
    renderProtected(<ProtectedRoute>SECRET</ProtectedRoute>);
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });

  it('renders children when every required permission is held', () => {
    setAuth({
      isAuthenticated: true,
      permissions: ['billing.read', 'billing.write']
    });
    renderProtected(
      <ProtectedRoute requiredPermissions={['billing.read', 'billing.write']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });

  it('redirects to /errors/401 when a required permission is missing', () => {
    // Bug class: a deny-by-default route silently allows access because the
    // gate evaluated permissions before they finished loading, or because
    // it was checking "any" semantics where it should check "all".
    setAuth({ isAuthenticated: true, permissions: ['billing.read'] });
    renderProtected(
      <ProtectedRoute requiredPermissions={['billing.read', 'billing.write']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.queryByText('SECRET')).toBeNull();
    expect(screen.getByText('UNAUTHORIZED_PAGE')).toBeInTheDocument();
  });

  it('grants access via the * wildcard permission', () => {
    setAuth({ isAuthenticated: true, permissions: ['*'] });
    renderProtected(
      <ProtectedRoute requiredPermissions={['billing.write', 'audit.admin']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });

  // Nested array means "any of these" rather than "all". ProtectedRoute
  // detects it via Array.isArray(requiredPermissions[0]).
  it('treats a nested-array requirement as any-of', () => {
    setAuth({ isAuthenticated: true, permissions: ['billing.read'] });
    renderProtected(
      <ProtectedRoute
        requiredPermissions={
          [['billing.read', 'billing.write']] as unknown as string[]
        }
      >
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });

  // Race condition (D2): on a reload the session answers first and the
  // permissions of the active org land a round trip later. useAuth already
  // holds the system role name then, so the list is never empty: the gate
  // must ask whether the tenant permissions are known, not whether the list
  // is empty, or an org_owner lands on /errors/401 on every reload.
  it('waits instead of refusing while the tenant permissions are loading', () => {
    setAuth({
      isAuthenticated: true,
      permissions: ['operator'],
      tenantPermissionsResolved: false
    });
    renderProtected(
      <ProtectedRoute requiredPermissions={['crm.contact.read']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.queryByText('SECRET')).toBeNull();
    expect(screen.queryByText('UNAUTHORIZED_PAGE')).toBeNull();
  });

  it('opens the page once the tenant permissions land with the key', () => {
    setAuth({
      isAuthenticated: true,
      permissions: ['operator'],
      tenantPermissionsResolved: false
    });
    // A fresh element each render: React skips re-rendering an identical one.
    const ui = () => (
      <ProtectedRoute requiredPermissions={[['crm.contact.read']]}>
        SECRET
      </ProtectedRoute>
    );
    const { rerender } = renderProtected(ui());
    expect(screen.queryByText('SECRET')).toBeNull();

    setAuth({
      isAuthenticated: true,
      permissions: ['crm.contact.read', 'operator'],
      tenantPermissionsResolved: true
    });
    rerender(
      <MemoryRouter initialEntries={['/secret']}>
        <Routes>
          <Route path="/secret" element={ui()} />
          <Route path="/errors/401" element={<div>UNAUTHORIZED_PAGE</div>} />
        </Routes>
      </MemoryRouter>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
    expect(screen.queryByText('UNAUTHORIZED_PAGE')).toBeNull();
  });

  it('refuses once the tenant permissions are known and lack the key', () => {
    setAuth({
      isAuthenticated: true,
      permissions: ['operator'],
      tenantPermissionsResolved: true
    });
    renderProtected(
      <ProtectedRoute requiredPermissions={['crm.contact.read']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('UNAUTHORIZED_PAGE')).toBeInTheDocument();
  });

  it('does not wait when what is already known grants the page', () => {
    // A platform role name or the * wildcard needs no tenant answer: no
    // spinner for an administrator on a route that lists the role.
    setAuth({
      isAuthenticated: true,
      permissions: ['administrator'],
      tenantPermissionsResolved: false
    });
    renderProtected(
      <ProtectedRoute
        requiredPermissions={[['forms.event.admin', 'administrator']]}
      >
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });

  it('refuses a user with no permission at all once that is known', () => {
    setAuth({
      isAuthenticated: true,
      permissions: [],
      tenantPermissionsResolved: true
    });
    renderProtected(
      <ProtectedRoute requiredPermissions={['billing.read']}>
        SECRET
      </ProtectedRoute>
    );
    expect(screen.getByText('UNAUTHORIZED_PAGE')).toBeInTheDocument();
  });

  it('passes children straight through when requireAuth=false', () => {
    setAuth({ isAuthenticated: false });
    renderProtected(
      <ProtectedRoute requireAuth={false}>SECRET</ProtectedRoute>
    );
    expect(screen.getByText('SECRET')).toBeInTheDocument();
  });
});
