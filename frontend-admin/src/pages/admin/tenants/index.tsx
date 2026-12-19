import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router';
import { Card, Col, Row } from 'react-bootstrap';
import { FontAwesomeIcon } from '@fortawesome/react-fontawesome';
import {
  faBuilding,
  faCircleCheck,
  faUsers,
  faLayerGroup
} from '@fortawesome/free-solid-svg-icons';
import { useTranslation } from 'react-i18next';
import { useTenantsAdmin } from 'hooks/useTenantsAdmin';
import StatCard from 'components/common/StatCard';
import SubtleBadge from 'components/common/SubtleBadge';
import type { BadgeColor } from 'components/common/SubtleBadge';
import {
  useListAllOrgsAdminQuery,
  type AdminOrgListItem
} from 'store/api/tenantApi';
import TenantTable from './TenantTable';
import ProvisioningPolicyCard from './ProvisioningPolicyCard';
import TenantDetailModal from './TenantDetailModal';
import CreateTenantModal from './CreateTenantModal';
import DeleteTenantModal from './DeleteTenantModal';
import PurgeTenantModal from './PurgeTenantModal';
import ChangePlanModal from './ChangePlanModal';

const planAccent: Record<string, BadgeColor> = {
  free: 'secondary',
  pro: 'primary',
  enterprise: 'success'
};

/**
 * Props for the reusable admin tenant page. The /admin/internal/tenants
 * and /admin/clients pages pass distinct kind + labels so the same
 * component renders as the operator-side or client-side console.
 */
export interface TenantAdminPageProps {
  /** Tenant tier to show — 'internal' or 'external'. Undefined = both. */
  kind?: 'internal' | 'external';
  /** Exclude tenants that have a parent (show root-level only). */
  rootsOnly?: boolean;
  /** Page heading / stat-card labels. */
  labels?: {
    /** Heading shown in the table toolbar (replaces the legacy
     * "Tenant Management" string). */
    toolbarTitle?: string;
    totalTitle?: string;
    activeTitle?: string;
    membersTitle?: string;
    createLabel?: string;
    createTitle?: string;
    createSubmitLabel?: string;
    emptyFootnote?: string;
  };
  /**
   * When set, clicking a row navigates to `${detailPathPrefix}/${orgId}`
   * instead of opening the in-page detail modal. Enables the Phase 4
   * tabbed detail pages at /admin/clients/:id and
   * /admin/internal/tenants/:id. Delete / purge modals still mount in
   * page so destructive actions remain a two-step confirm. The detail
   * page of an archived or purged tenant is a 404 (GET
   * /v1/admin/tenants/{id} reads live tenants only), so the purge and its
   * repeat are offered on the row itself (TenantTable onPurgeClick).
   */
  detailPathPrefix?: string;
}

