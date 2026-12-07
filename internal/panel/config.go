// config.go 面板配置页接口：读取当前配置、校验并保存（热生效 + 重启项标注）。
//
// 分工：cmd/server 持有 Config 类型与校验逻辑（Load/normalize），此处只做
// HTTP 编排——GET 回显、POST 透传给注入的 SaveConfig 闭包（由 main 完成
// "校验 → 落盘 → 热应用 → 返回需重启字段列表"）。
package panel

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
)

// getConfig 返回当前配置文件内容与路径（前端按 schema 渲染表单）。
//
// 安全边界：api_key 与 panel.auth.password_hash 绝不下发。前者是网关密钥，
// 后者是控制台密码的离线可爆破材料；面板只需要知道“是否已设置”，表单留空
// 即表示保持不变。配置页保存走 saveConfig，未提交的键由 main 的深合并保留。
func (p *Panel) getConfig(w http.ResponseWriter, r *http.Request) {
	if p.cfg.LoadConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	cfg, err := p.cfg.LoadConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	view, apiKeySet, panelPasswordSet, err := redactConfigView(cfg)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "redact config: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"path":               p.cfg.ConfigPath,
		"config":             view,
		"api_key_set":        apiKeySet,
		"panel_password_set": panelPasswordSet,
	})
}

// redactConfigView 把任意配置对象转成可下发的 map，并移除秘密字段。
func redactConfigView(v any) (map[string]any, bool, bool, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false, false, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false, false, err
	}
	apiKeySet := false
	if s, ok := m["api_key"].(string); ok {
		apiKeySet = s != ""
	}
	delete(m, "api_key")

	panelPasswordSet := false
	if panel, ok := m["panel"].(map[string]any); ok {
		if auth, ok := panel["auth"].(map[string]any); ok {
			if s, ok := auth["password_hash"].(string); ok {
				panelPasswordSet = s != ""
			}
			delete(auth, "password_hash")
		}
	}
	return m, apiKeySet, panelPasswordSet, nil
}

// saveConfig 保存配置：body 直接是配置 JSON（前端按 schema 组装完整对象）。
// SaveConfig 闭包内部完成校验+落盘+热应用；校验失败返回 400 且不写盘。
func (p *Panel) saveConfig(w http.ResponseWriter, r *http.Request) {
	if p.cfg.SaveConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	restartRequired, err := p.cfg.SaveConfig(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if restartRequired == nil {
		restartRequired = []string{}
	}
	log.Printf("panel: 配置已保存（热生效完成；需重启字段 %d 个）", len(restartRequired))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"restart_required": restartRequired,
	})
}
