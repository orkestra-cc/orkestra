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
const planChanges: Array<{ id: string; body: unknown }> = [];

beforeEach(() => {
  purges.length = 0;
  planChanges.length = 0;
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

  // An administrator with no workspace: the console cannot read their
  // system keys (they come from a tenant's /authz/me), so hasPermission
  // says no; the backend answers for them (useTenantsAdmin) and the
  // purge and plan buttons are offered.
  it('offers the purge and the plan change to an administrator with no workspace', async () => {
    mockedUseAuth.mockReturnValue(authWith([]));
    renderWithProviders(
      <TenantManagementPage detailPathPrefix="/admin/internal/tenants" />,
      {
        preloadedState: {
          tenant: {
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
            impersonatedTenantName: null
          }
        }
      }
    );

    expect(
      await within(await rowFor('Purged Tenant')).findByRole('button', {
        name: 'Repeat purge'
      })
    ).toBeInTheDocument();
    // The plan change follows the same check: offered, and its dialog opens.
    fireEvent.click(
      within(await rowFor('Active Tenant')).getByRole('button', {
        name: 'Change plan'
      })
    );
    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByRole('button', { name: 'Save plan' })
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

// The plan change is reached from the row of the list, in a modal,
// only by whoever holds system.tenants.admin (the admin route's gate).
describe('TenantManagementPage — plan change from the list', () => {
  const armPlan = (answer: () => Response) =>
    server.use(
      http.patch('*/v1/admin/tenants/:id/plan', async ({ params, request }) => {
        planChanges.push({ id: String(params.id), body: await request.json() });
        return answer();
      })
    );

  const openPlanModal = async () => {
    fireEvent.click(
      within(await rowFor('Active Tenant')).getByRole('button', {
        name: 'Change plan'
      })
    );
    return screen.findByRole('dialog');
  };

  it('changes the plan of the row through the admin route', async () => {
    mockedUseAuth.mockReturnValue(authWith(['system.tenants.admin']));
    armPlan(() =>
      HttpResponse.json(org({ id: 't-active', name: 'Active Tenant' }))
    );
    renderPage();

    const dialog = await openPlanModal();
    const select = within(dialog).getByRole('combobox');
    expect(select).toHaveValue('free');
    const save = within(dialog).getByRole('button', { name: 'Save plan' });
    // Nothing to save while the plan is the current one.
    expect(save).toBeDisabled();

    fireEvent.change(select, { target: { value: 'pro' } });
    fireEvent.click(save);

    await waitFor(() =>
      expect(planChanges).toEqual([{ id: 't-active', body: { plan: 'pro' } }])
    );
    await waitFor(() => expect(toast.success).toHaveBeenCalled());
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
  });

  it('shows a refusal by its translated sentence, not the server detail', async () => {
    mockedUseAuth.mockReturnValue(authWith(['system.tenants.admin']));
    armPlan(() =>
      HttpResponse.json(
        {
          status: 403,
          code: 'tenant.primary_owner_required',
          detail: 'server english detail'
        },
        { status: 403 }
      )
    );
    renderPage();

    const dialog = await openPlanModal();
    fireEvent.change(within(dialog).getByRole('combobox'), {
      target: { value: 'enterprise' }
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save plan' }));

    expect(
      await within(dialog).findByText(
        "Only the tenant's primary owner or a platform administrator can archive this tenant or change its plan."
      )
    ).toBeInTheDocument();
    expect(screen.queryByText(/server english detail/)).not.toBeInTheDocument();
  });

  it('offers no plan change to a caller without system.tenants.admin', async () => {
    mockedUseAuth.mockReturnValue(authWith([]));
    renderPage();

    await rowFor('Active Tenant');
    expect(
      screen.queryByRole('button', { name: 'Change plan' })
    ).not.toBeInTheDocument();
  });
});
