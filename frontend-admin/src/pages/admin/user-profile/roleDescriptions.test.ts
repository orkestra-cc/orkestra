// The role picker of the user page describes each platform role. Operator
// and manager read-only/read-write applies at platform level, and inside
// a tenant the tenant role decides, so the picker must not describe the
// operator as read-only everywhere.
import { describe, it, expect } from 'vitest';
import en from '../../../locales/en.json';
import it_ from '../../../locales/it.json';

describe('platform role descriptions in the role picker', () => {
  it.each([
    [
      'en',
      en.adminUserProfile.userActions.roleDescriptions,
      /inside a tenant the tenant role decides/i
    ],
    [
      'it',
      it_.adminUserProfile.userActions.roleDescriptions,
      /in un tenant decide il ruolo di tenant/i
    ]
  ])(
    '%s: operator and manager say the tenant role decides inside a tenant',
    (_l, d, re) => {
      expect(d.operator).toMatch(re);
      expect(d.manager).toMatch(re);
    }
  );
});
