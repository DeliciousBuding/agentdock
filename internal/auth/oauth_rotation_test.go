package auth

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOAuthRefreshRotationDefaultsToStrictRotation(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "")

	store := NewOAuthStore()
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)

	first := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)
	second := refreshWithFramework(t, manager, clientID, ctx, first.Refresh)
	if second.Refresh == "" || second.Refresh == first.Refresh || second.Access == first.Access {
		t.Fatalf("default rotation did not rotate tokens: first=%#v second=%#v", first, second)
	}
	third := refreshWithFramework(t, manager, clientID, ctx, second.Refresh)
	if third.Refresh == second.Refresh {
		t.Fatal("default rotation did not rotate the second refresh token")
	}
	// 默认轮换下 N-2 refresh token 仍立即触发重放吊销（N-1 仅允许受控宽限一次）。
	if _, err := manager.RefreshAccessToken(ctx, refreshRequest(first.Refresh, clientID, frameworkTestResource)); err == nil {
		t.Fatal("default rotation accepted the N-2 refresh token")
	}
	if _, err := manager.LoadAccessToken(ctx, third.Access); err == nil {
		t.Fatal("default rotation replay did not revoke the current access token")
	}
}

func TestOAuthRefreshRotationDisabledEnvValues(t *testing.T) {
	for _, value := range []string{"false", "0", "off", " FALSE ", "Off"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", value)
			if oauthRefreshRotationEnabled() {
				t.Fatalf("AGENTDOCK_OAUTH_REFRESH_ROTATION=%q kept rotation enabled", value)
			}
		})
	}
	for _, value := range []string{"", "true", "1", "on", "invalid"} {
		t.Run("enabled-"+value, func(t *testing.T) {
			t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", value)
			if !oauthRefreshRotationEnabled() {
				t.Fatalf("AGENTDOCK_OAUTH_REFRESH_ROTATION=%q disabled rotation", value)
			}
		})
	}
}

func TestOAuthRefreshRotationDisabledKeepsRefreshTokenAndAllowsRepeatedDelayedRefresh(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	defer slog.SetDefault(previousLogger)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")

	store := NewOAuthStore()
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)

	first := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)
	if first.Refresh == "" {
		t.Fatal("initial authorization did not issue a refresh token")
	}
	claims, ok := store.verifyRefreshToken(first.Refresh)
	if !ok || claims.Generation != 1 {
		t.Fatalf("initial refresh claims = (%#v, %v), want generation 1", claims, ok)
	}

	// 模拟 refresh_token 远早于当前时间签发（超过旧 30s 轮换重放宽限）：关闭轮换后多次刷新仍应成功。
	store.mu.Lock()
	grant := store.grants[claims.GrantID]
	grant.RefreshIssuedAt = time.Now().Add(-24 * time.Hour).Unix()
	grant.LastRotatedAtMs = time.Now().Add(-24 * time.Hour).UnixMilli()
	originalExpiresAt := grant.ExpiresAt
	store.grants[claims.GrantID] = grant
	store.mu.Unlock()

	previousAccess := first.Access
	for round := 0; round < 5; round++ {
		refreshed := refreshWithFramework(t, manager, clientID, ctx, first.Refresh)
		if refreshed.Refresh != first.Refresh {
			t.Fatalf("round %d: refresh token rotated or omitted: got %q want original", round, refreshed.Refresh)
		}
		if refreshed.Refresh == "" || refreshed.Access == "" || refreshed.Access == previousAccess {
			t.Fatalf("round %d: access token was not freshly issued: %#v", round, refreshed)
		}
		if _, err := manager.LoadAccessToken(ctx, refreshed.Access); err != nil {
			t.Fatalf("round %d: new access token rejected: %v", round, err)
		}
		// 仅紧邻上一代 access 仍可宽限访问，更早的 access 应失效。
		if round > 0 {
			if _, err := manager.LoadAccessToken(ctx, previousAccess); err != nil {
				t.Fatalf("round %d: previous access token rejected inside grace window: %v", round, err)
			}
		}
		previousAccess = refreshed.Access
	}

	store.mu.Lock()
	grant = store.grants[claims.GrantID]
	store.mu.Unlock()
	if grant.Revoked {
		t.Fatalf("grant revoked after repeated refresh rotation-disabled rounds: %#v", grant)
	}
	if grant.CurrentGeneration != 1 {
		t.Fatalf("current generation = %d, want 1", grant.CurrentGeneration)
	}
	if grant.AccessTokenHash == "" || grant.RefreshGraceUsedCount != 0 {
		t.Fatalf("unexpected grant state after repeated refresh: %#v", grant)
	}
	if grant.RefreshIssuedAt != time.Now().Add(-24*time.Hour).Unix() && time.Now().Unix()-grant.RefreshIssuedAt < 23*60*60 {
		t.Fatalf("refresh issued time was reset: %d", grant.RefreshIssuedAt)
	}
	if grant.ExpiresAt != originalExpiresAt {
		t.Fatalf("refresh token expiration changed: got %d want %d", grant.ExpiresAt, originalExpiresAt)
	}

	rawLogs := logs.String()
	for _, secret := range []string{first.Access, first.Refresh, previousAccess, clientID} {
		if secret != "" && strings.Contains(rawLogs, secret) {
			t.Fatalf("refresh logs leaked secret %q: %s", secret, rawLogs)
		}
	}
	records := parseAuthLogRecords(t, rawLogs)
	if hasAuthLogReason(records, "refresh_replay_revoked") {
		t.Fatalf("rotation-disabled refresh logged refresh_replay_revoked: %s", rawLogs)
	}
}

