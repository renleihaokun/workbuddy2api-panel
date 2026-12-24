package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWebPanelRoutesAndAssets(t *testing.T) {
	p := newTestPanel()
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/panel/", "app-shell"},
		{"/panel/", "workspace-overview"},
		{"/panel/classic/", `<script src="app.js"></script>`},
		{"/panel/assets/styles/tokens.css", `--accent: #b4512b`},
		{"/panel/assets/styles/tokens.css", `@font-face`},
		{"/panel/assets/styles/layers.css", `@layer legacy`},
		{"/panel/assets/styles/layout.css", `@layer layout`},
		{"/panel/assets/styles/components.css", `@layer components`},
		{"/panel/assets/styles/pages.css", `@layer pages`},
		{"/panel/assets/js/routes.js", "parseRoute"},
		{"/panel/assets/js/core/router.js", "routeHash"},
		{"/panel/assets/js/theme-init.js", "wb2api.theme"},
		{"/panel/assets/js/pages/overview.js", "renderTrendChart"},
	} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s code=%d want 200", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s missing %q", tc.path, tc.want)
		}
	}

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/assets/fonts/IBMPlexSans-Variable.ttf", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("font code=%d want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "font") {
		t.Fatalf("font Content-Type=%q", ct)
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "font-src 'self'") {
		t.Fatal("CSP must allow self-hosted fonts")
	}

	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/assets/styles/tokens.css", nil))
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("web asset missing ETag")
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/assets/styles/tokens.css", nil)
	req.Header.Set("If-None-Match", etag)
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("ETag request code=%d want 304", rec.Code)
	}
}

func TestWebPanelRedirectsAndClassicAssets(t *testing.T) {
	p := newTestPanel()
	for _, tc := range []struct{ path, want string }{
		{"/panel/preview", "/panel/"},
		{"/panel/preview/", "/panel/"},
		{"/panel/classic", "/panel/classic/"},
	} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusPermanentRedirect {
			t.Fatalf("%s code=%d want 308", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Location"); got != tc.want {
			t.Fatalf("%s Location=%q want %q", tc.path, got, tc.want)
		}
	}
	for _, name := range []string{"app.js", "mobile.css", "mobile.js", "controls.css", "controls.js"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/classic/"+name, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("classic asset %s code=%d want 200", name, rec.Code)
		}
	}
	if _, ok := p.webAssetMeta("../index.html"); ok {
		t.Fatal("web asset path traversal must be rejected")
	}
	if _, ok := p.webAssetMeta("styles\\..\\index.html"); ok {
		t.Fatal("web asset backslash traversal must be rejected")
	}
	for _, path := range []string{"/panel/", "/panel/classic/"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("%s missing ETag", path)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-None-Match", etag)
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("%s ETag code=%d want 304", path, rec.Code)
		}
	}
}

func TestNewIndexRetainsClassicIDs(t *testing.T) {
	classic, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("id=\"([^\"]+)\"")
	ids := func(b []byte) map[string]bool {
		out := map[string]bool{}
		for _, m := range re.FindAllSubmatch(b, -1) {
			out[string(m[1])] = true
		}
		return out
	}
	oldIDs, newIDs := ids(classic), ids(next)
	for id := range oldIDs {
		if !newIDs[id] {
			t.Errorf("new panel missing classic id %q", id)
		}
	}
}

func TestWebIndexSecurityShape(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `type="module" src="/panel/assets/js/app.js"`) {
		t.Fatal("new panel must load app.js as a module")
	}
	themeAt := strings.Index(body, `src="/panel/assets/js/theme-init.js"`)
	styleAt := strings.Index(body, `rel="stylesheet"`)
	if themeAt < 0 || styleAt < 0 || themeAt > styleAt {
		t.Fatal("theme-init.js must load before stylesheets")
	}
	if !strings.Contains(body, `href="#overview"`) {
		t.Fatal("new panel must use canonical #overview hash")
	}
	if strings.Contains(body, `href="#overview/overview"`) {
		t.Fatal("new panel still links to the non-canonical overview hash")
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "<script> ") {
		t.Fatal("new panel contains an inline script")
	}
	if strings.Contains(body, " onclick=") || strings.Contains(body, " onchange=") {
		t.Fatal("new panel contains an inline event handler")
	}
	if !strings.Contains(body, `id="loginVeil"`) || !strings.Contains(body, `id="cfgForm"`) || !strings.Contains(body, `id="accBody"`) {
		t.Fatal("new panel missing core compatibility ids")
	}
	if !strings.Contains(body, `id="btnAccBatch"`) || !strings.Contains(body, `class="xs batch-secondary"`) {
		t.Fatal("new panel missing mobile batch-action contract")
	}
}

