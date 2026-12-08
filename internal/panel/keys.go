package panel

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/apikeys"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

func (p *Panel) envAPIKeyOverride() bool {
	if p.cfg.Live != nil {
		return p.cfg.Live.Load().EnvAPIKeyOverride
	}
	return p.cfg.EnvAPIKeyOverride
}

func (p *Panel) keysList(w http.ResponseWriter, r *http.Request) {
	var list []apikeys.View
	tot, en := 0, 0
	persistBlocked := false
	if p.cfg.APIKeys != nil {
		list = p.cfg.APIKeys.List()
		tot, en = p.cfg.APIKeys.Counts()
		persistBlocked = p.cfg.APIKeys.PersistBlocked()
	}
	if list == nil {
		list = []apikeys.View{}
	}
	envOverride := p.envAPIKeyOverride()
	legacySet := !envOverride && p.apiKey() != ""
	a := p.authConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"keys":                  list,
		"total":                 tot,
		"enabled":               en,
		"persist_blocked":       persistBlocked,
		"legacy_config_key_set": legacySet,
		"env_key_override":      envOverride,
		"panel_auth_mode":       string(a.Mode),
		"can_clear_legacy":      legacySet && a.Mode != panelauth.ModeLegacyAPIKey && en > 0 && p.cfg.ClearLegacyAPIKey != nil,
	})
}

func (p *Panel) keysCreate(w http.ResponseWriter, r *http.Request) {
	if p.cfg.APIKeys == nil {
		writeErr(w, http.StatusNotImplemented, "api keys store not configured")
		return
	}
	var body struct {
		Name   string `json:"name"`
		Note   string `json:"note"`
		Secret string `json:"secret"`
	}
	if !decodeJSONBody(w, r, &body, 16<<10) {
		return
	}
	v, secret, err := p.cfg.APIKeys.Create(body.Name, body.Note, body.Secret, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, apikeys.ErrInvalidInput):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, apikeys.ErrDuplicateSecret):
			writeErr(w, http.StatusConflict, "相同密钥已存在")
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	log.Printf("panel: 新建 API 密钥 id=%s name=%q prefix=%s", v.ID, v.Name, v.Prefix)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"key":    v,
		"secret": secret,
	})
}

func (p *Panel) keysUpdate(w http.ResponseWriter, r *http.Request) {
	if p.cfg.APIKeys == nil {
		writeErr(w, http.StatusNotImplemented, "api keys store not configured")
		return
	}
	id := r.PathValue("id")
	var body struct {
		Name    *string `json:"name"`
		Note    *string `json:"note"`
		Enabled *bool   `json:"enabled"`
	}
	if !decodeJSONBody(w, r, &body, 16<<10) {
		return
	}
	if body.Name == nil && body.Note == nil && body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "没有提供可修改字段")
		return
	}
	v, err := p.cfg.APIKeys.Update(id, apikeys.UpdatePatch{
		Name:    body.Name,
		Note:    body.Note,
		Enabled: body.Enabled,
	})
	if err != nil {
		switch {
		case errors.Is(err, apikeys.ErrNotFound):
			writeErr(w, http.StatusNotFound, "API 密钥不存在")
		case errors.Is(err, apikeys.ErrInvalidInput):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	log.Printf("panel: 更新 API 密钥 id=%s name=%q enabled=%v", v.ID, v.Name, v.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"key": v,
	})
}

func (p *Panel) keysDelete(w http.ResponseWriter, r *http.Request) {
	if p.cfg.APIKeys == nil {
		writeErr(w, http.StatusNotImplemented, "api keys store not configured")
		return
	}
	id := r.PathValue("id")
	if err := p.cfg.APIKeys.Delete(id); err != nil {
		if errors.Is(err, apikeys.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "API 密钥不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("panel: 已吊销删除 API 密钥 id=%s", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *Panel) keysClearLegacy(w http.ResponseWriter, r *http.Request) {
	if p.cfg.ClearLegacyAPIKey == nil {
		writeErr(w, http.StatusNotImplemented, "clear legacy api_key not available")
		return
	}
	a := p.authConfig()
	if a.Mode == panelauth.ModeLegacyAPIKey {
		writeErr(w, http.StatusConflict, "请先在「配置 → 控制台安全」设置独立控制台密码，再清空旧版 api_key")
		return
	}
	if p.envAPIKeyOverride() {
		writeErr(w, http.StatusConflict, "当前密钥来自环境变量 WB2A_API_KEY，请在部署环境中移除后再清空")
		return
	}
	if p.cfg.APIKeys == nil {
		writeErr(w, http.StatusBadRequest, "api keys store not configured")
		return
	}
	_, enabled := p.cfg.APIKeys.Counts()
	if enabled == 0 {
		writeErr(w, http.StatusBadRequest, "请先创建并启用至少一把托管 API 密钥，再清空旧版 api_key")
		return
	}
	if err := p.cfg.ClearLegacyAPIKey(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("panel: 已清空 config.json 顶层兼容 api_key（后续网关鉴权完全由多密钥仓库接管）")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