func TestOAuthRefreshRotationDisabledRejectsRevokedAndExpiredGrants(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")

	store := NewOAuthStore()
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)

	first := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)
	if _, err := manager.RefreshAccessToken(ctx, refreshRequest(first.Refresh, clientID, frameworkTestResource)); err != nil {
		t.Fatalf("rotation-disabled refresh error = %v", err)
	}
	claims, ok := store.verifyRefreshToken(first.Refresh)
	if !ok {
		t.Fatal("verifyRefreshToken failed")
	}
	// 手动撤销 grant 后，即使关闭轮换也必须拒绝刷新与访问。
	if err := store.RevokeGrant(claims.GrantID, 90*24*time.Hour); err != nil {
		t.Fatalf("RevokeGrant error = %v", err)
	}
	if _, err := manager.RefreshAccessToken(ctx, refreshRequest(first.Refresh, clientID, frameworkTestResource)); err == nil {
		t.Fatal("revoked grant refresh accepted with rotation disabled")
	}
	if _, err := manager.LoadAccessToken(ctx, first.Access); err == nil {
		t.Fatal("revoked grant access accepted with rotation disabled")
	}

	// 过期的 refresh_token 同样拒绝。
	expired := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)
	expiredClaims, ok := store.verifyRefreshToken(expired.Refresh)
	if !ok {
		t.Fatal("verifyRefreshToken(expired) failed")
	}
	store.mu.Lock()
	grant := store.grants[expiredClaims.GrantID]
	grant.ExpiresAt = time.Now().Add(-time.Second).Unix()
	store.grants[expiredClaims.GrantID] = grant
	store.mu.Unlock()
	if _, err := manager.RefreshAccessToken(ctx, refreshRequest(expired.Refresh, clientID, frameworkTestResource)); err == nil {
		t.Fatal("expired refresh token accepted with rotation disabled")
	}
}

func TestOAuthRefreshRotationDisabledConcurrentRefreshAndPersistentReload(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")
	path := filepath.Join(t.TempDir(), "oauth", "state-v1.json")
	store, err := NewPersistentOAuthStore(path, frameworkTestKey)
	if err != nil {
		t.Fatal(err)
	}
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)
	issued := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)

	const workers = 6
	results := make([]oauthFrameworkTokens, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			info, refreshErr := manager.RefreshAccessToken(ctx, refreshRequest(issued.Refresh, clientID, frameworkTestResource))
			errs[idx] = refreshErr
			if refreshErr == nil {
				results[idx] = oauthFrameworkTokens{Access: info.GetAccess(), Refresh: info.GetRefresh()}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d refresh error = %v", i, errs[i])
		}
		if results[i].Refresh != issued.Refresh {
			t.Fatalf("worker %d refresh token = %q, want original", i, results[i].Refresh)
		}
	}

	// state-v1.json 必须保持版本兼容且不含明文令牌。
	rawState, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), issued.Access) || strings.Contains(string(rawState), issued.Refresh) {
		t.Fatal("state-v1.json persisted raw token")
	}
	var version struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(rawState, &version); err != nil {
		t.Fatal(err)
	}
	if version.Version != oauthStateVersion {
		t.Fatalf("state version = %d, want %d", version.Version, oauthStateVersion)
	}

	// 重启重载后继续使用同一 refresh token 刷新；当前有效 access 也保持可用。
	reloaded, err := NewPersistentOAuthStore(path, frameworkTestKey)
	if err != nil {
		t.Fatal(err)
	}
	reloadedManager, _ := newOAuthFrameworkTestManagerForClient(t, reloaded, clientID)
	after := refreshWithFramework(t, reloadedManager, clientID, ctx, issued.Refresh)
	if after.Refresh != issued.Refresh {
		t.Fatalf("refresh token after reload = %q, want original", after.Refresh)
	}
	if _, err := reloadedManager.LoadAccessToken(ctx, after.Access); err != nil {
		t.Fatalf("reloaded access token rejected: %v", err)
	}

	// 恢复默认严格轮换后，旧状态中的世代仍按严格规则推进。
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "true")
	rotated := refreshWithFramework(t, reloadedManager, clientID, ctx, issued.Refresh)
	if rotated.Refresh == "" || rotated.Refresh == issued.Refresh {
		t.Fatalf("rotation re-enabled did not rotate refresh token: %#v", rotated)
	}
	claims, ok := reloaded.verifyRefreshToken(rotated.Refresh)
	if !ok || claims.Generation != 2 {
		t.Fatalf("rotated refresh claims = (%#v, %v), want generation 2 from unchanged source generation 1", claims, ok)
	}
}

