import { describe, it, expect, vi } from 'vitest';
import { screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import NoWorkspaceNotice from './NoWorkspaceNotice';

const auth = vi.hoisted(() => ({ tenantsAdmin: false }));
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => ({ hasPermission: () => auth.tenantsAdmin })
}));

// A user who belongs to no tenant sees the pages of a tenant's data
// list nothing while every request is refused "tenant context
// required". One notice in the layout says why, instead of each page
// passing an empty list for "no data yet".

const tenant = (overrides: Record<string, unknown> = {}) => ({
  memberships: [],
  currentOrgId: null,
  permissions: [],
  features: [],
  systemRole: '',
  membershipsLoaded: true,
  permissionsOrgId: null,
  loading: false,
  error: null,
  impersonatedTenantId: null,
  impersonatedTenantName: null,
  ...overrides
});

const render = (state: ReturnType<typeof tenant>) =>
  renderWithProviders(<NoWorkspaceNotice />, {
    preloadedState: { tenant: state } as never
  });

describe('NoWorkspaceNotice', () => {
  it('says the user has no workspace once the memberships are known', () => {
    auth.tenantsAdmin = false;
    render(tenant());
    expect(screen.getByRole('status')).toHaveTextContent(
      'You are not a member of any workspace'
    );
    expect(screen.getByRole('status')).not.toHaveTextContent('nine-dot menu');
  });

  it('points a tenants administrator to impersonation', () => {
    auth.tenantsAdmin = true;
    render(tenant());
    expect(screen.getByRole('status')).toHaveTextContent('nine-dot menu');
    auth.tenantsAdmin = false;
  });

  it('points to impersonation whoever the platform tenant list answers', async () => {
    auth.tenantsAdmin = false;
    server.use(
      http.get('*/v1/admin/tenants', () => HttpResponse.json({ tenants: [] }))
    );
    render(tenant());
    expect(
      await screen.findByText(/impersonate it from the nine-dot menu/)
    ).toBeInTheDocument();
  });

  it('stays quiet while the memberships are loading', () => {
    render(tenant({ membershipsLoaded: false }));
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  it('stays quiet for a member, and during an impersonation', () => {
    const { unmount } = render(
      tenant({
        memberships: [
          {
            tenantId: 'org-a',
            name: 'A',
            slug: 'a',
            plan: 'free',
            kind: 'internal',
            roles: ['org_member'],
            isOwner: false
          }
        ],
        currentOrgId: 'org-a'
      })
    );
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
    unmount();

    render(
      tenant({ impersonatedTenantId: 'org-x', impersonatedTenantName: 'X' })
    );
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });
});