const TenantManagementPage: React.FC<TenantAdminPageProps> = ({
  kind,
  rootsOnly,
  labels,
  detailPathPrefix
}) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  // The purge route is gated by system.tenants.admin (+ MFA, which the
  // backend asks for on the request). The rows offer the purge only to
  // whoever could make it. useTenantsAdmin, not hasPermission: without a
  // workspace the console cannot read an administrator's system keys, and
  // the buttons disappeared for one.
  const canPurge = useTenantsAdmin();
  // The plan change goes through the same platform route group.
  const canChangePlan = canPurge;
  const [includeDeleted, setIncludeDeleted] = useState(false);
  const [searchTerm, setSearchTerm] = useState('');
  const [debouncedSearch, setDebouncedSearch] = useState('');
  const [includeDeletedUsers, setIncludeDeletedUsers] = useState(false);

  // Debounce the search input so each keystroke doesn't fire a backend
  // round-trip. 300ms tracks the typical typing cadence for "I'm searching
  // for someone, the result will appear shortly" feel without making the
  // result feel laggy after the last keystroke.
  useEffect(() => {
    const id = setTimeout(() => setDebouncedSearch(searchTerm.trim()), 300);
    return () => clearTimeout(id);
  }, [searchTerm]);

  const queryArg = {
    includeDeleted: includeDeleted || undefined,
    kind,
    rootsOnly: rootsOnly || undefined,
    q: debouncedSearch || undefined,
    includeDeletedUsers:
      debouncedSearch && includeDeletedUsers ? true : undefined
  };
  // Pass undefined when every filter is false so the RTK Query cache key
  // matches the pre-split "no arg" variant and existing consumers keep
  // their subscriptions.
  const hasFilter = Boolean(
    queryArg.includeDeleted ||
    queryArg.kind ||
    queryArg.rootsOnly ||
    queryArg.q ||
    queryArg.includeDeletedUsers
  );
  const { data, isLoading, error } = useListAllOrgsAdminQuery(
    hasFilter ? queryArg : undefined
  );

  const [selectedOrg, setSelectedOrg] = useState<AdminOrgListItem | null>(null);
  const [showCreate, setShowCreate] = useState(false);
  const [showDetail, setShowDetail] = useState(false);
  const [pendingDelete, setPendingDelete] = useState<AdminOrgListItem | null>(
    null
  );
  const [pendingPurge, setPendingPurge] = useState<AdminOrgListItem | null>(
    null
  );
  const [pendingPlan, setPendingPlan] = useState<AdminOrgListItem | null>(null);

  const stats = useMemo(() => {
    const orgs = data?.tenants ?? [];
    const active = orgs.filter(o => !o.deletedAt);
    const deleted = orgs.filter(o => !!o.deletedAt);
    const planBreakdown: Record<string, number> = {};
    let totalMembers = 0;
    for (const o of active) {
      const plan = o.plan || 'free';
      planBreakdown[plan] = (planBreakdown[plan] ?? 0) + 1;
      totalMembers += o.memberCount;
    }
    return {
      total: orgs.length,
      active: active.length,
      deleted: deleted.length,
      totalMembers,
      planBreakdown
    };
  }, [data]);

  const handleRowClick = (org: AdminOrgListItem) => {
    if (detailPathPrefix) {
      navigate(`${detailPathPrefix}/${org.id}`);
      return;
    }
    setSelectedOrg(org);
    setShowDetail(true);
  };

  const handleDelete = (org: AdminOrgListItem) => {
    setPendingDelete(org);
  };

  return (
    <>
      <Row className="g-3 mb-4">
        <Col md={6} xl={3}>
          <StatCard
            title={labels?.totalTitle ?? t('adminTenants.totalTitle')}
            value={stats.total}
            icon={faBuilding}
            color="primary"
            subtitle={
              stats.deleted > 0
                ? t('adminTenants.softDeletedBreakdown', {
                    active: stats.active,
                    deleted: stats.deleted
                  })
                : (labels?.emptyFootnote ?? t('adminTenants.emptyFootnote'))
            }
          />
        </Col>
        <Col md={6} xl={3}>
          <StatCard
            title={t('adminTenants.active')}
            value={stats.active}
            icon={faCircleCheck}
            color="success"
            badge={
              stats.deleted > 0
                ? {
                    text: t('adminTenants.deletedSuffix', {
                      count: stats.deleted
                    }),
                    bg: 'warning'
                  }
                : undefined
            }
            subtitle={
              stats.total > 0
                ? t('adminTenants.percentOfTotal', {
                    percent: Math.round((stats.active / stats.total) * 100)
                  })
                : '—'
            }
          />
        </Col>
        <Col md={6} xl={3}>
          <StatCard
            title={t('adminTenants.members')}
            value={stats.totalMembers}
            icon={faUsers}
            color="info"
            subtitle={
              stats.active > 0
                ? t('adminTenants.averagePerTenant', {
                    avg: (stats.totalMembers / stats.active).toFixed(1)
                  })
                : t('adminTenants.noTenantsYet')
            }
          />
        </Col>
        <Col md={6} xl={3}>
          <Card className="h-100 shadow-none border">
            <Card.Body>
              <div className="d-flex justify-content-between align-items-start">
                <div>
                  <h6 className="text-body-tertiary fs-10 text-uppercase mb-2">
                    {t('adminTenants.planMix')}
                  </h6>
                  <h3 className="fw-normal text-body mb-0">
                    {Object.keys(stats.planBreakdown).length || '—'}
                    <span className="fs-9 text-body-tertiary fw-normal ms-2">
                      {Object.keys(stats.planBreakdown).length === 1
                        ? t('adminTenants.plan')
                        : t('adminTenants.plans')}
                    </span>
                  </h3>
                </div>
                <div
                  className="d-flex align-items-center justify-content-center rounded-circle bg-warning-subtle"
                  style={{ width: 48, height: 48 }}
                >
                  <FontAwesomeIcon
                    icon={faLayerGroup}
                    className="fs-5 text-warning"
                  />
                </div>
              </div>
              <div className="d-flex flex-wrap gap-1 mt-3">
                {Object.entries(stats.planBreakdown).length === 0 ? (
                  <span className="fs-10 text-body-tertiary">
                    {t('adminTenants.noActiveTenants')}
                  </span>
                ) : (
                  Object.entries(stats.planBreakdown)
                    .sort((a, b) => b[1] - a[1])
                    .map(([plan, count]) => (
                      <SubtleBadge
                        key={plan}
                        bg={planAccent[plan] || 'secondary'}
                        pill
                        className="fs-11"
                      >
                        {plan} · {count}
                      </SubtleBadge>
                    ))
                )}
              </div>
            </Card.Body>
          </Card>
        </Col>
        {kind && (
          <Col md={6} xl={3}>
            <ProvisioningPolicyCard tier={kind} />
          </Col>
        )}
      </Row>

      <TenantTable
        orgs={data?.tenants ?? []}
        isLoading={isLoading}
        error={!!error}
        includeDeleted={includeDeleted}
        onIncludeDeletedChange={setIncludeDeleted}
        searchTerm={searchTerm}
        onSearchChange={setSearchTerm}
        includeDeletedUsers={includeDeletedUsers}
        onIncludeDeletedUsersChange={setIncludeDeletedUsers}
        searchActive={debouncedSearch !== ''}
        onRowClick={handleRowClick}
        onCreateClick={() => setShowCreate(true)}
        onDeleteClick={handleDelete}
        onPurgeClick={canPurge ? setPendingPurge : undefined}
        onPlanClick={canChangePlan ? setPendingPlan : undefined}
        title={labels?.toolbarTitle}
        createLabel={labels?.createLabel}
      />

      <CreateTenantModal
        show={showCreate}
        onHide={() => setShowCreate(false)}
        kind={kind}
        title={labels?.createTitle}
        submitLabel={labels?.createSubmitLabel}
      />

      <TenantDetailModal
        org={selectedOrg}
        show={showDetail}
        onHide={() => setShowDetail(false)}
        onDelete={o => {
          setShowDetail(false);
          setPendingDelete(o);
        }}
        onPurge={o => {
          setShowDetail(false);
          setPendingPurge(o);
        }}
      />

      <DeleteTenantModal
        org={pendingDelete}
        show={!!pendingDelete}
        onHide={() => setPendingDelete(null)}
      />

      <PurgeTenantModal
        org={pendingPurge}
        show={!!pendingPurge}
        onHide={() => setPendingPurge(null)}
      />

      <ChangePlanModal
        org={pendingPlan}
        show={!!pendingPlan}
        onHide={() => setPendingPlan(null)}
      />
    </>
  );
};

export default TenantManagementPage;
