package loginsite

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestSiteLookupAndRealmMapping(t *testing.T) {
	cn := For("")
	if cn.ID != SiteCN || cn.Realm != RealmCN || cn.Platform != "workbuddy" {
		t.Fatalf("default site mismatch: %+v", cn)
	}
	if st, _, _, origin := cn.Endpoints(); !strings.HasPrefix(st, "https://www.workbuddy.cn/") || !strings.Contains(st, "platform=workbuddy") || origin != "https://www.workbuddy.cn" {
		t.Fatalf("cn endpoints mismatch: state=%q origin=%q", st, origin)
	}

	wb := ForRealm(RealmGlobal)
	if wb.ID != SiteWorkBuddy || wb.API != BaseWorkBuddy || wb.Platform != "workbuddy-ai" {
		t.Fatalf("global ForRealm mismatch: %+v", wb)
	}

	intl := For(SiteIntl)
	if intl.ID != SiteIntl || intl.API != BaseOfficial || intl.Domain != "www.codebuddy.ai" {
		t.Fatalf("intl site mismatch: %+v", intl)
	}

	if got := ForDomain("www.codebuddy.ai", RealmGlobal); got.ID != SiteIntl {
		t.Errorf("ForDomain(codebuddy.ai) = %s want intl", got.ID)
	}
	if got := ForDomain("www.workbuddy.ai", RealmGlobal); got.ID != SiteWorkBuddy {
		t.Errorf("ForDomain(workbuddy.ai) = %s want workbuddy", got.ID)
	}
	if got := ForDomain("www.workbuddy.cn", RealmCN); got.ID != SiteCN {
		t.Errorf("ForDomain(workbuddy.cn) = %s want cn", got.ID)
	}
	if got := ForDomain("www.codebuddy.cn", RealmCN); got.ID != SiteCN || got.API != "https://www.workbuddy.cn" {
		t.Errorf("ForDomain(codebuddy.cn) = %+v want cn on www.workbuddy.cn", got)
	}
}

func TestWithVersionsSyncsUAAndURLVersion(t *testing.T) {
	s := For(SiteCN).WithVersions("5.12.0", "2.180.0")
	if s.Version != "5.12.0" || s.CLIVersion != "2.180.0" {
		t.Fatalf("versions not updated: %+v", s)
	}
	wantUA := "WorkBuddy/5.12.0 WorkBuddy/5.12.0 CLI/2.180.0"
	if s.UserAgent != wantUA {
		t.Errorf("UserAgent = %q want %q", s.UserAgent, wantUA)
	}

	gl := For(SiteIntl).WithVersions("5.12.1", "")
	wantGLUA := "workbuddy-ai/5.12.1 workbuddy-ai/5.12.1 CLI/2.176.0"
	if gl.UserAgent != wantGLUA {
		t.Errorf("global UserAgent = %q want %q", gl.UserAgent, wantGLUA)
	}
}

