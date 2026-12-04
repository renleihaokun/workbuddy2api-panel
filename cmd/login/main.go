// login — WorkBuddy OAuth 登录命令行工具（CN / intl / workbuddy 三站统一走 internal/loginsite）。
//
// 两个主子命令，由 login.sh 顺序驱动：
//
//	login [--site=cn|intl|workbuddy] [--realm=cn|global] url   → POST /v2/plugin/auth/state?platform=<站点 Platform>
//	login [--site=cn|intl|workbuddy] [--realm=cn|global] poll  → 读 state，GET /v2/plugin/auth/token 与 login/account
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"time"

	auth2 "github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
)

// 登录 state 落盘路径（var 便于测试替换临时文件；os.TempDir() 在 Windows 与 Linux 上均合法）
var stateFile = filepath.Join(os.TempDir(), "wb2api-login-state.json")

// exitFunc 供测试替换（默认 os.Exit；测试临时替换为 panic 以进程内捕获 fatal）。
var exitFunc = os.Exit

// realmConfig 按 realm 返回上游 base 与 Origin/Referer origin（兼容旧调用）。
func realmConfig(realm string) (base, origin string) {
	s := loginsite.ForRealm(realm)
	return s.API, s.Origin
}

func commonHeaders(site loginsite.Site) func(*http.Request) {
	hdrs := site.EndpointHeaders()
	return func(req *http.Request) {
		for k, v := range hdrs {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
	}
}

func withExtra(base func(*http.Request), extra map[string]string) func(*http.Request) {
	return func(req *http.Request) {
		base(req)
		for k, v := range extra {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
	}
}

// apiEnvelope 与 main.go 一致
type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type envelopeError struct {
	Code   int
	Msg    string
	Status int
}

func (e *envelopeError) Error() string {
	return fmt.Sprintf("code=%d msg=%s", e.Code, e.Msg)
}

// doJSON 发一次 JSON 请求并解信封：{code,msg,data}，code!=0 → *envelopeError。
func doJSON(client *http.Client, method, fullURL string, headers func(*http.Request), body io.Reader) (json.RawMessage, int, error) {
	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return nil, 0, err
	}
	if headers != nil {
		headers(req)
	} else {
		commonHeaders(loginsite.Default())(req)
	}
	resp, err := client.Do(req)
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
		return nil, resp.StatusCode, &envelopeError{Code: env.Code, Msg: env.Msg, Status: resp.StatusCode}
	}
	return env.Data, resp.StatusCode, nil
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "login: "+format+"\n", args...)
	exitFunc(1)
}

type loginState struct {
	State string `json:"state"`
	Realm string `json:"realm,omitempty"`
	Site  string `json:"site,omitempty"`
}

// realm 取值枚举（与 internal/auth 的 Realm() 归一化输出一致）。
const (
	realmCN     = loginsite.RealmCN
	realmGlobal = loginsite.RealmGlobal
)

// parseRealmArgs 解析开头的 --realm=cn|global（或分离式 --realm <v>）flag，缺省 cn。
func parseRealmArgs(args []string) (realm string, rest []string, err error) {
	realm = realmCN
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--realm":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--realm requires a value")
			}
			v := strings.ToLower(strings.TrimSpace(args[i+1]))
			if v != realmCN && v != realmGlobal {
				return "", nil, fmt.Errorf("invalid --realm %q (want cn|global)", args[i+1])
			}
			realm = v
			i++
		case strings.HasPrefix(a, "--realm="):
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--realm=")))
			if v != realmCN && v != realmGlobal {
				return "", nil, fmt.Errorf("invalid --realm %q (want cn|global)", v)
			}
			realm = v
		default:
			rest = append(rest, a)
		}
	}
	return realm, rest, nil
}

