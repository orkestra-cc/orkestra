package module

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// HasTenantPurge lets a module declare what a hard purge of a tenant
// (tenant.PurgeTenant, never a soft delete) erases from its collections. After
// InitAll the registry turns every declaration into one hook registered
// through iface.TenantPurgeHooks, for every registered module, whether its
// Init succeeded or not: its data exists either way.
//
// Every collection the module declares in Collections() must appear in the
// spec, either in Delete or in Exempt with a reason; the server's guard test
// (cmd/server/tenant_purge_guard_test.go) fails otherwise, so a new
// collection cannot silently survive a purge.
type HasTenantPurge interface {
	TenantPurge() TenantPurgeSpec
}

// TenantPurgeOf returns the module's purge declaration, or the zero spec.
func TenantPurgeOf(m Module) TenantPurgeSpec {
	if c, ok := m.(HasTenantPurge); ok {
		return c.TenantPurge()
	}
	return TenantPurgeSpec{}
}

// PurgeTarget names a collection whose documents of the purged tenant are
// deleted: every document whose Field equals the tenant's UUID, and nothing
// else. Field is a plain top-level field name ("tenantId" for every row
// stamped through tenantrepo).
type PurgeTarget struct {
	Collection string
	Field      string
	// Unindexed, when set, says why no index the module declares carries
	// Field, as checked by hand against the model and its write path. The
	// server's guard test otherwise requires Field to be a key of one of the
	// collection's declared indexes: a misspelt field would make the purge
	// delete nothing, or skip a held owner, silently.
	Unindexed string
}

// TenantPurgeSpec is a module's purge declaration.
type TenantPurgeSpec struct {
	// Delete lists the collections whose rows of the tenant are deleted.
	Delete []PurgeTarget
	// Exempt maps every other declared collection to the reason the generic
	// delete leaves it alone: platform-wide or per-user data with no tenant
	// key, a register that is kept on purpose, or data another path erases
	// (named in the reason).
	Exempt map[string]string
	// LegalHoldOwners names, per collection, the field that holds the UUID
	// of a person who owns the row (a dotted path reaches into an array of
	// sub-documents). Before any delete, every owner of the tenant's rows
	// (matched on "tenantId") is checked against the legal-hold checker
	// (ServiceLegalHoldChecker): one held owner, a missing checker or a
	// checker error keeps every row of the module and fails the hook. A
	// tenant with no owned rows needs no checker.
	LegalHoldOwners []PurgeTarget
	// Precheck, when set, runs before any delete of this module, after the
	// legal-hold check; an error keeps every row of the module and is
	// returned by the hook (the tenant service audits it), so a later purge
	// of the same tenant retries.
	Precheck func(ctx context.Context, env PurgeEnv, tenantUUID string) error
}

// PurgeEnv is what a purge runs against.
type PurgeEnv struct {
	DB       *mongo.Database
	Services *ServiceRegistry
}

// ErrPurgeTenantRequired refuses a purge without a tenant id: an empty id
// would match every platform row whose tenant field is empty.
var ErrPurgeTenantRequired = errors.New("tenant purge: tenant id is required")

// tenantPurgeStepTimeout bounds each step of a module's purge — the precheck
// and every collection's delete — separately, so a large collection does not
// eat the time of the ones after it. The purge hooks run after the tenant row
// is committed as purged, on a context detached from the request, so a client
// that disconnects does not stop the erasure halfway.
const tenantPurgeStepTimeout = 2 * time.Minute

// PurgeTenantData deletes, in each spec.Delete collection, the documents whose
// target field equals tenantUUID. It refuses an empty id and an invalid target
// before touching anything, runs spec.Precheck first, and keeps going past a
// failed collection so one error does not leave the others behind; the
// errors are joined. Deleting what is already gone is a no-op, so a second
// run is safe.
func PurgeTenantData(ctx context.Context, env PurgeEnv, tenantUUID string, spec TenantPurgeSpec) error {
	if strings.TrimSpace(tenantUUID) == "" {
		return ErrPurgeTenantRequired
	}
	for _, t := range spec.Delete {
		if err := validatePurgeTarget(t); err != nil {
			return err
		}
	}
	for _, o := range spec.LegalHoldOwners {
		if err := validateOwnerTarget(o); err != nil {
			return err
		}
	}
	if len(spec.LegalHoldOwners) > 0 {
		hctx, cancel := context.WithTimeout(ctx, tenantPurgeStepTimeout)
		err := checkLegalHolds(hctx, env, tenantUUID, spec.LegalHoldOwners)
		cancel()
		if err != nil {
			return err
		}
	}
	if spec.Precheck != nil {
		pctx, cancel := context.WithTimeout(ctx, tenantPurgeStepTimeout)
		err := spec.Precheck(pctx, env, tenantUUID)
		cancel()
		if err != nil {
			return err
		}
	}
	if len(spec.Delete) == 0 {
		return nil
	}
	if env.DB == nil {
		return errors.New("tenant purge: no database")
	}
	var errs []error
	for _, t := range spec.Delete {
		// Equality on one named field with a non-empty string: it matches
		// the purged tenant's rows only.
		dctx, cancel := context.WithTimeout(ctx, tenantPurgeStepTimeout)
		//tenantscope:allow system: tenant purge deletes exactly the purged tenant's rows by its id
		_, err := env.DB.Collection(t.Collection).DeleteMany(dctx, bson.M{t.Field: tenantUUID})
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.Collection, err))
		}
	}
	return errors.Join(errs...)
}

