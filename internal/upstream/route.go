// route.go 从上游响应里提取「实际应答模型」元数据。
//
// WorkBuddy 在 usage.quota.model 里报告实际模型（免费/促销档常见），部分上游
// 还会在顶层 routing_info 里报告 provider/model。这里只做容错提取，不改变
// 任何转发字节；提取结果只进请求归档与面板。
package upstream

import (
	"encoding/json"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

// maxRouteFieldLen 单个路由字段落盘/展示的最大字节数。模型 ID 很短，96 足够；
// 上限是为了防止异常上游塞超长字符串撑大归档。
const maxRouteFieldLen = 96

// RouteInfo 上游实际路由信息。空字段表示上游没有报告。
type RouteInfo struct {
	Model    string
	Provider string
}

// Merge 用 o 的非空字段覆盖 r 的对应字段（后到/更权威的来源覆盖先到的）。
func (r RouteInfo) Merge(o RouteInfo) RouteInfo {
	if o.Model != "" {
		r.Model = o.Model
	}
	if o.Provider != "" {
		r.Provider = o.Provider
	}
	return r
}

// RouteFromUsage 从完整 usage 对象里取 quota 子对象。
func RouteFromUsage(usage map[string]any) RouteInfo {
	if usage == nil {
		return RouteInfo{}
	}
	return RouteFromQuota(usage["quota"])
}

// RouteFromQuota 从 usage.quota 对象提取。非对象（字符串/数组/nil）返回空。
func RouteFromQuota(v any) RouteInfo {
	m, ok := v.(map[string]any)
	if !ok {
		return RouteInfo{}
	}
	return RouteInfo{
		Model:    firstRouteString(m, "model", "upstream_model", "actual_model"),
		Provider: firstRouteString(m, "provider", "provider_name", "channel", "upstream"),
	}
}

// RouteFromRouting 从顶层 routing_info 对象提取。非对象返回空。
func RouteFromRouting(v any) RouteInfo {
	m, ok := v.(map[string]any)
	if !ok {
		return RouteInfo{}
	}
	return RouteInfo{
		Model:    firstRouteString(m, "model", "upstream_model", "actual_model"),
		Provider: firstRouteString(m, "provider", "upstream", "channel", "provider_name"),
	}
}

// RouteFromQuotaRaw 是 RouteFromQuota 的 json.RawMessage 入口，供流式解析使用。
func RouteFromQuotaRaw(raw json.RawMessage) RouteInfo {
	if len(raw) == 0 {
		return RouteInfo{}
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return RouteInfo{}
	}
	return RouteFromQuota(v)
}

// RouteFromRoutingRaw 是 RouteFromRouting 的 json.RawMessage 入口。
func RouteFromRoutingRaw(raw json.RawMessage) RouteInfo {
	if len(raw) == 0 {
		return RouteInfo{}
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return RouteInfo{}
	}
	return RouteFromRouting(v)
}

func firstRouteString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := m[key].(string); ok {
			if v := cleanRouteString(s); v != "" {
				return v
			}
		}
	}
	return ""
}

func cleanRouteString(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return logfmt.Truncate(s, maxRouteFieldLen)
}
