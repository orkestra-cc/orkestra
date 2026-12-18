package errcode

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/module"
)

// goldenCodes is the wire-contract snapshot for every code declared in
// codes.go. Each entry maps the Go const name to the exact string the
// HTTP response carries. To add a code: declare it in codes.go AND add
// a row here in the same PR. To rename or remove a code: same, but the
// diff IS the wire-contract break — the SPA and any external clients
// must be coordinated.
//
// TestCodesMatchGoldenSnapshot fails if a const's value drifts;
// TestEveryConstSnapshotted fails if a new const is added without a
// matching row here (so a forgotten snapshot blocks the PR).
var goldenCodes = map[string]string{
	"NotificationSenderPatternInvalid":       "notification.sender_pattern_invalid",
	"NotificationSenderNoDefault":            "notification.sender_no_default",
	"NotificationSenderDuplicateDefault":     "notification.sender_duplicate_default",
	"NotificationSenderPatternConflict":      "notification.sender_pattern_conflict",
	"NotificationSenderUnknownDriver":        "notification.sender_unknown_driver",
	"NotificationSenderIncomplete":           "notification.sender_incomplete",
	"NotificationSenderNotFound":             "notification.sender_not_found",
	"NotificationSenderBadAllowedType":       "notification.sender_bad_allowed_type",
	"NotificationSendFailed":                 "notification.send_failed",
	"NotificationAddressSuppressed":          "notification.address_suppressed",
	"NotificationSuppressionUnavailable":     "notification.suppression_unavailable",
	"NotificationSenderDriverNoOneClick":     "notification.sender_driver_no_one_click",
	"NotificationPublicBaseURLMissing":       "notification.public_base_url_missing",
	"NotificationPushInvalidRequest":         "notification.push_invalid_request",
	"NotificationPushDeviceNotFound":         "notification.push_device_not_found",
	"NotificationPushSessionMissing":         "notification.push_session_missing",
	"NotificationPushUnavailable":            "notification.push_unavailable",
	"CompliancePolicyNotFound":               "compliance.policy_not_found",
	"ComplianceChangeRequestNotFound":        "compliance.change_request_not_found",
	"ComplianceTenantNotFound":               "compliance.tenant_not_found",
	"CompliancePolicyVersionConflict":        "compliance.policy_version_conflict",
	"CompliancePolicyPlatformProtected":      "compliance.policy_platform_protected",
	"CompliancePolicyInUse":                  "compliance.policy_in_use",
	"CompliancePolicyNameTaken":              "compliance.policy_name_taken",
	"ComplianceChangeRequestNotPending":      "compliance.change_request_not_pending",
	"ComplianceChangeRequestSelfApproval":    "compliance.change_request_self_approval",
	"CompliancePolicyInvalid":                "compliance.policy_invalid",
	"CompliancePolicyWarningsUnacknowledged": "compliance.policy_warnings_unacknowledged",
	"CompliancePolicyReasonRequired":         "compliance.policy_reason_required",
	"CompliancePolicyUnavailable":            "compliance.policy_unavailable",
	"CompliancePolicyPersistenceFailed":      "compliance.policy_persistence_failed",
	"ComplianceErasureRequestBusy":           "compliance.erasure_request_busy",
	"ComplianceErasureRequestStarted":        "compliance.erasure_request_started",
	"ComplianceErasureRequestNotClosable":    "compliance.erasure_request_not_closable",
	"ComplianceErasureCloseNoteRequired":     "compliance.erasure_close_note_required",
	"ComplianceLegalHoldActive":              "compliance.legal_hold_active",
	"ComplianceRetentionMinimumNotMet":       "compliance.retention_minimum_not_met",
	"ComplianceRetentionCheckUnavailable":    "compliance.retention_check_unavailable",
	"ComplianceErasureRequestExists":         "compliance.erasure_request_exists",
	"ComplianceErasureApprovalsMissing":      "compliance.erasure_approvals_missing",
	"ComplianceErasureSelfApproval":          "compliance.erasure_self_approval",
	"ComplianceErasureAlreadyApproved":       "compliance.erasure_already_approved",
	"ComplianceErasureModeMismatch":          "compliance.erasure_mode_mismatch",
	"ComplianceErasureReceiptUnavailable":    "compliance.erasure_receipt_unavailable",
	"ComplianceInvalidCursor":                "compliance.invalid_cursor",
	"ComplianceReasonRequired":               "compliance.reason_required",
	"ComplianceLegalHoldExpiryPast":          "compliance.legal_hold_expiry_past",
	"ComplianceExportStorageUnavailable":     "compliance.export_storage_unavailable",
	"ComplianceExportExpired":                "compliance.export_expired",
	"ComplianceExportErasureInProgress":      "compliance.export_erasure_in_progress",
	"ComplianceExportNotFound":               "compliance.export_not_found",
	"ComplianceSubjectNotFound":              "compliance.subject_not_found",
	"AuthEmailInUse":                         "auth.email_in_use",
	"AuthJWTNotConfigured":                   "auth.jwt_not_configured",
	"AuthUnavailable":                        "auth.unavailable",
	"AuthEmailNotVerified":                   "auth.email_not_verified",
	"AuthRegistrationDisabled":               "auth.registration_disabled",
	"AuthEmailDomainNotAllowed":              "auth.email_domain_not_allowed",
	"AuthLoginDisabled":                      "auth.login_disabled",
	"AuthCountryBlocked":                     "auth.country_blocked",
	"AuthPasswordConfirmUnavailable":         "auth.password_confirm_unavailable",
	"AuthPasswordAlreadySet":                 "auth.password_already_set",
	"AuthOAuthProviderDisabled":              "auth.oauth_provider_disabled",
	"AuthPolicyUnavailable":                  "auth.policy_unavailable",
	"AuthOAuthEmailUnverified":               "auth.oauth_email_unverified",
	"AuthPasswordLoginDisabled":              "auth.password_login_disabled",
	"AuthRecipientSuppressed":                "auth.recipient_suppressed",
	"AuthSuppressionUnavailable":             "auth.suppression_unavailable",
	"AuthLoginMethodLockout":                 "auth.login_method_lockout",
	"AuthTooManyAttempts":                    "auth.too_many_attempts",
	"AuthPINLoginDisabled":                   "auth.pin_login_disabled",
	"AuthPINInvalid":                         "auth.pin_invalid",
	"AuthPINTooWeak":                         "auth.pin_too_weak",
	"AuthPINUsernameRequired":                "auth.pin_username_required",
	"AuthPINUsernameNotUnique":               "auth.pin_username_not_unique",
	"AuthPINNotAllowed":                      "auth.pin_not_allowed",
	"AuthPINNotSet":                          "auth.pin_not_set",
	"AuthPINDeviceNotFound":                  "auth.pin_device_not_found",
	"AuthPINSessionForbidden":                "auth.pin_session_forbidden",
	"AuthInvalidCredentials":                 "auth.invalid_credentials",
	"AuthMFACodeInvalid":                     "auth.mfa_code_invalid",
	"AuthWebAuthnChallengeInvalid":           "auth.webauthn_challenge_invalid",
	"AuthWebAuthnAssertionFailed":            "auth.webauthn_assertion_failed",
	"AuthIPThresholdBelowAccount":            "auth.ip_threshold_below_account",
	"AuthOAuthStoreUnavailable":              "auth.oauth_store_unavailable",
	"AuthOAuthIdentityUnlinked":              "auth.oauth_identity_unlinked",
	"AuthOAuthIdentityConflict":              "auth.oauth_identity_conflict",
	"AuthOAuthProviderAlreadyLinked":         "auth.oauth_provider_already_linked",
	"AuthzPermissionUnknown":                 "authz.permission_unknown",
	"AuthzSystemPermissionForbidden":         "authz.system_permission_forbidden",
	"AuthzPlatformAdminRequired":             "authz.platform_admin_required",
	"AuthzCacheUnavailable":                  "authz.cache_unavailable",
	"AuthzBindingNotRevocable":               "authz.binding_not_revocable",
	"AuthzRoleNotChangeable":                 "authz.role_not_changeable",
	"AuthzTenantAdminGrantReserved":          "authz.tenant_admin_grant_reserved",
	"AuthzPlatformRoleNotGrantableInTenant":  "authz.platform_role_not_grantable_in_tenant",
	"AuthzTenantRoleNotGrantableGlobally":    "authz.tenant_role_not_grantable_globally",
	"TenantSlugAlreadyInUse":                 "tenant.slug_already_in_use",
	"TenantProvisioningLocked":               "tenant.provisioning_locked",
	"TenantInternalModeInvalid":              "tenant.internal_mode_invalid",
	"TenantSingleModeConflict":               "tenant.single_mode_conflict",
	"TenantDefaultReassignmentRequired":      "tenant.default_reassignment_required",
	"TenantPurgeIncomplete":                  "tenant.purge_incomplete",
	"TenantPrimaryOwnerProtected":            "tenant.primary_owner_protected",
	"TenantPrimaryOwnerRequired":             "tenant.primary_owner_required",
	"TenantMemberNotRemovable":               "tenant.member_not_removable",
	"TenantRoleInvalid":                      "tenant.role_invalid",
	"TenantInviteEmailMismatch":              "tenant.invite_email_mismatch",
	"TenantOwnerFlagRequiresOwnerRole":       "tenant.owner_flag_requires_owner_role",
	"TenantRoleNotGrantable":                 "tenant.role_not_grantable",
	"TenantInviteExpired":                    "tenant.invite_expired",
	"TenantInviteAlreadyAccepted":            "tenant.invite_already_accepted",
	"TenantNotMember":                        "tenant.not_member",
	"MarketingCardCodeCollision":             "marketing.card_code_collision",
	"MarketingCardInvalidTransition":         "marketing.card_invalid_transition",
	"RetrievalNotConfigured":                 "retrieval.not_configured",
	"RetrievalUnavailable":                   "retrieval.unavailable",
	"RetrievalCorpusNotFound":                "retrieval.corpus_not_found",
	"RetrievalCorpusRegistered":              "retrieval.corpus_registered",
	"RetrievalCorpusUnavailable":             "retrieval.corpus_unavailable",
	"RetrievalForbidden":                     "retrieval.forbidden",
	"RetrievalInvalidFilter":                 "retrieval.invalid_filter",
	"RetrievalInvalidRequest":                "retrieval.invalid_request",
	"RetrievalLocalityViolation":             "retrieval.locality_violation",
	"RetrievalVisibilityCheckFailed":         "retrieval.visibility_check_failed",
	"RetrievalInternal":                      "retrieval.internal",
	"NavigationOverrideUnknownParent":        "navigation.override_unknown_parent",
	"NavigationOverrideChildNotFound":        "navigation.override_child_not_found",
	"NavigationOverrideDuplicateChild":       "navigation.override_duplicate_child",
	"UserSelfDeleteForbidden":                "user.self_delete_forbidden",
	"UserLastAdminForbidden":                 "user.last_admin_forbidden",
	"UserRoleEscalationForbidden":            "user.role_escalation_forbidden",
	"UserTargetTierForbidden":                "user.target_tier_forbidden",
	"UserTargetChanged":                      "user.target_changed",
	"UserPreferencesModuleUnknown":           "user.preferences.module_unknown",
	"UserPreferencesInvalid":                 "user.preferences.invalid",
	"UserRoleLookupUnavailable":              "user.role_lookup_unavailable",
	"LoggingLogProviderUnavailable":          "logging.log_provider_unavailable",
	"LoggingLogPreviewInvalid":               "logging.log_preview_invalid",
	"LoggingLogProviderTimeout":              "logging.log_provider_timeout",
	"LoggingLogProviderFailed":               "logging.log_provider_failed",
	"LoggingMutationInvalid":                 "logging.mutation_invalid",
	"LoggingConfigConflict":                  "logging.config_conflict",
	"LoggingPersistenceFailed":               "logging.persistence_failed",
	"JobsNotFound":                           "jobs.not_found",
	"JobsRevisionConflict":                   "jobs.revision_conflict",
	"JobsAlreadyRunning":                     "jobs.already_running",
	"JobsAlreadyRequested":                   "jobs.already_requested",
	"JobsModuleStopped":                      "jobs.module_stopped",
	"JobsInvalidSchedule":                    "jobs.invalid_schedule",
	"JobsManualScheduleLocked":               "jobs.manual_schedule_locked",
	"JobsInvalidTimezone":                    "jobs.invalid_timezone",
	"JobsInvalidQuery":                       "jobs.invalid_query",
	"JobsPersistenceFailed":                  "jobs.persistence_failed",
	"LLMNotConfigured":                       "llm.not_configured",
	"LLMProviderUnavailable":                 "llm.provider_unavailable",
	"LLMNoEligibleModel":                     "llm.no_eligible_model",
	"LLMModelAccessDenied":                   "llm.model_access_denied",
	"LLMCapabilityMismatch":                  "llm.capability_mismatch",
	"LLMInvalidRequest":                      "llm.invalid_request",
	"LLMNotFound":                            "llm.not_found",
	"LLMNameInUse":                           "llm.name_in_use",
	"LLMCredentialInUse":                     "llm.credential_in_use",
	"LLMSecretKeyMissing":                    "llm.secret_key_missing",
	"LLMEndpointNotAllowed":                  "llm.endpoint_not_allowed",
	"LLMHostedDisabled":                      "llm.hosted_disabled",
	"LLMMockNotAllowed":                      "llm.mock_not_allowed",
	"LLMGrantNotMember":                      "llm.grant_not_member",
	"LLMBudgetExceeded":                      "llm.budget_exceeded",
	"LLMPlanQuotaExhausted":                  "llm.plan_quota_exhausted",
	"LLMUserAccountRequired":                 "llm.user_account_required",
	"LLMUserAccountReauthRequired":           "llm.user_account_reauth_required",
	"LLMPlanUsageDisabled":                   "llm.plan_usage_disabled",
	"LLMCredentialRejected":                  "llm.credential_rejected",
	"LLMRateLimited":                         "llm.rate_limited",
	"LLMPartialOutput":                       "llm.partial_output",
	"LLMRequestCanceled":                     "llm.request_canceled",
	"LLMSIWCConfigInvalid":                   "llm.siwc_config_invalid",
	"LLMSIWCDisabled":                        "llm.siwc_disabled",
	"LLMSIWCUnsupportedDeployment":           "llm.siwc_unsupported_deployment",
	"LLMSIWCCallbackInvalid":                 "llm.siwc_callback_invalid",
	"LLMSIWCStateInvalid":                    "llm.siwc_state_invalid",
	"LLMSIWCDenied":                          "llm.siwc_denied",
	"LLMSIWCExchangeFailed":                  "llm.siwc_exchange_failed",
	"LLMSIWCIDTokenInvalid":                  "llm.siwc_id_token_invalid",
	"SetupStatusUnavailable":                 "setup.status_unavailable",
	"SetupFinalizerStateUnavailable":         "setup.finalizer_state_unavailable",
	"SetupFinalizerBoundToAnotherAdmin":      "setup.finalizer_bound_to_another_admin",
	"SetupRecoveryRequiresSuperAdmin":        "setup.recovery_requires_super_admin",
	"SetupFinalizationAlreadyStarted":        "setup.finalization_already_started",
	"SetupAlreadyCompleted":                  "setup.already_completed",
	"SetupTenantNameRequired":                "setup.tenant_name_required",
	"SetupTenantSlugRequired":                "setup.tenant_slug_required",
}

