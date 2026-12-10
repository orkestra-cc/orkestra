import { describe, it, expect } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { renderWithProviders } from 'test/render';
import type { Org } from 'store/api/tenantApi';
import AttachMemberModal from './AttachMemberModal';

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

const ownerBox = () =>
  screen.getByRole('checkbox', { name: 'Mark as tenant owner' });
const roleSelect = () => screen.getByRole('combobox');

// The owner flag only travels with org_owner: the backend refuses it with
// any other role, and a role change away from org_owner turns it off.
describe('AttachMemberModal — owner flag', () => {
  it('enables the owner box only for org_owner and clears it when the role changes', async () => {
    renderWithProviders(
      <AttachMemberModal org={org} show onHide={() => undefined} />
    );

    expect(ownerBox()).toBeDisabled();

    await userEvent.selectOptions(roleSelect(), 'org_owner');
    expect(ownerBox()).toBeEnabled();
    await userEvent.click(ownerBox());
    expect(ownerBox()).toBeChecked();

    await userEvent.selectOptions(roleSelect(), 'org_admin');
    expect(ownerBox()).not.toBeChecked();
    expect(ownerBox()).toBeDisabled();
  });

  it('sends isOwner only with org_owner', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post('*/v1/admin/tenants/tenant-1/members', async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({
          member: {
            id: 'm-1',
            userUUID: 'u-1',
            tenantId: 'tenant-1',
            roles: ['org_owner'],
            isOwner: true
          }
        });
      })
    );
    renderWithProviders(
      <AttachMemberModal org={org} show onHide={() => undefined} />
    );

    await userEvent.type(screen.getByRole('textbox'), 'bob@acme.test');
    await userEvent.selectOptions(roleSelect(), 'org_owner');
    await userEvent.click(ownerBox());
    await userEvent.selectOptions(roleSelect(), 'org_member');
    await userEvent.click(screen.getByRole('button', { name: 'Attach' }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      userEmail: 'bob@acme.test',
      role: 'org_member',
      isOwner: false
    });
  });
});
