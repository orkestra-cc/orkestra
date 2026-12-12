import { useTranslation } from 'react-i18next';
import { FontAwesomeIcon } from '@fortawesome/react-fontawesome';
import { useAppSelector } from 'store/hooks';
import { useAuth } from 'hooks/auth/useAuthRTK';

/**
 * Thin information bar for a user who belongs to no tenant and is not
 * impersonating one. The pages that work on a tenant's data can only
 * show empty lists then, while the backend
 * refuses every request with "tenant context required": this says why, in
 * one place, instead of each page reading the refusal as "no data yet". A
 * tenants administrator is pointed to the nine-dot menu, where
 * impersonation starts.
 */
export default function NoWorkspaceNotice() {
  const { t } = useTranslation();
  const { hasPermission } = useAuth();
  const { membershipsLoaded, memberships, impersonatedTenantId } =
    useAppSelector(state => state.tenant);

  if (!membershipsLoaded || memberships.length > 0 || impersonatedTenantId) {
    return null;
  }

  return (
    <div
      role="status"
      className="d-flex align-items-center px-3 py-2 border-bottom bg-info-subtle text-info-emphasis fs-10"
    >
      <FontAwesomeIcon icon="info-circle" className="me-2 flex-shrink-0" />
      <span>
        {t('banner.noWorkspace.text')}{' '}
        {hasPermission('system.tenants.admin')
          ? t('banner.noWorkspace.impersonateHint')
          : t('banner.noWorkspace.askHint')}
      </span>
    </div>
  );
}
