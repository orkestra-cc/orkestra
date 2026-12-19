package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"go.mongodb.org/mongo-driver/bson"
)

// UserDisplayResolver looks up the natural-person display name + email for a
// userUUID. Wired by the tenant module's Init from the registered
// ClientUserProvider so this services package stays free of a direct
// dependency on the user models. Returns ("", "", err) when the user is
// missing — callers map that to an empty fallback rather than a hard fail.
type UserDisplayResolver func(ctx context.Context, userUUID string) (fullName, email string, err error)

// SetUserDisplayResolver wires the post-init resolver used by
// EnsureTenantForUser (to seed the new tenant's Name) and by
// ResolveBillingParty (to render the FatturaPA CedentePrestatore party name
// for sole-proprietor tenants where IsCompany=false). Optional — when nil,
// EnsureTenantForUser falls back to a generic name and ResolveBillingParty
// returns whatever LegalName is on the tenant row.
func (s *Service) SetUserDisplayResolver(fn UserDisplayResolver) { s.userDisplay = fn }

// ErrItalianBillableMissingProfile signals that SetItalianBillable was asked
// to flip the toggle on without a FatturaPA profile carrying at least one
// routing handle. Mapped to 422 by the handler so the operator knows to fill
// the billing-identity form before retrying.
var ErrItalianBillableMissingProfile = errors.New("tenant: cannot enable Italian billable mode without a FatturaPA profile (CodiceDestinatario or PECDestinatario required)")

// SetItalianBillable toggles Tenant.IsItalianBillable. When enabling
// (on=true), the tenant must already carry a FatturaPA profile with at least
// one routing handle — otherwise SDI would have nowhere to deliver the
// invoice. Disabling is unconditional. The send-time path enforces the same
// invariant a second time so the toggle on its own is not load-bearing.
func (s *Service) SetItalianBillable(ctx context.Context, tenantUUID string, on bool) error {
	if strings.TrimSpace(tenantUUID) == "" {
		return errors.New("tenant: SetItalianBillable requires tenantUUID")
	}
	t, err := s.repo.GetTenantByUUID(ctx, tenantUUID)
	if err != nil {
		return err
	}
	if on && !t.FatturaPA.HasRouting() {
		return ErrItalianBillableMissingProfile
	}
	if err := s.repo.UpdateTenant(ctx, tenantUUID, bson.M{"isItalianBillable": on}); err != nil {
		return err
	}
	s.emitAudit(ctx, iface.AuditEvent{
		TenantID:     tenantUUID,
		TenantKind:   string(t.Kind),
		Action:       "tenant.billing.italian_billable_changed",
		ResourceType: "tenant",
		ResourceID:   tenantUUID,
		Metadata:     map[string]any{"isItalianBillable": on},
	})
	return nil
}

// SetBillingIdentityInput is the cross-module write payload for the
// admin-only PATCH /v1/admin/clients/{tenantUUID}/billing-identity. All
// fields are optional pointers; nil means "leave the existing value".
// FatturaPA is wholesale-replaced when non-nil so callers don't have to
// merge sub-document fields field-by-field.
type SetBillingIdentityInput struct {
	IsCompany      *bool
	LegalName      *string
	VATNumber      *string
	FiscalCode     *string
	BillingAddress *models.TenantAddress
	FatturaPA      *models.FatturaPAProfile
}

// SetBillingIdentity persists the billing-identity sub-document of a tenant.
// Used by the operator-admin form on /admin/clients/:tenantUUID. Intentionally
// does NOT toggle IsItalianBillable — that flip lives behind its own
// validating endpoint so the UI affordance and the data model stay aligned.
func (s *Service) SetBillingIdentity(ctx context.Context, tenantUUID string, in SetBillingIdentityInput) error {
	if strings.TrimSpace(tenantUUID) == "" {
		return errors.New("tenant: SetBillingIdentity requires tenantUUID")
	}
	if _, err := s.repo.GetTenantByUUID(ctx, tenantUUID); err != nil {
		return err
	}
	update := bson.M{}
	if in.IsCompany != nil {
		update["isCompany"] = *in.IsCompany
	}
	if in.LegalName != nil {
		update["legalName"] = strings.TrimSpace(*in.LegalName)
	}
	if in.VATNumber != nil {
		update["vatNumber"] = strings.TrimSpace(*in.VATNumber)
	}
	if in.FiscalCode != nil {
		update["fiscalCode"] = strings.TrimSpace(*in.FiscalCode)
	}
	if in.BillingAddress != nil {
		update["billingAddress"] = *in.BillingAddress
	}
	if in.FatturaPA != nil {
		update["fatturaPA"] = *in.FatturaPA
	}
	if len(update) == 0 {
		return nil
	}
	return s.repo.UpdateTenant(ctx, tenantUUID, update)
}

