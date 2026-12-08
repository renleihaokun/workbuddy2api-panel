package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

func TestPanelAuthModeResolution(t *testing.T) {
	c := Default()
	c.APIKey = "gateway-key"
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.PanelAuthRuntime.Mode != panelauth.ModeLegacyAPIKey {
		t.Fatalf("mode=%q want legacy", c.PanelAuthRuntime.Mode)
	}

	c = Default()
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.PanelAuthRuntime.Mode != panelauth.ModeNone {
		t.Fatalf("mode=%q want none", c.PanelAuthRuntime.Mode)
	}

	c = Default()
	c.APIKey = "gateway-key"
	c.Panel.Auth.Mode = string(panelauth.ModePassword)
	hash, err := panelauth.Hash("new console password")
	if err != nil {
		t.Fatal(err)
	}
	c.Panel.Auth.PasswordHash = hash
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.PanelAuthRuntime.Mode != panelauth.ModePassword || c.PanelAuthRuntime.PasswordHash != hash {
		t.Fatalf("runtime=%+v", c.PanelAuthRuntime)
	}
}

func TestPanelAuthPasswordWithoutHashIsLockedNotFatal(t *testing.T) {
	c := Default()
	c.APIKey = "gateway-key"
	c.Panel.Auth.Mode = string(panelauth.ModePassword)
	if err := c.normalize(); err != nil {
		t.Fatalf("password without hash must not fail startup: %v", err)
	}
	if c.PanelAuthRuntime.Mode != panelauth.ModePassword || c.PanelAuthRuntime.PasswordHash != "" {
		t.Fatalf("runtime=%+v", c.PanelAuthRuntime)
	}
}

func TestPanelAuthValidation(t *testing.T) {
	hash, err := panelauth.Hash("valid password 123")
	if err != nil {
		t.Fatal(err)
	}
	base := func() *Config {
		c := Default()
		c.APIKey = "gateway-key"
		c.Panel.Auth.Mode = string(panelauth.ModePassword)
		c.Panel.Auth.PasswordHash = hash
		return c
	}

	c := base()
	c.Panel.Auth.Mode = "bogus"
	if err := c.normalize(); err == nil {
		t.Error("invalid mode should fail")
	}

	c = base()
	c.Panel.Auth.PasswordHash = "not-a-hash"
	if err := c.normalize(); err == nil {
		t.Error("invalid hash should fail")
	}

	c = base()
	c.Panel.Auth.CookieSecure = "sometimes"
	if err := c.normalize(); err == nil {
		t.Error("invalid cookie_secure should fail")
	}

	c = base()
	c.Panel.Auth.SessionTTL = "bogus"
	if err := c.normalize(); err == nil {
		t.Error("invalid session_ttl should fail")
	}

	c = base()
	c.Panel.Auth.SessionIdle = "-1m"
	if err := c.normalize(); err == nil {
		t.Error("negative session_idle should fail")
	}

	c = base()
	c.Panel.Auth.SessionIdle = "0"
	if err := c.normalize(); err != nil {
		t.Errorf("zero session_idle should validate: %v", err)
	}

	c = base()
	c.Panel.Auth.SessionTTL = "1h"
	c.Panel.Auth.SessionIdle = "2h"
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.PanelAuthRuntime.SessionIdle != time.Hour {
		t.Errorf("idle=%v want clamp to ttl", c.PanelAuthRuntime.SessionIdle)
	}

	c = Default()
	c.APIKey = ""
	c.Panel.Auth.Mode = string(panelauth.ModeLegacyAPIKey)
	if err := c.normalize(); err == nil {
		t.Error("legacy mode without api_key should fail")
	}
}

