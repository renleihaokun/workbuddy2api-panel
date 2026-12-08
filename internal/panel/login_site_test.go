package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func withTestSiteResolver(t *testing.T, base string) {
	t.Helper()
	orig := siteResolver
	siteResolver = func(want string) loginsite.Site {
		s := loginsite.For(want)
		s.API = base
		s.Origin = base
		return s
	}
	t.Cleanup(func() { siteResolver = orig })
}

func TestLoginStartSyncsRuntimeIdentityAndHeaders(t *testing.T) {
	var stateHdrs http.Header
	var gotPlatform string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPlatform = r.URL.Query().Get("platform")
		stateHdrs = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"code":0,"msg":"OK","data":{"state":"st-cn","authUrl":"http://%s/login?platform=workbuddy&state=st-cn"}}`, r.Host)
	}))
	defer srv.Close()

	withTestSiteResolver(t, srv.URL)
	up := &upstream.Client{
		ClientVersion: "5.12.9",
		CliVersion:    "2.181.0",
		DeviceToken:   "dev-global-1",
	}
	p := New(Config{Upstream: up})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader(`{"realm":"cn"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if gotPlatform != "workbuddy" {
		t.Errorf("platform=%q want workbuddy", gotPlatform)
	}
	if got := stateHdrs.Get("User-Agent"); got != "WorkBuddy/5.12.9 WorkBuddy/5.12.9 CLI/2.181.0" {
		t.Errorf("User-Agent = %q want synced runtime version", got)
	}
	if got := stateHdrs.Get("X-Domain"); got != "www.workbuddy.cn" {
		t.Errorf("X-Domain = %q want www.workbuddy.cn", got)
	}
	if got := stateHdrs.Get("X-Device-Token"); got != "dev-global-1" {
		t.Errorf("X-Device-Token = %q want dev-global-1", got)
	}
	for _, h := range []string{"Origin", "Referer", "X-Requested-With"} {
		if v := stateHdrs.Get(h); v != "" {
			t.Errorf("forbidden legacy browser header %s=%q", h, v)
		}
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(resp["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("version") != "5.12.9" {
		t.Errorf("authUrl version = %q want 5.12.9", u.Query().Get("version"))
	}
	if u.Query().Get("loginSessionId") == "" {
		t.Error("CN workbuddy authUrl missing loginSessionId")
	}
}

func TestReloginPicksSiteFromAccountDomainAndPreservesToken(t *testing.T) {
	var gotPlatform, gotDomain, gotDevTok string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPlatform = r.URL.Query().Get("platform")
		gotDomain = r.Header.Get("X-Domain")
		gotDevTok = r.Header.Get("X-Device-Token")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"code":0,"msg":"OK","data":{"state":"st-intl","authUrl":"http://%s/login?state=st-intl"}}`, r.Host)
	}))
	defer srv.Close()

	withTestSiteResolver(t, srv.URL)
	pl := pool.New("")
	pl.Add(&auth.Auth{UID: "g-1", Domain: "www.codebuddy.ai", DeviceToken: "dev-acct-1", AccessToken: "at"})
	p := New(Config{Pool: pl, Upstream: &upstream.Client{}})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/g-1/relogin/start", strings.NewReader("{}")))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if gotPlatform != "workbuddy-ai" || gotDomain != "www.codebuddy.ai" || gotDevTok != "dev-acct-1" {
		t.Errorf("relogin mismatch platform=%q domain=%q devTok=%q", gotPlatform, gotDomain, gotDevTok)
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["site"] != loginsite.SiteIntl || resp["realm"] != loginsite.RealmGlobal {
		t.Errorf("resp site/realm = %v/%v want intl/global", resp["site"], resp["realm"])
	}
}

func TestLoginPollPendingFatalAndExpired(t *testing.T) {
	mode := "pending-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/auth/state"):
			fmt.Fprintf(w, `{"code":0,"msg":"OK","data":{"state":"st-poll","authUrl":"http://%s/login?state=st-poll"}}`, r.Host)
		case strings.Contains(r.URL.Path, "/auth/token"):
			if mode == "fatal-token" {
				fmt.Fprint(w, `{"code":12005,"msg":"seat limit reached"}`)
				return
			}
			if mode == "pending-token" {
				fmt.Fprint(w, `{"code":11217,"msg":"login ing"}`)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"accessToken":"at-1","refreshToken":"rt-1","expiresIn":3600}}`)
		case strings.Contains(r.URL.Path, "/login/account"):
			fmt.Fprint(w, `{"code":12151,"msg":"syncing account"}`)
		}
	}))
	defer srv.Close()

	withTestSiteResolver(t, srv.URL)
	p := New(Config{})

	// Expired/unknown state returns 410 Gone
	recGone := httptest.NewRecorder()
	p.ServeHTTP(recGone, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=missing", nil))
	if recGone.Code != http.StatusGone {
		t.Errorf("missing state status=%d want 410", recGone.Code)
	}

	// Start login
	recStart := httptest.NewRecorder()
	p.ServeHTTP(recStart, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader("{}")))
	if recStart.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", recStart.Code, recStart.Body)
	}

	// 11217 keeps polling
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-poll", nil))
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"done":false`) || strings.Contains(rec1.Body.String(), `"fatal":true`) {
		t.Errorf("11217 unexpected response: %d %s", rec1.Code, rec1.Body)
	}

	// 12151 (RetryFetchAccount) keeps polling instead of 502
	mode = "pending-account"
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-poll", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"done":false`) {
		t.Errorf("12151 unexpected response: %d %s", rec2.Code, rec2.Body)
	}

	// 12005 terminates with fatal:true and deletes state
	mode = "fatal-token"
	rec3 := httptest.NewRecorder()
	p.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-poll", nil))
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), `"fatal":true`) {
		t.Errorf("12005 expected fatal:true, got %d %s", rec3.Code, rec3.Body)
	}
	recAfter := httptest.NewRecorder()
	p.ServeHTTP(recAfter, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-poll", nil))
	if recAfter.Code != http.StatusGone {
		t.Errorf("fatal state should be cleared -> 410, got %d", recAfter.Code)
	}
}