// ResolveBillingParty walks up Tenant.ParentTenantUUID until it finds a
// tenant whose IsItalianBillable=true AND FatturaPA carries a routing handle.
// Subscriptions stay attached to the consuming workspace; invoicing rolls up
// to the legal entity. Returns iface.ErrBillingPartyNotConfigured when the
// chain bottoms out with no match.
//
// For sole-proprietor tenants (IsCompany=false) the LegalName on the
// returned BillingParty falls back to the owner User's FullName via the
// wired UserDisplayResolver. When the resolver is nil (tests, dev path),
// LegalName is whatever the tenant row carries — usually empty for
// natural persons, which the billing send path will reject downstream.
//
// Cycle protection: the loop breaks after walking 32 ancestors. The closure
// table guarantees an acyclic hierarchy, so this is a defense-in-depth
// guard against a future bug introducing a cycle.
func (s *Service) ResolveBillingParty(ctx context.Context, tenantUUID string) (*iface.BillingParty, error) {
	if strings.TrimSpace(tenantUUID) == "" {
		return nil, errors.New("tenant: ResolveBillingParty requires tenantUUID")
	}
	t, err := walkBillingChain(tenantUUID, func(uuid string) (*models.Tenant, error) {
		return s.repo.GetTenantByUUID(ctx, uuid)
	})
	if err != nil {
		return nil, err
	}
	return s.buildBillingParty(ctx, t), nil
}

// walkBillingChain is the parent-walk core of ResolveBillingParty, factored
// out so unit tests can inject a tenant-by-UUID fetcher without touching
// Mongo. Returns the first tenant in the chain that satisfies the
// "billable" predicate (IsItalianBillable=true AND FatturaPA has a routing
// handle), or iface.ErrBillingPartyNotConfigured when the chain bottoms
// out. A repository.ErrNotFound encountered after the first hop is
// translated to ErrBillingPartyNotConfigured — a missing parent means the
// chain is broken, not that a different error happened.
func walkBillingChain(startUUID string, fetch func(uuid string) (*models.Tenant, error)) (*models.Tenant, error) {
	current := startUUID
	for hops := 0; hops < 32; hops++ {
		t, err := fetch(current)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) && hops > 0 {
				return nil, iface.ErrBillingPartyNotConfigured
			}
			return nil, err
		}
		if t.IsItalianBillable && t.FatturaPA.HasRouting() {
			return t, nil
		}
		if t.ParentTenantUUID == nil || strings.TrimSpace(*t.ParentTenantUUID) == "" {
			return nil, iface.ErrBillingPartyNotConfigured
		}
		current = *t.ParentTenantUUID
	}
	return nil, fmt.Errorf("tenant: ResolveBillingParty exceeded 32 ancestor hops starting at %s", startUUID)
}

