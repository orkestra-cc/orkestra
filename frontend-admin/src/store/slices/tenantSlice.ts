import { createSelector, createSlice, PayloadAction } from '@reduxjs/toolkit';
import type { RootState } from '../index';

/**
 * Membership entry returned by GET /v1/tenants. Mirrors the backend
 * memberDTO in tenant/handlers/handler.go.
 */
export interface Membership {
  tenantId: string;
  name: string;
  slug: string;
  plan: string;
  kind?: string;
  roles: string[];
  isOwner: boolean;
}

/**
 * Effective-permissions payload returned by
 * GET /v1/tenants/{tenantId}/authz/me.
 */
export interface EffectivePermissions {
  tenantId: string;
  permissions: string[];
  systemRole: string;
}

interface TenantState {
  memberships: Membership[];
  currentOrgId: string | null;
  /** Effective permissions in currentOrgId (union of all role bindings). */
  permissions: string[];
  /** Features enabled on the current org's plan. */
  features: string[];
  systemRole: string;
  /**
   * True once GET /v1/tenants has answered (or failed), so currentOrgId is
   * the org the user acts in — or null because there is none.
   */
  membershipsLoaded: boolean;
  /**
   * The org whose permissions `permissions` holds — set when its
   * GET .../authz/me answers or fails, cleared on a real org switch. With
   * membershipsLoaded it says whether a route guard can refuse a page yet
   * (selectTenantPermissionsResolved).
   */
  permissionsOrgId: string | null;
  loading: boolean;
  error: string | null;
  /**
   * Operator-admin impersonation target. When set, baseApi stamps this as
   * X-Tenant-ID instead of currentOrgId, plus the X-Impersonate-Tenant-ID
   * opt-in naming it; the backend impersonates only on that opt-in and only
   * for callers holding system.tenants.admin. Cleared on logout.
   */
  impersonatedTenantId: string | null;
  impersonatedTenantName: string | null;
}

const STORAGE_KEY = 'orkestra.currentOrgId';
const IMPERSONATION_STORAGE_KEY = 'orkestra.impersonatedTenant';

// currentOrgId starts null and is rehydrated from localStorage only after
// memberships load, validated against the fresh list. This prevents a stale
// localStorage value (e.g. after a backend DB wipe) from injecting
// X-Tenant-ID on requests before we know what tenants the user actually has.
// Rehydrate impersonation from sessionStorage only. Using sessionStorage
// (not localStorage) ensures a fresh tab never inherits an impersonation
// session — the admin must opt in explicitly each time.
const rehydrateImpersonation = (): {
  impersonatedTenantId: string | null;
  impersonatedTenantName: string | null;
} => {
  if (typeof window === 'undefined') {
    return { impersonatedTenantId: null, impersonatedTenantName: null };
  }
  try {
    const raw = window.sessionStorage.getItem(IMPERSONATION_STORAGE_KEY);
    if (!raw)
      return { impersonatedTenantId: null, impersonatedTenantName: null };
    const parsed = JSON.parse(raw) as {
      tenantId?: string;
      tenantName?: string;
    };
    return {
      impersonatedTenantId: parsed.tenantId || null,
      impersonatedTenantName: parsed.tenantName || null
    };
  } catch {
    return { impersonatedTenantId: null, impersonatedTenantName: null };
  }
};

/**
 * The user who chose the impersonation stored in sessionStorage, or null when
 * the record names none (written before the owner was kept, or absent).
 * sessionStorage survives a reload, and a reload is also how a tab picks up a
 * user who signed in in another tab: the sign-out cleanup keeps a rehydrated
 * impersonation only for the user who chose it.
 */
export const impersonationOwner = (): string | null => {
  if (typeof window === 'undefined') return null;
  try {
    const raw = window.sessionStorage.getItem(IMPERSONATION_STORAGE_KEY);
    if (!raw) return null;
    const userId = (JSON.parse(raw) as { userId?: unknown }).userId;
    return typeof userId === 'string' && userId ? userId : null;
  } catch {
    return null;
  }
};

/** Records who chose the impersonation stored in sessionStorage. */
export const markImpersonationOwner = (userId: string): void => {
  if (typeof window === 'undefined') return;
  try {
    const raw = window.sessionStorage.getItem(IMPERSONATION_STORAGE_KEY);
    if (!raw) return;
    const record = JSON.parse(raw) as Record<string, unknown>;
    window.sessionStorage.setItem(
      IMPERSONATION_STORAGE_KEY,
      JSON.stringify({ ...record, userId })
    );
  } catch {
    // An unreadable record is dropped by the next rehydration anyway.
  }
};

const initialState: TenantState = {
  memberships: [],
  currentOrgId: null,
  permissions: [],
  features: [],
  systemRole: '',
  membershipsLoaded: false,
  permissionsOrgId: null,
  loading: false,
  error: null,
  ...rehydrateImpersonation()
};

