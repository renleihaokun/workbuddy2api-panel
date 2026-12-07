package panel

import (
	"strings"
	"testing"
)

// 控制台登录层必须替代旧的密钥门；旧 id 残留会让 app.js 找不到节点。
func TestIndexHasLoginVeilNotKeyGate(t *testing.T) {
	body := string(indexHTML)
	for _, want := range []string{
		`id="loginVeil"`,
		`id="loginForm"`,
		`id="btnLogin"`,
		`id="btnLogout"`,
		`id="btnSecurity"`,
		`id="legacyBanner"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %s", want)
		}
	}
	for _, old := range []string{`id="keyVeil"`, `id="keyInput"`, `id="keyForm"`, `id="btnKey"`} {
		if strings.Contains(body, old) {
			t.Errorf("index.html still contains legacy key gate %s", old)
		}
	}
	if strings.Contains(body, "访问密钥") {
		t.Error("index.html still says 访问密钥")
	}
}

// app.js 不得再把 api_key 写进 localStorage；认证必须走 Cookie + CSRF 头。
func TestAppJSAuthFlowContract(t *testing.T) {
	src := string(appJS)
	for _, want := range []string{
		"auth/state",
		"auth/login",
		"auth/logout",
		"auth/password",
		"'X-WB2A-CSRF': '1'",
		"credentials: 'same-origin'",
		"removeItem(LEGACY_LS_KEY)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
	if strings.Contains(src, "localStorage.getItem(LS_KEY)") || strings.Contains(src, "LS_KEY,") {
		t.Error("app.js still reads the legacy api_key from localStorage")
	}
	if strings.Contains(src, "localStorage.setItem(LS_KEY") {
		t.Error("app.js still stores api_key in localStorage")
	}
	// 401 必须显式把 authenticated 置 false，否则 showLogin 会被旧缓存挡住。
	if !strings.Contains(src, "showLogin(Object.assign({}, authStateCache, { authenticated: false }))") {
		t.Error("app.js 401 branch must force authenticated=false before showLogin")
	}
	if !strings.Contains(src, "if (s.mode === 'none')") {
		t.Error("app.js must handle none mode without opening a useless login layer")
	}
}

// 配置页的 API 密钥字段必须明确“留空保持不变”，并提示不再用于控制台。
func TestIndexAPIKeyFieldIsWriteOnly(t *testing.T) {
	body := string(indexHTML)
	for _, want := range []string{
		`id="cfgKey"`,
		`placeholder="留空保持不变"`,
		`id="btnGenKey"`,
		"不再用于控制台登录",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}
