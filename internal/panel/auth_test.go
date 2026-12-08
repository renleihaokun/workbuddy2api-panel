package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

const testPanelAPIKey = "test-api-key"

func testAuthConfig(mode panelauth.Mode, hash string) panelauth.Config {
	return panelauth.Config{
		Mode:          mode,
		PasswordHash:  hash,
		SessionTTL:    time.Hour,
		SessionIdle:   30 * time.Minute,
		CookieSecure:  panelauth.CookieSecureNever,
		LoginMaxFails: 3,
		LoginLockout:  10 * time.Minute,
	}
}

func newPasswordPanel(t *testing.T) *Panel {
	t.Helper()
	hash, err := panelauth.Hash("correct password 123")
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		Auth:    testAuthConfig(panelauth.ModePassword, hash),
	})
}

func doLogin(t *testing.T, p *Panel, secret string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"secret": secret})
	req := httptest.NewRequest(http.MethodPost, "/panel/api/auth/login", strings.NewReader(string(body)))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeaderName, "1")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	return rec
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

func doAuthed(t *testing.T, p *Panel, method, path, body string, cookie *http.Cookie, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf {
		req.Header.Set(csrfHeaderName, "1")
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	return rec
}

func TestPanelAuthStateIsPublicAndDoesNotLeakSecrets(t *testing.T) {
	p := newPasswordPanel(t)
	rec := doAuthed(t, p, http.MethodGet, "/panel/api/auth/state", "", nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"mode":"password"`) {
		t.Errorf("state body missing mode: %s", body)
	}
	if strings.Contains(body, "correct password") || strings.Contains(body, "pbkdf2-sha256") {
		t.Errorf("state leaked credential material: %s", body)
	}
}

func TestPanelPasswordLoginSetsHttpOnlyLaxCookie(t *testing.T) {
	p := newPasswordPanel(t)
	rec := doLogin(t, p, "correct password 123")
	if rec.Code != http.StatusOK {
		t.Fatalf("login code=%d body=%s", rec.Code, rec.Body.String())
	}
	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("login did not set session cookie")
	}
	if !c.HttpOnly {
		t.Error("cookie must be HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite=%v want Lax", c.SameSite)
	}
	if c.Path != "/panel" {
		t.Errorf("Path=%q want /panel", c.Path)
	}
	if c.Value == "" {
		t.Error("empty cookie value")
	}
}

func TestPanelSessionPersistsAcrossRestartAndPolicyUpdateKeepsSession(t *testing.T) {
	hash, err := panelauth.Hash("correct password 123")
	if err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(t.TempDir(), "panel-sessions.json")
	live := livecfg.New(livecfg.Snapshot{
		APIKey: testPanelAPIKey,
		PanelAuth: panelauth.Config{
			Mode:         panelauth.ModePassword,
			PasswordHash: hash,
			SessionTTL:   30 * 24 * time.Hour,
			SessionIdle:  0,
			CookieSecure: panelauth.CookieSecureNever,
		},
	})
	makePanel := func() *Panel {
		return New(Config{
			Version:     "test",
			APIKey:      testPanelAPIKey,
			SessionFile: sessFile,
			Live:        live,
			SaveConfig: func(raw []byte) ([]string, error) {
				var patch map[string]any
				if err := json.Unmarshal(raw, &patch); err != nil {
					return nil, err
				}
				authPatch := patch["panel"].(map[string]any)["auth"].(map[string]any)
				snap := live.Load()
				if v, ok := authPatch["session_ttl"].(string); ok {
					d, err := time.ParseDuration(v)
					if err != nil {
						return nil, err
					}
					snap.PanelAuth.SessionTTL = d
				}
				if v, ok := authPatch["session_idle"].(string); ok {
					d, err := time.ParseDuration(v)
					if err != nil {
						return nil, err
					}
					snap.PanelAuth.SessionIdle = d
				}
				live.Store(snap)
				return nil, nil
			},
		})
	}
	p1 := makePanel()
	c := sessionCookie(doLogin(t, p1, "correct password 123"))
	if c == nil {
		t.Fatal("login failed")
	}
	p1.FlushSessions()

	// 模拟进程重启构造新 Panel，旧 Cookie 应继续可用。
	p2 := makePanel()
	rec := doAuthed(t, p2, http.MethodGet, "/panel/api/auth/state", "", c, false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatalf("persisted session rejected after restart: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 只调整会话策略（不改密码）时当前会话保持不掉线。
	rec = doAuthed(t, p2, http.MethodPost, "/panel/api/auth/password",
		`{"current_secret":"correct password 123","session_ttl":"168h","session_idle":"0"}`, c, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("update policy code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"relogin_required":false`) {
		t.Fatalf("expected relogin_required=false: %s", rec.Body.String())
	}
	rec = doAuthed(t, p2, http.MethodGet, "/panel/api/config", "", c, false)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("session lost after TTL-only update: %s", rec.Body.String())
	}
	_ = os.Remove(sessFile)
}

