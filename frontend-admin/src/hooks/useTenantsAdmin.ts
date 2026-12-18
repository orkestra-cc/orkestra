import { useAuth } from 'hooks/auth/useAuthRTK';
import { useAppSelector } from 'store/hooks';
import { useListAllOrgsAdminQuery } from 'store/api/tenantApi';

/**
 * Whether the user holds system.tenants.admin — the key that lets them
 * impersonate a tenant.
 *
 * The console learns system keys from GET /v1/tenants/{id}/authz/me, which
 * needs a workspace. A user with no membership has none, so only
 * super_admin's "*" is known — yet an administrator (and a developer
 * outside production) holds the key through the backend's role shortcut.
 * For that user the backend is asked directly: the platform tenant list
 * (GET /v1/admin/tenants, gated by system.tenants.admin) answers or
 * refuses. It is the list the nine-dot menu shows anyway, so the request
 * shares its cache entry.
 */
export function useTenantsAdmin(): boolean {
  const { hasPermission } = useAuth();
  const known = hasPermission('system.tenants.admin');
  const noWorkspace = useAppSelector(
    s => s.tenant.membershipsLoaded && s.tenant.memberships.length === 0
  );
  const { isSuccess } = useListAllOrgsAdminQuery(undefined, {
    skip: known || !noWorkspace
  });
  return known || (noWorkspace && isSuccess);
}

export default useTenantsAdmin;
