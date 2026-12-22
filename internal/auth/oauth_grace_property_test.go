package auth

import (
	"math/rand"
	"strconv"
	"testing"
	"time"
)

// TestOAuthRefreshGraceStateMachineProperties verifies core security & liveness invariants
// across deterministic randomized sequences of rotation, grace, replay, and clock skew.
func TestOAuthRefreshGraceStateMachineProperties(t *testing.T) {
	rng := rand.New(rand.NewSource(20261222))

	for _, cfg := range []struct {
		windowSec int
		maxUses   int
	}{
		{30, 1},
		{60, 2},
		{120, 3},
		{0, 0},
	} {
		t.Run("window="+strconv.Itoa(cfg.windowSec)+"_uses="+strconv.Itoa(cfg.maxUses), func(t *testing.T) {
			t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_SECONDS", strconv.Itoa(cfg.windowSec))
			t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_MAX_USES", strconv.Itoa(cfg.maxUses))

			if got := oauthRefreshGraceWindowDuration(); got != time.Duration(cfg.windowSec)*time.Second {
				t.Fatalf("grace window = %v, want %ds", got, cfg.windowSec)
			}
			if got := oauthRefreshGraceLimit(); got != uint32(cfg.maxUses) {
				t.Fatalf("grace limit = %d, want %d", got, cfg.maxUses)
			}

			for trial := 0; trial < 200; trial++ {
				curGen := uint64(1 + rng.Intn(8))
				rotatedAtMs := int64(1_700_000_000_000)
				used := uint32(rng.Intn(5))
				grant := OAuthGrant{
					CurrentGeneration:     curGen,
					LastRotatedAtMs:       rotatedAtMs,
					RefreshGraceUsedCount: used,
				}
				// Sample delta from [-5s, (windowSec+30)s]
				deltaMs := int64(rng.Intn((cfg.windowSec+35)*1000)) - 5000
				nowMs := rotatedAtMs + deltaMs
				// Sample candidate token generation around curGen
				candGen := uint64(0)
				if curGen > 0 {
					offset := rng.Intn(5) // 0..4 generations behind
					if uint64(offset) <= curGen {
						candGen = curGen - uint64(offset)
					}
				}

				_, ok := canAcceptRefreshGrace(grant, candGen, nowMs)

				// Invariant 1: N-2 or older (or >= N) is NEVER accepted via grace.
				if curGen <= 1 || candGen != curGen-1 {
					if ok {
						t.Fatalf("invariant 1 violated: curGen=%d candGen=%d accepted", curGen, candGen)
					}
					continue
				}
				// Invariant 2: Uses at or above limit NEVER accepted.
				if used >= uint32(cfg.maxUses) {
					if ok {
						t.Fatalf("invariant 2 violated: used=%d limit=%d accepted", used, cfg.maxUses)
					}
					continue
				}
				// Invariant 3: Negative clock skew or expired window NEVER accepted.
				windowMs := int64(cfg.windowSec) * 1000
				if deltaMs < 0 || deltaMs > windowMs {
					if ok {
						t.Fatalf("invariant 3 violated: deltaMs=%d windowMs=%d accepted", deltaMs, windowMs)
					}
					continue
				}
				// Invariant 4: Valid N-1 within [0, windowMs] and under limit MUST be accepted.
				if !ok {
					t.Fatalf("invariant 4 violated: valid grace rejected (curGen=%d candGen=%d used=%d/%d deltaMs=%d/%d)",
						curGen, candGen, used, cfg.maxUses, deltaMs, windowMs)
				}
			}
		})
	}
}

func TestOAuthRefreshGraceEnvBounds(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_SECONDS", "9999")
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_MAX_USES", "99")
	if got := oauthRefreshGraceWindowDuration(); got != 300*time.Second {
		t.Fatalf("upper bound window = %v, want 300s", got)
	}
	if got := oauthRefreshGraceLimit(); got != 10 {
		t.Fatalf("upper bound limit = %d, want 10", got)
	}

	t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_SECONDS", "invalid")
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_GRACE_MAX_USES", "-3")
	if got := oauthRefreshGraceWindowDuration(); got != oauthRefreshGraceWindow {
		t.Fatalf("invalid window fallback = %v, want %v", got, oauthRefreshGraceWindow)
	}
	if got := oauthRefreshGraceLimit(); got != oauthRefreshGraceMaxUses {
		t.Fatalf("invalid limit fallback = %d, want %d", got, oauthRefreshGraceMaxUses)
	}
}
