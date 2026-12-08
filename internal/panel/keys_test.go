package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/apikeys"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

func TestPanelMultiKeysLifecycleAndDecoupling(t *testing.T) {
	hash, err := panelauth.Hash("console password 123")
	if err != nil {
		t.Fatal(err)
	}
	store := apikeys.NewStore("")
	live := livecfg.New(livecfg.Snapshot{
		APIKey:    testPanelAPIKey,
		PanelAuth: testAuthConfig(panelauth.ModePassword, hash),
	})
	cleared := false
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		APIKeys: store,
		Live:    live,
		ClearLegacyAPIKey: func() error {
			cleared = true
			snap := live.Load()
			snap.APIKey = ""
			live.Store(snap)
			return nil
		},
	})
	c := sessionCookie(doLogin(t, p, "console password 123"))
	if c == nil {
		t.Fatal("login failed")
	}

	// 新建 Key 并一次性拿到明文。
	rec := doAuthed(t, p, http.MethodPost, "/panel/api/keys", `{"name":"Codex","note":"主力"}`, c, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key code=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		OK     bool         `json:"ok"`
		Key    apikeys.View `json:"key"`
		Secret string       `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.OK || created.Secret == "" || created.Key.ID == "" {
		t.Fatalf("unexpected create response: %+v", created)
	}

	// 重要：用托管网关 API Key 调控制台接口必须 401。
	req := httptest.NewRequest(http.MethodGet, "/panel/api/keys", nil)
	req.Header.Set("Authorization", "Bearer "+created.Secret)
	panelRec := httptest.NewRecorder()
	p.ServeHTTP(panelRec, req)
	if panelRec.Code != http.StatusUnauthorized {
		t.Fatalf("managed API key must NOT access panel: code=%d body=%s", panelRec.Code, panelRec.Body.String())
	}

	// GET /panel/api/keys 列表中不能包含明文。
	rec = doAuthed(t, p, http.MethodGet, "/panel/api/keys", "", c, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("list code=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), created.Secret) {
		t.Fatal("list response leaked plaintext secret")
	}
	if !strings.Contains(rec.Body.String(), `"can_clear_legacy":true`) {
		t.Fatalf("expected can_clear_legacy=true: %s", rec.Body.String())
	}

	// 清空旧单把 api_key，不踢出当前控制台会话。
	rec = doAuthed(t, p, http.MethodPost, "/panel/api/keys/clear_legacy", "", c, true)
	if rec.Code != http.StatusOK || !cleared {
		t.Fatalf("clear legacy failed: code=%d cleared=%v body=%s", rec.Code, cleared, rec.Body.String())
	}
	rec = doAuthed(t, p, http.MethodGet, "/panel/api/keys", "", c, false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"legacy_config_key_set":false`) {
		t.Fatalf("expected legacy cleared & session alive: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 停用与删除。
	rec = doAuthed(t, p, http.MethodPost, "/panel/api/keys/"+created.Key.ID+"/update", `{"enabled":false,"name":"Codex2"}`, c, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("update failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAuthed(t, p, http.MethodPost, "/panel/api/keys/"+created.Key.ID+"/delete", "", c, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelClearLegacyBlockedInLegacyAuthMode(t *testing.T) {
	store := apikeys.NewStore("")
	_, _, err := store.Create("Client", "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{
		Version: "test",
		APIKey:  testPanelAPIKey,
		APIKeys: store,
		ClearLegacyAPIKey: func() error {
			t.Fatal("must not call ClearLegacyAPIKey in legacy_api_key mode")
			return nil
		},
	})
	c := sessionCookie(doLogin(t, p, testPanelAPIKey))
	rec := doAuthed(t, p, http.MethodPost, "/panel/api/keys/clear_legacy", "", c, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 when mode=legacy_api_key, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPanelKeysListExposesPersistBlocked(t *testing.T) {
	fp := t.TempDir() + "/api-keys.json"
	if err := os.WriteFile(fp, []byte(`{corrupt`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := apikeys.NewStore(fp)
	p := New(Config{Version: "test", APIKeys: store})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/keys", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"persist_blocked":true`) {
		t.Fatalf("expected persist_blocked=true in /panel/api/keys: code=%d body=%s", rec.Code, rec.Body.String())
	}
}
