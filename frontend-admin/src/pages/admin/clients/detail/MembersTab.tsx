import { useState } from 'react';
import { Alert, Dropdown, Modal, Spinner, Table } from 'react-bootstrap';
import { FontAwesomeIcon } from '@fortawesome/react-fontawesome';
import { Trans, useTranslation } from 'react-i18next';
import { toast } from 'react-toastify';
import SubtleBadge from 'components/common/SubtleBadge';
import type { Org } from 'store/api/tenantApi';
import {
  useListOrgMembersAdminQuery,
  useRemoveOrgMemberAdminMutation,
  useSetOrgMemberRoleAdminMutation
} from 'store/api/tenantApi';
import {
  useResendVerificationClientUserAdminMutation,
  useResendVerificationUserAdminMutation,
  useSendPasswordResetClientUserAdminMutation,
  useSendPasswordResetUserAdminMutation
} from 'store/api/userApi';
import { Button } from 'react-bootstrap';
import AttachMemberModal from './AttachMemberModal';
import AdminResetMfaModal from 'pages/admin/users/AdminResetMfaModal';
import ClientPinModal from './ClientPinModal';
import { resolveErrorMessage } from 'helpers/errorMessage';
import {
  suppressedSendToast,
  useSuppressionManageLinks
} from 'components/notification/suppressedSend';

interface Props {
  org: Org;
}

interface MfaTarget {
  id: string;
  email: string;
  fullName?: string;
}

// The five seeded tenant-scoped roles an operator can assign inline. Mirrors
// AttachMemberModal's list; the backend re-points the authz binding on change
// so the new role's permissions take effect immediately.
const ORG_ROLES = [
  'org_owner',
  'org_admin',
  'org_member',
  'org_viewer',
  'org_billing'
] as const;

/**
 * Members tab — the tenant's memberships, with the inline role menu and the
 * per-row actions. Every row except the tenant's primary owner
 * (org.ownerUserUUID) can change role and be removed; the primary owner is
 * read-only here and protected by the backend too. The isOwner flag is only
 * the "owner" badge: it follows the org_owner role (the backend clears it
 * when the role changes) and no longer gates any action. The actions menu
 * also exposes the admin trigger surface that previously lived on the
 * retired user-detail page (resend verification, send password reset,
 * reset MFA, PIN) so operators can recover a member without leaving the
 * tenant. The members of an internal tenant are operators and those of an
 * external tenant are client users — the backend resolves their emails the
 * same way — so every account action calls the routes of that tier.
 */
