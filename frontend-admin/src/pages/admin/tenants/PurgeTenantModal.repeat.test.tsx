import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { toast } from 'react-toastify';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import type { AdminOrgListItem } from 'store/api/tenantApi';
import PurgeTenantModal from './PurgeTenantModal';

vi.mock('react-toastify', async importOriginal => {
  const actual = await importOriginal<typeof import('react-toastify')>();
  return {
    ...actual,
    toast: Object.assign(vi.fn(), {
      ...actual.toast,
      success: vi.fn(),
      error: vi.fn(),
      warning: vi.fn()
    })
  };
});

const baseOrg = (
  overrides: Partial<AdminOrgListItem> = {}
): AdminOrgListItem => ({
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

const confirmPurge = (slug: string, button: RegExp) => {
  fireEvent.click(screen.getByRole('button', { name: /i understand/i }));
  fireEvent.change(screen.getByPlaceholderText(slug), {
    target: { value: slug }
  });
  fireEvent.click(screen.getByRole('button', { name: button }));
};

describe('PurgeTenantModal — repeat and incomplete purge', () => {
  beforeEach(() => {
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    vi.mocked(toast.warning).mockClear();
  });

  it('a purged tenant gets the repeat copy, not the first-purge warning', () => {
    renderWithProviders(
      <PurgeTenantModal
        org={baseOrg({ status: 'purged', purgedAt: '2026-12-11T05:00:00Z' })}
        show
        onHide={() => {}}
      />
    );
    expect(screen.getByText(/already purged/i)).toBeInTheDocument();
    expect(screen.queryByText(/deleted from KMS/i)).not.toBeInTheDocument();
  });

  it('a tenant purged and then archived gets the repeat copy too', () => {
    renderWithProviders(
      <PurgeTenantModal
        org={baseOrg({ status: 'archived', purgedAt: '2026-12-11T05:00:00Z' })}
        show
        onHide={() => {}}
      />
    );
    expect(screen.getByText(/already purged/i)).toBeInTheDocument();
  });

  it('a repeat that succeeds says so', async () => {
    server.use(
      http.post(
        '*/v1/admin/tenants/tenant-1/purge',
        () => new HttpResponse(null, { status: 204 })
      )
    );
    const onHide = vi.fn();
    renderWithProviders(
      <PurgeTenantModal
        org={baseOrg({ status: 'purged', purgedAt: '2026-12-11T05:00:00Z' })}
        show
        onHide={onHide}
      />
    );
    confirmPurge('acme', /^repeat purge$/i);
    await waitFor(() => expect(toast.success).toHaveBeenCalled());
    expect(String(vi.mocked(toast.success).mock.calls[0][0])).toMatch(
      /repeated/i
    );
    expect(onHide).toHaveBeenCalled();
  });

  it('a 409 tenant.purge_incomplete is a warning that names the remedy, and closes the modal', async () => {
    server.use(
      http.post('*/v1/admin/tenants/tenant-1/purge', () =>
        HttpResponse.json(
          {
            status: 409,
            code: 'tenant.purge_incomplete',
            detail:
              'The tenant is purged, but some modules kept its data. Repeat the purge.'
          },
          { status: 409 }
        )
      )
    );
    const onHide = vi.fn();
    const onPurged = vi.fn();
    renderWithProviders(
      <PurgeTenantModal
        org={baseOrg()}
        show
        onHide={onHide}
        onPurged={onPurged}
      />
    );
    confirmPurge('acme', /^purge tenant$/i);
    await waitFor(() => expect(toast.warning).toHaveBeenCalled());
    expect(String(vi.mocked(toast.warning).mock.calls[0][0])).toMatch(
      /repeat the purge/i
    );
    expect(toast.error).not.toHaveBeenCalled();
    expect(onPurged).toHaveBeenCalled();
    expect(onHide).toHaveBeenCalled();
  });
});
