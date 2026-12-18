import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { toast } from 'react-toastify';
import i18n from '../../../i18n';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { url } from 'test/handlers';
import type { Role } from 'store/api/tenantApi';
import CreateBindingModal from './CreateBindingModal';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// Granting a platform role inside a tenant is refused with 400
// authz.platform_role_not_grantable_in_tenant. The modal shows the
// console's own sentence, in the console's language, not the server's
// English detail inside an Italian sentence.

const TENANT = 'org-1';
const SERVER_DETAIL = 'platform roles must be granted globally';

const administrator: Role = {
  id: 'r-admin',
  tenantId: '',
  name: 'administrator',
  description: '',
  permissions: ['tenant.read'],
  isSystem: true,
  isActive: true
};

const lastErrorToast = () =>
  String(vi.mocked(toast.error).mock.calls.slice(-1)[0]?.[0] ?? '');

describe('CreateBindingModal refusal codes', () => {
  beforeEach(() => vi.mocked(toast.error).mockClear());
  afterEach(async () => {
    await i18n.changeLanguage('en');
  });

  it.each(['en', 'it'])(
    'a platform role refused in a tenant shows the %s sentence',
    async lng => {
      await i18n.changeLanguage(lng);
      server.use(
        http.get(url(`/v1/tenants/${TENANT}/authz/roles`), () =>
          HttpResponse.json({ roles: [administrator] })
        ),
        http.post(url(`/v1/tenants/${TENANT}/authz/bindings`), () =>
          HttpResponse.json(
            {
              status: 400,
              title: 'Bad Request',
              detail: SERVER_DETAIL,
              code: 'authz.platform_role_not_grantable_in_tenant'
            },
            { status: 400 }
          )
        )
      );
      renderWithProviders(
        <CreateBindingModal tenantId={TENANT} show onHide={() => {}} />
      );

      await userEvent.type(screen.getByRole('textbox'), 'u-1');
      await screen.findByRole('option', { name: /administrator/ });
      await userEvent.selectOptions(screen.getByRole('combobox'), 'r-admin');
      await userEvent.click(
        screen.getByRole('button', {
          name: i18n.t('adminRoles.bindingModal.grant')
        })
      );

      await waitFor(() => expect(toast.error).toHaveBeenCalled());
      expect(
        i18n.exists('errors.authz.platform_role_not_grantable_in_tenant')
      ).toBe(true);
      expect(lastErrorToast()).toContain(
        i18n.t('errors.authz.platform_role_not_grantable_in_tenant')
      );
      expect(lastErrorToast()).not.toContain(SERVER_DETAIL);
    }
  );
});

// Only org_owner names an org_admin or org_owner. The backend lists the
// roles the caller may grant (grantableRoleIds); the modal offers only
// those.
describe('CreateBindingModal grantable roles', () => {
  const role = (id: string, name: string): Role => ({
    id,
    tenantId: '',
    name,
    description: '',
    permissions: ['tenant.read'],
    isSystem: true,
    isActive: true
  });

  it('offers only the roles the caller may grant', async () => {
    server.use(
      http.get(url(`/v1/tenants/${TENANT}/authz/roles`), () =>
        HttpResponse.json({
          roles: [
            role('r-owner', 'org_owner'),
            role('r-admin', 'org_admin'),
            role('r-member', 'org_member'),
            role('r-viewer', 'org_viewer')
          ],
          grantableRoleIds: ['r-member', 'r-viewer']
        })
      )
    );
    renderWithProviders(
      <CreateBindingModal tenantId={TENANT} show onHide={() => {}} />
    );

    await screen.findByRole('option', { name: /org_member/ });
    expect(screen.getByRole('option', { name: /org_viewer/ })).toBeTruthy();
    expect(screen.queryByRole('option', { name: /org_admin/ })).toBeNull();
    expect(screen.queryByRole('option', { name: /org_owner/ })).toBeNull();
  });
});
