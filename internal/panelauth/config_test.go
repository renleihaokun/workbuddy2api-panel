package panelauth

import (
	"strings"
	"testing"
	"time"
)

func TestHashVerifyRoundTrip(t *testing.T) {
	encoded, err := Hash("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, HashAlgorithm+"$") {
		t.Fatalf("encoded=%q", encoded)
	}
	if !Verify(encoded, "correct horse battery staple") {
		t.Error("correct password must verify")
	}
	if Verify(encoded, "correct horse battery stapl") {
		t.Error("wrong password must not verify")
	}
	if Verify(encoded, "") {
		t.Error("empty password must not verify")
	}
	if err := ValidateHash(encoded); err != nil {
		t.Errorf("ValidateHash: %v", err)
	}
	if NeedsRehash(encoded) {
		t.Error("default hash should not need rehash")
	}
}

func TestHashUsesIndependentSalt(t *testing.T) {
	a, err := Hash("same password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Hash("same password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two hashes of the same password must differ (random salt)")
	}
	if !Verify(a, "same password") || !Verify(b, "same password") {
		t.Error("both hashes must verify")
	}
}

func TestValidateHashRejectsMalformed(t *testing.T) {
	valid, err := Hash("some password")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(valid, "$")
	cases := []string{
		"",
		"plain-text",
		"pbkdf2-sha1$600000$c2FsdA$aGFzaA",
		"pbkdf2-sha256$abc$c2FsdA$aGFzaA",
		"pbkdf2-sha256$999$c2FsdA$aGFzaA",
		"pbkdf2-sha256$600000$not-base64!$aGFzaA",
		"pbkdf2-sha256$600000$c2FsdA$not-base64!",
		parts[0] + "$" + parts[1] + "$" + parts[2],
	}
	for _, c := range cases {
		if err := ValidateHash(c); err == nil {
			t.Errorf("ValidateHash(%q) = nil, want error", c)
		}
	}
}

func TestNeedsRehash(t *testing.T) {
	low, err := hashWithIterations("pw", MinIterations)
	if err != nil {
		t.Fatal(err)
	}
	if !NeedsRehash(low) {
		t.Error("MinIterations hash should need rehash")
	}
	high, err := hashWithIterations("pw", DefaultIterations)
	if err != nil {
		t.Fatal(err)
	}
	if NeedsRehash(high) {
		t.Error("DefaultIterations hash should not need rehash")
	}
}

func TestResolveMode(t *testing.T) {
	cases := []struct {
		configured string
		apiKey     string
		want       Mode
	}{
		{"", "k", ModeLegacyAPIKey},
		{"", "", ModeNone},
		{"password", "k", ModePassword},
		{"legacy_api_key", "k", ModeLegacyAPIKey},
		{"none", "k", ModeNone},
		{"bogus", "k", ""},
	}
	for _, c := range cases {
		if got := ResolveMode(c.configured, c.apiKey); got != c.want {
			t.Errorf("ResolveMode(%q,%q)=%q want %q", c.configured, c.apiKey, got, c.want)
		}
	}
}

func TestNormalizeConfigClamps(t *testing.T) {
	c := NormalizeConfig(Config{Mode: ModePassword})
	if c.SessionTTL != DefaultSessionTTL || c.SessionIdle != DefaultSessionIdle {
		t.Errorf("session defaults = %v/%v", c.SessionTTL, c.SessionIdle)
	}
	if c.LoginMaxFails != DefaultLoginMaxFails || c.LoginLockout != DefaultLoginLockout {
		t.Errorf("login defaults = %d/%v", c.LoginMaxFails, c.LoginLockout)
	}
	if c.CookieSecure != CookieSecureAuto {
		t.Errorf("cookie secure=%q", c.CookieSecure)
	}

	c = NormalizeConfig(Config{
		SessionTTL:    time.Hour,
		SessionIdle:   -time.Minute,
		LoginMaxFails: 99,
	})
	if c.SessionIdle != 0 {
		t.Errorf("negative idle should clamp to 0, got %v", c.SessionIdle)
	}

	c = NormalizeConfig(Config{
		SessionTTL:    time.Hour,
		SessionIdle:   2 * time.Hour,
		LoginMaxFails: 99,
	})
	if c.SessionIdle != time.Hour {
		t.Errorf("idle should clamp to ttl, got %v", c.SessionIdle)
	}
	if c.LoginMaxFails != MaxLoginMaxFails {
		t.Errorf("max fails=%d want %d", c.LoginMaxFails, MaxLoginMaxFails)
	}

	c = NormalizeConfig(Config{SessionTTL: time.Second, LoginLockout: time.Second})
	if c.SessionTTL != minSessionTTL || c.LoginLockout != minLoginLockout {
		t.Errorf("minimum clamp failed: %v/%v", c.SessionTTL, c.LoginLockout)
	}
}

func TestConfigValidate(t *testing.T) {
	hash, err := Hash("some long password")
	if err != nil {
		t.Fatal(err)
	}
	valid := NormalizeConfig(Config{
		Mode:         ModePassword,
		PasswordHash: hash,
	})
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}

	// password 模式缺 hash 是“锁定”而不是配置错误：网关必须还能启动。
	locked := NormalizeConfig(Config{Mode: ModePassword})
	if err := locked.Validate(); err != nil {
		t.Errorf("password without hash should validate (locked), got %v", err)
	}

	bad := valid
	bad.Mode = "bogus"
	if err := bad.Validate(); err == nil {
		t.Error("invalid mode should fail")
	}

	bad = valid
	bad.CookieSecure = "sometimes"
	if err := bad.Validate(); err == nil {
		t.Error("invalid cookie_secure should fail")
	}

	bad = valid
	bad.PasswordHash = "not-a-hash"
	if err := bad.Validate(); err == nil {
		t.Error("invalid password hash should fail")
	}

	bad = valid
	bad.SessionTTL = 0
	if err := bad.Validate(); err == nil {
		t.Error("zero session ttl should fail")
	}

	bad = valid
	bad.SessionIdle = -time.Second
	if err := bad.Validate(); err == nil {
		t.Error("negative session idle should fail")
	}

	zeroIdle := valid
	zeroIdle.SessionIdle = 0
	if err := zeroIdle.Validate(); err != nil {
		t.Errorf("zero session idle (disabled) should validate, got %v", err)
	}
}

func TestCredentialIDChanges(t *testing.T) {
	base := CredentialID(ModePassword, "hash-a", "key")
	if base == "" {
		t.Fatal("empty credential id")
	}
	if got := CredentialID(ModePassword, "hash-b", "key"); got == base {
		t.Error("password change must change credential id")
	}
	if got := CredentialID(ModeLegacyAPIKey, "", "key-a"); got == CredentialID(ModeLegacyAPIKey, "", "key-b") {
		t.Error("legacy api key change must change credential id")
	}
	if got := CredentialID(ModeNone, "", "key"); got == base {
		t.Error("mode change must change credential id")
	}
}
