import { Modal } from 'react-bootstrap';
import { useTranslation } from 'react-i18next';
import AdminPinSection from 'components/auth/pin/AdminPinSection';
import type { PinTier } from 'store/api/pinApi';

interface ClientPinModalProps {
  target: { id: string; email: string } | null;
  onHide: () => void;
  /** The member's tier: operators of an internal tenant, client users of an
   * external one. Defaults to client. */
  tier?: PinTier;
}

// PIN sign-in of a tenant member, opened from the members tab like the MFA
// reset: a client user on an external tenant, an operator on an internal one.
const ClientPinModal = ({
  target,
  onHide,
  tier = 'client'
}: ClientPinModalProps) => {
  const { t } = useTranslation();
  return (
    <Modal show={!!target} onHide={onHide} size="lg" centered>
      <Modal.Header closeButton>
        <Modal.Title>
          {t('pinMethod.clientModalTitle', { email: target?.email ?? '' })}
        </Modal.Title>
      </Modal.Header>
      <Modal.Body>
        {target && <AdminPinSection userId={target.id} tier={tier} />}
      </Modal.Body>
    </Modal>
  );
};

export default ClientPinModal;
