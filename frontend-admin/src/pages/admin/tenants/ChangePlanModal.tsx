import { useEffect, useState } from 'react';
import { Alert, Button, Form, Modal, Spinner } from 'react-bootstrap';
import { FontAwesomeIcon } from '@fortawesome/react-fontawesome';
import { toast } from 'react-toastify';
import { Trans, useTranslation } from 'react-i18next';
import {
  useUpdateOrgPlanAdminMutation,
  type AdminOrgListItem
} from 'store/api/tenantApi';
import resolveErrorMessage, { type ApiErrorBody } from 'helpers/errorMessage';

interface Props {
  org: AdminOrgListItem | null;
  show: boolean;
  onHide: () => void;
}

const PLANS = ['free', 'pro', 'enterprise'] as const;

/**
 * Changes the plan label of a tenant from the row of the list. It goes
 * through the platform route (PATCH /v1/admin/tenants/{id}/plan, gated by
 * system.tenants.admin + MFA): the page offers it only to that permission.
 * The backend stores the plan alone and records tenant.plan.changed with
 * the plan before and after; entitlements come from subscriptions, not from
 * this value. A refusal is shown by its translated code.
 */
const ChangePlanModal: React.FC<Props> = ({ org, show, onHide }) => {
  const { t } = useTranslation();
  const [updatePlan, { isLoading }] = useUpdateOrgPlanAdminMutation();
  const [plan, setPlan] = useState('');
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (show && org) {
      setPlan(org.plan);
      setError(null);
    }
  }, [show, org]);

  // A plan the backend holds but the console does not list (a label set by
  // hand) stays selectable, so opening the modal never changes it silently.
  const options =
    org && !PLANS.includes(org.plan as (typeof PLANS)[number])
      ? [org.plan, ...PLANS]
      : [...PLANS];
  const planLabel = (p: string) =>
    t(`adminTenants.planModal.plans.${p}`, { defaultValue: p });

  const onSave = async () => {
    if (!org) return;
    setError(null);
    try {
      await updatePlan({ tenantId: org.id, body: { plan } }).unwrap();
      toast.success(
        t('adminTenants.planModal.successToast', {
          name: org.name,
          plan: planLabel(plan)
        })
      );
      onHide();
    } catch (err: unknown) {
      const data = (err as { data?: ApiErrorBody } | null)?.data;
      setError(
        resolveErrorMessage(data, t('adminTenants.planModal.unknownError'))
      );
    }
  };

  return (
    <Modal show={show && !!org} onHide={onHide} backdrop="static" centered>
      <Modal.Header closeButton>
        <Modal.Title>
          <FontAwesomeIcon icon="layer-group" className="me-2" />
          {t('adminTenants.planModal.title')}
        </Modal.Title>
      </Modal.Header>
      <Modal.Body>
        <p className="mb-3">
          <Trans
            i18nKey="adminTenants.planModal.intro"
            values={{ name: org?.name }}
            components={{ strong: <strong /> }}
          />
        </p>
        {error && (
          <Alert variant="danger" className="fs-10">
            {error}
          </Alert>
        )}
        <Form.Group controlId="tenant-plan-select">
          <Form.Label className="fw-semibold fs-10">
            {t('adminTenants.planModal.planLabel')}
          </Form.Label>
          <Form.Select
            value={plan}
            onChange={e => setPlan(e.target.value)}
            disabled={isLoading}
          >
            {options.map(p => (
              <option key={p} value={p}>
                {planLabel(p)}
              </option>
            ))}
          </Form.Select>
          <Form.Text muted>{t('adminTenants.planModal.help')}</Form.Text>
        </Form.Group>
      </Modal.Body>
      <Modal.Footer>
        <Button variant="secondary" onClick={onHide} disabled={isLoading}>
          {t('adminTenants.planModal.cancel')}
        </Button>
        <Button
          variant="primary"
          onClick={onSave}
          disabled={!org || isLoading || plan === org.plan}
        >
          {isLoading ? (
            <>
              <Spinner size="sm" animation="border" className="me-2" />
              {t('adminTenants.planModal.saving')}
            </>
          ) : (
            t('adminTenants.planModal.save')
          )}
        </Button>
      </Modal.Footer>
    </Modal>
  );
};

export default ChangePlanModal;
