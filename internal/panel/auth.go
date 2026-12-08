// auth.go 控制台独立登录：密码/legacy 登录、HttpOnly 会话、CSRF、防爆破。
//
// 设计要点：
//   - password 模式只认会话 Cookie，api_key 完全不能进控制台；
//   - legacy_api_key 只作为迁移/逃生模式，脚本仍可用 Bearer，浏览器登录后也
//     改走 Cookie（不再把 key 存 localStorage）；
//   - 所有非 GET 的面板写操作在会话模式下都要求 X-WB2A-CSRF: 1 + 同源 Origin；
//   - 登录失败按 IP 限流，日志只记 IP/次数，不记密码。
package panel

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

const (
	sessionCookieName = "wb2a_panel"
	csrfHeaderName    = "X-WB2A-CSRF"
	loginBodyLimit    = 4 << 10
)

// authConfig 当前生效的控制台鉴权配置（Live 优先，回落静态字段）。
// 空 Mode 在 New 里已按 api_key 推导；这里再兜一层，兼容测试直接构造 Panel。
func (p *Panel) authConfig() panelauth.Config {
	if p.cfg.Live != nil {
		if a := p.cfg.Live.Load().PanelAuth; a.Mode != "" {
			return panelauth.NormalizeConfig(a)
		}
	}
	a := p.cfg.Auth
	if a.Mode == "" {
		a.Mode = panelauth.ResolveMode("", p.apiKey())
	}
	return panelauth.NormalizeConfig(a)
}

func (p *Panel) credentialID(a panelauth.Config) string {
	return panelauth.CredentialID(a.Mode, a.PasswordHash, p.apiKey())
}

// sessionStore 懒初始化，保证直接构造的 Panel（测试/裸用）也不会 panic。
func (p *Panel) sessionStore() *panelauth.SessionStore {
	p.authMu.Lock()
	defer p.authMu.Unlock()
	if p.sessions == nil {
		p.sessions = panelauth.NewPersistentSessionStore(p.cfg.SessionFile, 128)
	}
	return p.sessions
}

// loginLimiter 按当前配置取限流器；max_fails / lockout 变了就重建（计数清零，
// 属于可接受的配置切换代价）。
func (p *Panel) loginLimiter(a panelauth.Config) *panelauth.Limiter {
	id := limiterKey(a)
	p.authMu.Lock()
	defer p.authMu.Unlock()
	if p.limiter == nil || p.limiterID != id {
		p.limiter = panelauth.NewLimiter(a.LoginMaxFails, a.LoginLockout)
		p.limiterID = id
	}
	return p.limiter
}

func limiterKey(a panelauth.Config) string {
	return fmt.Sprintf("%d/%s", a.LoginMaxFails, a.LoginLockout)
}

// withAuth 面板 API 的统一鉴权入口。
func (p *Panel) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a := p.authConfig()
		viaSession := false
		switch a.Mode {
		case panelauth.ModeNone:
			// 显式关闭控制台鉴权：只适合隔离环境，启动日志已告警。
		case panelauth.ModePassword:
			if _, ok := p.sessionFor(r, a); !ok {
				writeErr(w, http.StatusUnauthorized, "login_required")
				return
			}
			viaSession = true
		case panelauth.ModeLegacyAPIKey:
			if _, ok := p.sessionFor(r, a); ok {
				viaSession = true
				break
			}
			key := p.apiKey()
			if key == "" {
				// 显式 legacy 但 api_key 为空是配置错误；不能因为空 key 让 Bearer 放行。
				writeErr(w, http.StatusServiceUnavailable, "panel_auth_misconfigured")
				return
			}
			if !httpauth.VerifyBearer(r, key) {
				writeErr(w, http.StatusUnauthorized, "invalid_api_key")
				return
			}
		default:
			writeErr(w, http.StatusServiceUnavailable, "panel_auth_misconfigured")
			return
		}
		if viaSession && !isSafeMethod(r.Method) {
			if err := p.checkCSRF(r); err != nil {
				writeErr(w, http.StatusForbidden, err.Error())
				return
			}
		}
		next(w, r)
	}
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// sessionFor 读取并校验当前会话；凭据变化（改密码/切模式/改 legacy api_key）
// 会立即清空所有旧会话。
func (p *Panel) sessionFor(r *http.Request, a panelauth.Config) (panelauth.Session, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return panelauth.Session{}, false
	}
	sess, ok := p.sessionStore().Get(c.Value, time.Now(), a.SessionIdle)
	if !ok {
		return panelauth.Session{}, false
	}
	if sess.CredentialID != p.credentialID(a) {
		p.sessionStore().DeleteAll()
		return panelauth.Session{}, false
	}
	return sess, true
}