const MembersTab: React.FC<Props> = ({ org }) => {
  const { t } = useTranslation();
  const { data, isLoading, error } = useListOrgMembersAdminQuery(org.id);
  const [removeMember] = useRemoveOrgMemberAdminMutation();
  const [setMemberRole] = useSetOrgMemberRoleAdminMutation();
  // A tenant without a kind is internal, as on the backend.
  const tier: 'operator' | 'client' =
    org.kind === 'external' ? 'client' : 'operator';
  // Both tiers' hooks are instantiated (rules of hooks); only the tenant's
  // tier is called.
  const [resendVerificationOperator] = useResendVerificationUserAdminMutation();
  const [resendVerificationClient] =
    useResendVerificationClientUserAdminMutation();
  const [sendPasswordResetOperator] = useSendPasswordResetUserAdminMutation();
  const [sendPasswordResetClient] =
    useSendPasswordResetClientUserAdminMutation();
  const resendVerification =
    tier === 'client' ? resendVerificationClient : resendVerificationOperator;
  const sendPasswordReset =
    tier === 'client' ? sendPasswordResetClient : sendPasswordResetOperator;
  const suppressionLinks = useSuppressionManageLinks();
  const [attachOpen, setAttachOpen] = useState(false);
  const [mfaTarget, setMfaTarget] = useState<MfaTarget | null>(null);
  const [pinTarget, setPinTarget] = useState<MfaTarget | null>(null);
  // The member a removal waits on: removing is asked for first.
  const [removeTarget, setRemoveTarget] = useState<MfaTarget | null>(null);
  const [removing, setRemoving] = useState(false);

  const unknownErr = t('adminClients.members.errorUnknown');

  const onRemove = async (userUUID: string) => {
    setRemoving(true);
    try {
      await removeMember({ tenantId: org.id, userUUID }).unwrap();
      toast.success(t('adminClients.members.toastRemoved'));
    } catch (err: unknown) {
      toast.error(
        t('adminClients.members.toastRemoveFailed', {
          error: extractError(err, unknownErr)
        })
      );
    } finally {
      setRemoving(false);
      setRemoveTarget(null);
    }
  };

  const onChangeRole = async (userUUID: string, role: string) => {
    try {
      await setMemberRole({ tenantId: org.id, userUUID, role }).unwrap();
      toast.success(t('adminClients.members.toastRoleChanged'));
    } catch (err: unknown) {
      toast.error(
        t('adminClients.members.toastRoleChangeFailed', {
          error: extractError(err, unknownErr)
        })
      );
    }
  };

  const onResendVerification = async (userUUID: string, email?: string) => {
    try {
      await resendVerification(userUUID).unwrap();
      toast.success(t('adminClients.members.toastVerificationSent'));
    } catch (err: unknown) {
      toast.error(
        suppressedSendToast(
          err,
          t('adminClients.members.toastResendFailed', {
            error: extractError(err, unknownErr)
          }),
          suppressionLinks,
          email
        )
      );
    }
  };

  const onSendPasswordReset = async (userUUID: string, email?: string) => {
    try {
      await sendPasswordReset(userUUID).unwrap();
      toast.success(t('adminClients.members.toastPasswordResetSent'));
    } catch (err: unknown) {
      toast.error(
        suppressedSendToast(
          err,
          t('adminClients.members.toastSendFailed', {
            error: extractError(err, unknownErr)
          }),
          suppressionLinks,
          email
        )
      );
    }
  };

  if (isLoading) {
    return (
      <div className="text-center py-4">
        <Spinner animation="border" size="sm" />
      </div>
    );
  }
  if (error) {
    return (
      <Alert variant="danger" className="fs-10">
        {t('adminClients.members.loadFailed')}
      </Alert>
    );
  }

  const members = data?.members ?? [];

  return (
    <>
      <div className="d-flex justify-content-between align-items-start mb-2 gap-3">
        <Alert variant="info" className="fs-10 py-2 mb-0 flex-grow-1">
          <Trans
            i18nKey="adminClients.members.intro"
            components={{ link: <a href="/admin/roles" /> }}
          />
        </Alert>
        <Button
          variant="primary"
          size="sm"
          onClick={() => setAttachOpen(true)}
          className="flex-shrink-0"
        >
          {t('adminClients.members.attachButton')}
        </Button>
      </div>
      <Table size="sm" className="fs-10 mb-0">
        <thead className="bg-body-tertiary">
          <tr>
            <th>{t('adminClients.members.colEmail')}</th>
            <th>{t('adminClients.members.colUserUUID')}</th>
            <th>{t('adminClients.members.colRoles')}</th>
            <th>{t('adminClients.members.colJoined')}</th>
            <th>{t('adminClients.members.colOwner')}</th>
            <th className="text-end">{t('adminClients.members.colActions')}</th>
          </tr>
        </thead>
        <tbody>
          {members.map(m => (
            <tr key={m.id} className="align-middle">
              <td className="text-900">
                {m.email || <span className="text-muted">—</span>}
              </td>
              <td className="font-monospace fs-11">{m.userUUID}</td>
              <td className="text-900">
                {/* Only the tenant's primary owner is read-only. */}
                {m.userUUID === org.ownerUserUUID ? (
                  m.roles.join(', ') || '—'
                ) : (
                  <Dropdown>
                    <Dropdown.Toggle
                      variant="link"
                      size="sm"
                      className="text-decoration-none p-0 fs-10 text-900"
                    >
                      {m.roles.join(', ') || '—'}
                    </Dropdown.Toggle>
                    <Dropdown.Menu className="border py-0">
                      {ORG_ROLES.map(r => (
                        <Dropdown.Item
                          key={r}
                          as="button"
                          type="button"
                          active={m.roles.includes(r)}
                          onClick={() => onChangeRole(m.userUUID, r)}
                        >
                          {r}
                        </Dropdown.Item>
                      ))}
                    </Dropdown.Menu>
                  </Dropdown>
                )}
              </td>
              <td className="text-muted">
                {m.joinedAt ? new Date(m.joinedAt).toLocaleDateString() : '—'}
              </td>
              <td>
                {m.isOwner && (
                  <SubtleBadge bg="primary" pill>
                    {t('adminClients.members.ownerBadge')}
                  </SubtleBadge>
                )}
              </td>
              <td className="text-end">
                <Dropdown align="end">
                  <Dropdown.Toggle
                    variant="orkestra-default"
                    size="sm"
                    className="border-0"
                  >
                    <FontAwesomeIcon icon="ellipsis-h" className="fs-11" />
                  </Dropdown.Toggle>
                  <Dropdown.Menu className="border py-0">
                    <div className="py-1">
                      <Dropdown.Item
                        as="button"
                        type="button"
                        onClick={() =>
                          onResendVerification(m.userUUID, m.email)
                        }
                      >
                        <FontAwesomeIcon icon="envelope" className="me-2" />
                        {t('adminClients.members.actionResendVerification')}
                      </Dropdown.Item>
                      <Dropdown.Item
                        as="button"
                        type="button"
                        onClick={() => onSendPasswordReset(m.userUUID, m.email)}
                      >
                        <FontAwesomeIcon icon="key" className="me-2" />
                        {t('adminClients.members.actionSendPasswordReset')}
                      </Dropdown.Item>
                      <Dropdown.Item
                        as="button"
                        type="button"
                        onClick={() =>
                          setMfaTarget({
                            id: m.userUUID,
                            email: m.email || m.userUUID
                          })
                        }
                      >
                        <FontAwesomeIcon icon="shield-alt" className="me-2" />
                        {t('adminClients.members.actionResetMfa')}
                      </Dropdown.Item>
                      <Dropdown.Item
                        as="button"
                        type="button"
                        onClick={() =>
                          setPinTarget({
                            id: m.userUUID,
                            email: m.email || m.userUUID
                          })
                        }
                      >
                        <FontAwesomeIcon icon="key" className="me-2" />
                        {t('adminClients.members.actionManagePin')}
                      </Dropdown.Item>
                      {m.userUUID !== org.ownerUserUUID && (
                        <>
                          <Dropdown.Divider className="my-1" />
                          <Dropdown.Item
                            as="button"
                            type="button"
                            className="text-danger"
                            onClick={() =>
                              setRemoveTarget({
                                id: m.userUUID,
                                email: m.email || m.userUUID
                              })
                            }
                          >
                            <FontAwesomeIcon
                              icon="trash-alt"
                              className="me-2"
                            />
                            {t('adminClients.members.actionRemove')}
                          </Dropdown.Item>
                        </>
                      )}
                    </div>
                  </Dropdown.Menu>
                </Dropdown>
              </td>
            </tr>
          ))}
          {members.length === 0 && (
            <tr>
              <td colSpan={6} className="text-center text-muted py-3">
                {t('adminClients.members.empty')}
              </td>
            </tr>
          )}
        </tbody>
      </Table>
      <AttachMemberModal
        org={org}
        show={attachOpen}
        onHide={() => setAttachOpen(false)}
      />
      <AdminResetMfaModal
        show={!!mfaTarget}
        user={mfaTarget}
        tier={tier}
        onHide={() => setMfaTarget(null)}
      />
      <ClientPinModal
        target={pinTarget}
        tier={tier}
        onHide={() => setPinTarget(null)}
      />
      <Modal
        show={!!removeTarget}
        onHide={() => !removing && setRemoveTarget(null)}
        centered
      >
        <Modal.Header closeButton={!removing}>
          <Modal.Title>
            {t('adminClients.members.removeConfirm.title')}
          </Modal.Title>
        </Modal.Header>
        <Modal.Body>
          <Trans
            i18nKey="adminClients.members.removeConfirm.body"
            values={{ member: removeTarget?.email, tenant: org.name }}
            components={{ strong: <strong /> }}
          />
        </Modal.Body>
        <Modal.Footer>
          <Button
            variant="secondary"
            onClick={() => setRemoveTarget(null)}
            disabled={removing}
          >
            {t('adminClients.members.removeConfirm.cancel')}
          </Button>
          <Button
            variant="danger"
            onClick={() => removeTarget && onRemove(removeTarget.id)}
            disabled={removing}
          >
            {removing && (
              <Spinner size="sm" animation="border" className="me-2" />
            )}
            {t('adminClients.members.removeConfirm.confirm')}
          </Button>
        </Modal.Footer>
      </Modal>
    </>
  );
};

// A code the console translates (errors.<code>, e.g. auth.recipient_suppressed)
// wins over the backend's English detail.
function extractError(err: unknown, unknownLabel: string): string {
  if (err && typeof err === 'object' && 'data' in err) {
    const data = (
      err as { data?: { code?: string; detail?: string; title?: string } }
    ).data;
    return resolveErrorMessage(data, data?.title || unknownLabel);
  }
  return String(err);
}

export default MembersTab;
