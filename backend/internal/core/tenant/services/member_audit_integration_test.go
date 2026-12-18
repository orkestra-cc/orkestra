package services

// Every membership write that succeeds leaves one row in the compliance
// audit trail, on the model of tenant.member.attached: the tenant, the
// actor's UUID, the membership (or invite) as resource, and what changed.
// Before this only AttachMember and AcceptInvite emitted: removing a member,
// changing a member's role, creating or revoking an invite left nothing.
// Emitted from the service, so the tenant routes, the /v1/admin/tenants
// routes and any in-process caller all leave the row.

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

func memberAuditFixture(t *testing.T) (*Service, *recordingAuditSink, *models.Tenant, context.Context) {
	t.Helper()
	db, cleanup := newDefaultsTestDB(t)
	t.Cleanup(cleanup)
	repo := repository.New(db)
	svc := New(repo)
	sink := &recordingAuditSink{}
	svc.SetAuditSink(sink)
	tn := seedDefaultsTenant(t, repo, nil)
	ctx := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-actor")
	return svc, sink, tn, ctx
}

func onlyEvent(t *testing.T, sink *recordingAuditSink, action string) iface.AuditEvent {
	t.Helper()
	var found []iface.AuditEvent
	for _, e := range sink.all() {
		if e.Action == action {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s events = %d (all: %+v), want exactly 1", action, len(found), sink.all())
	}
	return found[0]
}

func assertMemberAuditHead(t *testing.T, e iface.AuditEvent, tenantUUID, outcome, resourceType, resourceID string) {
	t.Helper()
	if e.TenantID != tenantUUID || e.ActorUserID != "u-actor" || e.ActorType != "user" ||
		e.Outcome != outcome || e.ResourceType != resourceType || e.ResourceID != resourceID {
		t.Fatalf("event = %+v\nwant tenant=%s actor=u-actor outcome=%q resource=%s/%s", e, tenantUUID, outcome, resourceType, resourceID)
	}
	if e.ActorEmail != "" {
		t.Fatalf("ActorEmail = %q: these tests carry no request e-mail", e.ActorEmail)
	}
}

func TestMemberAudit_RemoveMember(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	m, err := svc.AttachMember(ctx, tn.UUID, "u-target", "org_owner", true)
	if err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	if err := svc.RemoveMember(ctx, tn.UUID, "u-target"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.removed")
	assertMemberAuditHead(t, e, tn.UUID, "", "tenant_membership", m.UUID)
	want := map[string]any{"userUUID": "u-target", "roles": []string{"org_owner"}, "isOwner": true}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// Removing somebody who is not a member deletes nothing (204 as before) and
// writes no row.
func TestMemberAudit_RemoveNonMemberWritesNothing(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	if err := svc.RemoveMember(ctx, tn.UUID, "u-nobody"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("events = %+v, want none", got)
	}
}

func TestMemberAudit_SetMemberRoles(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	m, err := svc.AttachMember(ctx, tn.UUID, "u-target", "org_owner", true)
	if err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	if err := svc.SetMemberRoles(ctx, tn.UUID, "u-target", []string{"org_admin"}); err != nil {
		t.Fatalf("SetMemberRoles: %v", err)
	}
	e := onlyEvent(t, sink, "tenant.member.role_changed")
	assertMemberAuditHead(t, e, tn.UUID, "", "tenant_membership", m.UUID)
	want := map[string]any{
		"userUUID":        "u-target",
		"previousRoles":   []string{"org_owner"},
		"roles":           []string{"org_admin"},
		"previousIsOwner": true,
		"isOwner":         false,
	}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestMemberAudit_CreateAndRevokeInvite(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	inv, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: []string{"org_member"}})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.invited")
	assertMemberAuditHead(t, e, tn.UUID, "", "tenant_invite", inv.UUID)
	want := map[string]any{"role": "org_member", "invitedBy": "u-actor"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("invited metadata = %#v, want %#v (no invitee e-mail)", e.Metadata, want)
	}

	if err := svc.RevokeInvite(ctx, tn.UUID, inv.UUID); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	e = onlyEvent(t, sink, "tenant.membership.invite_revoked")
	assertMemberAuditHead(t, e, tn.UUID, "", "tenant_invite", inv.UUID)
}

func TestMemberAudit_RevokeMissingInviteWritesNothing(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	if err := svc.RevokeInvite(ctx, tn.UUID, "inv-missing"); err == nil {
		t.Fatal("RevokeInvite of a missing invite succeeded")
	}
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("events = %+v, want none", got)
	}
}

// The member route decides two refusals (primary owner, cascade read
// backwards) before reaching the service; it records them through the
// service with the existing denied-event convention.
func TestMemberAudit_RemovalDenied(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	svc.AuditMemberRemovalDenied(ctx, tn.UUID, "u-target", errcode.TenantMemberNotRemovable)
	e := onlyEvent(t, sink, "tenant.membership.removed")
	assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_membership", "")
	want := map[string]any{"userUUID": "u-target", "code": errcode.TenantMemberNotRemovable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// The member route refuses archiving an internal tenant or changing its
// plan to anyone but the primary owner or a platform tenant
// administrator, and records the refusal with the same convention.
func TestMemberAudit_LifecycleDenied(t *testing.T) {
	for _, action := range []string{AuditActionTenantDeleted, AuditActionTenantPlanChanged} {
		svc, sink, tn, ctx := memberAuditFixture(t)
		svc.AuditLifecycleDenied(ctx, tn.UUID, action, errcode.TenantPrimaryOwnerRequired)
		e := onlyEvent(t, sink, action)
		assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant", tn.UUID)
		want := map[string]any{"code": errcode.TenantPrimaryOwnerRequired}
		if !reflect.DeepEqual(e.Metadata, want) {
			t.Fatalf("%s metadata = %#v, want %#v", action, e.Metadata, want)
		}
	}
}

// A write made while impersonating the tenant says so in its own row.
func TestMemberAudit_ImpersonatedWriteIsMarked(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	if _, err := svc.AttachMember(ctx, tn.UUID, "u-target", "org_member", false); err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	ictx := context.WithValue(ctx, ctxauth.KeyTenantID, tn.UUID)
	ictx = context.WithValue(ictx, ctxauth.KeyTenantImpersonated, true)
	if err := svc.RemoveMember(ictx, tn.UUID, "u-target"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.removed")
	if e.ActorUserID != "u-actor" || e.Metadata["impersonated"] != true || e.Metadata["impersonatedTenantId"] != tn.UUID {
		t.Fatalf("event = %+v, want actor u-actor, impersonated=true, impersonatedTenantId=%s", e, tn.UUID)
	}
	if _, ok := onlyEvent(t, sink, "tenant.member.attached").Metadata["impersonated"]; ok {
		t.Fatal("a write made without impersonation is marked impersonated")
	}
	// The existing rows follow the same rule: an attach made impersonating.
	if _, err := svc.AttachMember(ictx, tn.UUID, "u-other", "org_member", false); err != nil {
		t.Fatalf("AttachMember impersonating: %v", err)
	}
	var marked bool
	for _, ev := range sink.all() {
		if ev.Action == "tenant.member.attached" && ev.Metadata["userUUID"] == "u-other" {
			marked = ev.Metadata["impersonated"] == true
		}
	}
	if !marked {
		t.Fatal("tenant.member.attached made impersonating is not marked")
	}
}

// An invite naming a role the inviter could not grant (the authz cascade
// rule, checked here because the acceptance binds as the platform granter)
// is refused with tenant.role_not_grantable, at creation and again at
// acceptance. Both refusals leave a denied row with what the success row
// carries — the role and the inviter, never the invitee's e-mail — and the
// code.
func TestMemberAudit_InviteBeyondInviterIsDenied(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	svc.SetTenantRoleGrantCheck(func(context.Context, string, string, string) (bool, error) { return false, nil })
	if _, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: []string{"org_owner"}}); !errors.Is(err, ErrRoleNotGrantable) {
		t.Fatalf("CreateInvite = %v, want ErrRoleNotGrantable", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.invited")
	assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_invite", "")
	want := map[string]any{"role": "org_owner", "invitedBy": "u-actor", "code": errcode.TenantRoleNotGrantable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestMemberAudit_AcceptInviteBeyondInviterIsDenied(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	svc.SetTenantRoleGrantCheck(func(context.Context, string, string, string) (bool, error) { return true, nil })
	inv, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: []string{"org_owner"}})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	// The inviter has since lost what the role confers.
	svc.SetTenantRoleGrantCheck(func(context.Context, string, string, string) (bool, error) { return false, nil })
	// The invitee accepts: the row's actor is them, the inviter is in
	// metadata.invitedBy.
	actx := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-invitee")
	if _, err := svc.AcceptInvite(actx, "u-invitee", "invitee@example.test", inv.Token); !errors.Is(err, ErrRoleNotGrantable) {
		t.Fatalf("AcceptInvite = %v, want ErrRoleNotGrantable", err)
	}
	e := onlyEvent(t, sink, "tenant.member.invite_accepted")
	if e.TenantID != tn.UUID || e.ActorUserID != "u-invitee" || e.ActorType != "user" || e.ActorEmail != "" ||
		e.Outcome != "denied" || e.ResourceType != "tenant_invite" || e.ResourceID != inv.UUID {
		t.Fatalf("event = %+v, want tenant=%s actor=u-invitee outcome=denied resource=tenant_invite/%s, no e-mail", e, tn.UUID, inv.UUID)
	}
	want := map[string]any{"role": "org_owner", "invitedBy": "u-actor", "code": errcode.TenantRoleNotGrantable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// A plan change that succeeds leaves a row of the action its refusal
// already uses (tenant.plan.changed), with the plan before and after,
// whichever route made it.
func TestMemberAudit_PlanChanged(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	if err := svc.UpdatePlan(ctx, tn.UUID, models.UpdatePlanInput{Plan: "free"}); err != nil {
		t.Fatalf("UpdatePlan to free: %v", err)
	}
	if err := svc.UpdatePlan(ctx, tn.UUID, models.UpdatePlanInput{Plan: "pro"}); err != nil {
		t.Fatalf("UpdatePlan to pro: %v", err)
	}
	var rows []iface.AuditEvent
	for _, e := range sink.all() {
		if e.Action == AuditActionTenantPlanChanged {
			rows = append(rows, e)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("%s rows = %+v, want one per change", AuditActionTenantPlanChanged, rows)
	}
	for i, want := range []map[string]any{
		{"previousPlan": "", "plan": "free"},
		{"previousPlan": "free", "plan": "pro"},
	} {
		assertMemberAuditHead(t, rows[i], tn.UUID, "", "tenant", tn.UUID)
		if !reflect.DeepEqual(rows[i].Metadata, want) {
			t.Fatalf("row %d metadata = %#v, want %#v", i, rows[i].Metadata, want)
		}
	}
}

// A plan change of a tenant that does not exist writes nothing and no row.
func TestMemberAudit_PlanChangeOfMissingTenantWritesNothing(t *testing.T) {
	svc, sink, _, ctx := memberAuditFixture(t)
	if err := svc.UpdatePlan(ctx, "tenant-missing", models.UpdatePlanInput{Plan: "pro"}); err == nil {
		t.Fatal("UpdatePlan of a missing tenant succeeded")
	}
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("events = %+v, want none", got)
	}
}

// The membership rows named the actor by UUID only, while the tenant
// lifecycle rows of the same trail (tenant.lifecycle.*, tenant.deleted,
// tenant.default.*) carry the actor's e-mail from the request. They now
// carry it the same way; the subject of the write stays a UUID
// (metadata.userUUID).
func TestMemberAudit_ActorEmailFromTheRequest(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	ctx = context.WithValue(ctx, ctxauth.KeyUserEmail, "actor@example.test")
	if _, err := svc.AttachMember(ctx, tn.UUID, "u-target", "org_member", false); err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	if err := svc.SetMemberRoles(ctx, tn.UUID, "u-target", []string{"org_admin"}); err != nil {
		t.Fatalf("SetMemberRoles: %v", err)
	}
	if err := svc.RemoveMember(ctx, tn.UUID, "u-target"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	if err := svc.UpdatePlan(ctx, tn.UUID, models.UpdatePlanInput{Plan: "pro"}); err != nil {
		t.Fatalf("UpdatePlan: %v", err)
	}
	for _, action := range []string{"tenant.member.attached", "tenant.member.role_changed", "tenant.membership.removed", "tenant.plan.changed"} {
		e := onlyEvent(t, sink, action)
		if e.ActorUserID != "u-actor" || e.ActorEmail != "actor@example.test" {
			t.Fatalf("%s actor = %q <%q>, want u-actor <actor@example.test>", action, e.ActorUserID, e.ActorEmail)
		}
		for k, v := range e.Metadata {
			if v == "actor@example.test" {
				t.Fatalf("%s metadata[%q] carries the e-mail", action, k)
			}
		}
	}
}