func TestLoginStartRejectsInvalidSite(t *testing.T) {
	p := New(Config{})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader(`{"site":"bogus","realm":"global"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid site status=%d want 400 body=%s", rec.Code, rec.Body)
	}
}

func TestIntlLoginPollSetsAndPreservesDomainWhenTokenDomainEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/auth/state"):
			fmt.Fprintf(w, `{"code":0,"data":{"state":"st-i1","authUrl":"http://%s/login?state=st-i1"}}`, r.Host)
		case strings.Contains(r.URL.Path, "/auth/token"):
			// 上游 /auth/token 返回空 domain
			fmt.Fprint(w, `{"code":0,"data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600,"domain":""}}`)
		case strings.Contains(r.URL.Path, "/login/account"):
			fmt.Fprint(w, `{"code":0,"data":{"uid":"g-intl-1","nickname":"intl-user"}}`)
		}
	}))
	defer srv.Close()
	withTestSiteResolver(t, srv.URL)

	auth.SetGlobalEnabled(true)
	dir := t.TempDir()
	pl := pool.New("")
	p := New(Config{Pool: pl, AuthDir: dir})

	// 1) 新建 intl 登录：即使 /auth/token 未返回 domain，仍落盘 www.codebuddy.ai
	recS := httptest.NewRecorder()
	p.ServeHTTP(recS, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader(`{"site":"intl"}`)))
	if recS.Code != http.StatusOK {
		t.Fatalf("start=%d %s", recS.Code, recS.Body)
	}
	recP := httptest.NewRecorder()
	p.ServeHTTP(recP, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-i1", nil))
	if recP.Code != http.StatusOK || !strings.Contains(recP.Body.String(), `"done":true`) {
		t.Fatalf("poll=%d %s", recP.Code, recP.Body)
	}
	a := pl.AuthByUID("g-intl-1")
	if a == nil || a.DomainValue() != "www.codebuddy.ai" {
		t.Fatalf("new intl account domain = %v want www.codebuddy.ai", a)
	}

	// 2) 重登既有自定义域名（保留 device_token 与 domain）
	fp := writeAuthFile(t, dir, "workbuddy-g-intl-1.json", "g-intl-1")
	custom := &auth.Auth{UID: "g-intl-1", Domain: "sub.codebuddy.ai", DeviceToken: "dev-keep", AccessToken: "old", FilePath: fp}
	_, _ = auth.BackfillRealmFor(custom, loginsite.RealmGlobal)
	pl.Add(custom)

	recRS := httptest.NewRecorder()
	p.ServeHTTP(recRS, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/g-intl-1/relogin/start", strings.NewReader("{}")))
	if recRS.Code != http.StatusOK {
		t.Fatalf("relogin start=%d %s", recRS.Code, recRS.Body)
	}
	recRP := httptest.NewRecorder()
	p.ServeHTTP(recRP, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-i1", nil))
	if recRP.Code != http.StatusOK || !strings.Contains(recRP.Body.String(), `"relogin":true`) {
		t.Fatalf("relogin poll=%d %s", recRP.Code, recRP.Body)
	}
	if got := pl.AuthByUID("g-intl-1").DomainValue(); got != "sub.codebuddy.ai" {
		t.Errorf("relogin erased stored domain: got %q want sub.codebuddy.ai", got)
	}
	raw, _ := os.ReadFile(fp)
	if !strings.Contains(string(raw), "dev-keep") || !strings.Contains(string(raw), "sub.codebuddy.ai") {
		t.Errorf("saved auth missing preserved fields: %s", raw)
	}
}

func TestLoginPollWithNilPoolAndProcessingGuard(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/auth/state"):
			fmt.Fprintf(w, `{"code":0,"data":{"state":"st-nil","authUrl":"http://%s/login?state=st-nil"}}`, r.Host)
		case strings.Contains(r.URL.Path, "/auth/token"):
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
			fmt.Fprint(w, `{"code":0,"data":{"accessToken":"at-nil","refreshToken":"rt-nil","expiresIn":3600}}`)
		case strings.Contains(r.URL.Path, "/login/account"):
			fmt.Fprint(w, `{"code":0,"data":{"uid":"u-nil-1","nickname":"n"}}`)
		}
	}))
	defer srv.Close()
	withTestSiteResolver(t, srv.URL)

	dir := t.TempDir()
	p := New(Config{AuthDir: dir}) // Pool == nil

	recS := httptest.NewRecorder()
	p.ServeHTTP(recS, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader("{}")))
	if recS.Code != http.StatusOK {
		t.Fatalf("start=%d", recS.Code)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-nil", nil))
		firstDone <- rec
	}()

	<-entered
	// Second concurrent poll hits sess.processing guard cleanly
	recDup := httptest.NewRecorder()
	p.ServeHTTP(recDup, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-nil", nil))
	if recDup.Code != http.StatusOK || !strings.Contains(recDup.Body.String(), "正在写入凭据") {
		t.Errorf("concurrent poll expected processing message, got %d %s", recDup.Code, recDup.Body)
	}

	close(release)
	recFirst := <-firstDone
	if recFirst.Code != http.StatusOK || !strings.Contains(recFirst.Body.String(), `"done":true`) {
		t.Fatalf("first poll expected done:true without Pool panic, got %d %s", recFirst.Code, recFirst.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-u-nil-1.json")); err != nil {
		t.Fatalf("auth file not written: %v", err)
	}
}

func TestCNReloginFromCodebuddyDomainUsesWorkbuddyCN(t *testing.T) {
	var gotPlatform, gotDomain string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/auth/state"):
			gotPlatform = r.URL.Query().Get("platform")
			gotDomain = r.Header.Get("X-Domain")
			fmt.Fprint(w, `{"code":0,"data":{"state":"st-cn-wb","authUrl":"https://www.workbuddy.cn/login?platform=workbuddy&state=st-cn-wb"}}`)
		case strings.Contains(r.URL.Path, "/auth/token"):
			fmt.Fprint(w, `{"code":0,"data":{"accessToken":"at-wb","refreshToken":"rt-wb","expiresIn":3600,"domain":"www.workbuddy.cn"}}`)
		case strings.Contains(r.URL.Path, "/login/account"):
			fmt.Fprint(w, `{"code":0,"data":{"uid":"cn-old-1","nickname":"wb-user"}}`)
		case strings.Contains(r.URL.Path, "/daily-checkin"):
			fmt.Fprint(w, `{"code":0,"msg":"ok"}`)
		}
	}))
	defer srv.Close()

	// 先校验默认 SiteCN 配置确实直连 www.workbuddy.cn，不走 copilot.tencent.com。
	defCN := loginsite.ForDomain("www.codebuddy.cn", loginsite.RealmCN)
	if defCN.ID != loginsite.SiteCN || defCN.API != "https://www.workbuddy.cn" {
		t.Fatalf("ForDomain(www.codebuddy.cn, cn) = %+v, want API https://www.workbuddy.cn", defCN)
	}

	withTestSiteResolver(t, srv.URL)
	dir := t.TempDir()
	pl := pool.New("")
	acct := &auth.Auth{
		UID:      "cn-old-1",
		Domain:   "www.codebuddy.cn",
		FilePath: filepath.Join(dir, "workbuddy-cn-old-1.json"),
	}
	_, _ = acct.BackfillRealm()
	pl.Add(acct)
	p := New(Config{
		Pool:     pl,
		AuthDir:  dir,
		Upstream: &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL},
	})

	recStart := httptest.NewRecorder()
	p.ServeHTTP(recStart, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/cn-old-1/relogin/start", strings.NewReader("{}")))
	if recStart.Code != http.StatusOK {
		t.Fatalf("relogin start=%d body=%s", recStart.Code, recStart.Body)
	}
	var startResp map[string]any
	_ = json.Unmarshal(recStart.Body.Bytes(), &startResp)
	if startResp["site"] != loginsite.SiteCN || startResp["realm"] != loginsite.RealmCN {
		t.Fatalf("start site/realm = %v/%v want cn/cn", startResp["site"], startResp["realm"])
	}
	u, err := url.Parse(startResp["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.workbuddy.cn" || u.Query().Get("loginSessionId") == "" {
		t.Errorf("unexpected CN relogin url: %s", startResp["url"])
	}
	if gotPlatform != "workbuddy" || gotDomain != "www.workbuddy.cn" {
		t.Errorf("outbound platform=%q domain=%q want workbuddy/www.workbuddy.cn", gotPlatform, gotDomain)
	}

	recPoll := httptest.NewRecorder()
	p.ServeHTTP(recPoll, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-cn-wb", nil))
	if recPoll.Code != http.StatusOK || !strings.Contains(recPoll.Body.String(), `"done":true`) {
		t.Fatalf("relogin poll=%d body=%s", recPoll.Code, recPoll.Body)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "workbuddy-cn-old-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"www.workbuddy.cn"`) {
		t.Errorf("saved auth did not persist www.workbuddy.cn domain: %s", raw)
	}
}
