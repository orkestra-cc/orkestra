package services

// The actor of a role or binding row was a bare UUID on screen, while the
// tenant lifecycle, auth, user and llm rows of the same trail carry the
// actor's e-mail. These rows now carry it the same way, from the request.

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
)

// The row of a write made from a request names the actor's e-mail, like
// the tenant lifecycle and auth rows of the same trail; the actor UUID
// stays the key. A write whose actor is not the request's user carries no
// e-mail.
func TestAudit_ActorEmailFromTheRequest(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-owner")
	ctx = context.WithValue(ctx, ctxauth.KeyUserEmail, "owner@example.test")

	svc, _, sink := refusalFixture(t)
	if _, err := svc.CreateBinding(ctx, "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-foreign"}); err == nil {
		t.Fatal("CreateBinding of another tenant's role succeeded")
	}
	if e := sink.only(t); e.ActorUserID != "u-owner" || e.ActorEmail != "owner@example.test" {
		t.Fatalf("actor = %q <%q>, want u-owner <owner@example.test>", e.ActorUserID, e.ActorEmail)
	}

	svc, _, sink = refusalFixture(t)
	if err := svc.DeleteBinding(ctx, "t-1", "b-closer", "u-someone-else"); err != nil && !errors.Is(err, ErrBindingNotRevocable) {
		t.Fatalf("DeleteBinding: %v", err)
	}
	if e := sink.only(t); e.ActorEmail != "" {
		t.Fatalf("ActorEmail = %q for an actor that is not the request's user", e.ActorEmail)
	}
}
