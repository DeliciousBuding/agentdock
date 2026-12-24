package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/uvwt/agentdock/internal/auth"
	"github.com/uvwt/agentdock/internal/config"
)

type oauthHTTPTokenPayload struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
}

func oauthEnvTestConfig(t *testing.T) config.Config {
	t.Helper()
	home := t.TempDir()
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatalf("config.FromEnv() error = %v", err)
	}
	cfg.AgentDockHome = filepath.Join(home, ".agentdock")
	cfg.AgentDockDefaultDir = filepath.Join(home, "AgentDock")
	cfg.OAuthEnabled = true
	cfg.OAuthServerURL = "https://agentdock.example"
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	return cfg
}

func postOAuthRefresh(t *testing.T, cfg config.Config, store *auth.OAuthStore, clientID, refreshToken string) *httptest.ResponseRecorder {
	t.Helper()
	return postTokenRequest(t, cfg, store, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
		"resource":      {cfg.OAuthServerURL + "/mcp"},
	})
}

func decodeOAuthHTTPToken(t *testing.T, response *httptest.ResponseRecorder) oauthHTTPTokenPayload {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("token response status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload oauthHTTPTokenPayload
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode token response: %v; body=%s", err, response.Body.String())
	}
	if payload.AccessToken == "" || payload.RefreshToken == "" || payload.TokenType != "Bearer" || payload.Scope != mcpOAuthScope {
		t.Fatalf("token response payload = %#v", payload)
	}
	return payload
}

func TestOAuthHTTPRefreshRotationDefaultsToStrictRotation(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_PASSWORD", "")
	t.Setenv("AGENTDOCK_OAUTH_TOKEN_SECRET", "token-signing-secret")
	t.Setenv("AGENTDOCK_OAUTH_ACCESS_TOKEN_TTL", "")
	t.Setenv("AGENTDOCK_OAUTH_ACCESS_TOKEN_TTL_SECONDS", "")
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "")
	cfg := oauthEnvTestConfig(t)
	store := auth.NewOAuthStore()
	clientID := oauthRegisteredClientID(t, store, oauthTestRedirect)
	authorizeValues := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {oauthTestRedirect},
		"code_challenge":        {oauthTestChallenge},
		"code_challenge_method": {"S256"},
		"resource":              {cfg.OAuthServerURL + "/mcp"},
		"state":                 {"rotation-default"},
	}
	initial := decodeOAuthHTTPToken(t, issueOAuthTokenForClient(t, cfg, store, clientID, authorizeValues))
	if initial.ExpiresIn != 3600 {
		t.Fatalf("default expires_in = %d, want 3600", initial.ExpiresIn)
	}
	firstRefresh := decodeOAuthHTTPToken(t, postOAuthRefresh(t, cfg, store, clientID, initial.RefreshToken))
	if firstRefresh.RefreshToken == initial.RefreshToken || firstRefresh.AccessToken == initial.AccessToken {
		t.Fatalf("default rotation did not rotate tokens: initial=%#v refreshed=%#v", initial, firstRefresh)
	}
	if firstRefresh.ExpiresIn != 3600 {
		t.Fatalf("default refreshed expires_in = %d, want 3600", firstRefresh.ExpiresIn)
	}
	secondRefresh := decodeOAuthHTTPToken(t, postOAuthRefresh(t, cfg, store, clientID, firstRefresh.RefreshToken))
	if secondRefresh.RefreshToken == firstRefresh.RefreshToken {
		t.Fatal("default rotation did not rotate the second refresh token")
	}
	// N-2 replay still revokes grant in default strict rotation mode.
	assertOAuthError(t, postOAuthRefresh(t, cfg, store, clientID, initial.RefreshToken), http.StatusBadRequest, "invalid_grant")
	if authorizedOAuthRequest(t, cfg, store, secondRefresh.AccessToken) {
		t.Fatal("default rotation replay did not revoke current access token")
	}
}

func authorizedOAuthRequest(t *testing.T, cfg config.Config, store *auth.OAuthStore, accessToken string) bool {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, cfg.OAuthServerURL+"/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+accessToken)
	ctx := auth.WithOAuthRequest(request.Context(), cfg.OAuthServerURL, cfg.OAuthServerURL+"/mcp", "")
	return authorizedOAuthForContext(t, request.WithContext(ctx), cfg, store)
}

func authorizedOAuthForContext(t *testing.T, request *http.Request, cfg config.Config, store *auth.OAuthStore) bool {
	t.Helper()
	issuer := cfg.OAuthServerURL
	_, err := newOAuthProtocolServer(cfg, store).ValidationBearerToken(request.WithContext(auth.WithOAuthRequest(request.Context(), issuer, issuer+"/mcp", "")))
	return err == nil
}