/**
 * The tenant the backend acts in for this console: the impersonated one
 * while an impersonation is on (baseApi sends it in X-Tenant-ID), otherwise
 * the user's own selection. Permissions, the org detail and the route
 * guards follow it — reading the home org during an impersonation showed
 * the home tenant's permissions and menu under the banner of another one.
 */
const effectiveOrgOf = (state: {
  impersonatedTenantId: string | null;
  currentOrgId: string | null;
}): string | null => state.impersonatedTenantId ?? state.currentOrgId;

const tenantSlice = createSlice({
  name: 'tenant',
  initialState,
  reducers: {
    setMemberships: (state, action: PayloadAction<Membership[]>) => {
      state.memberships = action.payload;
      state.membershipsLoaded = true;
      const previousOrgId = state.currentOrgId;
      // Pick a sensible default: stored selection if still valid, else first
      // owned org, else first membership. We re-read localStorage here (not
      // at slice init) so a stale id from a previous backend DB can't leak
      // through before memberships are known.
      const stored =
        typeof window !== 'undefined'
          ? window.localStorage.getItem(STORAGE_KEY)
          : null;
      const valid = action.payload.some(m => m.tenantId === stored);
      if (valid) {
        state.currentOrgId = stored;
      } else {
        const owned = action.payload.find(m => m.isOwner);
        state.currentOrgId =
          owned?.tenantId || action.payload[0]?.tenantId || null;
      }
      // The selection moved (e.g. the stored org left the list): the
      // permissions held belong to the previous org, as in setCurrentOrg.
      if (previousOrgId && previousOrgId !== state.currentOrgId) {
        state.permissions = [];
        state.features = [];
        state.permissionsOrgId = null;
      }
      if (state.currentOrgId && typeof window !== 'undefined') {
        window.localStorage.setItem(STORAGE_KEY, state.currentOrgId);
      } else if (typeof window !== 'undefined') {
        window.localStorage.removeItem(STORAGE_KEY);
      }
    },

    setCurrentOrg: (state, action: PayloadAction<string>) => {
      const exists = state.memberships.some(m => m.tenantId === action.payload);
      if (!exists) return;
      const changed = state.currentOrgId !== action.payload;
      state.currentOrgId = action.payload;
      if (typeof window !== 'undefined') {
        window.localStorage.setItem(STORAGE_KEY, action.payload);
      }
      // Permissions are scoped to the org, so clear them on a real switch.
      // Re-picking the current org (e.g. exiting impersonation via the
      // workspace list) keeps them — clearing would unmount every
      // hasPermission-gated surface until the authz/me refetch lands.
      if (changed) {
        state.permissions = [];
        state.features = [];
        state.permissionsOrgId = null;
      }
    },

    setEffectivePermissions: (
      state,
      action: PayloadAction<EffectivePermissions>
    ) => {
      if (action.payload.tenantId !== effectiveOrgOf(state)) return;
      state.permissions = action.payload.permissions;
      state.systemRole = action.payload.systemRole;
      state.permissionsOrgId = action.payload.tenantId;
      // Features come from the membership's plan — the memberships list
      // carries the plan name but not the feature set; we get features
      // from the org detail endpoint when needed. For now, leave it empty
      // and rely on RequireEntitlement at the backend.
    },

    /**
     * GET .../authz/me failed for the effective org (the impersonated one
     * during an impersonation). With no answer held yet the user holds
     * nothing there that we know of, and the guards may decide on that
     * rather than wait for an answer that is not coming. An answer already
     * held is kept: a failed refetch (a transient 5xx) says nothing about
     * what the user lost.
     */
    markPermissionsUnavailable: (state, action: PayloadAction<string>) => {
      if (action.payload !== effectiveOrgOf(state)) return;
      if (state.permissionsOrgId === action.payload) return;
      state.permissions = [];
      state.permissionsOrgId = action.payload;
    },

    /** GET /v1/tenants failed: decide with what is known (no org). */
    markMembershipsUnavailable: state => {
      state.membershipsLoaded = true;
    },

    setFeatures: (state, action: PayloadAction<string[]>) => {
      state.features = action.payload;
    },

    setLoading: (state, action: PayloadAction<boolean>) => {
      state.loading = action.payload;
    },

    setError: (state, action: PayloadAction<string | null>) => {
      state.error = action.payload;
    },

    resetTenantState: () => {
      if (typeof window !== 'undefined') {
        window.localStorage.removeItem(STORAGE_KEY);
        window.sessionStorage.removeItem(IMPERSONATION_STORAGE_KEY);
      }
      return {
        ...initialState,
        currentOrgId: null,
        impersonatedTenantId: null,
        impersonatedTenantName: null
      };
    },

    /**
     * Begin impersonating a tenant the user is NOT a member of. Gated
     * server-side by system.tenants.admin — the backend rejects the header
     * for everyone else. Stored in sessionStorage so it clears when the
     * tab closes.
     *
     * We intentionally do NOT clear permissions/features here. The caller
     * (NineDotMenu / ImpersonateButton) follows up with invalidateTags(...)
     * which triggers useGetEffectivePermissionsQuery to refetch against the
     * impersonated target; the resulting useEffect in useTenantBootstrap
     * overwrites this slice with the impersonated permissions. Clearing
     * eagerly would produce a render window where the caller's own gate
     * (hasPermission('system.tenants.admin')) returns false, hiding the
     * switcher mid-flow.
     */
    startImpersonation: (
      state,
      action: PayloadAction<{ tenantId: string; tenantName: string }>
    ) => {
      state.impersonatedTenantId = action.payload.tenantId;
      state.impersonatedTenantName = action.payload.tenantName;
      if (typeof window !== 'undefined') {
        window.sessionStorage.setItem(
          IMPERSONATION_STORAGE_KEY,
          JSON.stringify({
            tenantId: action.payload.tenantId,
            tenantName: action.payload.tenantName
          })
        );
      }
    },

    stopImpersonation: state => {
      state.impersonatedTenantId = null;
      state.impersonatedTenantName = null;
      // Leave permissions/features intact — see startImpersonation for why.
      // The refetch triggered by invalidateTags in the caller will overwrite
      // them with the admin's real-tenant permissions a moment later.
      if (typeof window !== 'undefined') {
        window.sessionStorage.removeItem(IMPERSONATION_STORAGE_KEY);
      }
    }
  }
});

