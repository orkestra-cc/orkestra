package services

// Test-only fakes used by the Phase 11 integration tests for policy
// gates (Login, Register, ChangePassword, OAuth callback). Each fake
// implements just the methods the path under test exercises; anything
// else panics so accidental coverage drift surfaces loudly.
//
// The user fakes deliberately keep state in plain maps — no Mongo or
// Redis is involved. Tests that need RSA key material reuse a single
// generated keypair via testRSAKey() to keep startup cheap.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/repository"
	"github.com/orkestra/backend/internal/shared/geoip"
	"github.com/orkestra/backend/internal/shared/utils"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// gateUserFake is a minimal in-memory iface.UserProvider. Tests pre-
// populate `byEmail` / `byUUID` with the users they expect to find.
// All methods that the gate paths might hit are implemented; anything
// else panics so a regression that adds a new dependency is visible
// immediately.
type gateUserFake struct {
	// addOAuthLinkErr, when set, fails AddOAuthLinkToUser (the read-model repair).
	addOAuthLinkErr  error
	mu               sync.Mutex
	byEmail          map[string]*iface.User
	byUUID           map[string]*iface.User
	count            int64
	updateUserCalls  []iface.UpdateUserInput
	lastLoginTouches []string
	createdUsers     []*iface.User
	createWithPwdErr error
	// createFromOAuthAbortErr lets a test capture the role assigned at
	// signup without driving the OAuth flow all the way through token
	// issuance (where downstream fakes panic). When non-nil, the input
	// is still appended to createdUsers before returning the error.
	createFromOAuthAbortErr error
	updateUserErr           error
	// getByEmailCalls counts GetUserByEmail — the lookup §4.4 forbids before
	// the verified-email and auto-link-policy checks.
	getByEmailCalls int
	// getByIDErr, when set, is returned by GetUserByID instead of consulting the
	// seeded map — the "Mongo is unreachable" input. Distinct from errNotFound on
	// purpose: the whole point of §4.9 is that those two produce different
	// statuses.
	getByIDErr error
	// getByEmailErr, when set, fails GetUserByEmail with a NON-not-found
	// error (an outage), which must never read as "no account".
	getByEmailErr        error
	createFromOAuthCalls int
	addOAuthLinkCalls    int
	// lifecycle overrides the UserLifecycleState answer per uuid (a
	// soft-deleted row answers "deleted" although GetUserByID says not found).
	lifecycle map[string]iface.UserLifecycleState
	// clearedFailedLogins records every ClearFailedLogins target so the
	// expired-lock test can assert the CALL happened, not merely that
	// the count reads zero.
	clearedFailedLogins []string
}

// UserLifecycleState implements iface.UserLifecycleStateProvider: an
// override wins; otherwise a seeded row is active/inactive, an unknown
// uuid is missing.
func (f *gateUserFake) UserLifecycleState(_ context.Context, userUUID string) (iface.UserLifecycleState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.lifecycle[userUUID]; ok {
		return st, nil
	}
	if u, ok := f.byUUID[userUUID]; ok {
		if u.IsActive {
			return iface.UserLifecycleActive, nil
		}
		return iface.UserLifecycleInactive, nil
	}
	return iface.UserLifecycleMissing, nil
}

// softDelete removes the row from the lookups (GetUserByID answers not
// found) while the lifecycle probe still reports it as deleted.
func (f *gateUserFake) softDelete(userUUID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		delete(f.byEmail, u.Email)
		delete(f.byUUID, userUUID)
	}
	if f.lifecycle == nil {
		f.lifecycle = map[string]iface.UserLifecycleState{}
	}
	f.lifecycle[userUUID] = iface.UserLifecycleDeleted
}

func (f *gateUserFake) setGetByIDErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getByIDErr = err
}

func newGateUserFake() *gateUserFake {
	return &gateUserFake{
		byEmail: map[string]*iface.User{},
		byUUID:  map[string]*iface.User{},
	}
}

func (f *gateUserFake) seed(u *iface.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byEmail[u.Email] = u
	f.byUUID[u.UUID] = u
	f.count++
}

func (f *gateUserFake) GetUserByID(_ context.Context, id string) (*iface.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getByIDErr != nil {
		return nil, f.getByIDErr
	}
	if u, ok := f.byUUID[id]; ok {
		return u, nil
	}
	return nil, errNotFound
}

func (f *gateUserFake) GetUserByEmail(_ context.Context, email string) (*iface.UserManagementResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getByEmailCalls++
	if f.getByEmailErr != nil {
		return nil, f.getByEmailErr
	}
	if u, ok := f.byEmail[email]; ok {
		return u.ToResponse(), nil
	}
	return nil, errNotFound
}

func (f *gateUserFake) GetUserForAuth(_ context.Context, email string) (*iface.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byEmail[email]; ok {
		return u, nil
	}
	return nil, errNotFound
}

// CreateUserFromOAuth persists the user and THEN honours the abort switch:
// the gate tests use the abort to stop the flow right after creation and
// inspect what was written.
func (f *gateUserFake) CreateUserFromOAuth(_ context.Context, in *iface.CreateUserInput) (*iface.User, error) {
	f.mu.Lock()
	f.createFromOAuthCalls++
	abort := f.createFromOAuthAbortErr
	f.mu.Unlock()
	u, _ := f.createInternal(in)
	if abort != nil {
		return nil, abort
	}
	return u, nil
}

func (f *gateUserFake) CreateUserWithPassword(_ context.Context, in *iface.CreateUserInput) (*iface.User, error) {
	if f.createWithPwdErr != nil {
		return nil, f.createWithPwdErr
	}
	return f.createInternal(in)
}

