// index.go 面板静态资源与安全响应头。
//
// 新面板使用 web/ 下的零构建静态资源；classic/ 旧资源保留一个发布周期用于回滚。
package panel

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

//go:embed web
var webAssets embed.FS

//go:embed index.html
var indexHTML []byte

//go:embed app.js
var appJS []byte

//go:embed mobile.css
var mobileCSS []byte

//go:embed mobile.js
var mobileJS []byte

//go:embed controls.css
var controlsCSS []byte

//go:embed controls.js
var controlsJS []byte

var (
	webIndexHTML    = mustReadWeb("web/index.html")
	webIndexETag    = assetETag(webIndexHTML)
	indexETag       = assetETag(indexHTML)
	appETag         = assetETag(appJS)
	cssETag         = assetETag(mobileCSS)
	mobileETag      = assetETag(mobileJS)
	controlsCSSETag = assetETag(controlsCSS)
	controlsJSETag  = assetETag(controlsJS)
	webAssetMu      sync.RWMutex
	webAssetMeta    = map[string]assetMeta{}
)

type assetMeta struct {
	data []byte
	etag string
}

func mustReadWeb(name string) []byte {
	b, err := webAssets.ReadFile(name)
	if err != nil {
		panic("panel: embedded asset missing: " + name + ": " + err.Error())
	}
	return b
}

const csp = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"font-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'none'; " +
	"frame-ancestors 'none'; base-uri 'none'"

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
}

func assetETag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func serveAsset(w http.ResponseWriter, r *http.Request, contentType string, data []byte, etag string) {
	setSecurityHeaders(w)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	for _, tag := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		tag = strings.TrimSpace(tag)
		if tag == etag || tag == "W/"+etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func assetContentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".ttf":
		return "font/ttf"
	case ".woff2":
		return "font/woff2"
	case ".svg":
		return "image/svg+xml"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func (p *Panel) webAssetMeta(name string) (assetMeta, bool) {
	if strings.Contains(name, "..") || strings.Contains(name, "\\") {
		return assetMeta{}, false
	}
	clean := path.Clean("/" + name)
	if clean == "/" || strings.Contains(clean, "..") {
		return assetMeta{}, false
	}
	key := strings.TrimPrefix(clean, "/")
	webAssetMu.RLock()
	m, ok := webAssetMeta[key]
	webAssetMu.RUnlock()
	if ok {
		return m, true
	}
	b, err := fs.ReadFile(webAssets, "web/assets/"+key)
	if err != nil {
		return assetMeta{}, false
	}
	m = assetMeta{data: b, etag: assetETag(b)}
	webAssetMu.Lock()
	webAssetMeta[key] = m
	webAssetMu.Unlock()
	return m, true
}

// newPanelDefault 控制默认入口是否已经切换到 v7。发布预览阶段保持 false：
// /panel/ 仍由 classic 承接，验收后再改为 true，并保留 /panel/classic/ 回退。
const newPanelDefault = false

// index 输出默认入口页面。
func (p *Panel) index(w http.ResponseWriter, r *http.Request) {
	if newPanelDefault {
		serveAsset(w, r, "text/html; charset=utf-8", webIndexHTML, webIndexETag)
		return
	}
	serveAsset(w, r, "text/html; charset=utf-8", indexHTML, indexETag)
}

// previewIndex 输出 v7 预览页面；验收期间所有新资源只从这里进入。
func (p *Panel) previewIndex(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/html; charset=utf-8", webIndexHTML, webIndexETag)
}

func (p *Panel) previewRedirect(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	http.Redirect(w, r, "/panel/preview/", http.StatusPermanentRedirect)
}

func (p *Panel) classicRedirect(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	http.Redirect(w, r, "/panel/classic/", http.StatusPermanentRedirect)
}

func (p *Panel) classicIndex(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/html; charset=utf-8", indexHTML, indexETag)
}

func (p *Panel) webAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.PathValue("path"), "/")
	m, ok := p.webAssetMeta(name)
	if !ok {
		setSecurityHeaders(w)
		http.NotFound(w, r)
		return
	}
	serveAsset(w, r, assetContentType(name), m.data, m.etag)
}

func (p *Panel) classicAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.PathValue("path"), "/")
	setSecurityHeaders(w)
	switch name {
	case "app.js":
		serveAsset(w, r, "text/javascript; charset=utf-8", appJS, appETag)
	case "mobile.css":
		serveAsset(w, r, "text/css; charset=utf-8", mobileCSS, cssETag)
	case "mobile.js":
		serveAsset(w, r, "text/javascript; charset=utf-8", mobileJS, mobileETag)
	case "controls.css":
		serveAsset(w, r, "text/css; charset=utf-8", controlsCSS, controlsCSSETag)
	case "controls.js":
		serveAsset(w, r, "text/javascript; charset=utf-8", controlsJS, controlsJSETag)
	default:
		http.NotFound(w, r)
	}
}

func (p *Panel) appScript(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/javascript; charset=utf-8", appJS, appETag)
}

func (p *Panel) mobileStyle(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/css; charset=utf-8", mobileCSS, cssETag)
}

func (p *Panel) mobileScript(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/javascript; charset=utf-8", mobileJS, mobileETag)
}

func (p *Panel) controlsStyle(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/css; charset=utf-8", controlsCSS, controlsCSSETag)
}

func (p *Panel) controlsScript(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, "text/javascript; charset=utf-8", controlsJS, controlsJSETag)
}