func TestPanelAuthDefaults(t *testing.T) {
	c := Default()
	c.APIKey = "gateway-key"
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	a := c.PanelAuthRuntime
	if a.SessionTTL != 30*24*time.Hour || a.SessionIdle != 0 {
		t.Errorf("session defaults=%v/%v", a.SessionTTL, a.SessionIdle)
	}
	if a.LoginMaxFails != 5 || a.LoginLockout != 15*time.Minute {
		t.Errorf("login defaults=%d/%v", a.LoginMaxFails, a.LoginLockout)
	}
	if a.CookieSecure != panelauth.CookieSecureAuto {
		t.Errorf("cookie secure=%q", a.CookieSecure)
	}
}

func TestCredentialEnvOnlyCoversAPIKey(t *testing.T) {
	t.Setenv("WB2A_API_KEY", "env-api-key")
	t.Setenv("WB2A_PANEL_AUTH_MODE", string(panelauth.ModePassword))
	t.Setenv("WB2A_PANEL_PASSWORD_HASH", "pbkdf2-sha256$600000$ignored$ignored")
	c := Default()
	if !applyCredentialEnv(c) {
		t.Fatal("applyCredentialEnv should report override")
	}
	if c.APIKey != "env-api-key" {
		t.Fatalf("api_key=%q", c.APIKey)
	}
	// 控制台鉴权刻意不从 env 读，避免面板保存后被 env 静默覆盖。
	c2 := Default()
	applyEnv(c2)
	if c2.Panel.Auth.Mode != "" || c2.Panel.Auth.PasswordHash != "" {
		t.Fatalf("panel.auth must ignore env: %+v", c2.Panel.Auth)
	}
}

func TestParseSavedConfigEnvAPIKeyWithLegacy(t *testing.T) {
	t.Setenv("WB2A_API_KEY", "env-api-key")
	merged := map[string]any{
		"api_key": "",
		"panel": map[string]any{
			"auth": map[string]any{"mode": "legacy_api_key"},
		},
	}
	cfg, err := parseSavedConfig(merged)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "env-api-key" {
		t.Fatalf("api_key=%q", cfg.APIKey)
	}
	if cfg.PanelAuthRuntime.Mode != panelauth.ModeLegacyAPIKey {
		t.Fatalf("mode=%s", cfg.PanelAuthRuntime.Mode)
	}
	// 落盘 map 不能被注入 env key。
	if merged["api_key"] != "" {
		t.Fatalf("merged map mutated: %#v", merged["api_key"])
	}
}
func TestPanelPasswordPatchMerges(t *testing.T) {
	hash, err := panelauth.Hash("new console password 456")
	if err != nil {
		t.Fatal(err)
	}
	curRaw := []byte(`{"api_key":"k","panel":{"auth":{"mode":"legacy_api_key"},"package_detail_limit":8}}`)
	patchRaw := []byte(`{"panel":{"auth":{"mode":"password","password_hash":"` + hash + `"}}}`)
	var cur, patch map[string]any
	if err := json.Unmarshal(curRaw, &cur); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(patchRaw, &patch); err != nil {
		t.Fatal(err)
	}
	merged := mergeConfigMaps(cur, patch)
	cfg, err := ParseConfig(mergedJSON(merged))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PanelAuthRuntime.Mode != panelauth.ModePassword || cfg.PanelAuthRuntime.PasswordHash != hash {
		t.Fatalf("merged panel auth=%+v", cfg.PanelAuthRuntime)
	}
	if cfg.APIKey != "k" || cfg.Panel.PackageDetailLimit != 8 {
		t.Fatalf("merge lost unrelated keys: api_key=%q limit=%d", cfg.APIKey, cfg.Panel.PackageDetailLimit)
	}
}

func TestWriteDefaultKeyIsLonger(t *testing.T) {
	dir := t.TempDir()
	key, err := WriteDefault(dir + "/config.json")
	if err != nil {
		t.Fatal(err)
	}
	// sk- + 32 字节 base64url = sk- + 43 字符。
	if !strings.HasPrefix(key, "sk-") || len(key) < 40 {
		t.Fatalf("key=%q too short", key)
	}
}
