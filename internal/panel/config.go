// config.go 面板配置页接口：读取当前配置、校验并保存（热生效 + 重启项标注）。
//
// 分工：cmd/server 持有 Config 类型与校验逻辑（Load/normalize），此处只做
// HTTP 编排——GET 回显、POST 透传给注入的 SaveConfig 闭包（由 main 完成
// "校验 → 落盘 → 热应用 → 返回需重启字段列表"）。
package panel

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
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
	// 配置页不编辑这些凭据（需手工改 config.json）；下发等于把上游/Redis
	// 的长期 token 暴露给浏览器，和 api_key 一样没有理由回显。
	if upstream, ok := m["upstream"].(map[string]any); ok {
		delete(upstream, "device_token")
	}
	if upstash, ok := m["upstash"].(map[string]any); ok {
		delete(upstash, "token")
	}
	return m, apiKeySet, panelPasswordSet, nil
}

// configTouchesPanelAuth 检查通用配置保存是否试图改 panel.auth。
// JSON 解析失败时返回 false，交给 SaveConfig 报更准确的语法错误。
//
// 注意：encoding/json 解析结构体时字段名大小写不敏感，而 saveConfig 的深合并
// 用的是原始键。这里必须按大小写不敏感处理 `panel` / `auth`，并拒绝
// `"panel": null`（它会把整块 panel 从盘上抹掉，使控制台回落 legacy）。
func configTouchesPanelAuth(raw []byte) bool {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	for key, value := range m {
		if !strings.EqualFold(key, "panel") {
			continue
		}
		panel, ok := value.(map[string]any)
		if !ok {
			// null / 数组 / 字符串：会整体覆盖 panel，直接拒绝。
			return true
		}
		for k := range panel {
			if strings.EqualFold(k, "auth") {
				return true
			}
		}
	}
	return false
}

// saveConfig 保存配置：body 直接是配置 JSON（前端按 schema 组装完整对象）。
// SaveConfig 闭包内部完成校验+落盘+热应用；校验失败返回 400 且不写盘。
func (p *Panel) saveConfig(w http.ResponseWriter, r *http.Request) {
	if p.cfg.SaveConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "config body exceeds 1 MiB")
			return
		}
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	// panel.auth 只能走 /panel/api/auth/password（要求复核当前凭据）；
	// 通用配置保存拒绝它，避免会话被盗后直接改模式/哈希。
	if configTouchesPanelAuth(raw) {
		writeErr(w, http.StatusBadRequest, "panel.auth 只能通过控制台安全接口修改")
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