func (f *gateUserFake) createInternal(in *iface.CreateUserInput) (*iface.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := &iface.User{
		UUID:          in.UUID,
		Email:         in.Email,
		FullName:      in.FullName,
		Role:          in.Role,
		PasswordHash:  in.PasswordHash,
		EmailVerified: in.EmailVerified,
		IsActive:      true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}
	if u.UUID == "" {
		u.UUID = uuid.NewString()
	}
	f.byEmail[u.Email] = u
	f.byUUID[u.UUID] = u
	f.count++
	f.createdUsers = append(f.createdUsers, u)
	return u, nil
}

func (f *gateUserFake) UpdatePasswordHash(_ context.Context, userUUID, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		u.PasswordHash = hash
	}
	return nil
}

func (f *gateUserFake) SetPasswordHashIfUnset(_ context.Context, userUUID, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.byUUID[userUUID]
	if u == nil {
		return iface.ErrUserNotFound
	}
	if u.PasswordHash != "" {
		return iface.ErrPasswordAlreadySet
	}
	u.PasswordHash = hash
	now := time.Now()
	u.PasswordUpdatedAt = &now
	return nil
}

func (f *gateUserFake) MarkEmailVerified(_ context.Context, userUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		u.EmailVerified = true
	}
	return nil
}

func (f *gateUserFake) RecordFailedLogin(_ context.Context, userUUID string, lockUntil *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		u.FailedLoginCount++
		u.LockedUntil = lockUntil
	}
	return nil
}

func (f *gateUserFake) ClearFailedLogins(_ context.Context, userUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearedFailedLogins = append(f.clearedFailedLogins, userUUID)
	if u, ok := f.byUUID[userUUID]; ok {
		u.FailedLoginCount = 0
		u.LockedUntil = nil
	}
	return nil
}

// ReserveFailedLogin, ReleaseFailedLogin, LockLogin and
// ClearExpiredLoginLock implement iface.LoginAttemptReserver with the
// repository's conditions, each under the fake's lock (one atomic write).
func (f *gateUserFake) ReserveFailedLogin(_ context.Context, userUUID, expectedHash string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byUUID[userUUID]
	if !ok {
		return 0, iface.ErrUserNotFound
	}
	if u.PasswordHash != expectedHash {
		return 0, iface.ErrPasswordChanged
	}
	u.FailedLoginCount++
	return u.FailedLoginCount, nil
}

func (f *gateUserFake) ReleaseFailedLogin(_ context.Context, userUUID, expectedHash string, attempt int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok && attempt > 0 && u.PasswordHash == expectedHash && u.FailedLoginCount > 0 {
		u.FailedLoginCount--
	}
	return nil
}

func (f *gateUserFake) LockLogin(_ context.Context, userUUID, expectedHash string, attempt int, until time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byUUID[userUUID]
	if !ok || u.PasswordHash != expectedHash || u.FailedLoginCount < attempt {
		return nil
	}
	if u.LockedUntil != nil && time.Now().Before(*u.LockedUntil) {
		return nil
	}
	u.LockedUntil = &until
	return nil
}

func (f *gateUserFake) ClearExpiredLoginLock(_ context.Context, userUUID string, expired time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearedFailedLogins = append(f.clearedFailedLogins, userUUID)
	if u, ok := f.byUUID[userUUID]; ok && u.LockedUntil != nil && u.LockedUntil.Equal(expired) {
		u.FailedLoginCount = 0
		u.LockedUntil = nil
	}
	return nil
}

// setExpiredLock puts an account in the state a lockout leaves behind
// once its window has passed: LockedUntil in the past, FailedLoginCount
// still at whatever produced the lock. Nothing resets that count on its
// own, so it is the input the expired-lock test needs.
func (f *gateUserFake) setExpiredLock(email string, failedCount int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byEmail[email]
	if !ok {
		panic("setExpiredLock: no such seeded user " + email)
	}
	past := time.Now().Add(-time.Minute)
	u.LockedUntil = &past
	u.FailedLoginCount = failedCount
}

// lockedUntilSet reports whether the account carries a LIVE durable
// lock. A LockedUntil already in the past is not a lock.
func (f *gateUserFake) lockedUntilSet(email string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byEmail[email]
	return ok && u.LockedUntil != nil && time.Now().Before(*u.LockedUntil)
}

// failedLoginsCleared reports whether ClearFailedLogins was called for
// the account. Observing the CALL rather than the resulting zero is
// what distinguishes "cleared" from "never incremented".
func (f *gateUserFake) failedLoginsCleared(email string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byEmail[email]
	if !ok {
		return false
	}
	for _, id := range f.clearedFailedLogins {
		if id == u.UUID {
			return true
		}
	}
	return false
}

func (f *gateUserFake) UpdateUser(_ context.Context, id string, in *iface.UpdateUserInput) (*iface.UserManagementResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateUserErr != nil {
		return nil, f.updateUserErr
	}
	u, ok := f.byUUID[id]
	if !ok {
		return nil, errNotFound
	}
	if in.IsActive != nil {
		u.IsActive = *in.IsActive
	}
	if in.Role != "" {
		u.Role = in.Role
	}
	if in.FullName != "" {
		u.FullName = in.FullName
	}
	f.updateUserCalls = append(f.updateUserCalls, *in)
	return u.ToResponse(), nil
}

func (f *gateUserFake) UpdateUserLastLogin(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastLoginTouches = append(f.lastLoginTouches, id)
	return nil
}

func (f *gateUserFake) DeleteUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[id]; ok {
		delete(f.byEmail, u.Email)
		delete(f.byUUID, id)
	}
	return nil
}

func (f *gateUserFake) SoftDeleteAndAliasEmail(_ context.Context, _ string) error { return nil }