// TestCodesMatchGoldenSnapshot asserts every snapshotted code resolves
// to its expected wire value. Uses go/ast to read codes.go so renames
// or value drift are caught even if the constant is not directly
// referenced from this test file.
func TestCodesMatchGoldenSnapshot(t *testing.T) {
	t.Parallel()

	got := parseCodeConsts(t)

	for name, want := range goldenCodes {
		actual, ok := got[name]
		if !ok {
			t.Errorf("snapshot lists %q but it is not declared in codes.go — remove from goldenCodes or restore the const", name)
			continue
		}
		if actual != want {
			t.Errorf("%s = %q, want %q (golden snapshot)", name, actual, want)
		}
	}
}

// TestEveryConstSnapshotted asserts every const declared in codes.go
// has a snapshot row. Forces a developer adding a code to also commit
// the wire value into the lock — otherwise the next renamer ships
// undetected.
func TestEveryConstSnapshotted(t *testing.T) {
	t.Parallel()

	got := parseCodeConsts(t)

	for name := range got {
		if _, ok := goldenCodes[name]; !ok {
			t.Errorf("const %s is declared in codes.go but not in goldenCodes — add %q: %q to the snapshot", name, name, got[name])
		}
	}
}

// parseCodeConsts walks codes.go and returns every top-level
// `const X = "..."` declaration as name → value. Source-locating is
// done via runtime.Caller so the test works regardless of the test
// runner's working directory.
func parseCodeConsts(t *testing.T) map[string]string {
	t.Helper()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed — cannot locate codes.go")
	}
	codesPath := filepath.Join(filepath.Dir(thisFile), "codes.go")

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, codesPath, nil, parser.AllErrors)
	if err != nil {
		t.Fatalf("parse %s: %v", codesPath, err)
	}

	out := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Values) == 0 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			for _, name := range vs.Names {
				if name.IsExported() {
					out[name.Name] = val
				}
			}
		}
	}
	return out
}

// TestNoCollisionWithSDKOwnedCodes: pkg/sdk/module owns
// module.config_revision_stale (it cannot import this package to share a
// constant), so the whole "module." namespace is reserved to the SDK. A
// constant here that reused it would give two different failures one wire
// identity.
func TestNoCollisionWithSDKOwnedCodes(t *testing.T) {
	for name, value := range goldenCodes {
		if value == module.CodeConfigRevisionStale || strings.HasPrefix(value, "module.") {
			t.Errorf("%s = %q collides with the SDK-owned module.* namespace", name, value)
		}
	}
}
