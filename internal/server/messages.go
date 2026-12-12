// messages.go Anthropic Messages 兼容的搜索端点 POST /v1/search/messages。
//
// 存在理由：DSH 内置的搜索 provider（`@deepseek-ai/dsh-web-search-deepseek`）把
// 搜索请求硬编码发到 `${baseURL}/messages`，且要求响应是 Anthropic Messages 形态
// （含 `web_search_tool_result` block）。把该协议壳做在网关侧，客户端只需把搜索
// baseURL 指向 `<网关>/v1/search`，零代码改动即可用上本网关的搜索能力。
//
// 为什么不占用 `/v1/messages`：那是 Anthropic **模型对话**的标准路径，将来网关若要
// 支持 Anthropic 协议的 chat 转发会与搜索冲突。搜索挂在 `/v1/search/messages`，
// 与 OpenAI 风格的 `/v1/search` 同前缀，语义清晰且互不干扰。
//
// 与真实 Anthropic 行为的差异（有意为之）：本端点**不做模型调用**。真实 Anthropic
// 的 web_search 是 server tool，由模型决定何时搜、并生成带引用的自然语言回答；
// 这里直接执行一次搜索并返回结构化结果块——因为网关没有模型，客户端（DSH）只从
// 结果块里取 sources，不消费自然语言回答。
package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// messagesQueryPrefix 辅助搜索模型收到的固定指令前缀（DSH/官方 CLI 的约定）。
// 它是给模型看的指令，不是搜索词的一部分，必须剥掉后再送去搜索。
const messagesQueryPrefix = "Perform a web search for the query:"

// messagesRequest Anthropic Messages 请求里本端点关心的字段。
type messagesRequest struct {
	Model    string             `json:"model"`
	Realm    string             `json:"realm,omitempty"` // 网关扩展：显式域，和 model 前缀一样禁用自动回退
	Tools    []messagesTool     `json:"tools"`
	Messages []messagesTurnItem `json:"messages"`
}

// messagesTool 工具声明。搜索工具两种形态都认：`{type:"web_search_20250305"}`
// 与 `{name:"web_search"}`（后者是部分客户端的简化形态）。
type messagesTool struct {
	Type           string          `json:"type"`
	Name           string          `json:"name"`
	MaxUses        *int            `json:"max_uses,omitempty"`
	AllowedDomains []string        `json:"allowed_domains,omitempty"`
	BlockedDomains []string        `json:"blocked_domains,omitempty"`
	Freshness      string          `json:"freshness,omitempty"`
	UserLocation   json.RawMessage `json:"user_location,omitempty"`
}

// messagesTurnItem 单条消息。content 既可能是字符串，也可能是 block 数组，
// 用 RawMessage 保留原始形态交给 extractMessagesQuery 处理。
type messagesTurnItem struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// messagesContentBlock Messages content 数组里的文本块。
type messagesContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// declaresWebSearch 判断请求是否声明了 web_search server tool。
// 判定口径与 DSH 内置 provider 的客户端实现一致：type 以 "web_search" 开头，
// 或 name 恰为 "web_search"。
func declaresWebSearch(tools []messagesTool) bool {
	return findWebSearchTool(tools) != nil
}

func findWebSearchTool(tools []messagesTool) *messagesTool {
	for i := range tools {
		if isWebSearchTool(&tools[i]) {
			return &tools[i]
		}
	}
	return nil
}

func isWebSearchTool(t *messagesTool) bool {
	return t != nil && (strings.HasPrefix(strings.ToLower(strings.TrimSpace(t.Type)), "web_search") ||
		strings.EqualFold(strings.TrimSpace(t.Name), "web_search"))
}

// extractMessagesQuery 从 Messages 请求里还原真实搜索词。
//
// 约定（DSH / 官方 CLI 相同）：请求里恰好一条 user 消息，文本为
// `Perform a web search for the query: <query>`。前缀必须剥掉，否则会把指令本身
// 当成搜索词送去上游。
//
// **只取最后一条带文本的消息**，不拼接整段历史。拼接会在客户端带多轮上下文时把
// 历史问句一起当搜索词送上游（且前缀因不在开头而剥不掉，最终搜的是一段垃圾）；
// 「最后一次提问」才是此处唯一正确的语义。
func extractMessagesQuery(items []messagesTurnItem) string {
	joined := ""
	for _, m := range items {
		// 标准 Messages 搜索请求的查询在 user 消息里；空 role 兼容早期测试/简化客户端。
		if m.Role != "" && !strings.EqualFold(m.Role, "user") {
			continue
		}
		if len(m.Content) == 0 {
			continue
		}
		// content 为纯字符串（Anthropic 允许的简写形态）。
		var plain string
		if err := json.Unmarshal(m.Content, &plain); err == nil {
			if t := strings.TrimSpace(plain); t != "" {
				joined = t
			}
			continue
		}
		var blocks []messagesContentBlock
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			continue
		}
		var text []string
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				text = append(text, b.Text)
			}
		}
		// 同一条消息内的多个 text block 拼接（一条消息被拆块是合法的）。
		if t := strings.TrimSpace(strings.Join(text, "\n")); t != "" {
			joined = t
		}
	}
	// 前缀大小写不敏感地剥离：不同客户端的模板大小写可能有差异。
	if len(joined) >= len(messagesQueryPrefix) &&
		strings.EqualFold(joined[:len(messagesQueryPrefix)], messagesQueryPrefix) {
		joined = strings.TrimSpace(joined[len(messagesQueryPrefix):])
	}
	return joined
}

