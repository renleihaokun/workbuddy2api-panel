// fetch.go 网页抓取接口：/agenttool/v1/webfetch。
//
// 上游契约（对齐官方客户端 WebFetch 工具，实测/反查 2026-10）：
//   - POST {chatBase}/agenttool/v1/webfetch
//   - 请求体 {"url":...,"format":"markdown","prompt":"","timeout":20,"max_length":100000}
//   - 响应为扁平 JSON：{url,title,content,content_type,context?...}
//   - 业务错误带 {code,msg}（如 15013 url is required、15021 目标域被拒、15022 目标不可达）
//   - 与搜索共用账号与 chatBase；WebFetch 额外携带 X-Wb-Uid（官方仅 WebFetch/knowledge-search 发）
//
// 该接口由上游执行实际抓取并返回 Markdown 正文，网关不解析目标网页 HTML。
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const (
	webFetchPath = "/agenttool/v1/webfetch"

	// webFetchHTTPTimeout 网关 HTTP 总超时。上游请求体 timeout=20s，网关多留
	// 10s 接收上游自身的超时/错误响应；客户端断开仍由请求 ctx 立即取消。
	webFetchHTTPTimeout = 30 * time.Second

	// webFetchUpstreamTimeoutSeconds / webFetchMaxLength 对齐官方客户端默认值
	// （客户端常量 2e4 / 1e5）。
	webFetchUpstreamTimeoutSeconds = 20
	webFetchMaxLength              = 100000

	// webFetchMaxResponseBytes 响应体安全上限。100K 字符 Markdown 最坏约 400KB，
	// 加 JSON 包装与上游 context 元数据，4 MiB 留足余量。
	webFetchMaxResponseBytes = 4 << 20
)

// ErrInvalidFetchResponse 表示上游 2xx 但没有返回可用的抓取结果（JSON 畸形、
// content 缺失/非字符串/为空、或响应体超过 4 MiB）。这不是账号故障，调用方
// 不得罚号或轮换。
var ErrInvalidFetchResponse = errors.New("upstream fetch returned an invalid response")

// WebFetchOutcome 一次网页抓取的结果（只保留下游需要的正文/标题；url 用于排障）。
type WebFetchOutcome struct {
	URL         string `json:"url"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	ContentType string `json:"content_type,omitempty"`
}

// webFetchRequestBody 出站抓取请求体。
//
// 用 struct 保持与官方 fetchContentViaApi 的字段顺序一致：url → format →
// prompt → timeout → max_length。prompt 固定空串（网关没有模型上下文，由上游
// 默认提取逻辑返回 Markdown 正文）；不发送 model_name。
type webFetchRequestBody struct {
	URL       string `json:"url"`
	Format    string `json:"format"`
	Prompt    string `json:"prompt"`
	Timeout   int    `json:"timeout"`
	MaxLength int    `json:"max_length"`
}

// WebFetchHeaders 抓取请求头。
//
// 复用 SearchHeaders 的桌面端头族与 JSON 覆盖项（Accept / Content-Type /
// X-Agent-Intent / X-Agent-Runtime），再补 WebFetch 特有的 X-Wb-Uid：官方客户端
// 只在 WebFetch 与 knowledge-search 上发该头，chat / 普通搜索不发，故不能放进
// ChatHeaders/SearchHeaders，避免污染其它路径指纹。
func (c *Client) WebFetchHeaders(req *http.Request, a *auth.Auth, meta ChatMeta) {
	c.SearchHeaders(req, a, meta)
	if a != nil && a.UID != "" {
		req.Header.Set("X-Wb-Uid", a.UID)
		return
	}
	req.Header.Del("X-Wb-Uid")
}

// WebFetch 调用上游 /agenttool/v1/webfetch 抓取网页正文（Markdown）。
//
// 只做一次上游调用 + 响应解析，不涉及选号/轮转/冷却（由 handler 负责）。
// 返回的 error 在 HTTP 非 2xx 或业务 code != 0 时是 *Error（带 Kind/Code，供
// handler 决定是否罚号与是否跨域）；响应畸形/正文为空/超过 4 MiB 时是 ErrInvalidFetchResponse。
func (c *Client) WebFetch(ctx context.Context, a *auth.Auth, rawURL string, meta ChatMeta) (*WebFetchOutcome, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return nil, &Error{Kind: ErrClient, Status: http.StatusBadRequest, Msg: "fetch url is required"}
	}
	body, err := json.Marshal(webFetchRequestBody{
		URL:       target,
		Format:    "markdown",
		Prompt:    "",
		Timeout:   webFetchUpstreamTimeoutSeconds,
		MaxLength: webFetchMaxLength,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, webFetchHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatBase(a)+webFetchPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.WebFetchHeaders(req, a, meta)
	return c.doWebFetch(req)
}

// doWebFetch 发抓取请求并解析扁平响应。
//
// 错误处理与 doSearch 同口径：
//   - HTTP >= 400 → Classify 出 Kind（15021/15022 强制归 ErrFetchTarget）
//   - 2xx 但业务 code != 0 → FrameKind/Classify 分类，保留 Raw 与 Code
//   - 2xx 且正文可用 → 返回 WebFetchOutcome
//   - 读体失败 → 普通 error；JSON 畸形/正文为空/响应超限 → ErrInvalidFetchResponse（不参与账号惩罚）
func (c *Client) doWebFetch(req *http.Request) (*WebFetchOutcome, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(raw) > webFetchMaxResponseBytes {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrInvalidFetchResponse, webFetchMaxResponseBytes)
	}
	codeStr, msgStr := frameBusinessFields(string(raw))
	code, _ := strconv.Atoi(codeStr)
	if resp.StatusCode >= 400 {
		kind := Classify(resp.StatusCode, string(raw))
		if code == 15021 || code == 15022 {
			kind = ErrFetchTarget
		}
		return nil, &Error{
			Kind:       kind,
			Status:     resp.StatusCode,
			Code:       code,
			Msg:        truncate(string(raw), 200),
			Raw:        string(raw),
			RetryAfter: searchRetryAfter(resp, raw),
		}
	}
	if codeStr != "" {
		kind := FrameKind(string(raw))
		if code == 15021 || code == 15022 {
			kind = ErrFetchTarget
		} else {
			if kind == ErrNone {
				kind = Classify(resp.StatusCode, string(raw))
			}
			if kind == ErrNone {
				kind = ErrClient
			}
		}
		status := resp.StatusCode
		if kind == ErrClient {
			status = http.StatusBadRequest
		}
		if msgStr == "" {
			msgStr = "upstream fetch error"
		}
		return nil, &Error{
			Kind:       kind,
			Status:     status,
			Code:       code,
			Raw:        string(raw),
			RetryAfter: searchRetryAfter(resp, raw),
			Msg:        fmt.Sprintf("code=%s msg=%s", codeStr, truncate(msgStr, 160)),
		}
	}
	// 业务错误帧可能带任意类型的 data/content 字段；先按 code 判错，再解成功形状，
	// 避免错误帧因 content 非字符串被误报成“正文不可用”。
	var parsed WebFetchOutcome
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidFetchResponse, err)
	}
	if strings.TrimSpace(parsed.Content) == "" {
		return nil, fmt.Errorf("%w: missing or empty content", ErrInvalidFetchResponse)
	}
	return &parsed, nil
}