export const {
  setMemberships,
  setCurrentOrg,
  setEffectivePermissions,
  markPermissionsUnavailable,
  markMembershipsUnavailable,
  setFeatures,
  setLoading,
  setError,
  resetTenantState,
  startImpersonation,
  stopImpersonation
} = tenantSlice.actions;

// --- Selectors ---

export const selectTenant = (state: RootState) => state.tenant;
export const selectMemberships = (state: RootState) => state.tenant.memberships;
export const selectCurrentOrgId = (state: RootState) =>
  state.tenant.currentOrgId;
/** See effectiveOrgOf: the impersonated tenant, else the current org. */
export const selectEffectiveOrgId = (state: RootState): string | null =>
  effectiveOrgOf(state.tenant);
export const selectCurrentMembership = (
  state: RootState
): Membership | null => {
  const id = state.tenant.currentOrgId;
  if (!id) return null;
  return state.tenant.memberships.find(m => m.tenantId === id) || null;
};
export const selectPermissions = (state: RootState) => state.tenant.permissions;
export const selectFeatures = (state: RootState) => state.tenant.features;
export const selectSystemRole = (state: RootState) => state.tenant.systemRole;
/**
 * True once the permissions of the org the user acts in are known: the
 * memberships have answered, and either there is no org or its
 * GET .../authz/me has answered (or failed). Until then a missing key means
 * "not loaded yet", not "not granted".
 */
export const selectTenantPermissionsResolved = (state: RootState): boolean => {
  const t = state.tenant;
  if (!t.membershipsLoaded) return false;
  const org = effectiveOrgOf(t);
  return org === null || t.permissionsOrgId === org;
};
export const selectImpersonation = createSelector(
  (state: RootState) => state.tenant.impersonatedTenantId,
  (state: RootState) => state.tenant.impersonatedTenantName,
  (tenantId, tenantName) => ({ tenantId, tenantName })
);
export const selectIsImpersonating = (state: RootState) =>
  !!state.tenant.impersonatedTenantId;

/** Returns true when the current user holds `permission` in the current org. */
export const selectHasPermission =
  (permission: string) =>
  (state: RootState): boolean => {
    const perms = state.tenant.permissions;
    if (perms.includes('*')) return true;
    return perms.includes(permission);
  };

/** Returns true when the current user has all of the listed permissions. */
export const selectHasAllPermissions =
  (required: string[]) =>
  (state: RootState): boolean => {
    const perms = state.tenant.permissions;
    if (perms.includes('*')) return true;
    return required.every(p => perms.includes(p));
  };

/** Returns true when the current user has any of the listed permissions. */
export const selectHasAnyPermission =
  (required: string[]) =>
  (state: RootState): boolean => {
    const perms = state.tenant.permissions;
    if (perms.includes('*')) return true;
    return required.some(p => perms.includes(p));
  };

/** Returns true when the current org's plan includes the given feature. */
export const selectHasFeature =
  (feature: string) =>
  (state: RootState): boolean => {
    const features = state.tenant.features;
    return features.includes('*') || features.includes(feature);
  };

export default tenantSlice.reducer;