func (f *gateUserFake) GetUserOAuthLinks(_ context.Context, _ string) ([]iface.OAuthLink, error) {
	return nil, nil
}

func (f *gateUserFake) RemoveOAuthLinkFromUser(_ context.Context, _ string, _ iface.OAuthProvider, _ string) error {
	return nil
}

func (f *gateUserFake) SetPrimaryOAuthLink(_ context.Context, _ string, _ iface.OAuthProvider, _ string) error {
	return nil
}

func (f *gateUserFake) GetUserCount(_ context.Context, _ *iface.UserFilters) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count, nil
}

func (f *gateUserFake) StartMFAGraceIfUnset(_ context.Context, userUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok && u.MFAGraceStartedAt == nil {
		now := time.Now()
		u.MFAGraceStartedAt = &now
	}
	return nil
}

func (f *gateUserFake) ResetMFAGrace(_ context.Context, userUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		now := time.Now()
		u.MFAGraceStartedAt = &now
	}
	return nil
}

func (f *gateUserFake) ClearMFAGrace(_ context.Context, userUUID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUUID[userUUID]; ok {
		u.MFAGraceStartedAt = nil
	}
	return nil
}

// AddOAuthLinkToUser appends to the user's embedded OAuthLinks slice.
// Used by the SelfLinkOAuth flow tests.
func (f *gateUserFake) AddOAuthLinkToUser(_ context.Context, userUUID string, link iface.OAuthLink) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addOAuthLinkCalls++
	if f.addOAuthLinkErr != nil {
		return f.addOAuthLinkErr
	}
	u, ok := f.byUUID[userUUID]
	if !ok {
		return errNotFound
	}
	u.OAuthLinks = append(u.OAuthLinks, link)
	return nil
}

// errNotFound mirrors the "not found" sentinel the user service returns when an
// email/uuid is unknown. It WRAPS iface.ErrUserNotFound because callers now
// introspect it: RefreshTokensWithRiskAssessment must answer 401 for a deleted
// account and 503 for an unreachable store, and a fake that returned a bare
// error would make that test pass while production classified it the other way.
var errNotFound = fmt.Errorf("fake user store: %w", iface.ErrUserNotFound)

// gateRefreshRepo is an in-memory refresh-token repository. Light
// enough that the gate tests never reach beyond CreateRefreshToken;
// rich enough that the Phase-16 orchestration tests can exercise the
// full RotateWithFamily / GetByTokenAny / RevokeFamily lineage. Other
// methods stay as panics so a refactor that takes a new dependency
// surfaces immediately.
type gateRefreshRepo struct {
	mu              sync.Mutex
	created         []*authModels.RefreshTokenDoc
	revoked         []string // userUUIDs that hit RevokeTokensByUser
	compromised     map[string]testFamilyRevocation
	revokeFamilyErr error
	// revokeBySessionErr forces the durable refresh revocation the
	// absolute cap performs to fail, so a test can pin that the cap
	// fails CLOSED rather than reporting a clean expiry.
	revokeBySessionErr error
	casReached         chan struct{}
	allowInsert        chan struct{}
	// byHash mirrors the production repo's "primary lookup" path.
	// Tests can pre-seed via seedRefreshDoc for the orchestration paths.
	byHash map[string]*authModels.RefreshTokenDoc
	// sweepErr forces CleanupExpiredTokens to fail, so a test can pin
	// that the sweep scheduler surfaces a repository error rather than
	// reporting a clean cycle.
	sweepErr error
	// onGetByTokenAny, when set, intercepts every GetByTokenAny: it receives the
	// 1-based call number and the COPY the map would have returned (possibly nil)
	// and decides what the caller sees. Models "the store failed" (Task 2) and
	// "the row changed / the store failed BETWEEN the read and the re-read"
	// (Task 2b). Deliberately not the same input as "no such row" (nil, nil) or
	// repository.ErrTokenAlreadyRotated: §4.9 exists precisely because those
	// used to produce one indistinguishable answer.
	onGetByTokenAny    func(call int, doc *authModels.RefreshTokenDoc) (*authModels.RefreshTokenDoc, error)
	getByTokenAnyCalls int
	// rotateErr short-circuits RotateWithFamily with the given error, no mutation.
	rotateErr error
	// familyRevokedErr makes FamilyRevoked fail — the read the race classifier
	// turns a family revocation on.
	familyRevokedErr error
	// revokeFamilyCalls counts RevokeFamily invocations, so a test can assert the
	// classifier did not DECIDE to revoke — activeFamilyMembers alone cannot tell
	// "never called" from "called and failed".
	revokeFamilyCalls int
}

// setGetByTokenAnyErr is the convenience form of setOnGetByTokenAny: every read
// fails with err, whatever the call number and whatever the map holds.
func (r *gateRefreshRepo) setGetByTokenAnyErr(err error) {
	r.setOnGetByTokenAny(func(int, *authModels.RefreshTokenDoc) (*authModels.RefreshTokenDoc, error) {
		return nil, err
	})
}

func (r *gateRefreshRepo) setOnGetByTokenAny(fn func(call int, doc *authModels.RefreshTokenDoc) (*authModels.RefreshTokenDoc, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onGetByTokenAny = fn
}

func (r *gateRefreshRepo) setRotateErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rotateErr = err
}

func (r *gateRefreshRepo) setFamilyRevokedErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.familyRevokedErr = err
}

// revokeFamilyCalled reports how many times RevokeFamily was invoked, counted
// before any error short-circuit so "called and failed" is distinguishable from
// "never called".
func (r *gateRefreshRepo) revokeFamilyCalled() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revokeFamilyCalls
}

type testFamilyRevocation struct {
	at     time.Time
	reason string
}

