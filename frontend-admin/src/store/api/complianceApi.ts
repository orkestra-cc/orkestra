import { baseApi } from './baseApi';

// complianceApi wraps the core compliance module's admin surface (ADR-0009):
// the GDPR DSR workflow (erasure requests), legal holds, retention preview,
// the audit-event trail, and the policy engine (catalog, assignments,
// four-eyes change requests). Destructive mutations (execute erasure, place /
// release hold) are step-up-gated on the backend; baseApi's 401 interceptor
// drives the StepUpModal + replays automatically, so callers just `.unwrap()`.

export interface AuditEvent {
  uuid: string;
  tenantId?: string;
  actorUserId?: string;
  actorEmail?: string;
  actorType: string;
  action: string;
  resourceType?: string;
  resourceId?: string;
  outcome: string;
  ipAddress?: string;
  timestamp: string;
  /** What the emitter recorded: the subject (userUUID), values before and
   * after, the code of a refusal, the impersonation mark. Shape per action. */
  metadata?: Record<string, unknown>;
}
export interface AuditEventsResponse {
  items: AuditEvent[];
  total: number;
  limit: number;
  offset: number;
}

export type ErasureRequestStatus =
  'pending' | 'incomplete' | 'completed' | 'rejected' | 'closed_partial';
export type ErasureProducerOutcome = 'done' | 'pending' | 'failed';
export interface ErasureProducerProgress {
  key: string;
  subject: string;
  outcome: ErasureProducerOutcome;
  rowsDeleted: number;
  rowsAnonymized: number;
  attempts: number;
  updatedAt: string;
}
export interface PurgeResult {
  rowsDeleted: number;
  rowsAnonymized: number;
  collections?: string[];
  pending?: boolean;
}

export interface ErasureApproval {
  by: string;
  at: string;
  note?: string;
}
export type ErasureListStatus =
  'open' | 'completed' | 'rejected' | 'closed_partial' | 'all';
export interface ListErasureRequestsArgs {
  status?: ErasureListStatus;
  userUuid?: string;
  limit?: number;
  after?: string;
}
export interface ErasureReceipt {
  requestUuid: string;
  subjectUserUuid: string;
  status: 'completed' | 'closed_partial';
  mode?: string;
  source?: string;
  requestedBy?: string;
  requestedAt: string;
  completedAt?: string;
  executedBy?: string;
  attempts: number;
  approvals: ErasureApproval[] | null;
  producers:
    | {
        key: string;
        outcome: ErasureProducerOutcome;
        rowsDeleted?: number;
        rowsAnonymized?: number;
      }[]
    | null;
  abandoned: string[] | null;
  closeNote?: string;
  totalRowsDeleted: number;
  totalRowsAnonymized: number;
  generatedAt: string;
}

export interface ErasureRequest {
  uuid: string;
  userUuid: string;
  tenantId?: string;
  reason?: string;
  status: ErasureRequestStatus;
  requestedAt: string;
  resolvedAt?: string;
  resolvedBy?: string;
  mode?: string;
  source?: 'request' | 'self_service' | 'retention' | 'admin';
  requestedBy?: string;
  // Missing on rows that predate the approvals workflow: counts as 1.
  requiredApprovals?: number;
  approvals?: ErasureApproval[];
  progress?: ErasureProducerProgress[];
  attempts?: number;
  nextAttemptAt?: string;
  lastError?: string;
  resolutionNote?: string;
  abandoned?: string[];
  closable?: boolean;
}

export interface LegalHold {
  uuid: string;
  userUuid: string;
  tenantId?: string;
  reason: string;
  caseRef?: string;
  placedBy: string;
  placedAt: string;
  active: boolean;
  reviewAt?: string;
  expiresAt?: string;
  notes?: LegalHoldNote[] | null;
  updatedAt?: string;
  releasedAt?: string;
  releasedBy?: string;
  releaseReason?: string;
  // reviewDue / expired are computed by the server against its clock.
  reviewDue?: boolean;
  expired?: boolean;
}

export interface LegalHoldNote {
  id: string;
  by: string;
  at: string;
  text: string;
}

export interface ListLegalHoldsArgs {
  userUuid?: string;
  includeReleased?: boolean;
}

