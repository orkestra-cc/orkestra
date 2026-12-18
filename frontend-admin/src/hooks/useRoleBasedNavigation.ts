/**
 * Custom hook for getting role-filtered navigation from backend API
 *
 * Navigation items are pre-filtered on the backend by system role and
 * tenant kind. The backend does not know the caller's permissions in the
 * active org, so this hook then drops every item whose page the caller
 * cannot open: the route guard and the menu read the same
 * `routePermissions` of the module manifests (modules/routeAccess.ts).
 */

import { useMemo } from 'react';
import { useGetNavigationQuery } from '../store/api/navigationApi';
import { useAuth } from './auth/useAuthRTK';
import { useAppSelector } from '../store/hooks';
import type { RouteGroup, NavItem, NavRealm } from '../store/api/navigationApi';
import { moduleCatalog } from 'modules';
import { filterNavGroups, filterNavRealms } from 'modules/routeAccess';

// Re-export types for convenience
export type { RouteGroup, NavItem, NavRealm };

interface UseRoleBasedNavigationResult {
  /** v1 flat groups from backend (legacy; still populated for back-compat). */
  filteredNavigation: RouteGroup[];
  /** v2 realm → section tree. Empty array when the backend is pre-v2. */
  realms: NavRealm[];
  /**
   * The v1 groups as the backend served them, before the routePermissions
   * filter: which modules are on, not which pages the caller opens
   * (modules/useActiveModuleNames.ts). Never render these as the menu.
   */
  servedNavigation: RouteGroup[];
  /** The v2 realms as served, before the routePermissions filter. */
  servedRealms: NavRealm[];
  /** Current user's role */
  userRole: string | null;
  /** Tenant kind used to filter the menu ("internal" | "external" | ""). */
  tenantKind: string;
  /** Whether user is authenticated */
  isAuthenticated: boolean;
  /** Whether navigation is loading */
  isLoading: boolean;
  /** Whether there was an error loading navigation */
  isError: boolean;
  /** Error details if any */
  error: unknown;
  /** Function to manually refetch navigation */
  refetch: () => void;
}

/**
 * Hook to get role-filtered navigation from backend API
 *
 * Navigation items are pre-filtered on the backend based on user's role.
 * This approach is more secure as role requirements are never exposed to the frontend.
 *
 * @example
 * ```tsx
 * const { filteredNavigation, isLoading, isError } = useRoleBasedNavigation();
 *
 * if (isLoading) return <LoadingSpinner />;
 * if (isError) return <ErrorMessage />;
 *
 * return <Navigation groups={filteredNavigation} />;
 * ```
 */
export const useRoleBasedNavigation = (): UseRoleBasedNavigationResult => {
  const { isAuthenticated, hasAnyPermission } = useAuth();
  // Same rationale as useModuleApi.ts: gate on access token being in
  // Redux, not just isAuthenticated. Prevents a race with /v1/auth/session
  // cookie rotation that trips the backend's family-replay guard.
  const hasAccessToken = useAppSelector(s => !!s.auth.accessToken);

  // Fetch navigation from backend (skip if not authenticated)
  const {
    data: navigationData,
    isLoading,
    isError,
    error,
    refetch
  } = useGetNavigationQuery(undefined, {
    skip: !isAuthenticated || !hasAccessToken
  });

  const result = useMemo((): UseRoleBasedNavigationResult => {
    if (!isAuthenticated || !navigationData) {
      return {
        filteredNavigation: [],
        realms: [],
        servedNavigation: [],
        servedRealms: [],
        userRole: null,
        tenantKind: '',
        isAuthenticated,
        isLoading,
        isError,
        error,
        refetch
      };
    }

    // Until the active org's permissions land, a module item stays hidden
    // unless what is already known (role name, *) opens its page: it
    // appears when the page would open, never before.
    return {
      filteredNavigation: filterNavGroups(
        navigationData.groups,
        hasAnyPermission,
        moduleCatalog
      ),
      realms: filterNavRealms(
        navigationData.realms ?? [],
        hasAnyPermission,
        moduleCatalog
      ),
      servedNavigation: navigationData.groups,
      servedRealms: navigationData.realms ?? [],
      userRole: navigationData.userRole,
      tenantKind: navigationData.tenantKind ?? '',
      isAuthenticated,
      isLoading,
      isError,
      error,
      refetch
    };
  }, [
    isAuthenticated,
    hasAnyPermission,
    navigationData,
    isLoading,
    isError,
    error,
    refetch
  ]);

  return result;
};

/**
 * Hook to check if current user can access a specific route path
 *
 * Note: This checks against the pre-filtered navigation from the backend.
 * For security, the definitive access check should always be on the backend.
 *
 * @param path - The route path to check access for
 * @returns Whether the path is accessible based on filtered navigation
 */
export const useCanAccessRoute = (path: string): boolean => {
  const { filteredNavigation, isLoading } = useRoleBasedNavigation();

  return useMemo(() => {
    if (isLoading) return false;

    const checkPath = (items: NavItem[]): boolean => {
      for (const item of items) {
        if (item.to === path) return true;
        if (item.children && checkPath(item.children)) return true;
      }
      return false;
    };

    for (const group of filteredNavigation) {
      if (checkPath(group.children)) return true;
    }

    return false;
  }, [filteredNavigation, path, isLoading]);
};

export default useRoleBasedNavigation;
