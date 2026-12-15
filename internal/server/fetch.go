// fetch.go 网页抓取协议：/v1/tools/fetch（DeepSeek Fetch API 兼容）与
// /v1/fetch（旧 baseURL / 别名）。上游走 /agenttool/v1/webfetch。
//
// 与搜索共用账号池、在途租约、token 刷新、错误冷却与退避；默认 CN，未显式
// 选域时 CN 可重试失败耗尽后回退 Global。上游 15021/15022 是目标域级失败，
// 同域换号无意义：不罚号、不继续轮转本域账号，未显式选域时直接换域再试。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/channelstat"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const (
	// fetchToolLabel 抓取流量在请求日志「模型」列里的标识。
	fetchToolLabel = "WorkBuddy抓取工具"

	// fetchBodyLimit 抓取请求体安全网；与搜索端点共用 1 MiB。
	fetchBodyLimit = searchBodyLimit

	// fetchMaxURLRunes DeepSeek Fetch API 的 url 长度上限（字符）。
	fetchMaxURLRunes = 8192
)

type deepSeekFetchRequest struct {
	URL   string `json:"url"`
	Realm string `json:"realm,omitempty"`
	Model string `json:"model,omitempty"`

	// 以下为上游 webfetch 的调优字段，但 DeepSeek Fetch API 只定义 url。
	// 本端点选择最小兼容：只要 JSON key 出现就必须明确拒绝（含显式 null 或
	// 类型不符），用 RawMessage 区分「未出现」与「出现但为零值」，不能静默忽略。
	Prompt    json.RawMessage `json:"prompt,omitempty"`
	MaxLength json.RawMessage `json:"max_length,omitempty"`
	Timeout   json.RawMessage `json:"timeout,omitempty"`
	Format    json.RawMessage `json:"format,omitempty"`
	ModelName json.RawMessage `json:"model_name,omitempty"`
}

type deepSeekFetchResponse struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

type fetchOptions struct {
	URL           string
	Realm         string
	AllowFallback bool
}

// normalizeFetchURL 校验 DeepSeek Fetch API 的 url 约束：必填、1–8192 字符、
// 含 host 的 http(s) 绝对地址、不能携带用户名/密码。实际抓取由上游执行，
// 内网/域名策略依赖上游 15021/15022，不做本地 DNS 解析。
func normalizeFetchURL(raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", errors.New("url is required")
	}
	if utf8.RuneCountInString(target) > fetchMaxURLRunes {
		return "", fmt.Errorf("url must be at most %d characters", fetchMaxURLRunes)
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", errors.New("url must be an absolute http(s) URL with a host and without credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", errors.New("url must be an absolute http(s) URL with a host and without credentials")
	}
	return target, nil
}

func rejectUnsupportedFetchFields(req deepSeekFetchRequest) (string, bool) {
	fields := []struct {
		name    string
		present bool
	}{
		{"prompt", len(req.Prompt) > 0},
		{"max_length", len(req.MaxLength) > 0},
		{"timeout", len(req.Timeout) > 0},
		{"format", len(req.Format) > 0},
		{"model_name", len(req.ModelName) > 0},
	}
	for _, f := range fields {
		if f.present {
			return f.name, true
		}
	}
	return "", false
}

// fetchDeepSeek 处理 POST /v1/tools/fetch 与 POST /v1/fetch。
func (h *Handler) fetchDeepSeek(w http.ResponseWriter, r *http.Request) {
	raw, err := readSearchBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeDeepSeekError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "body",
				fmt.Sprintf("request body exceeds the %d KiB limit", fetchBodyLimit>>10), "", 0)
			return
		}
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "body", "failed to read request body", "", 0)
		return
	}
	var req deepSeekFetchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "body", "request body must be a JSON object", "", 0)
		return
	}
	if field, bad := rejectUnsupportedFetchFields(req); bad {
		writeDeepSeekError(w, r, http.StatusBadRequest, "unsupported_parameter", field,
			field+" is not supported by this endpoint; only url, realm and model are accepted", "", 0)
		return
	}
	target, uerr := normalizeFetchURL(req.URL)
	if uerr != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "url", uerr.Error(), "", 0)
		return
	}
	realm, explicit, rerr := resolveSearchRealm(req.Realm, req.Model)
	if rerr != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "realm", rerr.Error(), "", 0)
		return
	}

	out, _, fail := h.runFetch(r.Context(), fetchOptions{
		URL:           target,
		Realm:         realm,
		AllowFallback: !explicit,
	}, searchMetaFromRequest(r))
	if fail != nil {
		writeDeepSeekError(w, r, fail.status, fail.code, fail.param, fail.msg, fail.hint, fail.retryAfter)
		return
	}
	writeJSON(w, http.StatusOK, deepSeekFetchResponse{
		Title:   out.Title,
		Content: out.Content,
	})
}