// messagesSearchResultItem 响应里 `web_search_tool_result.content[]` 的单项。
// 注意：Anthropic 原生不带 snippet，摘要走 text 块的 citations，故这里只有 url/title。
type messagesSearchResultItem struct {
	Type             string `json:"type"`
	URL              string `json:"url"`
	Title            string `json:"title"`
	EncryptedContent string `json:"encrypted_content"`
	PageAge          any    `json:"page_age"`
}

// messagesToolResultBlock 搜索结果块。
type messagesToolResultBlock struct {
	Type      string                     `json:"type"`
	ToolUseID string                     `json:"tool_use_id"`
	Content   []messagesSearchResultItem `json:"content"`
}

// messagesCitation 引用条目（snippet 的唯一承载处）。
type messagesCitation struct {
	Type           string `json:"type"`
	URL            string `json:"url"`
	Title          string `json:"title,omitempty"`
	CitedText      string `json:"cited_text"`
	EncryptedIndex string `json:"encrypted_index"`
}

// messagesTextBlock 承载 citations 的文本块。
type messagesTextBlock struct {
	Type      string             `json:"type"`
	Text      string             `json:"text"`
	Citations []messagesCitation `json:"citations,omitempty"`
}

// messagesUsage Anthropic 响应必带的 usage。搜索不消耗模型 token，故为 0。
type messagesUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// messagesResponse Anthropic Messages 响应。
type messagesResponse struct {
	ID           string        `json:"id"`
	Type         string        `json:"type"`
	Role         string        `json:"role"`
	Model        string        `json:"model"`
	Content      []any         `json:"content"`
	StopReason   string        `json:"stop_reason"`
	StopSequence any           `json:"stop_sequence"`
	Usage        messagesUsage `json:"usage"`
}

// buildMessagesSearchResponse 把上游搜索结果渲染成 Anthropic Messages 响应。
//
// 结构契约（DSH 内置 provider 的 mapAnthropicResponse 逐条要求）：
//   - 必须至少有一个 type="web_search_tool_result" 的 block，否则客户端报
//     WEB_PROVIDER_ERROR；
//   - 该 block 的 content[] 每项 type="web_search_result"，url 非空；
//   - snippet 只能从 text block 的 citations[].cited_text 取（web_search_result
//     本身不带摘要），故有摘要时追加一个 text block 承载引用。
func buildMessagesSearchResponse(query, model string, out *upstream.SearchOutcome) messagesResponse {
	items := make([]messagesSearchResultItem, 0, len(out.Results))
	citations := make([]messagesCitation, 0, len(out.Results))
	for _, r := range out.Results {
		if strings.TrimSpace(r.URL) == "" {
			// Anthropic 的 web_search_result.url 必填；空 URL 卡片不伪造网页来源。
			continue
		}
		title := r.Title
		if title == "" {
			title = r.URL
		}
		items = append(items, messagesSearchResultItem{
			Type:             "web_search_result",
			URL:              r.URL,
			Title:            title,
			EncryptedContent: "",
			PageAge:          nil,
		})
		if r.Snippet != "" {
			citations = append(citations, messagesCitation{
				Type:           "web_search_result_location",
				URL:            r.URL,
				Title:          title,
				CitedText:      r.Snippet,
				EncryptedIndex: "",
			})
		}
	}
	if model == "" {
		model = "web-search"
	}
	// tool_use_id 与 msg id 每次调用都必须唯一：Anthropic 协议里它们标识的是
	// 「一次工具调用」，不是「一次查询的内容」。用 query 哈希会让同一 query 的
	// 重复搜索返回同一个 id（下游按 id 缓存/去重会互相覆盖），32 位哈希本身也可
	// 能碰撞。随机 16 hex 兼顾唯一性与可读性。
	callID := randomHex(16)
	content := []any{messagesToolResultBlock{
		Type:      "web_search_tool_result",
		ToolUseID: "srvtoolu_" + callID,
		Content:   items,
	}}
	if len(citations) > 0 {
		content = append(content, messagesTextBlock{Type: "text", Text: "", Citations: citations})
	}
	return messagesResponse{
		ID:           "msg_wb2api_" + callID,
		Type:         "message",
		Role:         "assistant",
		Model:        model,
		Content:      content,
		StopReason:   "end_turn",
		StopSequence: nil,
		Usage:        messagesUsage{InputTokens: 0, OutputTokens: 0},
	}
}