export interface UpdateLegalHoldArgs {
  id: string;
  reviewAt?: string;
  expiresAt?: string;
  clearReviewAt?: boolean;
  clearExpiresAt?: boolean;
}

// DSRPreview is the dry-run of an erasure. Producer rows are per producer and
// can overlap (auth instances share rows): never add them into one total.
export interface DSRPreviewProducer {
  key: string;
  countable: boolean;
  rows: number;
  collections: string[] | null;
  error?: string;
}

export interface DSRPreview {
  userUuid: string;
  legalHolds: LegalHold[] | null;
  retention?: { retainUntil: string; reasons: string[] | null } | null;
  retentionError?: string;
  openRequests: ErasureRequest[] | null;
  producers: DSRPreviewProducer[] | null;
  hardDeleteAllowed: boolean;
  anonymizeAllowed: boolean;
}

export type DSRExportFormat = 'json' | 'csv';

export interface DSRExportRecord {
  uuid: string;
  userUuid: string;
  format: DSRExportFormat;
  requestedBy: string;
  reason: string;
  createdAt: string;
  expiresAt: string;
  sizeBytes: number;
  producers?: string[] | null;
  errorKeys?: string[] | null;
}

export interface DSRExportDownload {
  url: string;
  expiresIn: number;
}

export interface RetentionPreview {
  cutoff: string;
  count: number;
  userUuids: string[];
}

// SOC2Evidence is the point-in-time control snapshot from
// GET /v1/admin/compliance/soc2/evidence. `summary` is a flat metric→count
// map; `controls` keys are SOC2 CC codes (e.g. "CC6.1_logical_access") whose
// values are nested attribute objects. Both are open maps — the page renders
// known keys with friendly labels and falls back to the raw key otherwise.
export interface SOC2Evidence {
  generatedAt: string;
  summary: Record<string, number>;
  controls: Record<string, Record<string, unknown>>;
}

// --- Policy engine (compliance spec §1, §7) ---------------------------------

export type IPAddressMode = 'full' | 'truncated' | 'hashed' | 'omitted';
export type UserAgentMode = 'full' | 'omitted';
export type SubjectIDMode = 'uuid' | 'hashed' | 'omitted';
export type RetentionClassKey =
  | 'admin_access'
  | 'privileged_change'
  | 'client_activity'
  | 'authentication_security'
  | 'compliance_evidence';
export type AccountabilityRole =
  'controller' | 'processor' | 'joint_controller';

export interface LogContentPolicy {
  ipAddress: IPAddressMode;
  userAgent: UserAgentMode;
  subjectIds: SubjectIDMode;
  piiKeys: string[];
  scanFreeText: boolean;
}

export interface Accountability {
  role: AccountabilityRole;
  ropaRef: string;
  assessmentRef: string;
  owner: string;
  reviewDueAt?: string;
}

// The sink section is edited in a later stage; the console sends it back
// untouched on the platform policy.
export type SinkPolicy = Record<string, unknown>;

export interface PolicyInput {
  name: string;
  description: string;
  logContent: LogContentPolicy;
  retention: Partial<Record<RetentionClassKey, number>>;
  sinks?: SinkPolicy | null;
  accountability: Accountability;
}

export interface CompliancePolicy extends PolicyInput {
  uuid: string;
  isPlatformDefault: boolean;
  version: number;
  createdBy: string;
  updatedBy: string;
  createdAt: string;
  updatedAt: string;
  changeReason: string;
}

export interface CompliancePolicyView extends CompliancePolicy {
  assignedTenants: number;
  lessRestrictiveFields: string[];
  reviewOverdue: boolean;
}

export interface PolicyIssue {
  code: string;
  field?: string;
  params?: Record<string, unknown>;
}

export interface ValidationResult {
  errors: PolicyIssue[];
  warnings: PolicyIssue[];
}

export interface PolicyVersion {
  policyUuid: string;
  version: number;
  changeKind: 'create' | 'update' | 'delete';
  snapshot: CompliancePolicy;
  changedBy: string;
  changedAt: string;
  reason: string;
  changeRequestUuid?: string;
  approvedBy?: string;
}

