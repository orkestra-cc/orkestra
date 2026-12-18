import { useState } from 'react';
import { Spinner } from 'react-bootstrap';
import { faClipboardList } from '@fortawesome/free-solid-svg-icons';
import type { CellContext, ColumnDef } from '@tanstack/react-table';
import { useTranslation } from 'react-i18next';
import IconButton from 'components/common/IconButton';
import SubtleBadge from 'components/common/SubtleBadge';
import { byTimestamp } from 'components/common/advance-table/sorting';
import {
  useListAuditEventsQuery,
  type AuditEvent
} from 'store/api/complianceApi';
import EmptyState from 'components/common/EmptyState';
import SearchablePagedTable from 'components/common/advance-table/SearchablePagedTable';
import { formatDateTime, outcomeColor } from './complianceFormat';
import AuditEventDetailModal from './AuditEventDetailModal';
import { auditImpersonated, auditSubject, shortId } from './auditEventDetail';

// AuditEventsTab renders the immutable audit trail (latest 50 events). Read-only.
// Each row names who acted and on whom, and opens a detail with what changed,
// the code of a refusal and the impersonation mark.
const AuditEventsTab = () => {
  const { t } = useTranslation();
  const { data, isLoading } = useListAuditEventsQuery({ limit: 50 });
  const [detail, setDetail] = useState<AuditEvent | null>(null);

  const columns: ColumnDef<AuditEvent>[] = [
    {
      id: 'timestamp',
      // Formatted accessor + timestamp comparator — see byTimestamp. Search
      // matched the raw ISO string, so the time printed in this cell found
      // nothing while the UTC time behind it returned that very row.
      accessorFn: e => formatDateTime(e.timestamp),
      sortingFn: byTimestamp<AuditEvent>(e => e.timestamp),
      header: t('adminCompliance.audit.columns.time'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) =>
        formatDateTime(original.timestamp)
    },
    {
      accessorKey: 'action',
      header: t('adminCompliance.audit.columns.action'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <span className="font-monospace small">{original.action}</span>
      )
    },
    {
      id: 'actor',
      // Searchable by e-mail and by UUID alike.
      accessorFn: e =>
        [e.actorEmail, e.actorUserId, e.actorType].filter(Boolean).join(' '),
      header: t('adminCompliance.audit.columns.actor'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <span className="small">
          {original.actorEmail || original.actorUserId || original.actorType}
          {auditImpersonated(original) && (
            <SubtleBadge pill bg="warning" className="ms-2">
              {t('adminCompliance.audit.impersonated')}
            </SubtleBadge>
          )}
        </span>
      )
    },
    {
      id: 'subject',
      accessorFn: e => auditSubject(e) ?? '',
      header: t('adminCompliance.audit.columns.subject'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <span className="small font-monospace" title={auditSubject(original)}>
          {shortId(auditSubject(original) ?? '')}
        </span>
      )
    },
    {
      id: 'resource',
      // Searchable by the whole identifier; the cell shortens it (the
      // detail shows it whole) so the outcome and the detail button fit.
      accessorFn: e =>
        `${e.resourceType ?? ''}${e.resourceId ? `/${e.resourceId}` : ''}`,
      header: t('adminCompliance.audit.columns.resource'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <span
          className="small"
          title={
            original.resourceId
              ? `${original.resourceType ?? ''}/${original.resourceId}`
              : undefined
          }
        >
          {original.resourceType}
          {original.resourceId ? `/${shortId(original.resourceId)}` : ''}
        </span>
      )
    },
    {
      accessorKey: 'outcome',
      header: t('adminCompliance.audit.columns.outcome'),
      meta: { headerProps: { className: 'text-900' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <SubtleBadge pill bg={outcomeColor(original.outcome)}>
          {t(`adminCompliance.status.${original.outcome}`, {
            defaultValue: original.outcome
          })}
        </SubtleBadge>
      )
    },
    {
      id: 'actions',
      header: '',
      enableSorting: false,
      meta: { cellProps: { className: 'text-end' } },
      cell: ({ row: { original } }: CellContext<AuditEvent, unknown>) => (
        <IconButton
          size="sm"
          variant="outline-secondary"
          icon="search"
          aria-label={t('adminCompliance.audit.detail.openAria', {
            action: original.action
          })}
          onClick={() => setDetail(original)}
        >
          {t('adminCompliance.audit.detail.open')}
        </IconButton>
      )
    }
  ];

  const items = data?.items ?? [];

  return isLoading ? (
    <Spinner animation="border" size="sm" className="mt-2" />
  ) : items.length === 0 ? (
    <EmptyState
      icon={faClipboardList}
      message={t('adminCompliance.audit.emptyMessage')}
      hint={t('adminCompliance.audit.emptyHint')}
    />
  ) : (
    <>
      <SearchablePagedTable
        data={items}
        columns={columns}
        searchPlaceholder={t('adminCompliance.audit.searchPlaceholder')}
      />
      <AuditEventDetailModal event={detail} onClose={() => setDetail(null)} />
    </>
  );
};

export default AuditEventsTab;