// buildBillingParty produces the snapshot DTO. For natural-person tenants
// (IsCompany=false) it asks the wired user-display resolver for the owner's
// FullName when LegalName is empty.
func (s *Service) buildBillingParty(ctx context.Context, t *models.Tenant) *iface.BillingParty {
	bp := &iface.BillingParty{
		TenantUUID: t.UUID,
		LegalName:  t.LegalName,
		IsCompany:  t.IsCompany,
		VATNumber:  t.VATNumber,
		FiscalCode: t.FiscalCode,
		Country:    t.BillingAddress.Country,
		Email:      t.PrimaryContact.Email,
		Address: iface.BillingAddress{
			Line1:      t.BillingAddress.Line1,
			Line2:      t.BillingAddress.Line2,
			City:       t.BillingAddress.City,
			Province:   t.BillingAddress.Province,
			PostalCode: t.BillingAddress.PostalCode,
			Country:    t.BillingAddress.Country,
		},
	}
	if t.FatturaPA != nil {
		bp.FatturaPA = iface.FatturaPAProfile{
			CodiceDestinatario: t.FatturaPA.CodiceDestinatario,
			PECDestinatario:    t.FatturaPA.PECDestinatario,
			IsPA:               t.FatturaPA.IsPA,
			CodiceUfficio:      t.FatturaPA.CodiceUfficio,
			RiferimentoAmm:     t.FatturaPA.RiferimentoAmm,
			ConvenzioneNumero:  t.FatturaPA.ConvenzioneNumero,
		}
	}
	if !t.IsCompany && bp.LegalName == "" && s.userDisplay != nil && t.OwnerUserUUID != "" {
		if name, email, err := s.userDisplay(ctx, t.OwnerUserUUID); err == nil {
			if name != "" {
				bp.LegalName = name
			}
			if bp.Email == "" && email != "" {
				bp.Email = email
			}
		}
	}
	return bp
}