func TestNewPanelMobileAndFocusContracts(t *testing.T) {
	ui, err := os.ReadFile("web/assets/js/ui.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"labelTable", "MutationObserver", "setInert", "drawerTrap"} {
		if !strings.Contains(string(ui), want) {
			t.Errorf("ui.js missing %q", want)
		}
	}
	controls, err := os.ReadFile("web/assets/js/controls.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"aria-expanded", "ArrowDown", "ArrowUp", "confirmCopy", "opts.danger ? no : yes", "getBoundingClientRect().height"} {
		if !strings.Contains(string(controls), want) {
			t.Errorf("controls.js missing %q", want)
		}
	}
}

func TestNewPanelHydratesAfterAuth(t *testing.T) {
	app, err := os.ReadFile("web/assets/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(app)
	helperAt := strings.Index(text, "function loadCurrentSubview()")
	goAt := strings.Index(text, "function go(v)")
	if helperAt < 0 || goAt < helperAt {
		t.Fatal("loadCurrentSubview helper missing or misplaced")
	}
	helper := text[helperAt:goAt]
	for _, want := range []string{
		"if (!authed) return",
		"view === 'overview'",
		"view === 'accounts'",
		"view === 'usage'",
		"view === 'packages'",
		"view === 'channel'",
		"view === 'models'",
		"view === 'logs'",
		"view === 'keys'",
		"view === 'config'",
		"view === 'security'",
		"view === 'taskscenter'",
	} {
		if !strings.Contains(helper, want) {
			t.Errorf("loadCurrentSubview missing %q", want)
		}
	}
	goEnd := strings.Index(text[goAt:], "async function navigate")
	if goEnd < 0 {
		t.Fatal("navigate() missing")
	}
	goBlock := text[goAt : goAt+goEnd]
	if !strings.Contains(goBlock, "if (authed) loadCurrentSubview();") {
		t.Fatal("go() must hydrate only after auth")
	}
	startAt := strings.Index(text, "function start()")
	stopAt := strings.Index(text, "function stopTimers()")
	if startAt < 0 || stopAt < startAt {
		t.Fatal("start()/stopTimers() missing or misplaced")
	}
	if !strings.Contains(text[startAt:stopAt], "loadCurrentSubview();") {
		t.Fatal("start() must hydrate the current deep link after login")
	}
}

func TestNewPanelJSSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	files := []string{
		"app.js", "routes.js", "overview.js", "ui.js", "controls.js", "theme-init.js",
		"core/dom.js", "core/format.js", "core/router.js", "core/api.js", "components/toast.js",
		"components/shell.js", "components/state.js", "components/icons.js", "pages/overview.js", "pages/accounts.js", "pages/config-tools.js",
		"pages/observability.js", "pages/system.js", "charts/trend.js", "charts/axis.js",
	}
	for _, name := range files {
		path := filepath.Join("web", "assets", "js", name)
		out, err := exec.Command(node, "--check", path).CombinedOutput()
		if err != nil {
			t.Fatalf("%s syntax error:\n%s", name, out)
		}
	}
}

func TestNewPanelRouteContract(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	script := `import { parseRoute, routeHash } from './web/assets/js/routes.js';
const cases = [
  ['#overview', 'overview/overview'],
  ['#accounts', 'accounts/pool'],
  ['#usage', 'observability/usage'],
  ['#packages', 'accounts/packages'],
  ['#channel', 'observability/channel'],
  ['#taskscenter', 'accounts/tasks'],
  ['#models', 'observability/models'],
  ['#keys', 'system/keys'],
  ['#config', 'system/config'],
  ['#logs', 'observability/logs'],
  ['#system/security', 'system/security'],
  ['#unknown', 'overview/overview'],
];
const out = cases.map(([hash, want]) => {
  const got = parseRoute(hash).workspace + '/' + parseRoute(hash).subview;
  return got === want ? null : {hash, want, got};
}).filter(Boolean);
if (routeHash('overview', 'overview') !== '#overview') out.push({hash:'routeHash overview', want:'#overview', got:routeHash('overview','overview')});
if (routeHash('accounts', 'pool') !== '#accounts/pool') out.push({hash:'routeHash accounts', want:'#accounts/pool', got:routeHash('accounts','pool')});
process.stdout.write(JSON.stringify(out));`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	cmd.Dir = mustAbs(t, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node route test failed: %v\n%s", err, out)
	}
	var failures []map[string]string
	if err := json.Unmarshal(out, &failures); err != nil {
		t.Fatalf("bad route test output %q: %v", out, err)
	}
	if len(failures) != 0 {
		t.Fatalf("route contract failures: %#v", failures)
	}
}

