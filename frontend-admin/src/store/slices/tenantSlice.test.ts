import { describe, it, expect, beforeEach } from 'vitest';
import reducer, {
  setMemberships,
  setCurrentOrg,
  setEffectivePermissions,
  markMembershipsUnavailable,
  markPermissionsUnavailable,
  resetTenantState,
  selectTenantPermissionsResolved,
  type Membership
} from './tenantSlice';
import type { RootState } from '../index';

const memberships: Membership[] = [
  {
    tenantId: 'org-a',
    name: 'Default',
    slug: 'default',
    plan: 'free',
    kind: 'internal',
    roles: ['org_owner'],
    isOwner: true
  },
  {
    tenantId: 'org-b',
    name: 'Second',
    slug: 'second',
    plan: 'free',
    kind: 'internal',
    roles: ['org_owner'],
    isOwner: false
  }
];

// Build a state where org-a is current and its permissions are loaded.
const seededState = () => {
  let state = reducer(undefined, setMemberships(memberships));
  state = reducer(
    state,
    setEffectivePermissions({
      tenantId: state.currentOrgId as string,
      permissions: ['*'],
      systemRole: 'super_admin'
    })
  );
  return state;
};

beforeEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('tenantSlice setCurrentOrg', () => {
  it('keeps permissions when re-picking the already-current org', () => {
    const state = seededState();
    expect(state.currentOrgId).toBe('org-a');

    // Re-picking your own workspace (e.g. to exit impersonation) does not
    // change which org the permissions belong to — clearing them here
    // unmounts every hasPermission-gated surface for a network round-trip.
    const next = reducer(state, setCurrentOrg('org-a'));
    expect(next.permissions).toEqual(['*']);
  });

  it('clears permissions when switching to a different org', () => {
    const state = seededState();

    const next = reducer(state, setCurrentOrg('org-b'));
    expect(next.currentOrgId).toBe('org-b');
    expect(next.permissions).toEqual([]);
    expect(next.features).toEqual([]);
  });
});

// A route guard may refuse a page only once it knows the permissions of the
// active org: deciding on the empty list of a page still loading sends an
// org_owner to /errors/401 on every reload.
describe('tenantSlice selectTenantPermissionsResolved', () => {
  const resolved = (tenant: ReturnType<typeof reducer>) =>
    selectTenantPermissionsResolved({ tenant } as unknown as RootState);

  it('is false before the memberships are known', () => {
    expect(resolved(reducer(undefined, { type: 'init' }))).toBe(false);
  });

  it('is false while the permissions of the picked org are in flight', () => {
    const state = reducer(undefined, setMemberships(memberships));
    expect(state.currentOrgId).toBe('org-a');
    expect(resolved(state)).toBe(false);
  });

  it('is true once the permissions of the picked org land', () => {
    expect(resolved(seededState())).toBe(true);
  });

  it('is true for a user with no membership at all', () => {
    expect(resolved(reducer(undefined, setMemberships([])))).toBe(true);
  });

  it('is false again after switching org, until that org answers', () => {
    let state = reducer(seededState(), setCurrentOrg('org-b'));
    expect(resolved(state)).toBe(false);
    state = reducer(
      state,
      setEffectivePermissions({
        tenantId: 'org-b',
        permissions: ['crm.contact.read'],
        systemRole: 'operator'
      })
    );
    expect(resolved(state)).toBe(true);
  });

  it('stays true when the current org is picked again', () => {
    expect(resolved(reducer(seededState(), setCurrentOrg('org-a')))).toBe(true);
  });

  it('ignores permissions that belong to another org', () => {
    const state = reducer(
      reducer(undefined, setMemberships(memberships)),
      setEffectivePermissions({
        tenantId: 'org-b',
        permissions: ['crm.contact.read'],
        systemRole: 'operator'
      })
    );
    expect(resolved(state)).toBe(false);
  });

  it('is true when the permissions of the picked org cannot be read', () => {
    const state = reducer(
      reducer(undefined, setMemberships(memberships)),
      markPermissionsUnavailable('org-a')
    );
    expect(resolved(state)).toBe(true);
    expect(state.permissions).toEqual([]);
  });

  it('is true when the memberships cannot be read', () => {
    expect(resolved(reducer(undefined, markMembershipsUnavailable()))).toBe(
      true
    );
  });

  it('is false after logout', () => {
    expect(resolved(reducer(seededState(), resetTenantState()))).toBe(false);
  });

  // Impersonation refetches authz/me with another tenant in X-Tenant-ID and
  // the backend answers 404; a transient 5xx after a role change looks the
  // same. Neither says the user lost what they held: a failure ends the
  // wait, it never replaces an answer already held for that org.
  it('keeps the last answer when a refetch of the same org fails', () => {
    const state = reducer(seededState(), markPermissionsUnavailable('org-a'));
    expect(resolved(state)).toBe(true);
    expect(state.permissions).toEqual(['*']);
  });

  it('clears the permissions when a membership refetch moves the org', () => {
    let state = seededState();
    expect(state.currentOrgId).toBe('org-a');
    // org-a is gone from the fresh list: the selection moves to org-b.
    state = reducer(state, setMemberships([memberships[1]]));
    expect(state.currentOrgId).toBe('org-b');
    expect(state.permissions).toEqual([]);
    expect(resolved(state)).toBe(false);
  });

  it('keeps the permissions when a membership refetch keeps the org', () => {
    const state = reducer(seededState(), setMemberships(memberships));
    expect(state.permissions).toEqual(['*']);
    expect(resolved(state)).toBe(true);
  });
});
