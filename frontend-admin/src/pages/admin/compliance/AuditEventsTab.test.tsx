import { describe, it, expect, afterEach } from 'vitest';
import { http, HttpResponse } from 'msw';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import i18n from '../../../i18n';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import { url } from 'test/handlers';
import AuditEventsTab from './AuditEventsTab';

// The audit trail on screen said who acted only as a bare UUID and never
// on whom, nor what changed, the code of a refusal or whether the actor
// was impersonating. Each row now names its subject and opens a detail
// with all of it.

const SUBJECT = '8ed1d09f-0000-4000-8000-00000000bf26';

const roleChanged = {
  uuid: 'ev-1',
  tenantId: 't-1',
  actorUserId: 'u-actor',
  actorEmail: 'actor@example.test',
  actorType: 'user',
  action: 'tenant.member.role_changed',
  resourceType: 'tenant_membership',
  resourceId: 'm-1',
  outcome: 'success',
  timestamp: '2026-12-12T15:00:00Z',
  metadata: {
    userUUID: SUBJECT,
    previousRoles: ['org_member'],
    roles: ['org_viewer'],
    previousIsOwner: false,
    isOwner: false,
    impersonated: true,
    impersonatedTenantId: 't-1'
  }
};

const grantDenied = {
  uuid: 'ev-2',
  tenantId: 't-2',
  actorUserId: 'u-owner',
  actorType: 'user',
  action: 'authz.binding.granted',
  resourceType: 'authz_binding',
  outcome: 'denied',
  timestamp: '2026-12-12T15:01:00Z',
  metadata: {
    userUUID: SUBJECT,
    roleUUID: 'r-admin',
    roleName: 'administrator',
    code: 'authz.platform_role_not_grantable_in_tenant'
  }
};

const planChanged = {
  uuid: 'ev-3',
  tenantId: 't-1',
  actorUserId: 'u-actor',
  actorEmail: 'actor@example.test',
  actorType: 'user',
  action: 'tenant.plan.changed',
  resourceType: 'tenant',
  resourceId: 't-1',
  outcome: 'success',
  timestamp: '2026-12-12T15:02:00Z',
  metadata: { previousPlan: 'free', plan: 'pro' }
};

const serve = () =>
  server.use(
    http.get(url('/v1/admin/audit-events'), () =>
      HttpResponse.json({
        items: [roleChanged, grantDenied, planChanged],
        total: 3,
        limit: 50,
        offset: 0
      })
    )
  );

const openDetail = async (action: string) => {
  const row = (await screen.findByText(action)).closest('tr');
  expect(row).not.toBeNull();
  await userEvent.click(
    within(row as HTMLElement).getByRole('button', {
      name: i18n.t('adminCompliance.audit.detail.openAria', { action })
    })
  );
  return screen.findByRole('dialog');
};

describe('AuditEventsTab', () => {
  afterEach(async () => {
    await i18n.changeLanguage('en');
  });

  it('names the subject of each row and marks an impersonated write', async () => {
    serve();
    renderWithProviders(<AuditEventsTab />);
    const row = (await screen.findByText('tenant.member.role_changed')).closest(
      'tr'
    ) as HTMLElement;
    expect(within(row).getByText('actor@example.test')).toBeInTheDocument();
    expect(within(row).getByTitle('tenant_membership/m-1')).toBeInTheDocument();
    // Shortened in the list, whole in its title and in the detail.
    expect(within(row).getByTitle(SUBJECT)).toHaveTextContent('8ed1d09f…bf26');
    expect(
      within(row).getByText(i18n.t('adminCompliance.audit.impersonated'))
    ).toBeInTheDocument();
  });

  it('opens a detail with the actor, the subject and the roles before and after', async () => {
    serve();
    renderWithProviders(<AuditEventsTab />);
    const dialog = within(await openDetail('tenant.member.role_changed'));
    expect(dialog.getByText('actor@example.test')).toBeInTheDocument();
    expect(dialog.getByText('u-actor')).toBeInTheDocument();
    expect(dialog.getByText(SUBJECT)).toBeInTheDocument();
    expect(dialog.getByText('org_member')).toBeInTheDocument();
    expect(dialog.getByText('org_viewer')).toBeInTheDocument();
    // The owner flag, before and after, in words.
    expect(
      dialog.getAllByText(i18n.t('adminCompliance.audit.detail.no'))
    ).toHaveLength(2);
    expect(
      dialog.getByText(
        i18n.t('adminCompliance.audit.detail.impersonatedValue', {
          tenant: 't-1'
        })
      )
    ).toBeInTheDocument();
  });

  it('shows the plan before and after', async () => {
    serve();
    renderWithProviders(<AuditEventsTab />);
    const dialog = within(await openDetail('tenant.plan.changed'));
    expect(dialog.getByText('free')).toBeInTheDocument();
    expect(dialog.getByText('pro')).toBeInTheDocument();
  });

  it.each(['en', 'it'])(
    'shows the code of a refusal with its %s sentence',
    async lng => {
      await i18n.changeLanguage(lng);
      serve();
      renderWithProviders(<AuditEventsTab />);
      const dialog = within(await openDetail('authz.binding.granted'));
      expect(
        dialog.getByText('authz.platform_role_not_grantable_in_tenant')
      ).toBeInTheDocument();
      expect(
        dialog.getByText(
          i18n.t('errors.authz.platform_role_not_grantable_in_tenant')
        )
      ).toBeInTheDocument();
      expect(dialog.getByText('administrator')).toBeInTheDocument();
    }
  );
});

describe('AuditEventsTab codes that live only in the trail', () => {
  afterEach(async () => {
    await i18n.changeLanguage('en');
  });

  it.each(['en', 'it'])(
    'a role of another tenant has its %s sentence',
    async lng => {
      await i18n.changeLanguage(lng);
      server.use(
        http.get(url('/v1/admin/audit-events'), () =>
          HttpResponse.json({
            items: [
              {
                ...grantDenied,
                metadata: {
                  userUUID: SUBJECT,
                  roleUUID: 'r-foreign',
                  code: 'authz.role_not_in_tenant'
                }
              }
            ],
            total: 1,
            limit: 50,
            offset: 0
          })
        )
      );
      renderWithProviders(<AuditEventsTab />);
      const dialog = within(await openDetail('authz.binding.granted'));
      expect(dialog.getByText('authz.role_not_in_tenant')).toBeInTheDocument();
      expect(
        dialog.getByText(
          i18n.t('adminCompliance.audit.codes.authz.role_not_in_tenant')
        )
      ).toBeInTheDocument();
    }
  );
});