// parseSiteArgs 解析 --site=cn|intl|workbuddy 与 --realm=cn|global（显式 --site 优先）。
func parseSiteArgs(args []string) (site loginsite.Site, rest []string, err error) {
	var siteID string
	var kept []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--site":
			if i+1 >= len(args) {
				return loginsite.Site{}, nil, fmt.Errorf("--site requires a value")
			}
			siteID = args[i+1]
			i++
		case strings.HasPrefix(a, "--site="):
			siteID = strings.TrimPrefix(a, "--site=")
		default:
			kept = append(kept, a)
		}
	}
	realm, kept, err := parseRealmArgs(kept)
	if err != nil {
		return loginsite.Site{}, nil, err
	}
	if siteID != "" {
		id := strings.ToLower(strings.TrimSpace(siteID))
		if !loginsite.ValidID(id) {
			return loginsite.Site{}, nil, fmt.Errorf("invalid --site %q (want cn|intl|workbuddy)", siteID)
		}
		return loginsite.For(id), kept, nil
	}
	return loginsite.ForRealm(realm), kept, nil
}

// resolveRealmInput 把交互式选域的一行输入归一化为 realm。
func resolveRealmInput(input string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "", "1", "cn":
		return realmCN, true
	case "2", "global":
		return realmGlobal, true
	}
	return "", false
}

// promptRealm 交互式选域。
func promptRealm(in io.Reader, out io.Writer) string {
	fmt.Fprintln(out, "选择登录版本: 1) 国内版(cn) 2) 国际版(global) [默认 1/cn]: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return realmCN
	}
	if realm, ok := resolveRealmInput(line); ok {
		return realm
	}
	fmt.Fprintln(out, "无效选择，默认国内版 cn")
	return realmCN
}

func validateRealmMatch(stateRealm, cliRealm string) error {
	if stateRealm != "" && stateRealm != cliRealm {
		return fmt.Errorf("realm mismatch: state file realm=%q, command --realm=%q（url 与 poll 需同一 realm）", stateRealm, cliRealm)
	}
	return nil
}

func validateSiteMatch(stateSite, cliSite string) error {
	if stateSite != "" && stateSite != cliSite {
		return fmt.Errorf("site mismatch: state file site=%q, command --site=%q（url 与 poll 需同一站点）", stateSite, cliSite)
	}
	return nil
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

func loginDeviceToken() string {
	if tok := firstNonEmptyEnv("WB2A_DEVICE_TOKEN", "WB2A_LOGIN_DEVICE_TOKEN", "CODEBUDDY_LOGIN_DEVICE_TOKEN"); tok != "" {
		return tok
	}
	if p := firstNonEmptyEnv("WB2A_DEVICE_TOKEN_FILE", "WB2A_LOGIN_DEVICE_TOKEN_FILE", "CODEBUDDY_LOGIN_DEVICE_TOKEN_FILE"); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// runURL 执行 url 子命令：向站点 auth/state 端点 POST 取授权 URL，
// state 落盘（带 realm+site），stdout 打印修饰后 authURL。
func runURL(site loginsite.Site, statePath string, client *http.Client, out io.Writer) {
	epState, _, _, _ := site.Endpoints()
	headers := withExtra(commonHeaders(site), site.HeadersForState(loginDeviceToken()))
	data, _, err := doJSON(client, http.MethodPost, epState, headers, bytes.NewReader([]byte("{}")))
	if err != nil {
		fatal("auth state failed: %v", err)
	}
	var st struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &st); err != nil || st.State == "" || st.AuthURL == "" {
		fatal("auth state: missing state or authUrl")
	}
	st.AuthURL = loginsite.DecorateAuthURL(st.AuthURL, site, loginDeviceNonce(), loginsite.NewLoginSessionID())
	raw, _ := json.Marshal(loginState{State: st.State, Realm: site.Realm, Site: site.ID})
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		fatal("write state: %v", err)
	}
	fmt.Fprintln(out, st.AuthURL)
}

