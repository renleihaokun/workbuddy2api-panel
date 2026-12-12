// login.go 面板内嵌的 WorkBuddy OAuth 设备授权流程（CN / Global / intl 三站统一走 loginsite）。
//
//	POST /panel/api/login/start             → 拿 state+authUrl，state 存进程内，返回修饰后授权 URL；
//	POST /panel/api/accounts/{uid}/relogin/start → 给既有账号重登（按原账号 domain 选站、就地合并写）；
//	GET  /panel/api/login/poll              → 面板前端每 3s 轮询本接口；按官方码区分 pending/fatal，
//	  完成后取 uid/nickname、凭证就地落盘、热加载进池并顺带签到 + 余额刷新。
package panel

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
	"github.com/linguo2625469/workbuddy2api-panel/internal/outbound"
)

type loginSite = loginsite.Site

var siteResolver = loginsite.For

func siteOrDefault(id string) loginSite { return siteResolver(id) }

func siteForRealm(realm string) loginSite { return siteResolver(loginsite.ForRealm(realm).ID) }

func siteForAccount(a *auth.Auth) loginSite {
	if a == nil {
		return siteForRealm("")
	}
	return siteResolver(loginsite.ForDomain(a.DomainValue(), a.Realm()).ID)
}

func loginEndpointsFor(s loginSite) (state, token, account, origin string) { return s.Endpoints() }

// loginEndpoints 按 realm 返回设备授权三端点（auth/state、token、account）+ Origin。
func loginEndpoints(realm string) (state, token, account, origin string) {
	return loginEndpointsFor(siteForRealm(realm))
}

type loginEnvelopeError struct {
	Code   int
	Msg    string
	Status int
}

func (e *loginEnvelopeError) Error() string {
	return fmt.Sprintf("code=%d msg=%s", e.Code, e.Msg)
}

var loginEnvProxy atomic.Bool

// loginHTTP 设备授权专用 client（保留包级 var 供 relogin_test.go 替换 stub）：
// 禁用 ALPN h2（防半死连接拖死 auth/state 或轮询）；默认直连，环境代理由
// SetLoginEnvProxy 显式开启。
var loginHTTP = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: outbound.CheckRedirect,
	Transport: outbound.NewGuardTransport(&http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			if loginEnvProxy.Load() {
				return http.ProxyFromEnvironment(req)
			}
			return nil, nil
		},
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
	}),
}

// SetLoginEnvProxy 控制登录链路是否读取 HTTP(S)_PROXY。默认关闭，避免环境里的
// 反向代理参与登录请求；只有可信正向代理才可显式开启。
func SetLoginEnvProxy(enabled bool) {
	loginEnvProxy.Store(enabled)
}

func (p *Panel) effectiveLoginSite(site loginSite) loginSite {
	if p == nil || p.cfg.Upstream == nil {
		return site
	}
	out := site.WithVersions(
		p.cfg.Upstream.EffectiveClientVersion(site.Realm),
		p.cfg.Upstream.EffectiveCliVersion(site.Realm),
	)
	if ua := p.cfg.Upstream.EffectiveUserAgent(); ua != "" {
		out.UserAgent = ua
	}
	return out
}

func applyLoginHeaders(req *http.Request, hdrs map[string]string) {
	for k, v := range hdrs {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
}

// validUID 校验上游返回的 uid 是否可安全用于拼文件名。
// 只放行字母、数字、下划线、连字符（腾讯侧 uid 实测为 UUID 形态），
// 长度上限 64 兜底异常超长串；拒绝 . / \ 等路径字符与空串。
func validUID(uid string) bool {
	if uid == "" || len(uid) > 64 {
		return false
	}
	for _, c := range uid {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// apiEnvelope 与 upstream 同形：{code,msg,data}，code!=0 视为业务错误。
type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

const loginAttempts = 3

// doJSON 发一次设备码 JSON 请求并解信封；仅对「一个 HTTP 响应都没拿到」的纯传输故障重试。
func doJSON(method, fullURL string, extra map[string]string, body []byte, site loginSite) (json.RawMessage, int, error) {
	var lastErr error
	for attempt := 0; attempt < loginAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 400 * time.Millisecond)
		}
		data, status, err := doJSONOnce(method, fullURL, extra, body, site)
		if err == nil {
			return data, status, nil
		}
		if status != 0 {
			return nil, status, err
		}
		lastErr = err
	}
	return nil, 0, lastErr
}