// authState 公开的登录状态：只告诉前端模式/是否已登录/能否改密码，不泄露秘密。
func (p *Panel) authState(w http.ResponseWriter, r *http.Request) {
	a := p.authConfig()
	authenticated := a.Mode == panelauth.ModeNone
	if !authenticated {
		if _, ok := p.sessionFor(r, a); ok {
			authenticated = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                        true,
		"mode":                      string(a.Mode),
		"authenticated":             authenticated,
		"password_set":              a.PasswordHash != "",
		"legacy":                    a.Mode == panelauth.ModeLegacyAPIKey,
		"password_change_available": p.cfg.SaveConfig != nil && a.Mode != panelauth.ModeNone,
		"session_ttl":               a.SessionTTL.String(),
		"session_ttl_sec":           int(a.SessionTTL.Seconds()),
		"session_idle":              a.SessionIdle.String(),
		"session_idle_sec":          int(a.SessionIdle.Seconds()),
		"session_persistent":        p.sessionStore().Persistent(),
		"login_lockout_sec":         int(a.LoginLockout.Seconds()),
	})
}

// authLogin 登录：password 模式校验 PBKDF2，legacy 模式校验 api_key。
func (p *Panel) authLogin(w http.ResponseWriter, r *http.Request) {
	a := p.authConfig()
	if a.Mode == panelauth.ModeNone {
		writeErr(w, http.StatusConflict, "auth_not_required")
		return
	}
	if err := p.checkCSRF(r); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if a.Mode == panelauth.ModePassword && a.PasswordHash == "" {
		writeErr(w, http.StatusServiceUnavailable, "password_not_configured")
		return
	}
	var body struct {
		Secret string `json:"secret"`
	}
	if !decodeJSONBody(w, r, &body, loginBodyLimit) {
		return
	}
	secret := body.Secret
	if strings.TrimSpace(secret) == "" {
		writeErr(w, http.StatusBadRequest, "empty_secret")
		return
	}

	ip := p.clientIP(r)
	limiter := p.loginLimiter(a)
	now := time.Now()
	if ok, retry := limiter.Allow(ip, now); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		writeErr(w, http.StatusTooManyRequests, "too_many_attempts")
		return
	}

	var ok bool
	switch a.Mode {
	case panelauth.ModePassword:
		ok = panelauth.Verify(a.PasswordHash, secret)
	case panelauth.ModeLegacyAPIKey:
		ok = httpauth.VerifySecret(secret, p.apiKey())
	}
	if !ok {
		limiter.Fail(ip, now)
		log.Printf("panel: 控制台登录失败 ip=%s mode=%s failures=%d", ip, a.Mode, limiter.Failures(ip, now))
		writeErr(w, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	limiter.Reset(ip)

	token, expires, err := p.sessionStore().Create(p.credentialID(a), now, a.SessionTTL)
	if err != nil {
		log.Printf("panel: 创建控制台会话失败 ip=%s: %v", ip, err)
		writeErr(w, http.StatusInternalServerError, "create_session_failed")
		return
	}
	p.setSessionCookie(w, r, a, token)
	log.Printf("panel: 控制台登录成功 ip=%s mode=%s", ip, a.Mode)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"mode":       string(a.Mode),
		"expires_at": expires.Unix(),
	})
}

// authLogout 删除当前会话并清 Cookie（幂等）。
func (p *Panel) authLogout(w http.ResponseWriter, r *http.Request) {
	if err := p.checkCSRF(r); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		p.sessionStore().Delete(c.Value)
	}
	p.clearSessionCookie(w, r, p.authConfig())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// authPassword 修改控制台密码或会话保持策略；legacy 模式设置密码后自动切到 password。