func newGateRefreshRepo() *gateRefreshRepo {
	return &gateRefreshRepo{
		byHash:      map[string]*authModels.RefreshTokenDoc{},
		compromised: map[string]testFamilyRevocation{},
	}
}

func (r *gateRefreshRepo) setRotationBarrier(reached, release chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.casReached = reached
	r.allowInsert = release
}

func (r *gateRefreshRepo) CreateRefreshToken(_ context.Context, doc *authModels.RefreshTokenDoc) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created = append(r.created, doc)
	return nil
}
func (r *gateRefreshRepo) RevokeTokensByUser(_ context.Context, userUUID, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revoked = append(r.revoked, userUUID)
	return nil
}

// seedRefreshDoc lets orchestration tests load a known token row
// keyed by its hashed-token primary key so RefreshTokensWithRiskAssessment
// can find it.
func (r *gateRefreshRepo) seedRefreshDoc(tokenHash string, doc *authModels.RefreshTokenDoc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := *doc
	r.byHash[tokenHash] = &c
}

// backdateRevocation ages a row's revocation stamp so tests can step
// outside RefreshRotationGrace without sleeping.
func (r *gateRefreshRepo) backdateRevocation(tokenHash string, by time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.byHash[tokenHash]; ok && d.RevokedAt != nil {
		aged := d.RevokedAt.Add(-by)
		d.RevokedAt = &aged
	}
}

func (r *gateRefreshRepo) GetByTokenAny(_ context.Context, tokenHash string) (*authModels.RefreshTokenDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getByTokenAnyCalls++
	var out *authModels.RefreshTokenDoc
	if d, ok := r.byHash[tokenHash]; ok {
		c := *d
		if state, compromised := r.compromised[c.FamilyID]; compromised {
			c.IsRevoked = true
			c.RevokedAt = &state.at
			c.RevokedReason = state.reason
		}
		out = &c
	}
	if r.onGetByTokenAny != nil {
		return r.onGetByTokenAny(r.getByTokenAnyCalls, out)
	}
	return out, nil
}

