import type { AuditEvent } from 'store/api/complianceApi';

// Reading the metadata of an audit row. Each emitter records its own shape;
// these helpers pull out what the trail's rows share: the subject of the
// write, values before and after, the code of a refusal, and the
// impersonation mark. Whatever else a row carries is shown as it is.

/** The user the write acted on, when the row names one. */
export const auditSubject = (e: AuditEvent): string | undefined => {
  const v = e.metadata?.userUUID;
  return typeof v === 'string' && v !== '' ? v : undefined;
};

/** The code of a refusal (metadata.code), when the row has one. */
export const auditCode = (e: AuditEvent): string | undefined => {
  const v = e.metadata?.code;
  return typeof v === 'string' && v !== '' ? v : undefined;
};

export const auditImpersonated = (e: AuditEvent): boolean =>
  e.metadata?.impersonated === true;

/** A long identifier shortened for a list cell (the detail shows it whole),
 * the way the Bindings tab shows a user: 8ed1d09f…bf26. */
export const shortId = (id: string): string =>
  id.length > 16 ? `${id.slice(0, 8)}…${id.slice(-4)}` : id;

/** A value before and after the write, under its label key. */
export interface AuditChange {
  labelKey: string;
  before?: unknown;
  after?: unknown;
}

// The before/after pairs the emitters record: [label, previous key, key].
const CHANGE_PAIRS: [string, string, string][] = [
  ['roles', 'previousRoles', 'roles'],
  ['owner', 'previousIsOwner', 'isOwner'],
  ['plan', 'previousPlan', 'plan'],
  ['name', 'previousName', 'name'],
  ['active', 'previousIsActive', 'isActive']
];

/** The keys the detail shows in their own place, not among the others. */
const SHOWN_KEYS = new Set([
  'userUUID',
  'code',
  'impersonated',
  'impersonatedTenantId',
  'permissionsAdded',
  'permissionsRemoved'
]);

/**
 * auditChanges lists the values the write changed. A pair is shown only
 * when the row carries the previous value: the row of a role created names
 * its roles once, which is not a change.
 */
export const auditChanges = (e: AuditEvent): AuditChange[] => {
  const md = e.metadata ?? {};
  return CHANGE_PAIRS.filter(([, prev]) => prev in md).map(
    ([labelKey, prev, cur]) => ({
      labelKey,
      before: md[prev],
      after: md[cur]
    })
  );
};

/** The metadata entries not shown elsewhere in the detail. */
export const auditOtherMetadata = (e: AuditEvent): [string, unknown][] => {
  const md = e.metadata ?? {};
  const paired = new Set(
    CHANGE_PAIRS.filter(([, prev]) => prev in md).flatMap(([, p, c]) => [p, c])
  );
  return Object.entries(md).filter(
    ([k]) => !SHOWN_KEYS.has(k) && !paired.has(k)
  );
};

/** A metadata value as text: lists joined, objects as JSON, a boolean
 * through yesNo when given (the detail passes its translated words). */
export const formatAuditValue = (
  v: unknown,
  yesNo?: (b: boolean) => string
): string => {
  if (v === undefined || v === null || v === '') return '—';
  if (typeof v === 'boolean' && yesNo) return yesNo(v);
  if (Array.isArray(v))
    return v.length ? v.map(x => formatAuditValue(x, yesNo)).join(', ') : '—';
  if (typeof v === 'object') return JSON.stringify(v);
  return String(v);
};
