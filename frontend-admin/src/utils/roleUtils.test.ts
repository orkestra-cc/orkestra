import { describe, expect, it } from 'vitest';
import { PLATFORM_USER_ADMIN_ROLES } from 'utils/roleUtils';

describe('PLATFORM_USER_ADMIN_ROLES', () => {
  // The manager does not run platform users. The console pages of the
  // user directory (/admin/users,
  // /admin/user/profile/:userId) are guarded by this list, which matches
  // the roles holding user.read at global scope.
  it('holds the roles that run platform users', () => {
    expect([...PLATFORM_USER_ADMIN_ROLES].sort()).toEqual(
      ['administrator', 'developer', 'super_admin'].sort()
    );
  });

  it('leaves out manager, operator and guest', () => {
    for (const role of ['manager', 'operator', 'guest']) {
      expect(PLATFORM_USER_ADMIN_ROLES).not.toContain(role);
    }
  });
});