func TestOAuthRefreshRotationDisabledDoesNotRevokeGrantOnStaleGenerationToken(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "true")
	store := NewOAuthStore()
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)

	gen1 := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)
	gen2 := refreshWithFramework(t, manager, clientID, ctx, gen1.Refresh)

	// 升级前已轮换到 gen2 的 grant：升级并关闭轮换后，旧 gen1 token 被拒绝但不应吊销整条 grant。
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")
	if _, err := manager.RefreshAccessToken(ctx, refreshRequest(gen1.Refresh, clientID, frameworkTestResource)); err == nil {
		t.Fatal("stale generation refresh token accepted with rotation disabled")
	}
	gen2Claims, ok := store.verifyRefreshToken(gen2.Refresh)
	if !ok {
		t.Fatal("verifyRefreshToken(gen2) failed")
	}
	store.mu.Lock()
	grant := store.grants[gen2Claims.GrantID]
	store.mu.Unlock()
	if grant.Revoked {
		t.Fatalf("stale generation token revoked grant with rotation disabled: %#v", grant)
	}
	// 当前代 refresh_token 继续可用且仍返回原 refresh_token。
	refreshed := refreshWithFramework(t, manager, clientID, ctx, gen2.Refresh)
	if refreshed.Refresh != gen2.Refresh {
		t.Fatalf("current refresh token = %q, want original", refreshed.Refresh)
	}
	if _, err := manager.LoadAccessToken(ctx, refreshed.Access); err != nil {
		t.Fatalf("new access token rejected: %v", err)
	}
}

func TestOAuthRefreshRotationDisabledLoadsLegacyStateV1Grant(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")
	path := filepath.Join(t.TempDir(), "oauth", "legacy-state-v1.json")
	store, err := NewPersistentOAuthStore(path, frameworkTestKey)
	if err != nil {
		t.Fatal(err)
	}
	manager, clientID := newOAuthFrameworkTestManager(t, store)
	ctx := oauthFrameworkTestContext(clientID, frameworkTestResource)
	issued := authorizeAndExchangeWithFramework(t, manager, clientID, ctx)

	// 去掉 fork 新增的可选字段，模拟上游 f847013 正在运行的旧 state-v1.json。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	for _, entry := range state["grants"].(map[string]any) {
		grant := entry.(map[string]any)
		for _, key := range []string{
			"last_rotated_at_ms",
			"previous_access_token_hash",
			"previous_access_generation",
			"previous_access_grace_until",
			"refresh_grace_anchor_gen",
			"refresh_grace_used_count",
		} {
			delete(grant, key)
		}
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), issued.Access) || strings.Contains(string(encoded), issued.Refresh) {
		t.Fatal("legacy state file contains raw token")
	}

	reloaded, err := NewPersistentOAuthStore(path, frameworkTestKey)
	if err != nil {
		t.Fatalf("reload legacy state-v1.json with rotation disabled: %v", err)
	}
	reloadedManager, _ := newOAuthFrameworkTestManagerForClient(t, reloaded, clientID)
	if _, err := reloadedManager.LoadAccessToken(ctx, issued.Access); err != nil {
		t.Fatalf("legacy grant current access token rejected: %v", err)
	}
	refreshed := refreshWithFramework(t, reloadedManager, clientID, ctx, issued.Refresh)
	if refreshed.Refresh != issued.Refresh {
		t.Fatalf("legacy grant refresh token = %q, want original", refreshed.Refresh)
	}
	if _, err := reloadedManager.LoadAccessToken(ctx, refreshed.Access); err != nil {
		t.Fatalf("legacy grant refreshed access token rejected: %v", err)
	}
}
