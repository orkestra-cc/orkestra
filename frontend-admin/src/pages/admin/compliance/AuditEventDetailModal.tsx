import { Fragment } from 'react';
import { Button, Modal, Table } from 'react-bootstrap';
import { useTranslation } from 'react-i18next';
import SubtleBadge from 'components/common/SubtleBadge';
import { resolveErrorMessage } from 'helpers/errorMessage';
import type { AuditEvent } from 'store/api/complianceApi';
import { formatDateTime, outcomeColor } from './complianceFormat';
import {
  auditChanges,
  auditCode,
  auditImpersonated,
  auditOtherMetadata,
  auditSubject,
  formatAuditValue
} from './auditEventDetail';

// The sentence the console has for a code the API answers (addon namespace,
// then errors.*), or undefined: resolveErrorMessage falls back to the code.
const translatedCode = (code: string): string | undefined => {
  const sentence = resolveErrorMessage({ code });
  return sentence && sentence !== code ? sentence : undefined;
};

interface Props {
  event: AuditEvent | null;
  onClose: () => void;
}

// AuditEventDetailModal shows one row of the audit trail in full: who acted
// (e-mail and UUID) and on whom, what changed, the code of a refusal with
// the console's sentence for it, and whether the actor was impersonating
// the tenant. Read-only, from the row the list already holds.
const AuditEventDetailModal = ({ event, onClose }: Props) => {
  const { t, i18n } = useTranslation();
  if (!event) return null;

  const subject = auditSubject(event);
  const code = auditCode(event);
  // A code that lives only in the trail has its sentence here; a code the
  // API answers has the one the rest of the console shows.
  const codeSentence = !code
    ? undefined
    : i18n.exists(`adminCompliance.audit.codes.${code}`)
      ? t(`adminCompliance.audit.codes.${code}`)
      : translatedCode(code);
  const yesNo = (b: boolean) =>
    b
      ? t('adminCompliance.audit.detail.yes')
      : t('adminCompliance.audit.detail.no');
  const changes = auditChanges(event);
  const others = auditOtherMetadata(event);
  const added = event.metadata?.permissionsAdded;
  const removed = event.metadata?.permissionsRemoved;
  const impersonatedTenant = event.metadata?.impersonatedTenantId;

  return (
    <Modal show onHide={onClose} centered size="lg">
      <Modal.Header closeButton>
        <Modal.Title as="h5">
          {t('adminCompliance.audit.detail.title')}
        </Modal.Title>
      </Modal.Header>
      <Modal.Body>
        <dl className="row fs-10 mb-3">
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.time')}
          </dt>
          <dd className="col-sm-8">{formatDateTime(event.timestamp)}</dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.action')}
          </dt>
          <dd className="col-sm-8 font-monospace">{event.action}</dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.outcome')}
          </dt>
          <dd className="col-sm-8">
            <SubtleBadge pill bg={outcomeColor(event.outcome)}>
              {t(`adminCompliance.status.${event.outcome}`, {
                defaultValue: event.outcome
              })}
            </SubtleBadge>
          </dd>
          {code && (
            <>
              <dt className="col-sm-4">
                {t('adminCompliance.audit.detail.code')}
              </dt>
              <dd className="col-sm-8">
                <span className="font-monospace">{code}</span>
                {codeSentence && <div className="text-700">{codeSentence}</div>}
              </dd>
            </>
          )}
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.actor')}
          </dt>
          <dd className="col-sm-8">
            {event.actorEmail && <div>{event.actorEmail}</div>}
            {event.actorUserId && (
              <div className="font-monospace">{event.actorUserId}</div>
            )}
            {!event.actorEmail && !event.actorUserId && event.actorType}
          </dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.detail.impersonation')}
          </dt>
          <dd className="col-sm-8">
            {auditImpersonated(event)
              ? t('adminCompliance.audit.detail.impersonatedValue', {
                  tenant: formatAuditValue(impersonatedTenant)
                })
              : t('adminCompliance.audit.detail.notImpersonated')}
          </dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.subject')}
          </dt>
          <dd className="col-sm-8 font-monospace">{subject ?? '—'}</dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.detail.tenant')}
          </dt>
          <dd className="col-sm-8 font-monospace">{event.tenantId || '—'}</dd>
          <dt className="col-sm-4">
            {t('adminCompliance.audit.columns.resource')}
          </dt>
          <dd className="col-sm-8 font-monospace">
            {event.resourceType || '—'}
            {event.resourceId ? `/${event.resourceId}` : ''}
          </dd>
          {event.ipAddress && (
            <>
              <dt className="col-sm-4">
                {t('adminCompliance.audit.detail.ip')}
              </dt>
              <dd className="col-sm-8 font-monospace">{event.ipAddress}</dd>
            </>
          )}
        </dl>

        {(changes.length > 0 ||
          added !== undefined ||
          removed !== undefined) && (
          <Table size="sm" className="fs-10">
            <thead>
              <tr>
                <th>{t('adminCompliance.audit.detail.field')}</th>
                <th>{t('adminCompliance.audit.detail.before')}</th>
                <th>{t('adminCompliance.audit.detail.after')}</th>
              </tr>
            </thead>
            <tbody>
              {changes.map(c => (
                <tr key={c.labelKey}>
                  <td>
                    {t(`adminCompliance.audit.detail.fields.${c.labelKey}`)}
                  </td>
                  <td className="font-monospace text-break">
                    {formatAuditValue(c.before, yesNo)}
                  </td>
                  <td className="font-monospace text-break">
                    {formatAuditValue(c.after, yesNo)}
                  </td>
                </tr>
              ))}
              {(added !== undefined || removed !== undefined) && (
                <tr>
                  <td>
                    {t('adminCompliance.audit.detail.fields.permissions')}
                  </td>
                  <td className="font-monospace text-break">
                    {removed !== undefined && `− ${formatAuditValue(removed)}`}
                  </td>
                  <td className="font-monospace text-break">
                    {added !== undefined && `+ ${formatAuditValue(added)}`}
                  </td>
                </tr>
              )}
            </tbody>
          </Table>
        )}

        {others.length > 0 && (
          <>
            <h6 className="fs-10 text-700">
              {t('adminCompliance.audit.detail.otherMetadata')}
            </h6>
            <dl className="row fs-10 mb-0">
              {others.map(([k, v]) => (
                <Fragment key={k}>
                  <dt className="col-sm-4 font-monospace">{k}</dt>
                  <dd className="col-sm-8 font-monospace text-break">
                    {formatAuditValue(v, yesNo)}
                  </dd>
                </Fragment>
              ))}
            </dl>
          </>
        )}
      </Modal.Body>
      <Modal.Footer>
        <Button variant="orkestra-default" onClick={onClose}>
          {t('adminCompliance.audit.detail.close')}
        </Button>
      </Modal.Footer>
    </Modal>
  );
};

export default AuditEventDetailModal;