// EnsureTenantForUser is the lazy-provisioning seam introduced by Phase 1 of
// the Unified Client Aggregate refactor. It returns the user's existing
// personal tenant — uniquely identified by
// (Kind=external, IsCompany=false, SignupChannel=self_serve, OwnerUserUUID=userUUID)
// — or creates one when none exists. The new tenant's Name is the User's
// FullName via the wired UserDisplayResolver; when no resolver is wired or
// the user lookup fails, the name falls back to "Personal Workspace".
//
// Returned shape is iface.Tenant (the cross-module DTO) so the method
// satisfies iface.TenantProvider. Callers that need the concrete model
// re-fetch via GetTenantModel.
//
// Idempotent at the service level: a second call for the same user returns
// the existing tenant. Two concurrent calls may both pass the lookup and
// both attempt to create — the slug-uniqueness index breaks the tie, and the
// loser waits for the winner to finish provisioning (awaitPersonalTenant)
// and returns its row, or moves to the next slug if the winner rolled back.
func (s *Service) EnsureTenantForUser(ctx context.Context, userUUID string) (*iface.Tenant, error) {
	t, err := s.ensureTenantForUserModel(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	return tenantToIface(t), nil
}

// ensureTenantForUserModel is the concrete-model variant of
// EnsureTenantForUser. Kept unexported because callers that need the model
// can use GetTenantModel after EnsureTenantForUser; this helper exists
// solely to keep the main path uncluttered.
func (s *Service) ensureTenantForUserModel(ctx context.Context, userUUID string) (*models.Tenant, error) {
	if strings.TrimSpace(userUUID) == "" {
		return nil, errors.New("tenant: EnsureTenantForUser requires userUUID")
	}
	if existing, err := s.findPersonalTenant(ctx, userUUID); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}

	// Respect the external provisioning policy. When external tenants are not
	// freely creatable (manual mode), lazy-provisioning must not silently mint
	// a personal tenant — an admin assigns/creates the tenant instead. Existing
	// personal tenants still resolve above; only first-time creation is gated.
	if s.ProvisioningMode(ctx, models.TenantKindExternal) != models.ProvisioningModeOpen {
		return nil, ErrProvisioningLocked
	}

	name, _ := s.resolveUserDisplay(ctx, userUUID)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Personal Workspace"
	}
	// Personal-tenant names collide constantly (every "Mario Rossi"
	// produces the same slug), so a taken slug is retried with a suffix
	// (personalTenantSlug) instead of surfacing the slug error to the caller.
	base := slugify(name)
	var t *models.Tenant
	collisions := 0
	// Slugs the user's earlier rolled-back provisionings left behind, read a
	// page at a time as the walk reaches it, are skipped without an insert.
	// Every call of the user reads the same ones (a rollback landing between
	// two reads is met by the insert below and skipped there), so the calls
	// still meet on the same next free slug.
	deadSlugs := map[string]bool{}
	readUpTo := 0
	var lastErr error
	for attempt := 0; ; attempt++ {
		if attempt >= personalSlugSequence {
			if lastErr == nil {
				lastErr = fmt.Errorf("%w: no free personal slug for this user", ErrSlugAlreadyInUse)
			}
			return nil, lastErr
		}
		if attempt == readUpTo {
			page := make([]string, 0, personalSlugPage)
			for i := attempt; i < attempt+personalSlugPage && i < personalSlugSequence; i++ {
				page = append(page, personalTenantSlug(base, userUUID, i))
			}
			held, readErr := s.repo.SlugsHeldByDeletedTenants(ctx, page)
			if readErr != nil {
				return nil, readErr
			}
			for slug := range held {
				deadSlugs[slug] = true
			}
			readUpTo = attempt + len(page)
		}
		slug := personalTenantSlug(base, userUUID, attempt)
		if deadSlugs[slug] {
			continue
		}
		var err error
		// Inserted as self_serve, so a concurrent call of the same user
		// that loses the slug race recognises the row below.
		t, err = s.provisionTenant(ctx, userUUID, uuid.Must(uuid.NewV7()).String(), models.CreateTenantInput{
			Name: name,
			Slug: slug,
			Kind: models.TenantKindExternal,
		}, models.SignupChannelSelfServe)
		if err == nil {
			break
		}
		// Concurrent caller may have raced past us; re-read the predicate.
		if existing, lookupErr := s.findPersonalTenant(ctx, userUUID); lookupErr == nil && existing != nil {
			return existing, nil
		}
		if !errors.Is(err, ErrSlugAlreadyInUse) {
			return nil, err
		}
		lastErr = err
		holder, holderErr := s.repo.GetTenantBySlug(ctx, slug)
		if holderErr != nil && !errors.Is(holderErr, repository.ErrNotFound) {
			// Unknown holder: moving on could create a second tenant.
			return nil, holderErr
		}
		switch {
		case holder == nil:
			// No live row holds the slug: a provisioning that rolled back
			// soft-deleted its row, and the unique index keeps the slug.
			// Every call of this user meets the same ones in the same
			// order, so they are skipped together and not counted as
			// collisions.
		case isOwnPersonalRow(holder, userUUID) && time.Since(holder.CreatedAt) < personalTenantAbandonedAfter:
			// The predicate above misses a winner still being provisioned
			// (its isCompany=false is written last, below). Its slug is the
			// one this call asked for, because a user's slugs are
			// deterministic: wait for it to finish rather than move on and
			// create a second personal tenant — or return a row its own
			// rollback may still soft-delete.
			winner, done, waitErr := s.awaitPersonalTenant(ctx, slug, userUUID)
			if waitErr != nil {
				// A read failed, or ctx ended: say so, not the slug conflict.
				return nil, waitErr
			}
			if !done {
				return nil, err
			}
			if winner != nil {
				return winner, nil
			}
			// Rolled back: its slug stays taken, like the case above.
		default:
			// Another customer's slug, or an older own row the predicate does
			// not match, left half-made by an attempt that failed after the
			// insert without rolling back: nobody is finishing it, so its
			// slug is skipped like any other.
			collisions++
			if collisions >= personalSlugCollisions {
				return nil, err
			}
		}
	}
	// isCompany is omitempty on the model, so the insert leaves it out and
	// the personal-tenant predicate (isCompany: false) would not match.
	// Write both fields explicitly so it matches on subsequent
	// EnsureTenantForUser calls.
	if err := s.repo.UpdateTenant(ctx, t.UUID, bson.M{
		"signupChannel": models.SignupChannelSelfServe,
		"isCompany":     false,
	}); err != nil {
		return nil, err
	}
	t.SignupChannel = models.SignupChannelSelfServe
	t.IsCompany = false
	return t, nil
}

