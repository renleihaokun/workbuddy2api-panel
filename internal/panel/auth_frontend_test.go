package panel

import (
	"os"
	"os/exec"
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

// API 密钥管理视图已彻底与配置表单、控制台密码表单隔离。
func TestAPIKeysDecoupledFromConfigAndSecurityForms(t *testing.T) {
	body := string(indexHTML)
	for _, want := range []string{
		`href="#keys"`,
		`id="view-keys"`,
		`id="keysBody"`,
		`id="btnKeyAdd"`,
		`id="keyCreateVeil"`,
		`id="keySecretVeil"`,
		`id="secSessionTTL"`,
		`id="secSessionIdle"`,
		"API 密钥",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	if strings.Contains(body, `id="cfgKey"`) {
		t.Error("index.html still embeds legacy single api_key input cfgKey inside config view")
	}
}

// 控制台安全密码字段必须独立在 secForm 中，不能放进 cfgForm；配置文本字段须禁用自动填充，
// 防止浏览器把面板凭据/网址自动填进 upstream.user_agent 并在保存配置时发出。
func TestSecurityFormDecoupledFromConfigForm(t *testing.T) {
	body := string(indexHTML)
	secStart := strings.Index(body, `<form id="secForm">`)
	cfgStart := strings.Index(body, `<form id="cfgForm" autocomplete="off">`)
	if secStart < 0 || cfgStart < 0 {
		t.Fatalf("missing secForm (%d) or cfgForm autocomplete=off (%d)", secStart, cfgStart)
	}
	secEnd := strings.Index(body[secStart:], "</form>")
	cfgEnd := strings.Index(body[cfgStart:], "</form>")
	if secEnd < 0 || cfgEnd < 0 {
		t.Fatal("unclosed secForm or cfgForm")
	}
	secForm := body[secStart : secStart+secEnd]
	cfgForm := body[cfgStart : cfgStart+cfgEnd]

	for _, id := range []string{`id="secCurrent"`, `id="secNew"`, `id="secNew2"`, `id="btnSecSave"`} {
		if !strings.Contains(secForm, id) {
			t.Errorf("secForm missing %s", id)
		}
		if strings.Contains(cfgForm, id) {
			t.Errorf("cfgForm must not contain password security control %s", id)
		}
	}
	for _, want := range []string{
		`name="listen" placeholder=`,
		`name="user_agent" placeholder=`,
		`name="client_version" placeholder=`,
		`name="cli_version" placeholder=`,
		`name="prompt_file" placeholder=`,
		`name="checkin_hours" placeholder=`,
		`name="domestic_account_order" placeholder=`,
		`name="soft_rate" placeholder=`,
	} {
		idx := strings.Index(cfgForm, want)
		if idx < 0 {
			t.Errorf("cfgForm missing %q", want)
			continue
		}
		end := strings.Index(cfgForm[idx:], ">")
		if end < 0 || !strings.Contains(cfgForm[idx:idx+end], `autocomplete="off"`) {
			t.Errorf("cfgForm control %q must set autocomplete=\"off\"", want)
		}
	}
	if strings.Contains(cfgForm, `api_key`) || strings.Contains(cfgForm, `cfgKey`) {
		t.Error("cfgForm must not embed api_key inputs after multi-key separation")
	}
	if !strings.Contains(secForm, `id="secSessionTTL"`) || !strings.Contains(secForm, `id="secSessionIdle"`) {
		t.Error("secForm must expose session policy controls")
	}
}

func TestSyncAuthUiNormalizesGoDurationStrings(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; duration normalization test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const s=src.indexOf('function parsePolicyDurSec(');
const e=src.indexOf('  const syncSelectVal =', s);
if(s<0||e<0) throw new Error('duration helpers not found');
const ctx={Number,String,isNaN}; vm.createContext(ctx);
vm.runInContext(src.slice(s,e)+'\nthis.parsePolicyDurSec=parsePolicyDurSec;\nthis.formatPolicyDurValue=formatPolicyDurValue;',ctx);
const out={
  ttl: ctx.formatPolicyDurValue('720h0m0s', 2592000, false),
  idle30: ctx.formatPolicyDurValue('30m0s', 1800, true),
  idle0: ctx.formatPolicyDurValue('0s', 0, true),
  sec720h: ctx.parsePolicyDurSec('720h0m0s') === ctx.parsePolicyDurSec('720h'),
};
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "dur-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node duration test failed: %v\n%s", err, out)
	}
	want := `{"ttl":"720h","idle30":"30m","idle0":"0","sec720h":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("got %s want %s", strings.TrimSpace(string(out)), want)
	}
}