func TestPanelCookieSecureFollowsForwardedProto(t *testing.T) {
	hash, err := panelauth.Hash("correct password 123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testAuthConfig(panelauth.ModePassword, hash)
	cfg.CookieSecure = panelauth.CookieSecureAuto
	p := New(Config{Version: "test", APIKey: testPanelAPIKey, Auth: cfg})
	body := `{"secret":"correct password 123"}`
	req := httptest.NewRequest(http.MethodPost, "/panel/api/auth/login", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeaderName, "1")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("no cookie")
	}
	if !c.Secure {
		t.Error("cookie should be Secure when trusted X-Forwarded-Proto=https")
	}
}

func TestPanelCookieSecureNotTrustedFromNonLoopback(t *testing.T) {
	hash, err := panelauth.Hash("correct password 123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testAuthConfig(panelauth.ModePassword, hash)
	cfg.CookieSecure = panelauth.CookieSecureAuto
	p := New(Config{Version: "test", APIKey: testPanelAPIKey, Auth: cfg})
	body := `{"secret":"correct password 123"}`
	req := httptest.NewRequest(http.MethodPost, "/panel/api/auth/login", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.9:12345" // 非回环：不可信反代头
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeaderName, "1")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("no cookie")
	}
	if c.Secure {
		t.Error("cookie must not be Secure based on untrusted X-Forwarded-Proto")
	}
}

func TestPanelAuthStateAuthenticatedAfterLogin(t *testing.T) {
	p := newPasswordPanel(t)
	c := sessionCookie(doLogin(t, p, "correct password 123"))
	if c == nil {
		t.Fatal("no cookie")
	}
	rec := doAuthed(t, p, http.MethodGet, "/panel/api/auth/state", "", c, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatalf("state not authenticated: %s", rec.Body.String())
	}
}

func TestPanelPasswordModeRejectsAPIKeyBearer(t *testing.T) {
	p := newPasswordPanel(t)
	req := httptest.NewRequest(http.MethodGet, "/panel/api/config", nil)
	req.Header.Set("Authorization", "Bearer "+testPanelAPIKey)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("password mode accepted api_key: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelLegacyModeAcceptsBearerAndLogin(t *testing.T) {
	p := New(Config{Version: "test", APIKey: testPanelAPIKey}) // 空 Auth → legacy
	req := httptest.NewRequest(http.MethodGet, "/panel/api/config", nil)
	req.Header.Set("Authorization", "Bearer "+testPanelAPIKey)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("legacy Bearer rejected: %s", rec.Body.String())
	}

	rec = doLogin(t, p, testPanelAPIKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy login code=%d body=%s", rec.Code, rec.Body.String())
	}
	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("legacy login did not set session cookie")
	}
	rec = doAuthed(t, p, http.MethodGet, "/panel/api/config", "", c, false)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("legacy session rejected: %s", rec.Body.String())
	}
}

