import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { toast } from 'react-toastify';
import i18n from '../../../i18n';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { url } from 'test/handlers';
import { resolveErrorMessage } from 'helpers/errorMessage';
import type { Binding, Role } from 'store/api/tenantApi';
import BindingsTable from './BindingsTable';
import DeleteRoleModal from './DeleteRoleModal';
import EditRoleModal from './EditRoleModal';
import RolesTable from './RolesTable';

// Controls follow their route's key. Tests grant every key unless they say
// otherwise.
const granted = vi.hoisted(() => ({ keys: ['*'] as string[] }));
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => ({
    hasPermission: (p: string) =>
      granted.keys.includes('*') || granted.keys.includes(p),
    hasAnyPermission: (ps: string[]) =>
      granted.keys.includes('*') || ps.some(p => granted.keys.includes(p))
  })
}));

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// The two refusals of the cascade rule read backwards carry their own
// codes. The console must show its own translated sentence for them, not
// the server's English detail.

const TENANT = 'org-1';
const SERVER_DETAIL = 'server english detail that must not be shown';

const refuse = (code: string) => () =>
  HttpResponse.json(
    { status: 403, title: 'Forbidden', detail: SERVER_DETAIL, code },
    { status: 403 }
  );

const role: Role = {
  id: 'r-1',
  tenantId: TENANT,
  name: 'custom-high',
  description: '',
  permissions: ['crm.contact.read'],
  isSystem: false,
  isActive: true
};

const binding: Binding = {
  id: 'b-1',
  userUUID: 'u-1',
  tenantId: TENANT,
  roleId: 'r-1',
  roleName: 'custom-high',
  grantedAt: '2026-06-01T10:00:00Z'
};

const lastErrorToast = () =>
  String(vi.mocked(toast.error).mock.calls.slice(-1)[0]?.[0] ?? '');

describe('cascade refusal codes are translated', () => {
  beforeEach(() => vi.mocked(toast.error).mockClear());
  afterEach(async () => {
    await i18n.changeLanguage('en');
  });

  it.each(['en', 'it'])('both codes have their own %s sentence', async lng => {
    await i18n.changeLanguage(lng);
    for (const code of [
      'authz.binding_not_revocable',
      'authz.role_not_changeable'
    ]) {
      expect(i18n.exists(`errors.${code}`), `${lng} errors.${code}`).toBe(true);
      expect(resolveErrorMessage({ code, detail: SERVER_DETAIL })).not.toBe(
        SERVER_DETAIL
      );
    }
  });

  it('BindingsTable: a refused revoke shows the translated sentence', async () => {
    server.use(
      http.get(url(`/v1/tenants/${TENANT}/authz/bindings`), () =>
        HttpResponse.json({ bindings: [binding] })
      ),
      http.delete(
        url(`/v1/tenants/${TENANT}/authz/bindings/b-1`),
        refuse('authz.binding_not_revocable')
      )
    );
    window.confirm = vi.fn(() => true);
    renderWithProviders(<BindingsTable tenantId={TENANT} />);

    await userEvent.click(
      await screen.findByRole('button', { name: /revoke custom-high/i })
    );

    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(lastErrorToast()).toContain(
      i18n.t('errors.authz.binding_not_revocable')
    );
    expect(lastErrorToast()).not.toContain(SERVER_DETAIL);
  });

  it('RolesTable: a refused enable/disable shows the translated sentence', async () => {
    server.use(
      http.get(url(`/v1/tenants/${TENANT}/authz/roles`), () =>
        HttpResponse.json({ roles: [role] })
      ),
      http.patch(
        url(`/v1/tenants/${TENANT}/authz/roles/r-1`),
        refuse('authz.role_not_changeable')
      )
    );
    renderWithProviders(<RolesTable tenantId={TENANT} />);

    await userEvent.click(await screen.findByLabelText(/disable role/i));

    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(lastErrorToast()).toContain(
      i18n.t('errors.authz.role_not_changeable')
    );
    expect(lastErrorToast()).not.toContain(SERVER_DETAIL);
  });

  it('EditRoleModal: a refused save shows the translated sentence', async () => {
    server.use(
      http.patch(
        url(`/v1/tenants/${TENANT}/authz/roles/r-1`),
        refuse('authz.role_not_changeable')
      )
    );
    renderWithProviders(
      <EditRoleModal tenantId={TENANT} role={role} show onHide={() => {}} />
    );

    await userEvent.click(await screen.findByLabelText(/active/i));
    await userEvent.click(
      screen.getByRole('button', { name: /save changes/i })
    );

    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(lastErrorToast()).toContain(
      i18n.t('errors.authz.role_not_changeable')
    );
    expect(lastErrorToast()).not.toContain(SERVER_DETAIL);
  });

  it('DeleteRoleModal: a refused delete shows the translated sentence', async () => {
    server.use(
      http.delete(
        url(`/v1/tenants/${TENANT}/authz/roles/r-1`),
        refuse('authz.role_not_changeable')
      )
    );
    renderWithProviders(
      <DeleteRoleModal tenantId={TENANT} role={role} show onHide={() => {}} />
    );

    await userEvent.click(
      await screen.findByRole('button', { name: /delete role/i })
    );

    await waitFor(() => expect(toast.error).toHaveBeenCalled());
    expect(lastErrorToast()).toContain(
      i18n.t('errors.authz.role_not_changeable')
    );
    expect(lastErrorToast()).not.toContain(SERVER_DETAIL);
  });
});