// runFetch 带账号轮转执行一次网页抓取。
//
// 每个 realm 最多尝试 MaxRotate 个账号；请求级错误立即终止，15021/15022
// 目标域级错误不罚号且跳过本域剩余账号，由外层在允许时尝试另一域。
func (h *Handler) runFetch(ctx context.Context, opts fetchOptions, meta upstream.ChatMeta) (*upstream.WebFetchOutcome, *searchResultMeta, *searchFailure) {
	realm := strings.TrimSpace(opts.Realm)
	if realm == "" {
		realm = "cn"
	}
	realms := []string{realm}
	if opts.AllowFallback && realm == "cn" {
		realms = append(realms, "global")
	}
	maxAttempts := h.cfg.MaxRotate
	if len(realms) > 1 {
		maxAttempts *= len(realms)
	}

	tried := map[string]bool{}
	var lastErr error
	var lastMeta searchResultMeta
	var lastStatus int
	var lastKind upstream.ErrKind
	attempts := 0

	for _, currentRealm := range realms {
		realmAttempts := 0
		for realmAttempts < h.cfg.MaxRotate && attempts < maxAttempts {
			acct := h.cfg.Pool.PickExcludingForRealm(tried, "", currentRealm)
			if acct == nil {
				break
			}
			tried[acct.UID] = true
			realmAttempts++
			attempts++

			if !h.cfg.Pool.Acquire(acct.UID) {
				if !rotateBackoff(attempts-1, ctx) {
					break
				}
				continue
			}

			lastMeta = searchResultMeta{Realm: currentRealm, UID: acct.UID}

			// token 临近过期先刷新；RT 已死的号不重复撞刷新端点。
			if acct.NeedsRefresh(h.cfg.RefreshSkew) && !h.cfg.Pool.RefreshTokenDead(acct.UID) {
				if rerr := h.cfg.Upstream.RefreshToken(acct); rerr != nil {
					lastErr = rerr
					timedOut := isUpstreamTimeout(rerr, ctx.Err() != nil)
					if ctx.Err() != nil {
						h.cfg.Pool.Release(acct.UID)
						break
					}
					if timedOut {
						// 刷新超时同样按上游超时止损：不罚号、不轮转、不跨域。
						h.noteEvent(channelstat.KindTimeout)
						h.cfg.Pool.Release(acct.UID)
						return nil, nil, h.fetchFailureFrom(rerr, lastMeta, 0, upstream.ErrNone, true)
					}
					var ue *upstream.Error
					isDead := errors.As(rerr, &ue) && ue.Kind == upstream.ErrSessionDead
					if errors.As(rerr, &ue) {
						lastStatus, lastKind = ue.Status, ue.Kind
						if isDead {
							h.handleRefreshSessionDead(acct)
						} else {
							h.applyErrorPolicy(acct.UID, ue.Kind, ue.Msg, "", ue)
						}
					} else {
						h.cfg.Pool.NoteFailures(acct.UID)
						lastStatus = http.StatusServiceUnavailable
					}
					// RT 死但 AT 仍有效 → 继续用当前 AT 抓取。
					if !isDead || !upstream.AccessUsableWithoutRefresh(acct) {
						h.cfg.Pool.Release(acct.UID)
						if !rotateBackoff(attempts-1, ctx) {
							break
						}
						continue
					}
				} else if serr := acct.SaveAtomic(); serr != nil {
					log.Printf("ERR: [server] fetch refresh acct=%s: save auth failed: %v",
						logfmt.Label(acct.UID, acct.Nickname), serr)
				}
			}

			if tr := requestTraceFromContext(ctx); tr != nil {
				tr.account = logfmt.Label(acct.UID, acct.Nickname)
			}

			out, serr := h.cfg.Upstream.WebFetch(ctx, acct, opts.URL, meta)
			h.cfg.Pool.Release(acct.UID)
			if serr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				return out, &searchResultMeta{Realm: currentRealm, UID: acct.UID}, nil
			}

			lastErr = serr
			lastMeta = searchResultMeta{Realm: currentRealm, UID: acct.UID}
			// 客户端断开不是账号失败：不要喂 NoteFailures/降权；租约已在上面释放。
			if ctx.Err() != nil {
				break
			}
			if errors.Is(serr, upstream.ErrInvalidFetchResponse) {
				// 上游 2xx 但正文缺失/畸形：不是账号问题，直接如实报 502，不轮转。
				return nil, nil, h.fetchFailureFrom(serr, lastMeta, 0, upstream.ErrNone, false)
			}
			var ue *upstream.Error
			if errors.As(serr, &ue) {
				lastStatus, lastKind = ue.Status, ue.Kind
				if ue.Kind == upstream.ErrFetchTarget {
					// 15021/15022：目标域级失败，同域换号结果一致；跳出本域，由外层尝试另一域。
					break
				}
				if searchRequestLevel(ue.Kind, ue.Status) {
					// 请求级错误不罚号、不换号、不跨域。
					return nil, nil, h.fetchFailureFrom(serr, lastMeta, lastStatus, lastKind, false)
				}
				h.applyErrorPolicy(acct.UID, ue.Kind, ue.Msg, "", ue)
				if searchTerminal(ue.Kind, ue.Status) {
					return nil, nil, h.fetchFailureFrom(serr, lastMeta, lastStatus, lastKind, false)
				}
			} else if isUpstreamTimeout(serr, ctx.Err() != nil) {
				// 超时不是账号问题：立即终止本轮及跨域轮转，避免把单请求拖成
				// 多次 30s 等待；不调用 NoteFailures/applyErrorPolicy。
				h.noteEvent(channelstat.KindTimeout)
				return nil, nil, h.fetchFailureFrom(serr, lastMeta, 0, upstream.ErrNone, true)
			} else {
				h.cfg.Pool.NoteFailures(acct.UID)
			}
			if !rotateBackoff(attempts-1, ctx) {
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
	}

	if lastErr == nil {
		return nil, nil, &searchFailure{
			status: http.StatusServiceUnavailable,
			code:   "no_healthy_account",
			msg:    "all accounts are temporarily unavailable, please retry later",
			hint:   upstream.NoHealthyAccountHint(),
			realm:  realm,
		}
	}
	return nil, nil, h.fetchFailureFrom(lastErr, lastMeta, lastStatus, lastKind, false)
}

// fetchFailureFrom 把最后一跳的上游/传输错误映射为协议无关的出口描述。
func (h *Handler) fetchFailureFrom(err error, meta searchResultMeta, status int, kind upstream.ErrKind, timeout bool) *searchFailure {
	out := &searchFailure{realm: meta.Realm, uid: meta.UID, status: http.StatusBadGateway, code: "upstream_unavailable"}
	if errors.Is(err, upstream.ErrInvalidFetchResponse) {
		out.code = "upstream_error"
		out.msg = "upstream fetch returned no usable content"
		out.hint = "target page produced no extractable content; try another URL"
		return out
	}
	if timeout {
		out.status = http.StatusGatewayTimeout
		out.code = "upstream_timeout"
		out.msg = "upstream fetch timed out; retry later"
		out.hint = upstream.NoHealthyAccountHint()
		return out
	}
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		out.msg = "upstream fetch is unreachable; check the gateway network/proxy configuration"
		out.hint = upstream.NoHealthyAccountHint()
		return out
	}
	if ue.Kind == upstream.ErrFetchTarget {
		out.status = http.StatusBadGateway
		out.code = "upstream_error"
		body := upstreamBody(ue)
		out.msg = strings.TrimSpace(body)
		if out.msg == "" {
			out.msg = strings.TrimSpace(ue.Msg)
		}
		if out.msg == "" {
			out.msg = "upstream fetch target is unavailable"
		}
		out.hint = h.hintOf(ue.Kind, body, "", false, ue)
		out.retryAfter = ue.RetryAfter
		return out
	}
	out.status, out.code = searchErrorStatus(ue.Kind, ue.Status)
	// 抓取错误同样保留上游原始 body（含 code/msg/requestId），便于客户端定位。
	body := upstreamBody(ue)
	out.msg = strings.TrimSpace(body)
	if out.msg == "" {
		out.msg = strings.TrimSpace(ue.Msg)
	}
	if out.msg == "" {
		out.msg = "upstream fetch failed"
	}
	out.hint = h.hintOf(ue.Kind, body, "", false, ue)
	out.retryAfter = ue.RetryAfter
	if ue.Kind == upstream.ErrModelBusy && out.retryAfter <= 0 {
		out.retryAfter = 30 * time.Second
	}
	return out
}