func TestPanelSessionWriteRequiresCSRF(t *testing.T) {
	p := newPasswordPanel(t)
	c := sessionCookie(doLogin(t, p, "correct password 123"))
	if c == nil {
		t.Fatal("no cookie")
	}
	rec := doAuthed(t, p, http.MethodPost, "/panel/api/usage/save", "", c, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAuthed(t, p, http.MethodPost, "/panel/api/usage/save", "", c, true)
	if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
		t.Fatalf("valid CSRF should pass auth: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelCSRFRejectsCrossOriginAndCrossSite(t *testing.T) {
	p := newPasswordPanel(t)
	c := sessionCookie(doLogin(t, p, "correct password 123"))
	if c == nil {
		t.Fatal("no cookie")
	}
	req := httptest.NewRequest(http.MethodPost, "/panel/api/usage/save", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.AddCookie(c)
	req.Header.Set(csrfHeaderName, "1")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin: code=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/panel/api/usage/save", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.AddCookie(c)
	req.Header.Set(csrfHeaderName, "1")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelLoginRateLimit(t *testing.T) {
	p := newPasswordPanel(t)
	for i := 0; i < 3; i++ {
		rec := doLogin(t, p, "wrong password")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d code=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	rec := doLogin(t, p, "wrong password")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked attempt code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 missing Retry-After")
	}
	// 锁定期间正确密码也不能放行。
	rec = doLogin(t, p, "correct password 123")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("correct password during lockout code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelLogoutInvalidatesSession(t *testing.T) {
	p := newPasswordPanel(t)
	c := sessionCookie(doLogin(t, p, "correct password 123"))
	if c == nil {
		t.Fatal("no cookie")
	}
	rec := doAuthed(t, p, http.MethodPost, "/panel/api/auth/logout", "", c, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAuthed(t, p, http.MethodGet, "/panel/api/config", "", c, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie still valid: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelConfigRedactsSecrets(t *testing.T) {
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		LoadConfig: func() (any, error) {
			return map[string]any{
				"api_key": "super-secret-api-key",
				"panel": map[string]any{
					"auth": map[string]any{
						"mode":          "password",
						"password_hash": "pbkdf2-sha256$600000$secret$hash",
					},
				},
				"upstream": map[string]any{"device_token": "upstream-device-secret"},
				"upstash":  map[string]any{"token": "redis-secret"},
			}, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/panel/api/config", nil)
	req.Header.Set("Authorization", "Bearer "+testPanelAPIKey)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "super-secret-api-key") || strings.Contains(body, "pbkdf2-sha256") ||
		strings.Contains(body, "upstream-device-secret") || strings.Contains(body, "redis-secret") {
		t.Fatalf("config response leaked secrets: %s", body)
	}
	if !strings.Contains(body, `"api_key_set":true`) || !strings.Contains(body, `"panel_password_set":true`) {
		t.Fatalf("config response missing set flags: %s", body)
	}
}

func TestPanelConfigRejectsPanelAuthWrite(t *testing.T) {
	called := false
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		SaveConfig: func(raw []byte) ([]string, error) {
			called = true
			return nil, nil
		},
	})
	bodies := []string{
		`{"panel":{"auth":{"mode":"password","password_hash":"x"}}}`,
		`{"panel":null}`,
		`{"Panel":{"Auth":{"mode":"password","password_hash":"x"}}}`,
	}
	for _, body := range bodies {
		req := httptest.NewRequest(http.MethodPost, "/panel/api/config", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testPanelAPIKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s code=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	if called {
		t.Fatal("generic config save must not reach SaveConfig for panel.auth")
	}
}

func TestPanelPasswordChangeSwitchesLegacyToPassword(t *testing.T) {
	live := livecfg.New(livecfg.Snapshot{
		APIKey:    testPanelAPIKey,
		PanelAuth: testAuthConfig(panelauth.ModeLegacyAPIKey, ""),
	})
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		Live:    live,
		SaveConfig: func(raw []byte) ([]string, error) {
			var patch map[string]any
			if err := json.Unmarshal(raw, &patch); err != nil {
				return nil, err
			}
			hash := patch["panel"].(map[string]any)["auth"].(map[string]any)["password_hash"].(string)
			snap := live.Load()
			snap.PanelAuth = testAuthConfig(panelauth.ModePassword, hash)
			live.Store(snap)
			return nil, nil
		},
	})
	c := sessionCookie(doLogin(t, p, testPanelAPIKey))
	if c == nil {
		t.Fatal("legacy login failed")
	}
	rec := doAuthed(t, p, http.MethodPost, "/panel/api/auth/password",
		`{"current_secret":"`+testPanelAPIKey+`","new_password":"new console password 456"}`, c, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("password change code=%d body=%s", rec.Code, rec.Body.String())
	}
	// 旧会话必须失效。
	rec = doAuthed(t, p, http.MethodGet, "/panel/api/config", "", c, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session still valid: code=%d", rec.Code)
	}
	// 旧 api_key 不能再登录；新密码可以。
	if rec := doLogin(t, p, testPanelAPIKey); rec.Code != http.StatusUnauthorized {
		t.Fatalf("api_key still logs in: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doLogin(t, p, "new console password 456"); rec.Code != http.StatusOK {
		t.Fatalf("new password login failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelAPIKeyRotationKeepsPasswordSession(t *testing.T) {
	hash, err := panelauth.Hash("correct password 123")
	if err != nil {
		t.Fatal(err)
	}
	live := livecfg.New(livecfg.Snapshot{
		APIKey:    testPanelAPIKey,
		PanelAuth: testAuthConfig(panelauth.ModePassword, hash),
	})
	p := New(Config{Version: "test", APIKey: testPanelAPIKey, Live: live})
	c := sessionCookie(doLogin(t, p, "correct password 123"))
	if c == nil {
		t.Fatal("login failed")
	}
	snap := live.Load()
	snap.APIKey = "rotated-api-key"
	live.Store(snap)
	rec := doAuthed(t, p, http.MethodGet, "/panel/api/config", "", c, false)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("api_key rotation kicked console session: %s", rec.Body.String())
	}
}

func TestPanelLegacyWithoutAPIKeyFailsClosed(t *testing.T) {
	p := New(Config{Version: "test", Auth: testAuthConfig(panelauth.ModeLegacyAPIKey, "")})
	rec := doAuthed(t, p, http.MethodGet, "/panel/api/config", "", nil, false)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("legacy without api_key must fail closed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelPasswordWithoutHashLocksLogin(t *testing.T) {
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		Auth:    testAuthConfig(panelauth.ModePassword, ""),
	})
	rec := doLogin(t, p, "anything")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelNoneModeIsOpen(t *testing.T) {
	p := New(Config{Version: "test", Auth: testAuthConfig(panelauth.ModeNone, "")})
	rec := doAuthed(t, p, http.MethodGet, "/panel/api/config", "", nil, false)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("none mode should be open: %s", rec.Body.String())
	}
}