func (p *Panel) authPassword(w http.ResponseWriter, r *http.Request) {
	a := p.authConfig()
	if a.Mode == panelauth.ModeNone {
		writeErr(w, http.StatusConflict, "auth_not_required")
		return
	}
	if p.cfg.SaveConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	if err := p.checkCSRF(r); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	var body struct {
		CurrentSecret string `json:"current_secret"`
		NewPassword   string `json:"new_password"`
		SessionTTL    string `json:"session_ttl"`
		SessionIdle   string `json:"session_idle"`
	}
	if !decodeJSONBody(w, r, &body, loginBodyLimit) {
		return
	}
	changePW := body.NewPassword != ""
	ttlStr := strings.TrimSpace(body.SessionTTL)
	idleStr := strings.TrimSpace(body.SessionIdle)
	if !changePW && ttlStr == "" && idleStr == "" {
		writeErr(w, http.StatusBadRequest, "no_changes")
		return
	}
	if changePW {
		if n := utf8.RuneCountInString(body.NewPassword); n < panelauth.MinPasswordLen || n > panelauth.MaxPasswordLen {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("password_length_%d_%d", panelauth.MinPasswordLen, panelauth.MaxPasswordLen))
			return
		}
	}
	if ttlStr != "" {
		d, err := time.ParseDuration(ttlStr)
		if err != nil || d < panelauth.MinSessionTTL {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid_session_ttl_min_%s", panelauth.MinSessionTTL))
			return
		}
	}
	if idleStr != "" {
		d, err := time.ParseDuration(idleStr)
		if err != nil || d < 0 {
			writeErr(w, http.StatusBadRequest, "invalid_session_idle")
			return
		}
	}

	ip := p.clientIP(r)
	limiter := p.loginLimiter(a)
	now := time.Now()
	if ok, retry := limiter.Allow(ip, now); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		writeErr(w, http.StatusTooManyRequests, "too_many_attempts")
		return
	}
	var ok bool
	switch a.Mode {
	case panelauth.ModePassword:
		ok = panelauth.Verify(a.PasswordHash, body.CurrentSecret)
	case panelauth.ModeLegacyAPIKey:
		ok = httpauth.VerifySecret(body.CurrentSecret, p.apiKey())
	}
	if !ok {
		limiter.Fail(ip, now)
		log.Printf("panel: 修改控制台安全设置时当前凭据校验失败 ip=%s mode=%s", ip, a.Mode)
		writeErr(w, http.StatusUnauthorized, "invalid_current_secret")
		return
	}

	authPatch := map[string]any{}
	if changePW {
		hash, err := panelauth.Hash(body.NewPassword)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "hash_password_failed")
			return
		}
		authPatch["mode"] = string(panelauth.ModePassword)
		authPatch["password_hash"] = hash
	}
	if ttlStr != "" {
		authPatch["session_ttl"] = ttlStr
	}
	if idleStr != "" {
		authPatch["session_idle"] = idleStr
	}
	patch := map[string]any{
		"panel": map[string]any{
			"auth": authPatch,
		},
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "marshal_patch_failed")
		return
	}
	if _, err := p.cfg.SaveConfig(raw); err != nil {
		writeErr(w, http.StatusBadRequest, "save_config: "+err.Error())
		return
	}
	limiter.Reset(ip)
	if changePW {
		// 凭据已变：所有旧会话立即失效（包括当前这条），前端重新登录。
		p.sessionStore().DeleteAll()
		p.clearSessionCookie(w, r, a)
		log.Printf("panel: 控制台密码已更新 ip=%s mode=password（旧会话已全部失效）", ip)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"mode":             string(panelauth.ModePassword),
			"relogin_required": true,
		})
		return
	}
	updated := p.authConfig()
	log.Printf("panel: 控制台会话策略已更新 ip=%s session_ttl=%s session_idle=%s", ip, updated.SessionTTL, updated.SessionIdle)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"mode":             string(updated.Mode),
		"relogin_required": false,
		"session_ttl":      updated.SessionTTL.String(),
		"session_idle":     updated.SessionIdle.String(),
	})
}

func (p *Panel) setSessionCookie(w http.ResponseWriter, r *http.Request, a panelauth.Config, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/panel",
		HttpOnly: true,
		Secure:   p.cookieSecure(r, a),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(a.SessionTTL.Seconds()),
	})
}

func (p *Panel) clearSessionCookie(w http.ResponseWriter, r *http.Request, a panelauth.Config) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/panel",
		HttpOnly: true,
		Secure:   p.cookieSecure(r, a),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}

// cookieSecure 决定 Cookie 的 Secure 标志。
// auto：直接 TLS，或“回环反代 + X-Forwarded-Proto: https”。nginx 配置已经设置
// X-Forwarded-Proto，因此公网 HTTPS 访问会拿到 Secure Cookie；本机 HTTP 直连
// 则不会，避免浏览器拒收导致登录循环。
func (p *Panel) cookieSecure(r *http.Request, a panelauth.Config) bool {
	switch strings.ToLower(strings.TrimSpace(a.CookieSecure)) {
	case panelauth.CookieSecureAlways:
		return true
	case panelauth.CookieSecureNever:
		return false
	}
	if r.TLS != nil {
		return true
	}
	if remoteIsLoopback(r.RemoteAddr) && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	return false
}

// checkCSRF 双层校验：自定义头（跨站表单带不上）+ Origin/Sec-Fetch-Site。
// 只用于会话型写操作；legacy 的 Bearer 请求天然不受 CSRF 影响。
func (p *Panel) checkCSRF(r *http.Request) error {
	if r.Header.Get(loginCSRFHeader()) != "1" {
		return fmt.Errorf("missing_csrf_header")
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Hostname(), requestHostname(r)) {
			return fmt.Errorf("origin_mismatch")
		}
	}
	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" {
		if site != "same-origin" && site != "none" {
			return fmt.Errorf("cross_site_request")
		}
	}
	return nil
}

func loginCSRFHeader() string { return csrfHeaderName }

func requestHostname(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// clientIP 取真实客户端 IP：只有直连方是回环（本机 nginx）时才信任反代头，
// 防止服务被直接暴露时外部伪造 X-Real-IP 绕过限流。
func (p *Panel) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if remoteIsLoopback(r.RemoteAddr) {
		if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(v) != nil {
			return v
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if net.ParseIP(first) != nil {
				return first
			}
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}

func remoteIsLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, "content_type_must_be_json")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json")
		return false
	}
	return true
}
