import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Consumer-branching test: the three sources the hook combines are mocked,
// the same way ProtectedRoute's test mocks useAuth.
const modulesQuery = vi.fn();
const navigation = vi.fn();
const hasPermission = vi.fn((_permission: string) => true);

vi.mock('store/api/moduleApi', () => ({
  useGetModulesQuery: () => modulesQuery()
}));
vi.mock('hooks/useRoleBasedNavigation', () => ({
  useRoleBasedNavigation: () => navigation()
}));
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => ({ hasPermission })
}));
vi.mock('store/hooks', () => ({ useAppSelector: () => true }));
vi.mock('./index', () => {
  // Defined inside the factory: vi.mock is hoisted above every declaration.
  const Dummy = () => null;
  return {
    moduleCatalog: {
      widgets: {
        name: 'widgets',
        routes: () => [],
        contributions: {
          'reports.detail.tabs': [
            {
              key: 'widgets.summary',
              labelKey: 'tabs.summary',
              component: Dummy
            },
            {
              key: 'widgets.secret',
              labelKey: 'tabs.secret',
              permission: 'widgets.secret.read',
              component: Dummy
            }
          ]
        }
      },
      // Its page is reserved, its contributions are not: they follow the
      // served menu item even when the visible menu hides it.
      follower: {
        name: 'follower',
        routes: () => [],
        contributionsFollowServedNavigation: true,
        contributions: {
          'reports.detail.tabs': [
            {
              key: 'follower.tab',
              labelKey: 'tabs.follower',
              permission: 'follower.read',
              component: Dummy
            }
          ]
        }
      }
    }
  };
});

import { useSlotContributions } from './useSlotContributions';

const group = (names: string[]) =>
  names.length
    ? [
        {
          label: 'Tools',
          children: names.map(moduleName => ({ name: moduleName, moduleName }))
        }
      ]
    : [];

// visible: the menu after the routePermissions filter; served: what the
// backend sent (defaults to the visible menu).
const navWith = (moduleName?: string, served?: string[]) => ({
  filteredNavigation: group(moduleName ? [moduleName] : []),
  realms: [],
  servedNavigation: group(served ?? (moduleName ? [moduleName] : [])),
  servedRealms: [],
  isLoading: false,
  isError: false
});

const running = [{ moduleName: 'widgets', enabled: true, status: 'running' }];

const keysFor = () =>
  renderHook(() =>
    useSlotContributions('reports.detail.tabs')
  ).result.current.map(c => c.key);

beforeEach(() => {
  hasPermission.mockImplementation(() => true);
});

describe('useSlotContributions', () => {
  it('admin: uses the enabled-and-running module list', () => {
    modulesQuery.mockReturnValue({ data: running, isError: false });
    navigation.mockReturnValue(navWith());
    expect(keysFor()).toEqual(['widgets.secret', 'widgets.summary']);
  });

  it('admin: a disabled module contributes nothing even if navigation lists it', () => {
    modulesQuery.mockReturnValue({
      data: [{ moduleName: 'widgets', enabled: false, status: 'disabled' }],
      isError: false
    });
    navigation.mockReturnValue(navWith('widgets'));
    expect(keysFor()).toEqual([]);
  });

  it('non-admin (403): falls back to navigation visibility', () => {
    modulesQuery.mockReturnValue({ data: undefined, isError: true });
    navigation.mockReturnValue(navWith('widgets'));
    expect(keysFor()).toEqual(['widgets.secret', 'widgets.summary']);
    navigation.mockReturnValue(navWith());
    expect(keysFor()).toEqual([]);
  });

  it('non-admin: keeps the navigation fallback while the refused list refetches', () => {
    // RTK Query refetches a rejected entry for every new subscriber; while
    // pending, isError is false but the previous error is still there.
    modulesQuery.mockReturnValue({
      data: undefined,
      isError: false,
      error: { status: 403 }
    });
    navigation.mockReturnValue(navWith('widgets'));
    expect(keysFor()).toEqual(['widgets.secret', 'widgets.summary']);
  });

  it('renders nothing while modules are unknown', () => {
    modulesQuery.mockReturnValue({ data: undefined, isError: false });
    navigation.mockReturnValue(navWith('widgets'));
    expect(keysFor()).toEqual([]);
  });

  it('hides a contribution whose permission the caller lacks', () => {
    modulesQuery.mockReturnValue({ data: running, isError: false });
    navigation.mockReturnValue(navWith());
    hasPermission.mockImplementation(p => p !== 'widgets.secret.read');
    expect(keysFor()).toEqual(['widgets.summary']);
  });

  it('non-admin: a module whose item is served but hidden contributes nothing', () => {
    modulesQuery.mockReturnValue({ data: undefined, isError: true });
    navigation.mockReturnValue(navWith(undefined, ['widgets']));
    expect(keysFor()).toEqual([]);
  });

  it('non-admin: an opted-in module contributes while its item is served, even hidden', () => {
    modulesQuery.mockReturnValue({ data: undefined, isError: true });
    navigation.mockReturnValue(navWith(undefined, ['follower']));
    expect(keysFor()).toEqual(['follower.tab']);
    hasPermission.mockImplementation(p => p !== 'follower.read');
    expect(keysFor()).toEqual([]);
    hasPermission.mockImplementation(() => true);
    navigation.mockReturnValue(navWith());
    expect(keysFor()).toEqual([]);
  });
});
