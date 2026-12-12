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
// The row's actions toggle (the last of its two toggles, after the role
// menu), not its last button: with the menu open the last button is
// "Remove from tenant", which this helper used to click.
const openActions = async (row: HTMLElement) => {
  const toggle = within(row)
    .getAllByRole('button')
    .filter(b => b.hasAttribute('aria-expanded'))
    .pop();
  if (!toggle) throw new Error('no actions toggle in the row');
  await userEvent.click(toggle);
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
    await userEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Remove'
      })
    );

    await waitFor(() => expect(removed).toEqual(['u-flagged']));
  });

  // The entry used to remove the member at the first click, with no
  // confirmation. It now asks first, naming who and from where.
  it('asks before removing, and removes nothing when cancelled', async () => {
    const removed: string[] = [];
    server.use(
      http.get('*/v1/admin/tenants/tenant-1/members', () =>
        HttpResponse.json({
          members: [member({ userUUID: 'u-x', email: 'x@acme.test' })]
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

    const row = await rowOf('x@acme.test');
    await openActions(row);
    await userEvent.click(await within(row).findByText('Remove from tenant'));

    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('x@acme.test');
    expect(dialog).toHaveTextContent('Acme');
    expect(removed).toEqual([]);

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel' })
    );
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
    expect(removed).toEqual([]);
  });
});

// The members of an internal tenant are operators, and the members of an
// external tenant are client users (the backend resolves their emails the
// same way). The account actions used to call the client-user routes on every
// row, so on an internal tenant they answered 404 "Client user not found".
describe('MembersTab — account actions follow the tenant tier', () => {
  it.each([
    { kind: 'internal' as const, base: '/v1/admin/users/u-x' },
    { kind: 'external' as const, base: '/v1/admin/client-users/u-x' }
  ])('$kind tenant: actions call $base', async ({ kind, base }) => {
    const calls: string[] = [];
    const record = ({ request }: { request: Request }) => {
      calls.push(`${request.method} ${new URL(request.url).pathname}`);
      return HttpResponse.json({ success: true });
    };
    server.use(
      http.get('*/v1/admin/tenants/tenant-1/members', () =>
        HttpResponse.json({
          members: [member({ userUUID: 'u-x', email: 'x@acme.test' })]
        })
      ),
      http.post('*/v1/auth/operator/mfa/verify', () =>
        HttpResponse.json({ verified: true })
      ),
      ...['users', 'client-users'].flatMap(coll => [
        http.post(`*/v1/admin/${coll}/:id/send-password-reset`, record),
        http.post(`*/v1/admin/${coll}/:id/resend-verification`, record),
        http.post(`*/v1/admin/${coll}/:id/mfa/reset`, record),
        http.get(`*/v1/admin/${coll}/:id/auth-methods/pin`, record)
      ])
    );

    renderWithProviders(<MembersTab org={{ ...org, kind }} />);
    const row = await rowOf('x@acme.test');

    await openActions(row);
    await userEvent.click(await within(row).findByText('Send password reset'));
    await waitFor(() =>
      expect(calls).toContain(`POST ${base}/send-password-reset`)
    );

    await openActions(row);
    await userEvent.click(await within(row).findByText('Resend verification'));
    await waitFor(() =>
      expect(calls).toContain(`POST ${base}/resend-verification`)
    );

    await openActions(row);
    await userEvent.click(await within(row).findByText('Reset MFA…'));
    const mfa = await screen.findByRole('dialog');
    await userEvent.type(within(mfa).getByRole('textbox'), '123456');
    await userEvent.click(
      within(mfa).getByRole('button', { name: 'Reset MFA' })
    );
    await waitFor(() => expect(calls).toContain(`POST ${base}/mfa/reset`));

    await openActions(row);
    await userEvent.click(await within(row).findByText('Manage PIN'));
    await waitFor(() =>
      expect(calls).toContain(`GET ${base}/auth-methods/pin`)
    );

    // Nothing reached the other tier's routes.
    const other =
      kind === 'internal' ? '/v1/admin/client-users/' : '/v1/admin/users/';
    expect(calls.filter(c => c.includes(other))).toEqual([]);
  });
});
