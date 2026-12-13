import { describe, it, expect, vi, afterEach } from 'vitest';
import { http, HttpResponse } from 'msw';
import { screen } from '@testing-library/react';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { url } from 'test/handlers';
import type { Role } from 'store/api/tenantApi';
import RolesTable from './RolesTable';

// Each control on the roles page follows its route's key, and a custom
// role the caller does not cover (one that runs members and roles, for an
// org_admin) offers no change at all.
const granted = vi.hoisted(() => ({ keys: [] as string[] }));
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => ({
    hasPermission: (p: string) => granted.keys.includes(p),
    hasAnyPermission: (ps: string[]) => ps.some(p => granted.keys.includes(p))
  })
}));

const TENANT = 'org-1';
const custom = (id: string, name: string): Role => ({
  id,
  tenantId: TENANT,
  name,
  description: '',
  permissions: ['crm.contact.read'],
  isSystem: false,
  isActive: true
});
const system: Role = {
  id: 'r-sys',
  tenantId: '',
  name: 'org_member',
  description: '',
  permissions: ['crm.contact.read'],
  isSystem: true,
  isActive: true
};

const stub = () =>
  server.use(
    http.get(url(`/v1/tenants/${TENANT}/authz/roles`), () =>
      HttpResponse.json({
        roles: [
          system,
          custom('r-work', 'work-role'),
          custom('r-vice', 'vice-role')
        ],
        grantableRoleIds: ['r-work'],
        revocableRoleIds: ['r-work']
      })
    )
  );

describe('RolesTable controls follow the keys', () => {
  afterEach(() => {
    granted.keys = [];
  });

  it('a reader (authz.role.read only) gets no create, edit or delete', async () => {
    granted.keys = ['authz.role.read'];
    stub();
    renderWithProviders(<RolesTable tenantId={TENANT} />);
    await screen.findByText('work-role');
    expect(
      screen.queryByRole('button', { name: /new custom role/i })
    ).toBeNull();
    expect(screen.queryByRole('button', { name: /edit role/i })).toBeNull();
    expect(screen.queryByRole('button', { name: /delete role/i })).toBeNull();
  });

  it('an org_admin changes only the custom roles it covers, never a system row', async () => {
    granted.keys = [
      'authz.role.read',
      'authz.role.create',
      'authz.role.update',
      'authz.role.delete'
    ];
    stub();
    renderWithProviders(<RolesTable tenantId={TENANT} />);
    await screen.findByText('work-role');
    expect(
      screen.getByRole('button', { name: /new custom role/i })
    ).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: /edit role work-role/i })
    ).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: /delete role work-role/i })
    ).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /role vice-role/i })
    ).toBeNull();
    expect(
      screen.queryByRole('button', { name: /edit role org_member/i })
    ).toBeNull();
  });
});