// runPoll 执行 poll 子命令：读 state 文件（校验 realm+site），GET auth/token，
// 成功再 GET login/account（带 Bearer），stdout 打印完整 token+account JSON。
func runPoll(site loginsite.Site, statePath string, client *http.Client, out io.Writer) {
	raw, err := os.ReadFile(statePath)
	if err != nil {
		fatal("read state: %v (先跑 login url)", err)
	}
	var ls loginState
	if err := json.Unmarshal(raw, &ls); err != nil {
		fatal("parse state: %v", err)
	}
	if err := validateRealmMatch(ls.Realm, site.Realm); err != nil {
		fatal("%v", err)
	}
	if err := validateSiteMatch(ls.Site, site.ID); err != nil {
		fatal("%v", err)
	}
	_, epToken, epAcct, _ := site.Endpoints()
	tokHdr := withExtra(commonHeaders(site), site.HeadersForToken())
	tokRaw, status, errTok := doJSON(client, http.MethodGet, epToken+ls.State, tokHdr, nil)
	if errTok != nil {
		var envErr *envelopeError
		if errors.As(errTok, &envErr) && loginsite.CodeFatal(envErr.Code) {
			fatal("登录被上游拒绝（code=%d）：%s", envErr.Code, envErr.Msg)
		}
		if status == 0 || status >= 500 {
			fatal("token endpoint error: %v", errTok)
		}
		fatal("登录未完成（waiting for login）。请确认已在浏览器完成登录再按 y")
	}
	var tok struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(tokRaw, &tok); err != nil || tok.AccessToken == "" {
		fatal("登录未完成（waiting for login）。请确认已在浏览器完成登录再按 y")
	}
	var acct struct {
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	acctHdr := withExtra(commonHeaders(site), site.HeadersForAccount(tok.AccessToken))
	acctRaw, acctStatus, errAcct := doJSON(client, http.MethodGet, epAcct+ls.State, acctHdr, nil)
	if errAcct != nil {
		var envErr *envelopeError
		if errors.As(errAcct, &envErr) {
			if loginsite.CodeFatal(envErr.Code) {
				fatal("登录被上游拒绝（code=%d）：%s", envErr.Code, envErr.Msg)
			}
			if loginsite.CodePending(envErr.Code) {
				fatal("账号信息正在落库（code=%d），请稍候再试 poll", envErr.Code)
			}
		}
		fatal("account endpoint error (http %d): %v（state 已保留，可重试 poll）", acctStatus, errAcct)
	}
	_ = json.Unmarshal(acctRaw, &acct)
	if acct.UID == "" {
		fatal("login done but no uid（token 已发但账号信息为空，state 已保留，可重试 poll）")
	}
	oraw, _ := json.Marshal(buildLoginOutput(tok, site.Realm, acct))
	fmt.Fprintln(out, string(oraw))
	os.Remove(statePath)
}

// buildLoginOutput 组装 poll 输出的完整 JSON（login.sh 据此落盘 auth 文件）。
func buildLoginOutput(tok struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	Domain       string `json:"domain"`
}, realm string, acct struct {
	UID          string `json:"uid"`
	EnterpriseID string `json:"enterpriseId"`
	Nickname     string `json:"nickname"`
}) map[string]any {
	return map[string]any{
		"access_token":  tok.AccessToken,
		"refresh_token": tok.RefreshToken,
		"expires_in":    tok.ExpiresIn,
		"domain":        tok.Domain,
		"realm":         auth2.ResolveRealm(realm, tok.Domain),
		"uid":           acct.UID,
		"enterprise_id": acct.EnterpriseID,
		"nickname":      acct.Nickname,
	}
}

func main() {
	site, rest, err := parseSiteArgs(os.Args[1:])
	if err != nil {
		fatal("%v (usage: login [--site=cn|intl|workbuddy] [--realm=cn|global] <url|poll|realm>)", err)
	}
	if len(rest) < 1 {
		fatal("usage: login [--site=cn|intl|workbuddy] [--realm=cn|global] <url|poll>")
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Timeout: 30 * time.Second,
		Jar:     jar,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   8 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
		},
	}

	switch rest[0] {
	case "url":
		runURL(site, stateFile, client, os.Stdout)

	case "poll":
		runPoll(site, stateFile, client, os.Stdout)

	case "realm":
		realm := promptRealm(os.Stdin, os.Stderr)
		fmt.Println(realm)

	default:
		fatal("unknown subcommand %q (want url|poll|realm)", rest[0])
	}
}