func (r *gateRefreshRepo) RotateWithFamily(_ context.Context, oldHash string, newDoc *authModels.RefreshTokenDoc) error {
	r.mu.Lock()
	if err := r.rotateErr; err != nil {
		r.mu.Unlock()
		return err
	}
	old, ok := r.byHash[oldHash]
	if !ok || old.IsRevoked {
		r.mu.Unlock()
		return repository.ErrTokenAlreadyRotated
	}
	now := time.Now()
	old.IsRevoked = true
	old.RevokedAt = &now
	old.RevokedReason = authModels.RevokeReasonRotated
	old.SucceededBy = newDoc.UUID
	reached, release := r.casReached, r.allowInsert
	r.casReached, r.allowInsert = nil, nil
	r.mu.Unlock()
	if reached != nil {
		close(reached)
		<-release
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	c := *newDoc
	state, compromised := r.compromised[c.FamilyID]
	if compromised {
		c.IsRevoked = true
		c.RevokedAt = &state.at
		c.RevokedReason = state.reason
	}
	r.byHash[utils.HashRefreshToken(newDoc.Token)] = &c
	if compromised {
		return repository.ErrTokenAlreadyRotated
	}
	return nil
}

// FamilyRevoked mirrors the durable revocation fence the real
// repository keeps: the `compromised` map IS that fence in these fakes.
func (r *gateRefreshRepo) FamilyRevoked(_ context.Context, familyID string) (bool, error) {
	if familyID == "" {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.familyRevokedErr != nil {
		return false, r.familyRevokedErr
	}
	_, revoked := r.compromised[familyID]
	return revoked, nil
}

func (r *gateRefreshRepo) RevokeFamily(_ context.Context, familyID, reason string) (int64, error) {
	r.mu.Lock()
	r.revokeFamilyCalls++
	r.mu.Unlock()
	if r.revokeFamilyErr != nil {
		return 0, r.revokeFamilyErr
	}
	if familyID == "" {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.compromised[familyID] = testFamilyRevocation{at: now, reason: reason}
	var n int64
	for _, d := range r.byHash {
		if d.FamilyID == familyID && !d.IsRevoked {
			d.IsRevoked = true
			d.RevokedAt = &now
			d.RevokedReason = reason
			n++
		}
	}
	return n, nil
}

func (r *gateRefreshRepo) activeFamilyMembers(familyID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	active := 0
	for _, d := range r.byHash {
		if d.FamilyID == familyID && !d.IsRevoked {
			active++
		}
	}
	return active
}

// Methods we never reach — panic loudly if a refactor crosses the line.
func (r *gateRefreshRepo) GetByToken(context.Context, string) (*authModels.RefreshTokenDoc, error) {
	panic("gateRefreshRepo.GetByToken not used by gate tests")
}
func (r *gateRefreshRepo) GetBySessionUUID(context.Context, string) (*authModels.RefreshTokenDoc, error) {
	panic("not used")
}
func (r *gateRefreshRepo) GetActiveTokensByUser(context.Context, string) ([]*authModels.RefreshTokenDoc, error) {
	panic("not used")
}
func (r *gateRefreshRepo) GetUnexpiredTokensByUser(context.Context, string) ([]*authModels.RefreshTokenDoc, error) {
	panic("not used")
}
func (r *gateRefreshRepo) GetActiveTokensByDevice(context.Context, string, string) ([]*authModels.RefreshTokenDoc, error) {
	panic("not used")
}
func (r *gateRefreshRepo) UpdateLastActivity(context.Context, string) error { panic("not used") }
func (r *gateRefreshRepo) UpdateRiskScore(context.Context, string, float64, []string) error {
	panic("not used")
}
func (r *gateRefreshRepo) RotateToken(context.Context, string, string) error       { panic("not used") }
func (r *gateRefreshRepo) RevokeToken(context.Context, string, string) error       { panic("not used") }
func (r *gateRefreshRepo) RevokeTokenByUUID(context.Context, string, string) error { panic("not used") }

// RevokeTokensBySession revokes every seeded row that belongs to the
// session. It began life as a no-op for the user-security session tests,
// which only needed revokeSessionInternal to run; the absolute-cap tests
// assert the refresh rows are genuinely revoked, so it now does the work
// the production repository does.
//
// Fidelity caveat: it walks `byHash` only. `CreateRefreshToken` appends
// to `created` without indexing the row, so a token this fake minted
// (rather than one seeded via seedRefreshDoc or inserted by
// RotateWithFamily) is invisible here — as it is to GetByTokenAny. Every
// current caller seeds, so no test is affected; a test that mints then
// expects revocation would need `created` folded into the index.
func (r *gateRefreshRepo) RevokeTokensBySession(_ context.Context, sessionUUID, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.revokeBySessionErr != nil {
		return r.revokeBySessionErr
	}
	now := time.Now()
	for _, d := range r.byHash {
		if d.SessionUUID == sessionUUID && !d.IsRevoked {
			d.IsRevoked = true
			d.RevokedAt = &now
			d.RevokedReason = reason
		}
	}
	return nil
}
func (r *gateRefreshRepo) RevokeTokensByDevice(context.Context, string, string, string) error {
	// Device dedup on a new login: nothing to revoke in the gate fixture.
	return nil
}

// CleanupExpiredTokens mirrors the production sweep: delete at most
// `limit` expired rows, sorted deterministically so batching tests can
// make assertions about which rows land in which cycle, and report
// hasMore from the count of eligible rows beyond the batch — never from
// a separate count call.
func (r *gateRefreshRepo) CleanupExpiredTokens(_ context.Context, limit int) (int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sweepErr != nil {
		return 0, false, r.sweepErr
	}
	now := time.Now()
	var expired []string
	for hash, d := range r.byHash {
		if d.ExpiresAt.Before(now) {
			expired = append(expired, hash)
		}
	}
	sort.Strings(expired) // deterministic batching
	hasMore := len(expired) > limit
	if hasMore {
		expired = expired[:limit]
	}
	for _, h := range expired {
		delete(r.byHash, h)
	}
	return int64(len(expired)), hasMore, nil
}

// CountExpiredTokens is the one-shot backlog count Task 16's scheduler
// takes on entry to drain mode.
func (r *gateRefreshRepo) CountExpiredTokens(_ context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	now := time.Now()
	for _, d := range r.byHash {
		if d.ExpiresAt.Before(now) {
			n++
		}
	}
	return n, nil
}
func (r *gateRefreshRepo) DeleteAllByUser(context.Context, string) (int64, error) {
	panic("not used")
}
func (r *gateRefreshRepo) GetTokenStats(context.Context, string) (*repository.TokenStats, error) {
	panic("not used")
}
func (r *gateRefreshRepo) GetDeviceTokenCount(context.Context, string, string) (int64, error) {
	panic("not used")
}
func (r *gateRefreshRepo) CountFamilyMembers(context.Context, string) (int64, error) {
	panic("not used")
}

// gateSessionRepo is a no-op auth-session repo. Records the
// most recent CreateSession arg so tests can inspect it.
type gateSessionRepo struct {
	mu               sync.Mutex
	created          []*authModels.AuthSessionDoc
	deviceHistory    map[string][]*authModels.AuthSessionDoc // key: userUUID|deviceID
	deviceHistoryErr error
	terminated       []string // session UUIDs that hit TerminateSession
	// getErr forces every GetByUUID to fail so a test can drive the
	// absolute-cap helper's fail-closed branch — and prove the disabled
	// cap never reaches the repository at all.
	getErr error
	// expiredForMaxAge counts the CAS transitions ExpireSessionForMaxAge
	// actually WON, per session UUID. Two concurrent refreshes on the
	// same session must produce exactly one.
	expiredForMaxAge map[string]int
}

func newGateSessionRepo() *gateSessionRepo {
	return &gateSessionRepo{
		deviceHistory:    map[string][]*authModels.AuthSessionDoc{},
		expiredForMaxAge: map[string]int{},
	}
}

func (r *gateSessionRepo) CreateSession(_ context.Context, doc *authModels.AuthSessionDoc) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created = append(r.created, doc)
	return nil
}

func (r *gateSessionRepo) GetDeviceSessionHistory(_ context.Context, userUUID, deviceID string, _ int) ([]*authModels.AuthSessionDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deviceHistoryErr != nil {
		return nil, r.deviceHistoryErr
	}
	return r.deviceHistory[userUUID+"|"+deviceID], nil
}

// GetByUUID serves rows the fake was told about via CreateSession or
// seedSession. The absolute-cap helper reads this on every refresh, so a
// panic here would make every cap test a panic test.
func (r *gateSessionRepo) GetByUUID(_ context.Context, uuid string) (*authModels.AuthSessionDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	for _, d := range r.created {
		if d.UUID == uuid {
			c := *d
			return &c, nil
		}
	}
	return nil, nil
}

// seedSession inserts a row directly, so a test can set StartedAt in the
// past without going through CreateSession (which stamps time.Now()).
func (r *gateSessionRepo) seedSession(doc *authModels.AuthSessionDoc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created = append(r.created, doc)
}

// ageSession rewrites a seeded row's anchor timestamps relative to now,
// so cap boundaries are crossed by moving the clock in the data rather
// than by sleeping.
func (r *gateSessionRepo) ageSession(t *testing.T, uuid string, delta time.Duration) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.created {
		if d.UUID == uuid {
			d.StartedAt = time.Now().Add(delta)
			d.CreatedAt = d.StartedAt
			return
		}
	}
	t.Fatalf("ageSession: no seeded session %q", uuid)
}

// failEveryGet makes the repository unreadable. Used both to drive the
// fail-closed branch and to prove a disabled cap never queries at all.
func (r *gateSessionRepo) failEveryGet(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getErr = errors.New("session store unavailable")
}

// expiryTransitions reports how many callers WON the max-age CAS for the
// session — the count the cap event and metric must match.
func (r *gateSessionRepo) expiryTransitions(uuid string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.expiredForMaxAge[uuid]
}

// Unused — panic loudly.
func (r *gateSessionRepo) GetByUserAndDevice(context.Context, string, string) (*authModels.AuthSessionDoc, error) {
	panic("not used")
}

// GetActiveSessionsByUser serves the sessions this fake was told about
// via CreateSession. The credential-change revocation path walks it to
// tear down one session at a time.
func (r *gateSessionRepo) GetActiveSessionsByUser(_ context.Context, userUUID string) ([]*authModels.AuthSessionDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []*authModels.AuthSessionDoc{}
	for _, d := range r.created {
		if d.UserUUID == userUUID && d.IsActive {
			out = append(out, d)
		}
	}
	return out, nil
}
func (r *gateSessionRepo) UpdateLastActivity(context.Context, string) error { panic("not used") }
func (r *gateSessionRepo) UpdateRiskScore(context.Context, string, float64, string) error {
	panic("not used")
}
func (r *gateSessionRepo) AddSecurityEvent(context.Context, string, *authModels.SecurityEventLog) error {
	panic("not used")
}
func (r *gateSessionRepo) UpdateDeviceInfo(context.Context, string, *authModels.DeviceInfo) error {
	panic("not used")
}
func (r *gateSessionRepo) TerminateSession(_ context.Context, uuid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.created {
		if d.UUID == uuid {
			d.IsActive = false
			r.terminated = append(r.terminated, uuid)
			return nil
		}
	}
	return errors.New("session not found")
}

// ExpireSessionForMaxAge mirrors the real repository's CAS semantics:
// only a session that is still active flips to inactive and reports
// itself the winner. Task 10's absolute-cap enforcement tests drive
// this directly.
func (r *gateSessionRepo) ExpireSessionForMaxAge(_ context.Context, uuid string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.created {
		if d.UUID == uuid && d.IsActive {
			d.IsActive = false
			r.expiredForMaxAge[uuid]++
			return true, nil
		}
	}
	return false, nil
}

func (r *gateSessionRepo) TerminateSessionByDevice(context.Context, string, string) error {
	panic("not used")
}
func (r *gateSessionRepo) TerminateAllUserSessions(context.Context, string) error { panic("not used") }
func (r *gateSessionRepo) TerminateExpiredSessions(context.Context) (int64, error) {
	panic("not used")
}
func (r *gateSessionRepo) DeleteAllByUser(context.Context, string) (int64, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetSessionStats(context.Context, string) (*repository.SessionStats, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetActiveDevices(context.Context, string) ([]*repository.DeviceSession, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetSessionsByLocation(context.Context, string, string) ([]*authModels.AuthSessionDoc, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetHighRiskSessions(context.Context, float64) ([]*authModels.AuthSessionDoc, error) {
	panic("not used")
}
func (r *gateSessionRepo) RenameDevice(context.Context, string, string, string) error {
	panic("not used")
}
func (r *gateSessionRepo) GetRecentSecurityEvents(context.Context, string, string, time.Time) ([]*authModels.SecurityEventLog, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetSuspiciousSessions(context.Context, string) ([]*authModels.AuthSessionDoc, error) {
	panic("not used")
}
func (r *gateSessionRepo) CountSessionsByUserAndFingerprint(context.Context, string, string, time.Time) (int64, error) {
	panic("not used")
}
func (r *gateSessionRepo) CountSessionsByUserAndIP(context.Context, string, string, time.Time) (int64, error) {
	panic("not used")
}
func (r *gateSessionRepo) GetMostRecentSessionByUser(context.Context, string) (*authModels.AuthSessionDoc, error) {
	panic("not used")
}

// gateGeoResolver is a fixed-IP-to-country fake. Tests pre-load the
// (ip → country) map.
type gateGeoResolver struct {
	byIP map[string]string
}

func newGateGeoResolver(byIP map[string]string) *gateGeoResolver {
	return &gateGeoResolver{byIP: byIP}
}

func (g *gateGeoResolver) Lookup(_ context.Context, ip string) (*geoip.Location, error) {
	if g == nil {
		return nil, nil
	}
	if c, ok := g.byIP[ip]; ok {
		return &geoip.Location{IP: ip, Country: c}, nil
	}
	return nil, nil
}

func (g *gateGeoResolver) Close() error { return nil }

// gateClaimer is a no-op FirstAdminClaimer that always grants the
// first claim and silently accepts releases. Tests can swap it for a
// stricter variant if they need to assert the rollback path.
type gateClaimer struct {
	claimed  map[string]bool
	released []string
	claimErr error
	calls    int
}

func newGateClaimer() *gateClaimer { return &gateClaimer{claimed: map[string]bool{}} }

func (c *gateClaimer) ClaimFirstAdmin(_ context.Context, userUUID string) (bool, error) {
	c.calls++
	if c.claimErr != nil {
		return false, c.claimErr
	}
	if len(c.claimed) > 0 {
		return false, nil
	}
	c.claimed[userUUID] = true
	return true, nil
}

// claimCalls counts ClaimFirstAdmin invocations, successful or not.
func (c *gateClaimer) claimCalls() int { return c.calls }

// failWith makes every claim fail with err (a broken sentinel store).
func (c *gateClaimer) failWith(err error) { c.claimErr = err }

// alreadyClaimed seeds a taken sentinel: the next claim loses the race.
func (c *gateClaimer) alreadyClaimed() { c.claimed["someone-else"] = true }

// claimedUUID returns the uuid the sentinel holds, or "" when unclaimed.
func (c *gateClaimer) claimedUUID() string {
	for u := range c.claimed {
		if u != "someone-else" {
			return u
		}
	}
	return ""
}
func (c *gateClaimer) Release(_ context.Context, userUUID string) error {
	delete(c.claimed, userUUID)
	c.released = append(c.released, userUUID)
	return nil
}

// gateNotifier is a stub iface.NotificationSender that records every
// SendTemplated request. IsConfigured returns whatever `configured`
// is set to.
type gateNotifier struct {
	mu         sync.Mutex
	configured bool
	sends      []iface.TemplatedNotificationRequest
}

func (g *gateNotifier) IsConfigured(_ context.Context) bool { return g.configured }
func (g *gateNotifier) Send(context.Context, iface.NotificationRequest) (*iface.NotificationResult, error) {
	panic("Send not used in these tests")
}
func (g *gateNotifier) SendTemplated(_ context.Context, req iface.TemplatedNotificationRequest) (*iface.NotificationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sends = append(g.sends, req)
	return &iface.NotificationResult{Status: "sent"}, nil
}

// gateTenantProvider implements iface.TenantProvider with the bare
// minimum the gate paths exercise: ListUserMemberships returns no
// memberships so MFA evaluation skips the privileged-role branch and
// the user gets a non-MFA token. Methods used elsewhere panic.
type gateTenantProvider struct{}

func (gateTenantProvider) GetTenant(context.Context, string) (*iface.Tenant, error) {
	panic("not used")
}
func (gateTenantProvider) ListUserMemberships(context.Context, string) ([]iface.TenantMembership, error) {
	return nil, nil
}
func (gateTenantProvider) IsMember(context.Context, string, string) (bool, error) {
	panic("not used")
}
func (gateTenantProvider) ActivateTenant(context.Context, string) error {
	panic("not used")
}
func (gateTenantProvider) SetTenantStripeCustomerID(context.Context, string, string) error {
	panic("not used")
}
func (gateTenantProvider) EnsureTenantForUser(context.Context, string) (*iface.Tenant, error) {
	panic("not used")
}

// testRSAKey returns a process-wide cached RSA key pair for JWT
// signing in the gate tests. Generated lazily on first use so
// `go test` doesn't pay the cost when only the policy reader tests
// run.
var (
	testRSAKeyOnce sync.Once
	testRSAKeyPair *rsa.PrivateKey
)

func testRSAKey() *rsa.PrivateKey {
	testRSAKeyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testRSAKeyPair = k
	})
	return testRSAKeyPair
}

// activeUser builds a User row whose state is "live and clean" — the
// caller can mutate the returned pointer for cases that need a
// stale lastLogin / inactive flag / etc.
func activeUser(email, hash string) *iface.User {
	return &iface.User{
		UUID:          uuid.NewString(),
		Email:         email,
		FullName:      "Test User",
		Role:          "operator",
		PasswordHash:  hash,
		IsActive:      true,
		EmailVerified: true,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}
}

// gateAuditSink captures emitted audit events so the break-glass tests
// can assert exactly one auth.policy.break_glass_used with the right
// minimized fields.
type gateAuditSink struct {
	mu     sync.Mutex
	events []iface.AuditEvent
}

func (g *gateAuditSink) Emit(_ context.Context, e iface.AuditEvent) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.events = append(g.events, e)
}

func (g *gateAuditSink) byAction(action string) []iface.AuditEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []iface.AuditEvent
	for _, e := range g.events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// sawAction reports whether at least one event with this action was
// emitted.
func (g *gateAuditSink) sawAction(action string) bool {
	return len(g.byAction(action)) > 0
}

// gateEmailTokenRepo is the minimal EmailTokenRepository the ForgotPassword
// and AdminTriggerPasswordReset paths touch. Everything else panics.
type gateEmailTokenRepo struct {
	mu      sync.Mutex
	created []*authModels.EmailTokenDoc
}

func (g *gateEmailTokenRepo) Create(_ context.Context, d *authModels.EmailTokenDoc) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.created = append(g.created, d)
	return nil
}
func (g *gateEmailTokenRepo) GetByHash(context.Context, string) (*authModels.EmailTokenDoc, error) {
	panic("GetByHash not used in these tests")
}
func (g *gateEmailTokenRepo) MarkUsed(context.Context, string) error {
	panic("MarkUsed not used in these tests")
}
func (g *gateEmailTokenRepo) InvalidateByUserAndPurpose(context.Context, string, string) error {
	return nil
}
func (g *gateEmailTokenRepo) DeleteAllByUser(context.Context, string) (int64, error) {
	panic("DeleteAllByUser not used in these tests")
}

// ===== login-lockout fixtures =====
//
// One builder behind every newLockoutTestService* constructor: a
// gatesEnv with the attempt counter wired, a Verify-counting password
// service, and one seeded account per non-success branch of Login. The
// constructors are thin projections of it so each test names only the
// handle it asserts on.

// correctTestPassword is the ONE password the fixtures seed. Anything
// else handed to Login is a wrong password by construction.
const correctTestPassword = "correct horse battery staple"

// knownTestUserUUID is the fixed UUID the lockout fixture assigns to
// "known@example.com" (instead of activeUser's random one) so a test
// that only has a UUID to work with — ChangePassword,
// ConfirmPasswordWithSecurity — can reach that seeded account directly.
const knownTestUserUUID = "018f0000-0000-7000-8000-00000000b055"

// countingPasswordService counts Verify calls while delegating every
// method to a real argon2id PasswordService. The branch-cost test is
// about the actual verification, so a stub that skipped the KDF would
// measure nothing — this wraps, it does not replace.
type countingPasswordService struct {
	PasswordService
	mu       sync.Mutex
	verifies int
}

func (c *countingPasswordService) Verify(plaintext, encoded string) (bool, error) {
	c.mu.Lock()
	c.verifies++
	c.mu.Unlock()
	return c.PasswordService.Verify(plaintext, encoded)
}

func (c *countingPasswordService) verifyCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.verifies
}

// argon2id at the production parameters costs tens of milliseconds, and
// every fixture seeds the same literal — hash it once for the package.
var (
	lockoutHashOnce sync.Once
	lockoutHash     string
	lockoutHashErr  error
)

func lockoutPasswordHash(t *testing.T, pwd PasswordService) string {
	t.Helper()
	lockoutHashOnce.Do(func() { lockoutHash, lockoutHashErr = pwd.Hash(correctTestPassword) })
	if lockoutHashErr != nil {
		t.Fatalf("hash %q: %v", correctTestPassword, lockoutHashErr)
	}
	return lockoutHash
}

// lockoutFixture bundles the handles the lockout tests reach into.
type lockoutFixture struct {
	env     *gatesEnv
	users   *gateUserFake
	counter *MemoryAttemptCounter
	pwd     *countingPasswordService
}

// newLockoutFixture wires an operator-audience service whose account
// threshold is `threshold`. The ADDRESS pair is deliberately left at its
// 100/15m defaults: the point of the separate scope is that it does not
// move with the account threshold.
func newLockoutFixture(t *testing.T, threshold int) *lockoutFixture {
	t.Helper()
	counter, ok := NewMemoryAttemptCounter().(*MemoryAttemptCounter)
	if !ok {
		t.Fatal("NewMemoryAttemptCounter no longer returns *MemoryAttemptCounter")
	}
	pwd := &countingPasswordService{}
	env := newGatesEnv(t, PolicyAudienceOperator, map[string]string{
		"accountLockoutThreshold": strconv.Itoa(threshold),
	}, nil, func(cfg *PasswordAuthConfig) {
		pwd.PasswordService = cfg.PasswordService
		cfg.PasswordService = pwd
		cfg.AttemptCounter = counter
	})

	// One account per non-success branch of Login, in the order Login
	// reaches them.
	hash := lockoutPasswordHash(t, env.pwd)
	known := activeUser("known@example.com", hash)
	known.UUID = knownTestUserUUID
	env.users.seed(known)

	inactive := activeUser("inactive@example.com", hash)
	inactive.IsActive = false
	env.users.seed(inactive)

	principal := activeUser("svc@example.com", hash)
	principal.Kind = iface.UserKindService
	env.users.seed(principal)

	env.users.seed(activeUser("oauthonly@example.com", ""))

	locked := activeUser("locked@example.com", hash)
	future := time.Now().Add(time.Hour)
	locked.LockedUntil = &future
	env.users.seed(locked)

	return &lockoutFixture{env: env, users: env.users, counter: counter, pwd: pwd}
}

func newLockoutTestService(t *testing.T, threshold int) *PasswordAuthService {
	t.Helper()
	return newLockoutFixture(t, threshold).env.auth
}

func newLockoutTestServiceWithPassword(t *testing.T, threshold int) (*PasswordAuthService, *countingPasswordService) {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	return f.env.auth, f.pwd
}

func newLockoutTestServiceWithCounter(t *testing.T, threshold int) (*PasswordAuthService, *MemoryAttemptCounter) {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	return f.env.auth, f.counter
}

func newLockoutTestServiceWithUsers(t *testing.T, threshold int) (*PasswordAuthService, *gateUserFake) {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	return f.env.auth, f.users
}

// newLockoutTestServiceWithAudit exposes the fixture's gateAuditSink so a
// test can assert a failure branch left the right row behind.
func newLockoutTestServiceWithAudit(t *testing.T, threshold int) (*PasswordAuthService, *gateAuditSink) {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	return f.env.auth, f.env.audit
}

// newLockoutTestServiceWithFailingCounter drives the documented
// fail-open path: every counter call reports the store is unavailable,
// so only the durable FailedLoginCount rule is left.
func newLockoutTestServiceWithFailingCounter(t *testing.T, threshold int) (*PasswordAuthService, *gateUserFake) {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	f.counter.FailWith(errors.New("attempt counter store unavailable"))
	return f.env.auth, f.users
}

// sameSentinel reports whether two Login answers are the SAME answer.
// errors.Is in either direction covers a sentinel against a sentinel or
// against a wrapper of it. It does NOT cover two distinct lockedError
// values — each carries its own Retry-After, and neither is the other's
// target — yet those are the same answer on the wire, so both sides are
// collapsed onto their login sentinel first.
func sameSentinel(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if errors.Is(a, b) || errors.Is(b, a) {
		return true
	}
	sa, sb := loginSentinel(a), loginSentinel(b)
	return sa != nil && sa == sb
}

// loginSentinel maps a Login error onto the package sentinel that
// decides its wire status, or nil when it is none of them.
func loginSentinel(err error) error {
	for _, sentinel := range []error{
		ErrAccountLocked,
		ErrInvalidCredentials,
		ErrEmailNotVerified,
		ErrLoginDisabled,
		ErrPasswordLoginDisabled,
		ErrCountryBlocked,
	} {
		if errors.Is(err, sentinel) {
			return sentinel
		}
	}
	return nil
}

func (r *gateSessionRepo) GetActiveByUUIDs(context.Context, []string) ([]*authModels.AuthSessionDoc, error) {
	panic("not used")
}
