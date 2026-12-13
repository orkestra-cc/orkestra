// platform.cedar — system-role shortcuts.
//
// These policies grant broad permissions based on the user's platform-level
// system role (stored on User.system_role). They are the Cedar equivalent
// of the role-table shortcuts in authz/services/service.go: super_admin
// gets the wildcard, administrator inherits every registered action,
// developer is environment-gated.
//
// Every policy is annotated with @id so structured shadow-mode logs can
// report the matching policy id. Policy ids follow the scheme
//   <file>.<role_or_rule>.<variant>

// super_admin: wildcard. The canonical "god mode" role; no further checks.
@id("platform.super_admin.wildcard")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "super_admin"
};

// administrator: full access to every declared action. Tier scoping is
// enforced separately by tenant_scope.cedar forbid rules.
@id("platform.administrator.all")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "administrator"
};

// developer: full access in non-production environments (dev, staging).
// Environment is carried on the request Context so one deployed binary
// per environment can produce different developer privilege in a way that
// matches the existing role-seeder logic.
@id("platform.developer.nonprod")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "developer" &&
    context has env && context.env != "production"
};

// developer: production downgrade — read-only system actions only.
// Mirrors authz.Service.GetEffectivePermissions's developer-in-prod
// filter: keys ending in .read, .view, or .self are permitted; all
// other actions fall through to forbid.
@id("platform.developer.prod_readonly")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "developer" &&
    context has env && context.env == "production" &&
    context has action_suffix && (
        context.action_suffix == "read" ||
        context.action_suffix == "view" ||
        context.action_suffix == "self"
    )
};

// --- manager / operator / guest at GLOBAL scope (evaluator rule 2b) ---
//
// A platform system role conveys its SeedSystemRoles permission set only
// when no tenant is in scope (context.scope == "global": the platform user
// routes, RequireSystemPermission). Inside a tenant the same principal is
// an ordinary member and tenant_roles.cedar decides. Platform-reserved
// keys stay with the administrator/developer permits above. The engine
// stamps the key's System and PlatformRoleGrant flags as
// context.platform_reserved / context.platform_role_grant; the operator and
// guest permits read them, the manager permit still uses `action_module !=
// "system"` as the proxy, so the System:true keys it carries under other
// modules (auth.service_accounts.*, notification.template.manage,
// llm.*.admin) diverge there in shadow logs
// only, and none of them is enforced through Cedar.
//
// operator and guest leave out every platform-reserved key their module
// does not mark PlatformRoleGrant, as their seeded rows do: the engine
// stamps the key's flags as context.platform_reserved and
// context.platform_role_grant, so for these two roles the "system" module
// is no longer the only proxy.
//
// operator and guest do not read the platform user directory: user.read
// is excluded from their suffix permits below, as SeedSystemRoles leaves
// it off their rows (user.cedar names who does hold it). The manager does
// not run platform users at all: user.read, user.create and user.update
// are excluded from its permit, as from its seeded row.

// manager: read + create + update, no delete, no admin, no platform user
// management, no tenant administration (authz.*, tenant.*: they come from
// the tenant role inside a tenant, and the seeded row leaves them out) —
// global scope. The row also leaves out every platform-reserved key
// without PlatformRoleGrant; this permit does not read
// context.platform_reserved yet, so the ones outside the "system" module
// (auth.service_accounts.*, llm.*.admin, notification administration)
// still diverge here in shadow logs only, as the note above says.
@id("platform.manager.global_no_delete_no_admin")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "manager" &&
    context has scope && context.scope == "global" &&
    context has action_module && context.action_module != "system" &&
    context.action_module != "authz" && context.action_module != "tenant" &&
    action != Action::"user.read" &&
    action != Action::"user.create" &&
    action != Action::"user.update" &&
    context has action_suffix &&
    context.action_suffix != "delete" &&
    context.action_suffix != "admin"
};

// operator: read + self-service — global scope, without user.read.
@id("platform.operator.global_read_self")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "operator" &&
    context has scope && context.scope == "global" &&
    context has action_module && context.action_module != "system" &&
    !(context has platform_reserved && context.platform_reserved &&
      !(context has platform_role_grant && context.platform_role_grant)) &&
    action != Action::"user.read" &&
    context has action_suffix && (
        context.action_suffix == "read" ||
        context.action_suffix == "self"
    )
};

// operator: PIN sign-in. auth.pin_login has a
// neutral suffix, so SeedSystemRoles grants it to operator by name and
// this permit mirrors that grant literally. Global scope only: the
// permission is checked at sign-in, before any tenant is in play.
@id("platform.operator.global_pin_login")
permit (
    principal,
    action == Action::"auth.pin_login",
    resource
) when {
    principal has system_role && principal.system_role == "operator" &&
    context has scope && context.scope == "global"
};

// guest: read-only — global scope, without user.read.
@id("platform.guest.global_read_only")
permit (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "guest" &&
    context has scope && context.scope == "global" &&
    context has action_module && context.action_module != "system" &&
    !(context has platform_reserved && context.platform_reserved &&
      !(context has platform_role_grant && context.platform_role_grant)) &&
    action != Action::"user.read" &&
    context has action_suffix && context.action_suffix == "read"
};

// guest: read-only INSIDE a tenant, whatever tenant role it holds.
// Mirrors services.guestTenantKey: a person whose system role is guest
// keeps the .read/.view keys and what is about themselves (.self/.own),
// never a write and never the member list. A forbid, so it outweighs the
// tenant_roles permits (org_owner, org_admin, …). A service account is a
// guest by construction (ADR-0014) and writes through its bindings: the
// rule is about people, hence the user_kind exemption.
@id("platform.guest.tenant_read_only")
forbid (
    principal,
    action,
    resource
) when {
    principal has system_role && principal.system_role == "guest" &&
    context has scope && context.scope == "tenant" &&
    (action == Action::"tenant.member.read" ||
     !(context has action_suffix &&
       (context.action_suffix == "read" ||
        context.action_suffix == "view" ||
        context.action_suffix == "self" ||
        context.action_suffix == "own")))
} unless {
    principal has user_kind && principal.user_kind == "service"
};