func TestEndpointHeaderFamilies(t *testing.T) {
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for _, id := range []string{SiteCN, SiteIntl, SiteWorkBuddy} {
		s := For(id)

		hState := s.HeadersForState("dev-tok")
		for _, forbidden := range []string{"Origin", "Referer", "X-Requested-With"} {
			if hState[forbidden] != "" {
				t.Errorf("%s state header unexpectedly contains %s=%q", id, forbidden, hState[forbidden])
			}
		}
		if hState["Content-Type"] != "application/json" || hState["X-Custom-Channel-Id"] != "unknown" {
			t.Errorf("%s state headers missing required fields: %v", id, hState)
		}
		if hState["X-Domain"] != s.Domain || hState["X-Device-Token"] != "dev-tok" || hState["X-No-Authorization"] != "true" {
			t.Errorf("%s state domain/token/sentinel mismatch: %v", id, hState)
		}
		if !hex32.MatchString(hState["X-Request-ID"]) {
			t.Errorf("%s state X-Request-ID = %q want 32 hex", id, hState["X-Request-ID"])
		}

		// No forged X-Device-Token when empty
		if hNoDev := s.HeadersForState(""); hNoDev["X-Device-Token"] != "" {
			t.Errorf("%s empty deviceToken should omit X-Device-Token", id)
		}

		hTok := s.HeadersForToken()
		if hTok["X-Domain"] != "" || hTok["Content-Type"] != "" {
			t.Errorf("%s token headers should omit X-Domain and Content-Type: %v", id, hTok)
		}
		if hTok["X-No-Authorization"] != "true" || hTok["X-No-User-Id"] != "true" {
			t.Errorf("%s token sentinels missing: %v", id, hTok)
		}

		hAcct := s.HeadersForAccount("at-123")
		if hAcct["X-No-Authorization"] != "" {
			t.Errorf("%s account headers must omit X-No-Authorization", id)
		}
		if hAcct["Authorization"] != "Bearer at-123" || hAcct["X-Domain"] != s.Domain {
			t.Errorf("%s account headers mismatch: %v", id, hAcct)
		}
	}
}

func TestDecorateAuthURL(t *testing.T) {
	cnURL := DecorateAuthURL("https://www.workbuddy.cn/login?platform=workbuddy&state=s1", For(SiteCN), "nonce-1", "sess-1")
	uCN, err := url.Parse(cnURL)
	if err != nil {
		t.Fatalf("parse cnURL: %v", err)
	}
	if uCN.Query().Get("version") != DefaultClientVersionCN || uCN.Query().Get("loginSessionId") != "sess-1" || uCN.Query().Get("ww_device_nonce") != "nonce-1" {
		t.Errorf("unexpected CN decorated URL: %s", cnURL)
	}

	// Empty nonce must not be added
	cnNoNonce := DecorateAuthURL("https://www.workbuddy.cn/login?platform=workbuddy&state=s1", For(SiteCN), "", "sess-2")
	uCN2, _ := url.Parse(cnNoNonce)
	if uCN2.Query().Has("ww_device_nonce") {
		t.Errorf("empty nonce should not appear in %s", cnNoNonce)
	}

	// Global uses platform=workbuddy-ai: adds version only, no loginSessionId/ww_device_nonce
	glURL := DecorateAuthURL("https://www.workbuddy.ai/login/?platform=workbuddy-ai&state=s2", For(SiteWorkBuddy), "nonce-ignored", "sess-ignored")
	uGL, _ := url.Parse(glURL)
	if uGL.Query().Get("version") != DefaultClientVersionGlobal {
		t.Errorf("global version = %q want %q", uGL.Query().Get("version"), DefaultClientVersionGlobal)
	}
	if uGL.Query().Has("loginSessionId") || uGL.Query().Has("ww_device_nonce") {
		t.Errorf("global URL should not carry CN-only journey params: %s", glURL)
	}
}

func TestCodeClassificationAndBaseForDomain(t *testing.T) {
	for _, c := range []int{CodeRetryFetchToken, CodeRetryFetchAccount} {
		if !CodePending(c) || CodeFatal(c) {
			t.Errorf("code %d should be pending only", c)
		}
	}
	for _, c := range []int{CodeLicenseSeatLimit, CodeLicenseExpired, CodeTrialExpired} {
		if !CodeFatal(c) || CodePending(c) {
			t.Errorf("code %d should be fatal only", c)
		}
	}
	if got := BaseForDomain("sub.codebuddy.ai"); got != BaseOfficial {
		t.Errorf("BaseForDomain(sub.codebuddy.ai) = %q", got)
	}
	if got := BaseForDomain("www.workbuddy.ai"); got != BaseWorkBuddy {
		t.Errorf("BaseForDomain(www.workbuddy.ai) = %q", got)
	}
	if got := BaseForDomain("www.codebuddy.cn"); got != "" {
		t.Errorf("BaseForDomain(www.codebuddy.cn) = %q want empty", got)
	}
}