export interface PolicyAssignmentView {
  tenantId: string;
  tenantKind: 'internal' | 'external';
  policyUuid: string;
  assignedBy: string;
  assignedAt: string;
  reason: string;
  tenantName?: string;
  policyName?: string;
}

export interface PolicyDetail {
  policy: CompliancePolicy;
  assignments: PolicyAssignmentView[];
}

export type ChangeRequestStatus =
  'pending' | 'approved' | 'rejected' | 'superseded' | 'expired';
export type ChangeRequestFilter = ChangeRequestStatus | 'all';

export interface ChangeRequest {
  uuid: string;
  kind: 'create' | 'update' | 'assign' | 'unassign';
  policyUuid?: string;
  tenantId?: string;
  payload: {
    policy?: PolicyInput;
    tenantId?: string;
    policyUuid?: string;
    previousPolicyUuid?: string;
  };
  expectedVersion: number;
  warnings: string[];
  reason: string;
  requestedBy: string;
  requestedAt: string;
  status: ChangeRequestStatus;
  decidedBy?: string;
  decidedAt?: string;
  decisionNote?: string;
}

export interface WriteResponse {
  applied: boolean;
  policy?: CompliancePolicy;
  assignment?: PolicyAssignmentView;
  changeRequest?: ChangeRequest;
  warnings: PolicyIssue[];
}

export interface RetentionClassInfo {
  key: RetentionClassKey;
  events: string;
  purpose: string;
  legalBasis: string;
  minDays: number;
  hardMinimum: boolean;
  defaultDays: number;
  tenantSettable: boolean;
}

export interface RetentionDecision {
  class: RetentionClassKey;
  policyUuid: string;
  policyVersion: number;
  days: number;
}

export interface EffectivePolicy {
  tenantId: string;
  source: 'assigned' | 'platform';
  policy: CompliancePolicy;
  assignment?: PolicyAssignmentView;
  retention: RetentionDecision[];
}

// Every policy-engine write can change policies, assignments and requests.
const policyEngineTags = [
  'CompliancePolicy',
  'CompliancePolicyAssignment',
  'ComplianceChangeRequest'
] as const;