func TestOAuthHTTPRefreshRotationDisabledAndAccessTokenTTLSeconds(t *testing.T) {
	t.Setenv("AGENTDOCK_OAUTH_PASSWORD", "")
	t.Setenv("AGENTDOCK_OAUTH_TOKEN_SECRET", "token-signing-secret")
	t.Setenv("AGENTDOCK_OAUTH_ACCESS_TOKEN_TTL", "24h")
	t.Setenv("AGENTDOCK_OAUTH_ACCESS_TOKEN_TTL_SECONDS", "86400")
	t.Setenv("AGENTDOCK_OAUTH_REFRESH_ROTATION", "false")
	cfg := oauthEnvTestConfig(t)
	if cfg.OAuthAccessTokenTTLSeconds != 86400 || cfg.OAuthAccessTokenNeverExpires {
		t.Fatalf("config TTL = (%d, never=%v), want (86400, false)", cfg.OAuthAccessTokenTTLSeconds, cfg.OAuthAccessTokenNeverExpires)
	}
	store := auth.NewOAuthStore()
	clientID := oauthRegisteredClientID(t, store, oauthTestRedirect)
	resource := cfg.OAuthServerURL + "/mcp"
	initial := decodeOAuthHTTPToken(t, issueOAuthTokenForClient(t, cfg, store, clientID, url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {oauthTestRedirect},
		"code_challenge":        {oauthTestChallenge},
		"code_challenge_method": {"S256"},
		"resource":              {resource},
		"state":                 {"rotation-off"},
	}))
	if initial.ExpiresIn != 86400 {
		t.Fatalf("initial expires_in = %d, want 86400", initial.ExpiresIn)
	}
	originalRefresh := initial.RefreshToken
	currentAccess := initial.AccessToken
	for round := 0; round < 4; round++ {
		refreshed := decodeOAuthHTTPToken(t, postOAuthRefresh(t, cfg, store, clientID, originalRefresh))
		if refreshed.RefreshToken != originalRefresh {
			t.Fatalf("round %d refresh_token = %q, want original refresh token %q", round, refreshed.RefreshToken, originalRefresh)
		}
		if refreshed.AccessToken == currentAccess {
			t.Fatalf("round %d did not issue a new access token", round)
		}
		if refreshed.ExpiresIn != 86400 {
			t.Fatalf("round %d expires_in = %d, want 86400", round, refreshed.ExpiresIn)
		}
		currentAccess = refreshed.AccessToken
	}

	// 响应必须原样返回当前 refresh_token 字段，而不仅是在表单环绕下省略字段。
	rawResponse := postOAuthRefresh(t, cfg, store, clientID, originalRefresh)
	if rawResponse.Code != http.StatusOK {
		t.Fatalf("refresh response status = %d, body = %s", rawResponse.Code, rawResponse.Body.String())
	}
	var responseObject map[string]any
	if err := json.Unmarshal(rawResponse.Body.Bytes(), &responseObject); err != nil {
		t.Fatal(err)
	}
	if got, ok := responseObject["refresh_token"].(string); !ok || got != originalRefresh {
		t.Fatalf("refresh response refresh_token = %#v, want original token present", responseObject["refresh_token"])
	}
	currentAccess = responseObject["access_token"].(string)

	// 新签发 access token 的存储 TTL 与响应 expires_in 一致（86400s）。
	info, err := store.GetByAccess(context.Background(), currentAccess)
	if err != nil || info == nil {
		t.Fatalf("GetByAccess() = (%v, %v), want stored access token", info, err)
	}
	if lifetime := info.GetAccessExpiresIn(); lifetime < 86390*time.Second || lifetime > 86400*time.Second {
		t.Fatalf("stored access lifetime = %v, want about 86400s", lifetime)
	}
	if !authorizedOAuthRequest(t, cfg, store, currentAccess) {
		t.Fatal("refreshed access token was rejected")
	}

	// 手动撤销整条 grant 后，同一 refresh_token 刷新和 access token 访问都必须被拒绝。
	if err := store.RemoveByAccess(context.Background(), currentAccess); err != nil {
		t.Fatalf("RemoveByAccess() error = %v", err)
	}
	assertOAuthError(t, postOAuthRefresh(t, cfg, store, clientID, originalRefresh), http.StatusBadRequest, "invalid_grant")
	if authorizedOAuthRequest(t, cfg, store, currentAccess) {
		t.Fatal("revoked grant access token was accepted")
	}
}