func TestWebV7RealmColorsAndAccountLayout(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("web", "assets", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tokens := read("styles/tokens.css")
	for _, want := range []string{
		"--realm-cn: #4d6873;",
		"--realm-global: #6a5a8c;",
		"--realm-cn: #9dbac4;",
		"--realm-global: #b6a6d6;",
	} {
		if !strings.Contains(tokens, want) {
			t.Errorf("tokens.css missing realm token %q", want)
		}
	}
	components := read("styles/components.css")
	for _, want := range []string{
		"@media (max-width: 1280px)",
		".grp-badge.realm-cn",
		".grp-badge.realm-global",
		".acct-pane.grp-cn .acct-pane-hd::before",
		".acct-pane.grp-global .acct-pane-hd::before",
		".switch input[type=\"checkbox\"] {",
		"height: 22px;",
		"border-radius: var(--r-pill);",
		"button[disabled] { opacity: .65; cursor: not-allowed; }",
	} {
		if !strings.Contains(components, want) {
			t.Errorf("components.css missing %q", want)
		}
	}
	pages := read("styles/pages.css")
	for _, want := range []string{
		"min-height: 120px;",
		".ctx-pop button { min-height: 44px; }",
		"position: static;",
		".acct-pane .acc.pool.compact th:last-child {",
		"position: sticky;",
		"top: 0;",
		"white-space: normal; overflow-wrap: anywhere;",
		".acct-pane .acc.pool.compact td:nth-child(3) .rate-limit span {",
		"display: grid !important;",
		"@media (min-width: 1281px) and (max-width: 1400px) {",
		"width: 22% !important;",
	} {
		if !strings.Contains(pages, want) {
			t.Errorf("pages.css missing %q", want)
		}
	}
	responsive := read("styles/responsive.css")
	for _, want := range []string{"grid-row: 2;", "grid-row: 4;", ".switch input[type=\"checkbox\"] {", "min-height: 22px;", "body.batch-menu-ready .acct-actions .batch-secondary", "#btnAccBatch"} {
		if !strings.Contains(responsive, want) {
			t.Errorf("responsive.css missing %q", want)
		}
	}
	app := read("js/app.js")
	for _, want := range []string{
		`grp-badge realm-`,
		"function realmBadge(realm, label)",
		`realm-tag realm-global`,
		"function loadCurrentSubview()",
		"ACCOUNT_BATCH_ACTIONS",
		"batch-menu-ready",
		"title: '放弃未保存修改'",
		"danger: true",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}

func TestWebV8DrawerModalLayering(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("web", "assets", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !strings.Contains(read("styles/components.css"), ".veil { z-index: 80;") {
		t.Error("components.css missing .veil { z-index: 80; } above drawer veil")
	}
	if !strings.Contains(read("styles/pages.css"), ".confirm-veil { z-index: 85;") {
		t.Error("pages.css missing .confirm-veil { z-index: 85; } above regular veil")
	}
	controls := read("js/controls.js")
	if !strings.Contains(controls, "stillLocked") || !strings.Contains(controls, "stillInert") {
		t.Error("controls.js confirm modal must guard lock and inert separately")
	}
	if !strings.Contains(read("js/app.js"), "'.sel-pop, .sel-sheet, .ctx-pop, .confirm-veil'") {
		t.Error("app.js keydown trap must skip .confirm-veil")
	}
	if !strings.Contains(read("js/ui.js"), "'.confirm-veil, .veil.on, .ctx-pop'") {
		t.Error("ui.js global Escape handler must skip open modals and context menu")
	}
	if !strings.Contains(read("styles/responsive.css"), ".nav .sig, .sig") {
		t.Error("responsive.css icon rail must reset legacy .nav .sig padding")
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	v, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
