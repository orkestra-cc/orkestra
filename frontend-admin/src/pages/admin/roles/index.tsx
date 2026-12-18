import { useSearchParams } from 'react-router';
import { Card, Col, Row, Tab, Tabs, Alert } from 'react-bootstrap';
import { Trans, useTranslation } from 'react-i18next';
import { useAppSelector } from 'store/hooks';
import {
  selectEffectiveOrgId,
  selectCurrentMembership,
  selectImpersonation
} from 'store/slices/tenantSlice';
import { useAuth } from 'hooks/auth/useAuthRTK';
import RolesTable from './RolesTable';
import BindingsTable from './BindingsTable';

// The role bindings name every member of the tenant: like the member list,
// they are for who manages it. The backend answers 403 without one of these
// keys, so the tab is not offered.
const BINDINGS_PERMISSIONS = ['tenant.member.read', 'system.tenants.admin'];

/**
 * Role Management page — per-tenant view of roles and bindings backed by the
 * authz module. Requires a tenant context (X-Tenant-ID header) so you must
 * have selected a tenant in the top navbar before opening this page.
 *
 * It reads the tenant the console serves: the impersonated one during an
 * impersonation (baseApi sends it in X-Tenant-ID, and the backend answers
 * /v1/tenants/{id}/authz/* only for that tenant), else the current org.
 */
const RoleManagementPage: React.FC = () => {
  const { t } = useTranslation();
  const [searchParams, setSearchParams] = useSearchParams();
  const { hasAnyPermission } = useAuth();
  const canSeeBindings = hasAnyPermission(BINDINGS_PERMISSIONS);
  const requestedTab = searchParams.get('tab') || 'roles';
  const tab =
    requestedTab === 'bindings' && !canSeeBindings ? 'roles' : requestedTab;
  const orgId = useAppSelector(selectEffectiveOrgId);
  const impersonation = useAppSelector(selectImpersonation);
  const currentMembership = useAppSelector(selectCurrentMembership);
  const orgName = impersonation.tenantId
    ? impersonation.tenantName
    : currentMembership?.name;

  if (!orgId) {
    return (
      <Row className="g-3">
        <Col xxl={12}>
          <Alert variant="warning">
            <Alert.Heading>{t('adminTenants.noOrgSelected')}</Alert.Heading>
            <p className="mb-0">{t('adminTenants.rolesNeedOrg')}</p>
          </Alert>
        </Col>
      </Row>
    );
  }

  return (
    <Row className="g-3">
      <Col xxl={12}>
        <Card>
          <Card.Header>
            <Row className="align-items-center">
              <Col>
                <h5 className="mb-1">{t('adminRoles.pageTitle')}</h5>
                <p className="text-muted small mb-0">
                  <Trans
                    i18nKey="adminRoles.intro"
                    values={{
                      tenant: orgName ?? orgId
                    }}
                    components={{ strong: <strong /> }}
                  />
                </p>
              </Col>
            </Row>
          </Card.Header>
          <Card.Body>
            <Tabs
              id="role-management-tabs"
              activeKey={tab}
              onSelect={k => {
                if (!k) return;
                setSearchParams(
                  prev => {
                    prev.set('tab', k);
                    return prev;
                  },
                  { replace: true }
                );
              }}
              className="mb-3"
            >
              <Tab eventKey="roles" title={t('adminRoles.tabs.roles')}>
                <RolesTable tenantId={orgId} />
              </Tab>
              {canSeeBindings && (
                <Tab eventKey="bindings" title={t('adminRoles.tabs.bindings')}>
                  <BindingsTable tenantId={orgId} />
                </Tab>
              )}
            </Tabs>
          </Card.Body>
        </Card>
      </Col>
    </Row>
  );
};

export default RoleManagementPage;