export const complianceApi = baseApi.injectEndpoints({
  endpoints: builder => ({
    listAuditEvents: builder.query<
      AuditEventsResponse,
      { actionPrefix?: string; limit?: number } | void
    >({
      query: params => {
        const sp = new URLSearchParams();
        if (params && params.actionPrefix)
          sp.set('actionPrefix', params.actionPrefix);
        sp.set('limit', String((params && params.limit) || 50));
        return {
          url: `/v1/admin/audit-events?${sp.toString()}`,
          method: 'GET'
        };
      },
      providesTags: [{ type: 'AuditEvent' as const, id: 'LIST' }]
    }),

    listErasureRequests: builder.query<
      { items: ErasureRequest[]; next?: string },
      ListErasureRequestsArgs | void
    >({
      query: args => {
        const sp = new URLSearchParams();
        if (args?.status && args.status !== 'open')
          sp.set('status', args.status);
        if (args?.userUuid) sp.set('userUuid', args.userUuid);
        if (args?.limit) sp.set('limit', String(args.limit));
        if (args?.after) sp.set('after', args.after);
        const qs = sp.toString();
        return {
          url: `/v1/admin/compliance/erasure-requests${qs ? `?${qs}` : ''}`,
          method: 'GET'
        };
      },
      providesTags: [{ type: 'ErasureRequest' as const, id: 'LIST' }]
    }),
    openErasureRequest: builder.mutation<
      ErasureRequest,
      { userUuid: string; reason: string; mode: string }
    >({
      query: body => ({
        url: '/v1/admin/compliance/erasure-requests',
        method: 'POST',
        body
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'ErasureRequest' as const, id: 'LIST' }]
    }),
    approveErasureRequest: builder.mutation<
      ErasureRequest,
      { id: string; mode: string; note: string }
    >({
      query: ({ id, mode, note }) => ({
        url: `/v1/admin/compliance/erasure-requests/${encodeURIComponent(
          id
        )}/approve`,
        method: 'POST',
        body: { mode, note }
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'ErasureRequest' as const, id: 'LIST' }]
    }),
    getErasureReceipt: builder.query<ErasureReceipt, string>({
      query: id => ({
        url: `/v1/admin/compliance/erasure-requests/${encodeURIComponent(
          id
        )}/receipt`,
        method: 'GET'
      })
    }),
    executeErasureRequest: builder.mutation<
      {
        status: 'completed' | 'incomplete';
        purged: Record<string, PurgeResult>;
        progress: ErasureProducerProgress[];
      },
      // mode omitted: the backend uses the mode locked by the approvals.
      { id: string; mode?: string }
    >({
      query: ({ id, mode }) => ({
        url: `/v1/admin/compliance/erasure-requests/${encodeURIComponent(
          id
        )}/execute`,
        method: 'POST',
        body: mode ? { mode } : {}
      }),
      // An erasure deletes the subject's stored exports: refetch their list.
      invalidatesTags: (_r, e) =>
        e
          ? []
          : [
              { type: 'ErasureRequest' as const, id: 'LIST' },
              { type: 'DSRExport' as const, id: 'LIST' }
            ]
    }),
    rejectErasureRequest: builder.mutation<void, { id: string; note: string }>({
      query: ({ id, note }) => ({
        url: `/v1/admin/compliance/erasure-requests/${encodeURIComponent(
          id
        )}/reject`,
        method: 'POST',
        body: { note }
      }),
      invalidatesTags: [{ type: 'ErasureRequest' as const, id: 'LIST' }]
    }),
    closeErasureRequest: builder.mutation<
      ErasureRequest,
      { id: string; note: string }
    >({
      query: ({ id, note }) => ({
        url: `/v1/admin/compliance/erasure-requests/${encodeURIComponent(
          id
        )}/close`,
        method: 'POST',
        body: { note }
      }),
      invalidatesTags: [{ type: 'ErasureRequest' as const, id: 'LIST' }]
    }),

    listLegalHolds: builder.query<
      { items: LegalHold[] },
      ListLegalHoldsArgs | void
    >({
      query: args => {
        const sp = new URLSearchParams();
        if (args?.userUuid) sp.set('userUuid', args.userUuid);
        if (args?.includeReleased) sp.set('includeReleased', 'true');
        const qs = sp.toString();
        return {
          url: `/v1/admin/compliance/legal-holds${qs ? `?${qs}` : ''}`,
          method: 'GET'
        };
      },
      providesTags: [{ type: 'LegalHold' as const, id: 'LIST' }]
    }),
    placeLegalHold: builder.mutation<
      LegalHold,
      {
        userUuid: string;
        reason: string;
        caseRef?: string;
        reviewAt?: string;
        expiresAt?: string;
      }
    >({
      query: body => ({
        url: '/v1/admin/compliance/legal-holds',
        method: 'POST',
        body
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'LegalHold' as const, id: 'LIST' }]
    }),
    updateLegalHold: builder.mutation<LegalHold, UpdateLegalHoldArgs>({
      query: ({ id, ...body }) => ({
        url: `/v1/admin/compliance/legal-holds/${encodeURIComponent(id)}`,
        method: 'PATCH',
        body
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'LegalHold' as const, id: 'LIST' }]
    }),
    addLegalHoldNote: builder.mutation<LegalHold, { id: string; text: string }>(
      {
        query: ({ id, text }) => ({
          url: `/v1/admin/compliance/legal-holds/${encodeURIComponent(
            id
          )}/notes`,
          method: 'POST',
          body: { text }
        }),
        invalidatesTags: (_r, e) =>
          e ? [] : [{ type: 'LegalHold' as const, id: 'LIST' }]
      }
    ),
    releaseLegalHold: builder.mutation<
      void,
      { id: string; releaseReason: string }
    >({
      query: ({ id, releaseReason }) => ({
        url: `/v1/admin/compliance/legal-holds/${encodeURIComponent(id)}`,
        method: 'DELETE',
        body: { releaseReason }
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'LegalHold' as const, id: 'LIST' }]
    }),

    dsrPreview: builder.query<DSRPreview, string>({
      query: userUuid => ({
        url: `/v1/admin/compliance/dsr/preview?userUuid=${encodeURIComponent(
          userUuid
        )}`,
        method: 'GET'
      }),
      providesTags: [
        { type: 'LegalHold' as const, id: 'LIST' },
        { type: 'ErasureRequest' as const, id: 'LIST' }
      ]
    }),
    listDsrExports: builder.query<{ items: DSRExportRecord[] | null }, string>({
      query: userUuid => ({
        url: `/v1/admin/compliance/dsr/exports?userUuid=${encodeURIComponent(
          userUuid
        )}`,
        method: 'GET'
      }),
      providesTags: [{ type: 'DSRExport' as const, id: 'LIST' }]
    }),
    createDsrExport: builder.mutation<
      DSRExportRecord,
      { userUuid: string; format: DSRExportFormat; reason: string }
    >({
      query: body => ({
        url: '/v1/admin/compliance/dsr/exports',
        method: 'POST',
        body
      }),
      invalidatesTags: (_r, e) =>
        e ? [] : [{ type: 'DSRExport' as const, id: 'LIST' }]
    }),
    // The signed URL is single-purpose and short-lived: callers open it and
    // drop it, never store or log it.
    downloadDsrExport: builder.mutation<DSRExportDownload, string>({
      query: id => ({
        url: `/v1/admin/compliance/dsr/exports/${encodeURIComponent(
          id
        )}/download`,
        method: 'GET'
      })
    }),

    retentionPreview: builder.query<RetentionPreview, void>({
      query: () => ({
        url: '/v1/admin/compliance/retention/preview',
        method: 'GET'
      })
    }),

    // SOC2 evidence snapshot — recomputed server-side on each call (idempotent).
    // 404s when the compliance.soc2_enabled sub-feature is off.
    soc2Evidence: builder.query<SOC2Evidence, void>({
      query: () => ({
        url: '/v1/admin/compliance/soc2/evidence',
        method: 'GET'
      })
    }),

    // Policy engine: catalog, assignments and four-eyes change requests.
    listCompliancePolicies: builder.query<
      { items: CompliancePolicyView[] },
      void
    >({
      query: () => ({ url: '/v1/admin/compliance/policies', method: 'GET' }),
      providesTags: ['CompliancePolicy']
    }),
    getCompliancePolicy: builder.query<PolicyDetail, string>({
      query: id => ({
        url: `/v1/admin/compliance/policies/${encodeURIComponent(id)}`,
        method: 'GET'
      }),
      providesTags: ['CompliancePolicy', 'CompliancePolicyAssignment']
    }),
    listPolicyVersions: builder.query<{ items: PolicyVersion[] }, string>({
      query: id => ({
        url: `/v1/admin/compliance/policies/${encodeURIComponent(id)}/versions`,
        method: 'GET'
      }),
      providesTags: ['CompliancePolicy']
    }),
    getEffectivePolicy: builder.query<EffectivePolicy, string>({
      query: tenantId => ({
        url: `/v1/admin/compliance/policies/effective?tenantId=${encodeURIComponent(tenantId)}`,
        method: 'GET'
      }),
      providesTags: ['CompliancePolicy', 'CompliancePolicyAssignment']
    }),
    listRetentionClasses: builder.query<{ items: RetentionClassInfo[] }, void>({
      query: () => ({
        url: '/v1/admin/compliance/retention-classes',
        method: 'GET'
      })
    }),
    validatePolicy: builder.mutation<
      ValidationResult,
      { policyId?: string; policy: PolicyInput }
    >({
      query: body => ({
        url: '/v1/admin/compliance/policies/validate',
        method: 'POST',
        body
      })
    }),
    createPolicy: builder.mutation<
      WriteResponse,
      { policy: PolicyInput; reason: string; acknowledgeWarnings: boolean }
    >({
      query: body => ({
        url: '/v1/admin/compliance/policies',
        method: 'POST',
        body
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    updatePolicy: builder.mutation<
      WriteResponse,
      {
        id: string;
        expectedVersion: number;
        policy: PolicyInput;
        reason: string;
        acknowledgeWarnings: boolean;
      }
    >({
      query: ({ id, ...body }) => ({
        url: `/v1/admin/compliance/policies/${encodeURIComponent(id)}`,
        method: 'PUT',
        body
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    deletePolicy: builder.mutation<
      void,
      { id: string; expectedVersion: number; reason: string }
    >({
      query: ({ id, expectedVersion, reason }) => ({
        url: `/v1/admin/compliance/policies/${encodeURIComponent(id)}?expectedVersion=${expectedVersion}`,
        method: 'DELETE',
        body: { reason }
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    listPolicyAssignments: builder.query<
      { items: PolicyAssignmentView[] },
      void
    >({
      query: () => ({
        url: '/v1/admin/compliance/policy-assignments',
        method: 'GET'
      }),
      providesTags: ['CompliancePolicyAssignment']
    }),
    validateAssignment: builder.mutation<
      ValidationResult,
      { tenantId: string; policyId?: string }
    >({
      query: ({ tenantId, policyId }) => ({
        url: `/v1/admin/compliance/policy-assignments/${encodeURIComponent(tenantId)}/validate`,
        method: 'POST',
        body: { policyId }
      })
    }),
    assignPolicy: builder.mutation<
      WriteResponse,
      {
        tenantId: string;
        policyId: string;
        reason: string;
        acknowledgeWarnings: boolean;
      }
    >({
      query: ({ tenantId, ...body }) => ({
        url: `/v1/admin/compliance/policy-assignments/${encodeURIComponent(tenantId)}`,
        method: 'PUT',
        body
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    unassignPolicy: builder.mutation<
      WriteResponse,
      { tenantId: string; reason: string; acknowledgeWarnings: boolean }
    >({
      query: ({ tenantId, ...body }) => ({
        url: `/v1/admin/compliance/policy-assignments/${encodeURIComponent(tenantId)}`,
        method: 'DELETE',
        body
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    listChangeRequests: builder.query<
      { items: ChangeRequest[] },
      ChangeRequestFilter
    >({
      query: status => ({
        url:
          status === 'all'
            ? '/v1/admin/compliance/change-requests'
            : `/v1/admin/compliance/change-requests?status=${encodeURIComponent(status)}`,
        method: 'GET'
      }),
      providesTags: ['ComplianceChangeRequest']
    }),
    approveChangeRequest: builder.mutation<
      WriteResponse,
      { id: string; note: string }
    >({
      query: ({ id, note }) => ({
        url: `/v1/admin/compliance/change-requests/${encodeURIComponent(id)}/approve`,
        method: 'POST',
        body: { note }
      }),
      invalidatesTags: [...policyEngineTags]
    }),
    rejectChangeRequest: builder.mutation<
      ChangeRequest,
      { id: string; note: string }
    >({
      query: ({ id, note }) => ({
        url: `/v1/admin/compliance/change-requests/${encodeURIComponent(id)}/reject`,
        method: 'POST',
        body: { note }
      }),
      invalidatesTags: ['ComplianceChangeRequest']
    })
  })
});

export const {
  useListAuditEventsQuery,
  useListErasureRequestsQuery,
  useLazyListErasureRequestsQuery,
  useOpenErasureRequestMutation,
  useApproveErasureRequestMutation,
  useGetErasureReceiptQuery,
  useExecuteErasureRequestMutation,
  useRejectErasureRequestMutation,
  useCloseErasureRequestMutation,
  useListLegalHoldsQuery,
  usePlaceLegalHoldMutation,
  useUpdateLegalHoldMutation,
  useAddLegalHoldNoteMutation,
  useReleaseLegalHoldMutation,
  useDsrPreviewQuery,
  useListDsrExportsQuery,
  useCreateDsrExportMutation,
  useDownloadDsrExportMutation,
  useRetentionPreviewQuery,
  useSoc2EvidenceQuery,
  useListCompliancePoliciesQuery,
  useGetCompliancePolicyQuery,
  useListPolicyVersionsQuery,
  useGetEffectivePolicyQuery,
  useListRetentionClassesQuery,
  useValidatePolicyMutation,
  useCreatePolicyMutation,
  useUpdatePolicyMutation,
  useDeletePolicyMutation,
  useListPolicyAssignmentsQuery,
  useValidateAssignmentMutation,
  useAssignPolicyMutation,
  useUnassignPolicyMutation,
  useListChangeRequestsQuery,
  useApproveChangeRequestMutation,
  useRejectChangeRequestMutation
} = complianceApi;