// personalSlugSequence is how far a user's slug sequence goes, read
// personalSlugPage slugs per query; personalSlugCollisions is how many of
// its slugs may be held by a live row (another customer's, or an own row
// left half-made) before a call gives up. The rest of the sequence is used
// up by provisionings that rolled back: the soft-deleted row keeps its slug
// in the unique index, one per failed call — and a client retrying through
// a KMS or authz outage makes many. Those slugs cost no insert, only a read
// per page, so a user is out of slugs only after about a thousand failed
// provisionings.
const (
	personalSlugSequence   = 1024
	personalSlugPage       = 64
	personalSlugCollisions = 8
)

// personalTenantSlug is the slug the attempt-th try at creating userUUID's
// personal tenant asks for: the plain name first, then the name with a
// suffix hashed from (userUUID, attempt). A name with nothing to slugify
// becomes "personal-<suffix>".
//
// The suffix is not the user's UUID prefix: the leading characters of a
// UUIDv7 are its timestamp, shared by every user created in the same ~65
// seconds, and that fallback made the third same-name customer of the
// window fail with a 500. It is not random either, at any attempt: two
// concurrent calls for the same user must ask for the same slugs, so the
// unique slug index lets one win and the other wait for the winner's row,
// instead of both creating a tenant. Random suffixes past the fifth attempt
// did exactly that once earlier rollbacks had used up the first five slugs.
func personalTenantSlug(base, userUUID string, attempt int) string {
	if attempt == 0 && base != "" {
		return base
	}
	if base == "" {
		base = "personal"
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", userUUID, attempt)))
	return base + "-" + hex.EncodeToString(sum[:4])
}

// isOwnPersonalRow reports whether t was inserted as userUUID's personal
// tenant by an EnsureTenantForUser of the same user (self_serve), whether
// or not its provisioning has finished.
func isOwnPersonalRow(t *models.Tenant, userUUID string) bool {
	return t.OwnerUserUUID == userUUID && t.Kind == models.TenantKindExternal &&
		t.SignupChannel == models.SignupChannelSelfServe && !t.IsCompany
}

// personalTenantAbandonedAfter is how old an own half-made row must be to
// be taken as abandoned rather than still being provisioned: provisioning
// takes well under personalTenantWait.
const personalTenantAbandonedAfter = time.Minute

// personalTenantWait bounds how long a call that lost the slug race waits
// for the winner to finish provisioning (KMS key, closure row, membership,
// owner binding).
const personalTenantWait = 5 * time.Second

// awaitPersonalTenant waits for the concurrent call holding slug to finish.
// done=true with the tenant once the personal-tenant predicate matches, or
// with nil when the winner rolled back (no live row holds the slug any
// more); done=false when the wait ran out. A read that fails, or ctx
// ending, returns that error at once: it must not read as a slug conflict
// at the end of the wait.
func (s *Service) awaitPersonalTenant(ctx context.Context, slug, userUUID string) (*models.Tenant, bool, error) {
	deadline := time.Now().Add(personalTenantWait)
	for {
		t, err := s.findPersonalTenant(ctx, userUUID)
		if err != nil {
			return nil, false, err
		}
		if t != nil {
			return t, true, nil
		}
		_, err = s.repo.GetTenantBySlug(ctx, slug)
		if errors.Is(err, repository.ErrNotFound) {
			return nil, true, nil
		}
		if err != nil {
			return nil, false, err
		}
		if time.Now().After(deadline) {
			return nil, false, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// findPersonalTenant returns the tenant matching the canonical personal-tenant
// predicate, or (nil, nil) when none exists. Wraps the repository's
// FindPersonalTenant so callers can branch on "no row" without importing
// the repository's ErrNotFound sentinel.
func (s *Service) findPersonalTenant(ctx context.Context, userUUID string) (*models.Tenant, error) {
	t, err := s.repo.FindPersonalTenant(ctx, userUUID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return t, nil
}

// resolveUserDisplay calls the wired resolver, returning empty strings when
// the resolver is absent or errors. EnsureTenantForUser tolerates either.
func (s *Service) resolveUserDisplay(ctx context.Context, userUUID string) (fullName, email string) {
	if s.userDisplay == nil {
		return "", ""
	}
	name, addr, err := s.userDisplay(ctx, userUUID)
	if err != nil {
		return "", ""
	}
	return name, addr
}
