import { describe, it, expect } from 'vitest';
import { http, HttpResponse } from 'msw';
import { screen } from '@testing-library/react';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { url } from 'test/handlers';
import type { Role } from 'store/api/tenantApi';
import RoleManagementPage from './index';

const role = (tenantId: string, name: string): Role => ({
  id: `r-${name}`,
  tenantId,
  name,
  description: '',
  permissions: [],
  isSystem: false,
  isActive: true
});

const tenantState = (impersonating: boolean) => ({
  memberships: [
    {
      tenantId: 'org-a',
      name: 'Home Org',
      slug: 'home',
      plan: 'free',
      kind: 'internal',
      roles: ['org_owner'],
      isOwner: true
    }
  ],
  currentOrgId: 'org-a',
  permissions: ['*'],
  features: [],
  systemRole: 'super_admin',
  membershipsLoaded: true,
  permissionsOrgId: impersonating ? 'org-x' : 'org-a',
  loading: false,
  error: null,
  impersonatedTenantId: impersonating ? 'org-x' : null,
  impersonatedTenantName: impersonating ? 'X Corp' : null
});

// The backend serves /v1/tenants/{id}/authz/* only for the tenant it
// resolved from X-Tenant-ID (assertTenantScope): baseApi sends the
// impersonated tenant there, so any other id in the path answers 404.
const stubRoles = () =>
  server.use(
    http.get(url('/v1/tenants/org-a/authz/roles'), () =>
      HttpResponse.json({ roles: [role('org-a', 'home-role')] })
    ),
    http.get(url('/v1/tenants/org-x/authz/roles'), () =>
      HttpResponse.json({ roles: [role('org-x', 'impersonated-role')] })
    ),
    http.get(url('/v1/tenants/:id/authz/bindings'), () =>
      HttpResponse.json({ bindings: [] })
    )
  );

describe('RoleManagementPage tenant', () => {
  it('reads the impersonated tenant while an impersonation is on', async () => {
    stubRoles();
    renderWithProviders(<RoleManagementPage />, {
      preloadedState: { tenant: tenantState(true) }
    });

    expect(await screen.findByText('impersonated-role')).toBeInTheDocument();
    expect(screen.queryByText('home-role')).not.toBeInTheDocument();
    expect(screen.getByText('X Corp')).toBeInTheDocument();
  });

  it('names the impersonated tenant by id when its name is unknown', async () => {
    stubRoles();
    renderWithProviders(<RoleManagementPage />, {
      preloadedState: {
        tenant: { ...tenantState(true), impersonatedTenantName: null }
      }
    });

    expect(await screen.findByText('impersonated-role')).toBeInTheDocument();
    expect(screen.getByText('org-x')).toBeInTheDocument();
    expect(screen.queryByText('Home Org')).not.toBeInTheDocument();
  });

  it('reads the current org otherwise', async () => {
    stubRoles();
    renderWithProviders(<RoleManagementPage />, {
      preloadedState: { tenant: tenantState(false) }
    });

    expect(await screen.findByText('home-role')).toBeInTheDocument();
    expect(screen.getByText('Home Org')).toBeInTheDocument();
  });
});

// The role bindings name every member of the tenant, so they are for who
// manages it — tenant.member.read (org_owner, org_admin) or
// system.tenants.admin. The backend answers 403 otherwise; the page does
// not offer the tab, even when the URL asks for it.
describe('RoleManagementPage bindings tab', () => {
  const withPermissions = (permissions: string[]) => ({
    ...tenantState(false),
    permissions,
    systemRole: 'operator'
  });

  it('shows the bindings tab to who may read the member list', async () => {
    stubRoles();
    renderWithProviders(<RoleManagementPage />, {
      preloadedState: {
        tenant: withPermissions(['authz.role.read', 'tenant.member.read'])
      }
    });
    expect(await screen.findByText('home-role')).toBeInTheDocument();
    expect(screen.getByText('Role Bindings')).toBeInTheDocument();
  });

  it('hides the bindings tab, even from ?tab=bindings, without it', async () => {
    stubRoles();
    renderWithProviders(<RoleManagementPage />, {
      preloadedState: { tenant: withPermissions(['authz.role.read']) },
      routerEntries: ['/admin/roles?tab=bindings']
    });
    expect(await screen.findByText('home-role')).toBeInTheDocument();
    expect(screen.queryByText('Role Bindings')).not.toBeInTheDocument();
  });
});