// randomHex 返回 n 字节随机数的 hex 串。熵源失败时回落时间+计数派生值：
// 仍保证非空且每次调用都不同（id 唯一性是这里的硬要求）。
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%0*x", n*2, uint64(time.Now().UnixNano())^atomic.AddUint64(&idSeq, 1))
	}
	return hex.EncodeToString(b)
}

// idSeq 熵源故障时的兜底计数器（正常路径不使用）。
var idSeq uint64

// messages 处理 POST /v1/search/messages（Anthropic Messages 兼容搜索端点）。
func (h *Handler) messages(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	usageMeta := searchResultMeta{Realm: "cn"}
	ok := false
	defer func() { h.recordSearchUsage(r, started, usageMeta, ok) }()

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, searchBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeAnthropicError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "body",
				fmt.Sprintf("request body exceeds the %d KiB limit", searchBodyLimit>>10), "")
			return
		}
		writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", "body", "failed to read request body", "")
		return
	}
	var req messagesRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", "body", "request body must be a JSON object", "")
		return
	}

	realm, explicit, rerr := resolveSearchRealm(req.Realm, req.Model)
	if rerr != nil {
		param := "model"
		if strings.TrimSpace(req.Realm) != "" {
			param = "realm"
		}
		writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", param, rerr.Error(), "")
		return
	}
	usageMeta.Realm = realm

	// 只服务搜索：没有声明 web_search 的 Messages 请求属于模型对话，不该打到本端点。
	if findWebSearchTool(req.Tools) == nil {
		writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", "tools",
			"request does not declare the web_search tool; this endpoint only serves web search, not chat", "")
		return
	}
	// 客户端可能声明多个 web_search 工具；任何一个带未实现参数都必须拒绝，
	// 不能只检查第一个，否则后续工具的过滤条件会被静默忽略。
	for i := range req.Tools {
		tool := &req.Tools[i]
		if !isWebSearchTool(tool) {
			continue
		}
		if tool.MaxUses != nil && *tool.MaxUses < 1 {
			writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", "max_uses",
				"max_uses must be at least 1 when provided", "")
			return
		}
		if len(tool.AllowedDomains) > 0 {
			writeAnthropicError(w, r, http.StatusBadRequest, "unsupported_parameter", "allowed_domains",
				"allowed_domains is not supported by the upstream WorkBuddy search service", "")
			return
		}
		if len(tool.BlockedDomains) > 0 {
			writeAnthropicError(w, r, http.StatusBadRequest, "unsupported_parameter", "blocked_domains",
				"blocked_domains is not supported by the upstream WorkBuddy search service", "")
			return
		}
		if strings.TrimSpace(tool.Freshness) != "" {
			writeAnthropicError(w, r, http.StatusBadRequest, "unsupported_parameter", "freshness",
				"freshness is not supported by the upstream WorkBuddy search service", "")
			return
		}
		if len(tool.UserLocation) > 0 && strings.TrimSpace(string(tool.UserLocation)) != "null" {
			writeAnthropicError(w, r, http.StatusBadRequest, "unsupported_parameter", "user_location",
				"user_location is not supported by the upstream WorkBuddy search service", "")
			return
		}
	}

	query := extractMessagesQuery(req.Messages)
	if utf8.RuneCountInString(query) < upstream.SearchMinQueryLen {
		writeAnthropicError(w, r, http.StatusBadRequest, "invalid_request", "messages",
			fmt.Sprintf("could not read a search query from the request (need at least %d characters)", upstream.SearchMinQueryLen), "")
		return
	}

	out, meta, fail := h.runSearch(r.Context(), searchOptions{
		Query:         query,
		Realm:         realm,
		AllowFallback: !explicit,
	}, searchMetaFromRequest(r))
	if meta != nil {
		usageMeta = *meta
	}
	if fail != nil {
		usageMeta.Realm = fail.realm
		usageMeta.UID = fail.uid
		if fail.retryAfter > 0 {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int((fail.retryAfter+time.Second-1)/time.Second)))
		}
		writeAnthropicError(w, r, fail.status, fail.code, fail.param, fail.msg, fail.hint)
		return
	}
	ok = true
	writeJSON(w, http.StatusOK, buildMessagesSearchResponse(query, req.Model, out))
}
