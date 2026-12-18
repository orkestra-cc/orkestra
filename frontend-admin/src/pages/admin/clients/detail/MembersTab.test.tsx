import { describe, it, expect } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import type { MembershipRecord, Org } from 'store/api/tenantApi';
import MembersTab from './MembersTab';

const org: Org = {
  id: 'tenant-1',
  name: 'Acme',
  slug: 'acme',
  ownerUserUUID: 'u-primary',
  plan: 'enterprise',
  features: [],
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
  status: 'active',
  kind: 'internal'
};

const member = (overrides: Partial<MembershipRecord>): MembershipRecord => ({
  id: `m-${overrides.userUUID}`,
  userUUID: 'u-x',
  tenantId: org.id,
  roles: ['org_member'],
  isOwner: false,
  joinedAt: '2026-12-10T00:00:00Z',
  ...overrides
});

const rowOf = async (email: string) =>
  (await screen.findByText(email)).closest('tr') as HTMLElement;

describe('MembersTab — role menu', () => {
  it('lets the operator change the role of a member attached with the owner flag', async () => {
    const patched: Array<{ url: string; body: unknown }> = [];
    server.use(
      http.get('*/v1/admin/tenants/tenant-1/members', () =>
        HttpResponse.json({
          members: [
            member({
              userUUID: 'u-primary',
              email: 'primary@acme.test',
              roles: ['org_owner'],
              isOwner: true
            }),
            member({
              userUUID: 'u-flagged',
              email: 'flagged@acme.test',
              roles: ['org_owner'],
              isOwner: true
            })
          ]
        })
      ),
      http.patch(
        '*/v1/admin/tenants/tenant-1/members/:userUUID/role',
        async ({ request }) => {
          patched.push({ url: request.url, body: await request.json() });
          return new HttpResponse(null, { status: 204 });
        }
      )
    );

    renderWithProviders(<MembersTab org={org} />);

    // The tenant's primary owner stays read-only: the role is shown as
    // plain text, with no menu toggle around it.
    const primary = await rowOf('primary@acme.test');
    const primaryRole = within(primary).getByText('org_owner');
    expect(primaryRole.closest('button')).toBeNull();
    expect(
      within(primary).queryByRole('button', { name: 'org_owner' })
    ).not.toBeInTheDocument();

    // A member who only carries the owner flag gets the role menu.
    const flagged = await rowOf('flagged@acme.test');
    await userEvent.click(
      within(flagged).getByRole('button', { name: 'org_owner' })
    );
    await userEvent.click(
      await within(flagged).findByRole('button', { name: 'org_admin' })
    );

    await waitFor(() => expect(patched).toHaveLength(1));
    expect(patched[0].url).toMatch(/\/members\/u-flagged\/role$/);
    expect(patched[0].body).toEqual({ role: 'org_admin' });
  });
});

// The per-row actions menu is the last button of the row (an icon-only
// toggle).
const openActions = async (row: HTMLElement) => {
  const buttons = within(row).getAllByRole('button');
  await userEvent.click(buttons[buttons.length - 1]);
};

describe('MembersTab — remove action', () => {
  it('offers "Remove" on every row except the primary owner, owner-flagged rows included', async () => {
    const removed: string[] = [];
    server.use(
      http.get('*/v1/admin/tenants/tenant-1/members', () =>
        HttpResponse.json({
          members: [
            member({
              userUUID: 'u-primary',
              email: 'primary@acme.test',
              roles: ['org_owner'],
              isOwner: true
            }),
            member({
              userUUID: 'u-flagged',
              email: 'flagged@acme.test',
              roles: ['org_owner'],
              isOwner: true
            })
          ]
        })
      ),
      http.delete(
        '*/v1/admin/tenants/tenant-1/members/:userUUID',
        ({ params }) => {
          removed.push(String(params.userUUID));
          return new HttpResponse(null, { status: 204 });
        }
      )
    );

    renderWithProviders(<MembersTab org={org} />);

    const primary = await rowOf('primary@acme.test');
    await openActions(primary);
    // The menu opened (its other entries are there) but has no Remove.
    expect(
      await within(primary).findByText('Reset MFA', { exact: false })
    ).toBeInTheDocument();
    expect(
      within(primary).queryByText('Remove from tenant')
    ).not.toBeInTheDocument();

    const flagged = await rowOf('flagged@acme.test');
    await openActions(flagged);
    await userEvent.click(
      await within(flagged).findByText('Remove from tenant')
    );

    await waitFor(() => expect(removed).toEqual(['u-flagged']));
  });
});