// ValidatePurgeTarget reports whether t names a collection and a plain field.
func validatePurgeTarget(t PurgeTarget) error {
	if t.Collection == "" || t.Field == "" || strings.HasPrefix(t.Field, "$") || strings.ContainsAny(t.Field, ". \t") {
		return fmt.Errorf("tenant purge: invalid purge target %q/%q", t.Collection, t.Field)
	}
	return nil
}

// validateOwnerTarget reports whether o names a collection and a field path
// whose segments are plain names.
func validateOwnerTarget(o PurgeTarget) error {
	if o.Collection == "" || o.Field == "" {
		return fmt.Errorf("tenant purge: invalid legal hold owner %q/%q", o.Collection, o.Field)
	}
	for _, seg := range strings.Split(o.Field, ".") {
		if seg == "" || strings.HasPrefix(seg, "$") || strings.ContainsAny(seg, " \t") {
			return fmt.Errorf("tenant purge: invalid legal hold owner %q/%q", o.Collection, o.Field)
		}
	}
	return nil
}

// checkLegalHolds refuses the purge while an owner of the tenant's rows is
// under legal hold, or when that cannot be known. The error counts the held
// owners and never names them.
func checkLegalHolds(ctx context.Context, env PurgeEnv, tenantUUID string, owners []PurgeTarget) error {
	if env.DB == nil {
		return errors.New("tenant purge: no database for the legal hold check")
	}
	ids := map[string]bool{}
	for _, o := range owners {
		//tenantscope:allow system: tenant purge reads the owners of the purged tenant's rows only
		vals, err := env.DB.Collection(o.Collection).Distinct(ctx, o.Field, bson.M{"tenantId": tenantUUID})
		if err != nil {
			return fmt.Errorf("tenant purge: read the owners of the tenant's rows: %w", err)
		}
		for _, v := range vals {
			if s, ok := v.(string); ok && s != "" {
				ids[s] = true
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var checker iface.LegalHoldChecker
	if env.Services != nil {
		checker, _ = GetTyped[iface.LegalHoldChecker](env.Services, ServiceLegalHoldChecker)
	}
	if checker == nil {
		return errors.New("tenant purge: legal hold checker unavailable; the module's rows of the tenant are kept")
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	held := 0
	for _, id := range sorted {
		h, err := checker.IsHeld(ctx, id)
		if err != nil {
			return fmt.Errorf("tenant purge: legal hold state unknown, the module's rows of the tenant are kept: %w", err)
		}
		if h {
			held++
		}
	}
	if held > 0 {
		return fmt.Errorf("tenant purge: %d of %d owners under legal hold; the module's rows of the tenant are kept", held, len(sorted))
	}
	return nil
}

// RegisterTenantPurges registers one purge hook per module that declares
// something to delete or a precheck, and returns how many it registered. A
// hook's error names its module. A nil hooks registry (no tenant module)
// registers nothing and logs one warning.
func RegisterTenantPurges(hooks iface.TenantPurgeHooks, env PurgeEnv, mods []Module, logger *slog.Logger) int {
	if logger == nil {
		logger = slog.Default()
	}
	if hooks == nil {
		logger.Warn("tenant purge: no tenant purge hook registry; module data is not erased on purge")
		return 0
	}
	n := 0
	for _, m := range mods {
		spec := TenantPurgeOf(m)
		if len(spec.Delete) == 0 && spec.Precheck == nil && len(spec.LegalHoldOwners) == 0 {
			continue
		}
		name := m.Name()
		hooks.RegisterTenantPurgeHook(func(ctx context.Context, tenantUUID string) error {
			if err := PurgeTenantData(context.WithoutCancel(ctx), env, tenantUUID, spec); err != nil {
				return fmt.Errorf("module %s: %w", name, err)
			}
			return nil
		})
		n++
	}
	logger.Info("Registered tenant purge hooks", slog.Int("count", n))
	return n
}

// registerTenantPurges wires every registered module's declaration into the
// tenant service's purge hooks. Called once by InitAll.
func (r *ModuleRegistry) registerTenantPurges(deps *Dependencies) {
	hooks, _ := GetTyped[iface.TenantPurgeHooks](deps.Services, ServiceTenantService)
	RegisterTenantPurges(hooks, PurgeEnv{DB: deps.DB, Services: deps.Services}, r.modules, r.logger)
}
