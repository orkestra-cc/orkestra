package handlers

// The public login-completion route counted a guess only AFTER verifying
// it, on both of its counters: the per-challenge counter and the outer cap
// per (audience, user). Requests that arrive together all pass both peeks
// and are all verified: a parallel burst got one TOTP guess per request,
// on one challenge or spread over several. These tests hold every
// verification at a gate until each request of the burst has either
// reached it or answered, so the interleaving is the worst one, every time.

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/orkestra/backend/internal/core/auth/services"
)

// gatedMFA refuses every code, counts the verifications, and holds each one
// until release is closed.
type gatedMFA struct {
	services.MFAService
	mu       sync.Mutex
	verifies int
	entered  chan struct{}
	release  chan struct{}
}

func newGatedMFA(burst int) *gatedMFA {
	return &gatedMFA{entered: make(chan struct{}, burst), release: make(chan struct{})}
}

func (g *gatedMFA) Verify(context.Context, string, string) error {
	g.mu.Lock()
	g.verifies++
	g.mu.Unlock()
	g.entered <- struct{}{}
	<-g.release
	return services.ErrMFAInvalidCode
}

func (g *gatedMFA) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.verifies
}

// runMFABurst starts one LoginVerify per challenge id, waits until each has
// reached the gate or answered, opens the gate and returns the statuses.
func runMFABurst(t *testing.T, h *MFAHandler, g *gatedMFA, ids []string) []int {
	t.Helper()
	statuses := make([]int, len(ids))
	done := make(chan struct{}, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			req := &MFALoginVerifyRequest{}
			req.Body.ChallengeID = id
			req.Body.Code = "000000"
			_, err := h.LoginVerify(context.Background(), req)
			if err == nil {
				statuses[i] = http.StatusOK
			} else {
				var se huma.StatusError
				if errors.As(err, &se) {
					statuses[i] = se.GetStatus()
				}
			}
			done <- struct{}{}
		}(i, id)
	}
	timeout := time.After(30 * time.Second)
	for n := 0; n < len(ids); n++ {
		select {
		case <-g.entered:
		case <-done:
		case <-timeout:
			t.Fatalf("burst stuck after %d of %d requests", n, len(ids))
		}
	}
	close(g.release)
	wg.Wait()
	return statuses
}

// One challenge, a parallel burst: at most MFAMaxAttempts codes verified,
// even with no outer cap wired (the per-challenge counter is then the only
// bound, as the route's own comment says).
func TestLoginVerify_ParallelBurstOnOneChallengeIsBoundedByItsBudget(t *testing.T) {
	const burst = 4 * services.MFAMaxAttempts
	g := newGatedMFA(burst)
	challenges := newChallengeService(t)
	h := NewMFAHandler(g, challenges, completionJWT{}, completionUsers{}, &completionIssuer{}, "cookie", "", false)
	ch := newOAuthLoginChallenge(t, challenges, "u-burst-one")

	ids := make([]string, burst)
	for i := range ids {
		ids[i] = ch.ID
	}
	statuses := runMFABurst(t, h, g, ids)

	if n := g.count(); n > services.MFAMaxAttempts {
		t.Fatalf("%d codes verified on one challenge in a burst of %d, want at most %d", n, burst, services.MFAMaxAttempts)
	}
	for i, s := range statuses {
		if s != http.StatusUnauthorized {
			t.Fatalf("request %d: status %d, want 401", i, s)
		}
	}
	if _, err := challenges.Peek(context.Background(), ch.ID); err == nil {
		t.Fatal("a challenge whose budget is spent must be gone")
	}
}

// Several challenges of the same user (a password holder mints one per
// login), a parallel burst across them: the outer cap bounds the total.
func TestLoginVerify_ParallelBurstAcrossChallengesIsBoundedByTheOuterCap(t *testing.T) {
	const perChallenge = services.MFAMaxAttempts
	const challengesN = 4
	g := newGatedMFA(perChallenge * challengesN)
	challenges := newChallengeService(t)
	h := NewMFAHandler(g, challenges, completionJWT{}, completionUsers{}, &completionIssuer{}, "cookie", "", false)
	counter := services.NewMemoryAttemptCounter()
	h.SetVerifyAttemptCounter(counter, services.PolicyAudienceOperator)
	const user = "u-burst-many"

	var ids []string
	for c := 0; c < challengesN; c++ {
		ch := newOAuthLoginChallenge(t, challenges, user)
		for i := 0; i < perChallenge; i++ {
			ids = append(ids, ch.ID)
		}
	}
	statuses := runMFABurst(t, h, g, ids)

	if n := g.count(); n > services.MFALoginLimit.Threshold {
		t.Fatalf("%d codes verified across %d challenges, want at most %d (the outer cap)", n, challengesN, services.MFALoginLimit.Threshold)
	}
	for i, s := range statuses {
		if s != http.StatusUnauthorized && s != http.StatusTooManyRequests {
			t.Fatalf("request %d: status %d, want 401 or 429", i, s)
		}
	}
	// The next request meets the cap, as after a serial run.
	next := newOAuthLoginChallenge(t, challenges, user)
	g2 := &gatedMFA{entered: make(chan struct{}, 1), release: make(chan struct{})}
	close(g2.release)
	h.mfa = g2
	if status, err := callLoginVerify(t, h, next.ID, "000000"); status != http.StatusTooManyRequests {
		t.Fatalf("after the burst: status %d (%v), want 429", status, err)
	}
	if g2.count() != 0 {
		t.Fatal("a capped caller must not get a code verified")
	}
}
