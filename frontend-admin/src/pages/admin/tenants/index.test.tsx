import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { toast } from 'react-toastify';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import type { AdminOrgListItem } from 'store/api/tenantApi';
import TenantManagementPage from './index';

// Both list pages pass detailPathPrefix, so a row navigates to the detail
// page — a 404 for an archived or purged tenant — and TenantDetailModal,
// the only place that offered the purge, never opened. The purge and its
// repeat are now reached from the row of the list and open PurgeTenantModal
// with its double confirm.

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

const mockedUseAuth = vi.fn();
vi.mock('hooks/auth/useAuthRTK', () => ({ useAuth: () => mockedUseAuth() }));
const authWith = (permissions: string[]) => ({
  hasPermission: (p: string) => permissions.includes(p)
});

const org = (overrides: Partial<AdminOrgListItem>): AdminOrgListItem => ({
  id: 'tenant-1',
  name: 'Acme',
  slug: 'acme',
  ownerUserUUID: 'u-1',
  plan: 'free',
  features: [],
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
  status: 'active',
  kind: 'internal',
  memberCount: 3,
  ...overrides
});

const tenants = [
  org({ id: 't-active', name: 'Active Tenant', slug: 'active' }),
  org({
    id: 't-archived',
    name: 'Archived Tenant',
    slug: 'archived',
    status: 'archived',
    deletedAt: '2026-01-02T00:00:00Z'
  }),
  org({
    id: 't-purged',
    name: 'Purged Tenant',
    slug: 'purged',
    status: 'purged',
    purgedAt: '2026-01-03T00:00:00Z'
  })
];

const purges: string[] = [];

beforeEach(() => {
  purges.length = 0;
  vi.mocked(toast.success).mockClear();
  vi.mocked(toast.warning).mockClear();
  vi.mocked(toast.error).mockClear();
  server.use(
    http.get('*/v1/admin/tenants', () => HttpResponse.json({ tenants })),
    http.post('*/v1/admin/tenants/:id/purge', ({ params }) => {
      purges.push(String(params.id));
      return HttpResponse.json(
        {
          status: 409,
          code: 'tenant.purge_incomplete',
          detail: 'The tenant is purged, but some modules kept its data.'
        },
        { status: 409 }
      );
    })
  );
});

const rowFor = async (name: string) => {
  const cell = await screen.findByText(name);
  return cell.closest('tr') as HTMLElement;
};

const renderPage = () =>
  renderWithProviders(
    <TenantManagementPage detailPathPrefix="/admin/internal/tenants" />
  );

describe('TenantManagementPage — purge from the list', () => {
  it('a purged row opens the repeat in PurgeTenantModal, behind its double confirm', async () => {
    mockedUseAuth.mockReturnValue(authWith(['system.tenants.admin']));
    renderPage();

    fireEvent.click(
      within(await rowFor('Purged Tenant')).getByRole('button', {
        name: 'Repeat purge'
      })
    );

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/already purged/i)).toBeInTheDocument();
    // Nothing is sent before the warning is acknowledged and the slug typed.
    expect(purges).toEqual([]);
    fireEvent.click(
      within(dialog).getByRole('button', { name: /i understand/i })
    );
    fireEvent.change(within(dialog).getByPlaceholderText('purged'), {
      target: { value: 'purged' }
    });
    fireEvent.click(
      within(dialog).getByRole('button', { name: /^repeat purge$/i })
    );

    await waitFor(() => expect(purges).toEqual(['t-purged']));
    // 409 tenant.purge_incomplete stays a warning inviting a repeat.
    await waitFor(() => expect(toast.warning).toHaveBeenCalled());
    expect(toast.error).not.toHaveBeenCalled();
  });

  it('an archived row opens the first purge', async () => {
    mockedUseAuth.mockReturnValue(authWith(['system.tenants.admin']));
    renderPage();

    fireEvent.click(
      within(await rowFor('Archived Tenant')).getByRole('button', {
        name: 'Purge'
      })
    );

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).queryByText(/already purged/i)
    ).not.toBeInTheDocument();
    expect(
      within(dialog).getByRole('button', { name: /i understand/i })
    ).toBeInTheDocument();
  });

  it('offers no purge to a caller without system.tenants.admin', async () => {
    mockedUseAuth.mockReturnValue(authWith([]));
    renderPage();

    await rowFor('Purged Tenant');
    expect(
      screen.queryByRole('button', { name: /purge/i })
    ).not.toBeInTheDocument();
  });
});
