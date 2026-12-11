package cedar

import "testing"

// A guest inside a tenant only reads, whatever tenant role it holds. Cedar
// mirrors the evaluator's guest filter with a forbid that outweighs every
// tenant-role permit, at tenant scope only, and not for a service account
// (principal.user_kind "service").
func TestGuestInTenantOnlyReads(t *testing.T) {
	e := newTestEngine(t, "production")
	tenant := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}
	guest := Principal{UserUUID: "u1", SystemRole: "guest", TenantRoles: []string{"org_owner"}}

	for _, action := range []string{"crm.contact.read", "forms.document.view", "user.self", "tenant.read"} {
		if d := e.IsAuthorized(guest, action, tenant); !d.Allowed {
			t.Errorf("guest + org_owner should read %s in a tenant: %+v", action, d)
		}
	}
	for _, action := range []string{"crm.contact.write", "tenant.delete", "tenant.plan.update", "tenant.member.read", "crm.mail.log"} {
		if d := e.IsAuthorized(guest, action, tenant); d.Allowed {
			t.Errorf("guest + org_owner must not be allowed %s in a tenant: %+v", action, d)
		}
	}

	// Not a guest: unchanged.
	op := Principal{UserUUID: "u2", SystemRole: "operator", TenantRoles: []string{"org_owner"}}
	if d := e.IsAuthorized(op, "crm.contact.write", tenant); !d.Allowed {
		t.Errorf("operator + org_owner must keep crm.contact.write: %+v", d)
	}
	// A service account is a guest by construction: unchanged.
	svc := Principal{UserUUID: "u3", SystemRole: "guest", UserKind: "service", TenantRoles: []string{"org_owner"}}
	if d := e.IsAuthorized(svc, "crm.contact.write", tenant); !d.Allowed {
		t.Errorf("a service account bound org_owner must keep crm.contact.write: %+v", d)
	}
	// Global scope: the guest permit there is unchanged.
	if d := e.IsAuthorized(Principal{UserUUID: "u1", SystemRole: "guest"}, "crm.contact.read", Resource{}); !d.Allowed {
		t.Errorf("guest at global scope should keep crm.contact.read: %+v", d)
	}
}