func doJSONOnce(method, fullURL string, extra map[string]string, body []byte, site loginSite) (json.RawMessage, int, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, fullURL, rdr)
	if err != nil {
		return nil, 0, err
	}
	applyLoginHeaders(req, site.EndpointHeaders())
	applyLoginHeaders(req, extra)
	resp, err := loginHTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, resp.StatusCode, fmt.Errorf("read body: %w", readErr)
	}
	if resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("http_error: upstream %d", resp.StatusCode)
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("parse failed: %w", err)
	}
	if env.Code != 0 {
		return nil, resp.StatusCode, &loginEnvelopeError{Code: env.Code, Msg: env.Msg, Status: resp.StatusCode}
	}
	return env.Data, resp.StatusCode, nil
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func loginDeviceNonce() string {
	return firstNonEmptyEnv("WB2A_LOGIN_DEVICE_NONCE", "CODEBUDDY_LOGIN_DEVICE_NONCE")
}

func (p *Panel) loginDeviceToken(target *auth.Auth) string {
	if p != nil && p.cfg.Upstream != nil {
		if tok := strings.TrimSpace(p.cfg.Upstream.ResolveLoginDeviceToken(target)); tok != "" {
			return tok
		}
	}
	if tok := firstNonEmptyEnv("WB2A_LOGIN_DEVICE_TOKEN", "CODEBUDDY_LOGIN_DEVICE_TOKEN"); tok != "" {
		return tok
	}
	if path := firstNonEmptyEnv("WB2A_LOGIN_DEVICE_TOKEN_FILE", "CODEBUDDY_LOGIN_DEVICE_TOKEN_FILE"); path != "" {
		if b, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// loginStart 发起设备授权：POST auth/state 拿授权 URL。
// body 支持 {"site":"cn"|"intl"|"workbuddy"}（优先）或老前端 {"realm":"global"}（缺省 cn）。
func (p *Panel) loginStart(w http.ResponseWriter, r *http.Request) {
	p.startLogin(w, r, "")
}

// accountReloginStart 给指定账号发起重登（needs_relogin 的唯一出路）。
// 与添加新账号共用同一条设备授权流程，差别只在：realm/site 跟账号走、扫回来必须是它、
// 落盘就地合并（保留 device_token 等手写键）、成功后自动解禁。
func (p *Panel) accountReloginStart(w http.ResponseWriter, r *http.Request) {
	p.startLogin(w, r, r.PathValue("uid"))
}

// startLogin 设备授权流程本体。targetUID 非空 = 给该账号重登。
func (p *Panel) startLogin(w http.ResponseWriter, r *http.Request, targetUID string) {
	// 记录请求开始时刻，而不是 auth/state 返回后才记。慢速 OAuth 请求期间
	// 若账号被删除，登录完成时也必须被 accountDeletedAt 拦住。
	started := time.Now()
	p.accountMu.Lock()
	expectedByUID, snapErr := auth.SnapshotRefreshTokens(p.cfg.AuthDir)
	p.accountMu.Unlock()
	if snapErr != nil {
		writeErr(w, http.StatusInternalServerError, "snapshot auth tokens: "+snapErr.Error())
		return
	}
	site := siteOrDefault("")
	var targetAuth *auth.Auth
	expectedRT := ""
	if targetUID != "" {
		if p.cfg.Pool == nil {
			writeErr(w, http.StatusNotFound, "account not found")
			return
		}
		targetAuth = p.cfg.Pool.AuthByUID(targetUID)
		if targetAuth == nil {
			writeErr(w, http.StatusNotFound, "account not found")
			return
		}
		// realm 与站点必须跟原账号走（含 codebuddy.ai vs workbuddy.ai）。
		site = siteForAccount(targetAuth)
		expectedRT = targetAuth.RefreshTokenValue()
		if expectedRT == "" {
			expectedRT = expectedByUID[targetUID]
		}
	} else if r.Body != nil {
		var reqBody struct {
			Realm string `json:"realm"`
			Site  string `json:"site"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&reqBody); err == nil {
			if s := strings.ToLower(strings.TrimSpace(reqBody.Site)); s != "" {
				if !loginsite.ValidID(s) {
					writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid site %q (want cn|intl|workbuddy)", reqBody.Site))
					return
				}
				site = siteOrDefault(s)
			} else {
				site = siteForRealm(strings.ToLower(strings.TrimSpace(reqBody.Realm)))
			}
		}
	}
	site = p.effectiveLoginSite(site)
	epState, _, _, _ := loginEndpointsFor(site)
	devTok := p.loginDeviceToken(targetAuth)
	data, status, err := doJSON(http.MethodPost, epState, site.HeadersForState(devTok), []byte("{}"), site)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("auth state (upstream %d): %v", status, err))
		return
	}
	var st struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &st); err != nil || st.State == "" || st.AuthURL == "" {
		writeErr(w, http.StatusBadGateway, "auth state: missing state or authUrl")
		return
	}
	st.AuthURL = loginsite.DecorateAuthURL(st.AuthURL, site, loginDeviceNonce(), loginsite.NewLoginSessionID())

	p.loginMu.Lock()
	p.registerLoginSessionLocked(st.State, loginSession{
		created:       started,
		realm:         site.Realm,
		site:          site.ID,
		targetUID:     targetUID,
		expectedByUID: expectedByUID,
		expectedRT:    expectedRT,
	}, time.Now())
	p.loginMu.Unlock()

	action := "添加账号"
	if targetUID != "" {
		action = "重登 uid=" + targetUID
	}
	log.Printf("panel: 发起 OAuth %s realm=%s site=%s ver=%s（state=%s...）",
		action, site.Realm, site.ID, site.Version, st.State[:min(8, len(st.State))])
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "url": st.AuthURL, "state": st.State,
		"realm": site.Realm, "site": site.ID, "uid": targetUID,
	})
}

func (p *Panel) logPollOnce(state, msg string) {
	p.loginMu.Lock()
	s, ok := p.logins[state]
	if !ok || s.lastMsg == msg {
		p.loginMu.Unlock()
		return
	}
	s.lastMsg = msg
	p.logins[state] = s
	p.loginMu.Unlock()
	log.Printf("panel: 登录轮询 state=%s... 上游=%s", state[:min(8, len(state))], msg)
}

func writeLoginFatal(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"done":    false,
		"fatal":   true,
		"code":    code,
		"message": fmt.Sprintf("登录被上游拒绝（code=%d）：%s", code, msg),
	})
}

// loginPoll 轮询登录态。未完成 → {done:false}；终态拒登 → {done:false,fatal:true}；
// 完成 → 建凭证、就地合并落盘、热加载、签到 + 余额校验。
func (p *Panel) loginPoll(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		writeErr(w, http.StatusBadRequest, "missing state")
		return
	}
	p.loginMu.Lock()
	sess, known := p.logins[state]
	if known && sess.processing {
		p.loginMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": "正在写入凭据…"})
		return
	}
	if known {
		sess.processing = true
		p.logins[state] = sess
	}
	p.loginMu.Unlock()
	if !known {
		writeErr(w, http.StatusGone, "login session 已过期，请关闭后重新添加账号")
		return
	}
	defer func() {
		p.loginMu.Lock()
		if s, ok := p.logins[state]; ok {
			s.processing = false
			p.logins[state] = s
		}
		p.loginMu.Unlock()
	}()

	pollSite := siteOrDefault(sess.site)
	if sess.site == "" {
		pollSite = siteForRealm(sess.realm)
	}
	pollSite = p.effectiveLoginSite(pollSite)
	_, epToken, epAcct, _ := loginEndpointsFor(pollSite)

	tokRaw, _, err := doJSON(http.MethodGet, epToken+state, pollSite.HeadersForToken(), nil, pollSite)
	if err != nil {
		var envErr *loginEnvelopeError
		if errors.As(err, &envErr) && loginsite.CodeFatal(envErr.Code) {
			p.loginMu.Lock()
			delete(p.logins, state)
			p.loginMu.Unlock()
			log.Printf("panel: 登录被上游拒绝 state=%s... code=%d msg=%s", state[:min(8, len(state))], envErr.Code, envErr.Msg)
			writeLoginFatal(w, envErr.Code, envErr.Msg)
			return
		}
		p.logPollOnce(state, err.Error())
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": err.Error()})
		return
	}
	var tok struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(tokRaw, &tok); err != nil || tok.AccessToken == "" {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": "waiting for login"})
		return
	}

	var acct struct {
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	acctRaw, _, errAcct := doJSON(http.MethodGet, epAcct+state, pollSite.HeadersForAccount(tok.AccessToken), nil, pollSite)
	if errAcct == nil {
		_ = json.Unmarshal(acctRaw, &acct)
	} else {
		var envErr *loginEnvelopeError
		if errors.As(errAcct, &envErr) {
			if loginsite.CodePending(envErr.Code) {
				p.logPollOnce(state, errAcct.Error())
				writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": errAcct.Error()})
				return
			}
			if loginsite.CodeFatal(envErr.Code) {
				p.loginMu.Lock()
				delete(p.logins, state)
				p.loginMu.Unlock()
				log.Printf("panel: 登录账号信息被上游拒绝 state=%s... code=%d msg=%s", state[:min(8, len(state))], envErr.Code, envErr.Msg)
				writeLoginFatal(w, envErr.Code, envErr.Msg)
				return
			}
		}
	}
	if acct.UID == "" {
		writeErr(w, http.StatusBadGateway, "login done but no uid（token 已发但账号信息获取失败，请重试）")
		return
	}
	// UID 来自上游响应，未经校验就用于拼文件名会被路径穿越利用
	// （filepath.Join("./auths", "workbuddy-../../evil.json") → auths/evil.json）。
	// UID 是腾讯侧账号标识，实测为 UUID（十六进制与连字符），故只放行 [A-Za-z0-9_-]。
	if !validUID(acct.UID) {
		writeErr(w, http.StatusBadGateway, "上游返回的 uid 含非法字符，拒绝落盘（防路径穿越）")
		return
	}
	// 重登：扫回来的必须是目标账号本身。不一致时一个字节都不动。
	if sess.targetUID != "" && acct.UID != sess.targetUID {
		p.loginMu.Lock()
		delete(p.logins, state)
		p.loginMu.Unlock()
		writeErr(w, http.StatusConflict, fmt.Sprintf(
			"扫到的账号（uid=%s）与目标账号（uid=%s）不一致：目标账号未被改动，请重新发起重登并确认扫的是同一个号",
			acct.UID, sess.targetUID))
		return
	}

	if err := os.MkdirAll(p.cfg.AuthDir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "mkdir auth dir: "+err.Error())
		return
	}
	// /auth/token 有时不回传或回传空 domain：重登时优先继承原号已存 domain（防把
	// codebuddy.ai 重登抹成空），新国际站登录若仍空则按站点域名兜底（codebuddy.ai/workbuddy.ai）。
	domain := strings.TrimSpace(tok.Domain)
	if domain == "" && sess.targetUID != "" && p.cfg.Pool != nil {
		if prev := p.cfg.Pool.AuthByUID(sess.targetUID); prev != nil {
			domain = strings.TrimSpace(prev.DomainValue())
		}
	}
	if domain == "" && pollSite.Realm == loginsite.RealmGlobal {
		domain = pollSite.Domain
	}
	const maxLoginExpiresInSeconds = int64(10 * 365 * 24 * time.Hour / time.Second)
	if tok.ExpiresIn <= 0 || tok.ExpiresIn > maxLoginExpiresInSeconds {
		writeErr(w, http.StatusBadGateway, "invalid expires_in from upstream")
		return
	}
	a := &auth.Auth{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix(),
		Domain:       domain,
		UID:          acct.UID,
		EnterpriseID: acct.EnterpriseID,
		Nickname:     acct.Nickname,
		FilePath:     p.authFileForUID(acct.UID),
	}
	if sess.realm == loginsite.RealmGlobal {
		if _, err := auth.BackfillRealmFor(a, loginsite.RealmGlobal); err != nil {
			writeErr(w, http.StatusInternalServerError, "set realm: "+err.Error())
			return
		}
	} else {
		_, _ = a.BackfillRealm()
	}
	p.accountMu.Lock()
	if p.accountDeletedAfterLocked(acct.UID, sess.created) {
		p.accountMu.Unlock()
		p.loginMu.Lock()
		delete(p.logins, state)
		p.loginMu.Unlock()
		writeErr(w, http.StatusConflict, "account was removed while login was in progress; please start a new login")
		return
	}
	files, findErr := auth.FindFilesByUID(p.cfg.AuthDir, acct.UID)
	if findErr != nil {
		p.accountMu.Unlock()
		writeErr(w, http.StatusInternalServerError, "scan auth files: "+findErr.Error())
		return
	}
	if len(files) > 1 {
		p.accountMu.Unlock()
		writeErr(w, http.StatusConflict, "multiple auth files exist for this uid; clean up duplicates before login")
		return
	}
	expectedRT := sess.expectedByUID[acct.UID]
	if sess.targetUID == acct.UID && sess.expectedRT != "" {
		expectedRT = sess.expectedRT
	}
	if len(files) == 1 && expectedRT == "" {
		p.accountMu.Unlock()
		writeErr(w, http.StatusConflict, "auth file appeared during login; please retry")
		return
	}
	a.SetExpectedDiskRefreshToken(expectedRT)
	a.SetRequireExistingFile(expectedRT != "")
	if err := a.SaveAtomicMerged(); err != nil {
		p.accountMu.Unlock()
		writeErr(w, http.StatusInternalServerError, "save auth: "+err.Error())
		return
	}
	if p.cfg.Pool != nil {
		p.cfg.Pool.Add(a)
		p.cfg.Pool.Revive(acct.UID)
		p.cfg.Pool.ClearRefreshTokenDead(acct.UID)
	}
	p.accountMu.Unlock()

	checkinMsg := ""
	remain := int64(-1)
	total := int64(0)
	if p.cfg.Upstream != nil {
		if sess.realm == loginsite.RealmGlobal {
			if activated, err := p.cfg.Upstream.GlobalCompleteRegistration(a); err != nil {
				checkinMsg = "注册激活失败: " + err.Error()
				log.Printf("panel: global 注册激活 uid=%s: %v", acct.UID, err)
			} else if activated {
				log.Printf("panel: global 注册激活 uid=%s 完成", acct.UID)
			}
			if claimed, err := p.cfg.Upstream.ClaimTrial(a); err != nil {
				checkinMsg = joinMsg(checkinMsg, "trial 领取失败: "+err.Error())
				log.Printf("panel: global trial uid=%s: %v", acct.UID, err)
			} else if claimed {
				log.Printf("panel: global trial uid=%s 已领", acct.UID)
			}
		} else if !a.IsEnterprise() {
			if err := p.cfg.Upstream.DailyCheckin(a); err != nil {
				checkinMsg = err.Error()
			}
		}
		if rm, tt, err := p.cfg.Upstream.UserResource(a); err == nil {
			remain, total = rm, tt
			if p.cfg.Pool != nil {
				p.cfg.Pool.ReenableIfCredits(acct.UID, rm, tt)
			}
		}
	}

	p.loginMu.Lock()
	delete(p.logins, state)
	p.loginMu.Unlock()
	relogin := sess.targetUID != ""
	if relogin {
		log.Printf("panel: 重登完成 uid=%s nickname=%q realm=%s site=%s（凭证已就地改写并解禁）", acct.UID, acct.Nickname, sess.realm, pollSite.ID)
	} else {
		log.Printf("panel: 新账号已热加载 uid=%s nickname=%q realm=%s site=%s（免重启生效）", acct.UID, acct.Nickname, sess.realm, pollSite.ID)
	}
	if a.IsEnterpriseSession() && !a.IsEnterprise() {
		log.Printf("panel: WARN uid=%s 的凭证带企业上下文（JWT enterprise_id 非空）：成长任务行为事件会被上游丢弃；建议移除账号后以个人身份重新登录", acct.UID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"done":            true,
		"uid":             acct.UID,
		"nickname":        acct.Nickname,
		"realm":           sess.realm,
		"site":            pollSite.ID,
		"credits":         remain,
		"credits_total":   total,
		"checkin_message": checkinMsg,
		"relogin":         relogin,
	})
}

// authFileForUID 找该 uid 已存在的 auth 文件（就地改写用）；找不到才回落
// workbuddy-<uid>.json。
//
// 为什么不能直接拼默认名：用户从本机导入/手写的文件可能叫别的名字
// （workbuddy-cn-1.json 之类）。按默认名新建会在 auths 里留下同 uid 的两份，
// 而 LoadDir 用文件名排序决定谁覆盖谁——加载结果变成运气问题。
func (p *Panel) authFileForUID(uid string) string {
	if files, err := auth.FindFilesByUID(p.cfg.AuthDir, uid); err == nil && len(files) > 0 {
		return files[0]
	}
	return filepath.Join(p.cfg.AuthDir, fmt.Sprintf("workbuddy-%s.json", uid))
}

// joinMsg 拼接 login 完成后的提示消息（多段用「；」连接，空段跳过）。
func joinMsg(parts ...string) string {
	out := ""
	for _, s := range parts {
		if s == "" {
			continue
		}
		if out != "" {
			out += "；"
		}
		out += s
	}
	return out
}

// loginRegions 返回 global 注册可选地区（panel 前端选地区弹窗用；CN 不调用）。
// 未持账号时返回白名单静态兜底（前端只读展示，不依赖上游）。
func (p *Panel) loginRegions(w http.ResponseWriter, r *http.Request) {
	// 静态白名单（对齐国际版 web 展示集）：面板前端只读展示，无需账号态。
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"regions": []map[string]string{
			{"code": "HK", "name": "Hong Kong"},
			{"code": "MO", "name": "Macao"},
			{"code": "SG", "name": "Singapore"},
			{"code": "TH", "name": "Thailand"},
			{"code": "PH", "name": "Philippines"},
			{"code": "MY", "name": "Malaysia"},
			{"code": "ID", "name": "Indonesia"},
		},
	})
}
