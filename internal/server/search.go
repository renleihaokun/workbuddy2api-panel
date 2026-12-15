// search.go 联网搜索的轮转内核与搜索用量入口。
//
// 搜索与 chat 共享账号池、在途租约、token 刷新和错误冷却；但搜索没有模型维度，
// 因此按 realm 选号，默认 CN，CN 的可重试失败耗尽后可回退 Global。
package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/channelstat"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// searchToolLabel 搜索流量在请求日志「模型」列里的标识。
const searchToolLabel = "WorkBuddy搜索工具"

// searchBodyLimit 搜索/抓取请求体安全网；搜索与抓取端点共用 1 MiB。
const searchBodyLimit = 1 << 20

// messagesBodyLimit 保留旧测试/调用的常量名，实际与搜索/抓取端点共用同一上限。
const messagesBodyLimit = searchBodyLimit

// searchOptions 一次搜索的协议无关参数。
type searchOptions struct {
	Query         string
	MaxResults    int
	MinQueryLen   int // 0 = WorkBuddy 原生下限（2 rune）
	Realm         string
	AllowFallback bool
}

// searchResultMeta 搜索实际使用的账号/域，供请求日志和用量面板记录。
type searchResultMeta struct {
	Realm string
	UID   string
}

// searchFailure 轮转全部失败后的出口状态（由调用方渲染成对应协议错误）。
type searchFailure struct {
	status     int
	code       string
	msg        string
	hint       string
	param      string
	retryAfter time.Duration
	realm      string
	uid        string
}

// searchMetaFromRequest 从入站请求头提取会话头族并补全聚合主键。
func searchMetaFromRequest(r *http.Request) upstream.ChatMeta {
	meta := upstream.ChatMeta{
		ConversationID:        strings.TrimSpace(r.Header.Get("X-Conversation-ID")),
		ConversationRequestID: strings.TrimSpace(r.Header.Get("X-Conversation-Request-ID")),
		TraceID:               strings.TrimSpace(r.Header.Get("X-Trace-ID")),
	}
	if meta.ConversationRequestID == "" {
		meta.ConversationRequestID = session.NewMessageID()
	}
	return meta
}

// resolveSearchRealm 解析搜索选域：显式 realm 优先，其次 model 的 realm 前缀，
// 都没有时默认 CN。第二个返回值表示调用方是否显式指定了域（显式域不回退）。
func resolveSearchRealm(realm, model string) (string, bool, error) {
	if s := strings.ToLower(strings.TrimSpace(realm)); s != "" {
		if s != "cn" && s != "global" {
			return "cn", true, errors.New("realm must be cn or global")
		}
		return s, true, nil
	}
	r, _, explicit := resolveModelDetail(strings.TrimSpace(model))
	if r == "" {
		r = "cn"
	}
	return r, explicit, nil
}

// runSearch 带账号轮转执行一次搜索。
//
// 每个 realm 最多尝试 MaxRotate 个账号；只有可重试失败才继续，请求级 4xx 和
// 上游级满载/模型忙立即终止。CN 自动回退时总尝试上限为 2×MaxRotate。
func (h *Handler) runSearch(ctx context.Context, opts searchOptions, meta upstream.ChatMeta) (*upstream.SearchOutcome, *searchResultMeta, *searchFailure) {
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
	minQueryLen := opts.MinQueryLen
	if minQueryLen <= 0 {
		minQueryLen = upstream.SearchMinQueryLen
	}

	tried := map[string]bool{}
	var lastErr error
	var lastMeta searchResultMeta
	var lastStatus int
	var lastKind upstream.ErrKind
	var lastTimeout bool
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

			// Acquire 成功后才是真正的新一跳：清掉上一跳的超时标记，并记录
			// 实际尝试的账号（Acquire 抢输的候选不能被误记进用量）。
			lastMeta = searchResultMeta{Realm: currentRealm, UID: acct.UID}
			lastTimeout = false

			// token 临近过期先刷新；RT 已死的号不重复撞刷新端点。
			if acct.NeedsRefresh(h.cfg.RefreshSkew) && !h.cfg.Pool.RefreshTokenDead(acct.UID) {
				if rerr := h.cfg.Upstream.RefreshToken(acct); rerr != nil {
					lastErr = rerr
					lastTimeout = isUpstreamTimeout(rerr, ctx.Err() != nil)
					// 客户端主动断开时，refresh 失败也不能归因为账号故障。
					if ctx.Err() != nil {
						h.cfg.Pool.Release(acct.UID)
						break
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
					// RT 死但 AT 仍有效 → 继续用当前 AT 搜索。
					if !isDead || !upstream.AccessUsableWithoutRefresh(acct) {
						h.cfg.Pool.Release(acct.UID)
						if !rotateBackoff(attempts-1, ctx) {
							break
						}
						continue
					}
				} else if serr := acct.SaveAtomic(); serr != nil {
					log.Printf("ERR: [server] search refresh acct=%s: save auth failed: %v",
						logfmt.Label(acct.UID, acct.Nickname), serr)
				}
			}

			if tr := requestTraceFromContext(ctx); tr != nil {
				tr.account = logfmt.Label(acct.UID, acct.Nickname)
			}

			out, serr := h.cfg.Upstream.SearchWithMinQueryLen(ctx, acct, opts.Query, opts.MaxResults, meta, minQueryLen)
			h.cfg.Pool.Release(acct.UID)
			if serr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				return out, &searchResultMeta{Realm: currentRealm, UID: acct.UID}, nil
			}

			lastErr = serr
			lastMeta = searchResultMeta{Realm: currentRealm, UID: acct.UID}
			lastTimeout = false
			// 客户端断开不是账号失败：不要喂 NoteFailures/降权；租约已在上面释放。
			if ctx.Err() != nil {
				break
			}
			var ue *upstream.Error
			if errors.As(serr, &ue) {
				lastStatus, lastKind = ue.Status, ue.Kind
				if searchRequestLevel(ue.Kind, ue.Status) {
					// 请求级错误不罚号、不换号、不跨域。
					fail := h.searchFailureFrom(serr, lastMeta, lastStatus, lastKind, false)
					return nil, nil, fail
				}
				h.applyErrorPolicy(acct.UID, ue.Kind, ue.Msg, "", ue)
				if searchTerminal(ue.Kind, ue.Status) {
					fail := h.searchFailureFrom(serr, lastMeta, lastStatus, lastKind, false)
					return nil, nil, fail
				}
			} else if isUpstreamTimeout(serr, ctx.Err() != nil) {
				lastTimeout = true
				h.noteEvent(channelstat.KindTimeout)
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
	return nil, nil, h.searchFailureFrom(lastErr, lastMeta, lastStatus, lastKind, lastTimeout)
}

func searchRequestLevel(kind upstream.ErrKind, status int) bool {
	switch kind {
	case upstream.ErrContentBlocked, upstream.ErrBadParams, upstream.ErrChannelRefused,
		upstream.ErrModelBlocked, upstream.ErrPromptTooLong, upstream.ErrImageInvalid:
		return true
	case upstream.ErrClient:
		return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
	default:
		return false
	}
}

func searchTerminal(kind upstream.ErrKind, status int) bool {
	if searchRequestLevel(kind, status) {
		return true
	}
	switch kind {
	case upstream.ErrUpstreamBusy, upstream.ErrModelBusy:
		return true
	default:
		return false
	}
}

// searchFailureFrom 把最后一跳的上游/传输错误映射为协议无关的出口描述。
func (h *Handler) searchFailureFrom(err error, meta searchResultMeta, status int, kind upstream.ErrKind, timeout bool) *searchFailure {
	out := &searchFailure{realm: meta.Realm, uid: meta.UID, status: http.StatusBadGateway, code: "upstream_unavailable"}
	if timeout {
		out.status = http.StatusGatewayTimeout
		out.code = "upstream_timeout"
		out.msg = "upstream search timed out; retry later"
		out.hint = upstream.NoHealthyAccountHint()
		return out
	}
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		out.msg = "upstream search is unreachable; check the gateway network/proxy configuration"
		out.hint = upstream.NoHealthyAccountHint()
		return out
	}
	out.status, out.code = searchErrorStatus(ue.Kind, ue.Status)
	// 搜索错误体沿用上游原文（含 code/msg/requestId），不能只回截断后的
	// Msg；Raw 由 upstream.Search 的 HTTP 错误分支填充。
	body := upstreamBody(ue)
	out.msg = strings.TrimSpace(body)
	if out.msg == "" {
		out.msg = strings.TrimSpace(ue.Msg)
	}
	if out.msg == "" {
		out.msg = "upstream search failed"
	}
	out.hint = h.hintOf(ue.Kind, body, "", false, ue)
	out.retryAfter = ue.RetryAfter
	if ue.Kind == upstream.ErrModelBusy && out.retryAfter <= 0 {
		out.retryAfter = 30 * time.Second
	}
	return out
}

func searchErrorStatus(kind upstream.ErrKind, status int) (int, string) {
	switch kind {
	case upstream.ErrHardCredit, upstream.ErrSessionDead, upstream.ErrAccountFault:
		return http.StatusBadGateway, "upstream_credentials_exhausted"
	case upstream.ErrSoftRate:
		return http.StatusTooManyRequests, "rate_limit_exceeded"
	case upstream.ErrNotFound:
		return http.StatusBadGateway, "upstream_not_found"
	case upstream.ErrServer:
		return http.StatusBadGateway, "upstream_server_error"
	case upstream.ErrContentBlocked:
		return http.StatusBadRequest, "content_blocked"
	case upstream.ErrBadParams:
		return http.StatusBadRequest, "bad_params"
	case upstream.ErrChannelRefused:
		return http.StatusBadRequest, "channel_refused"
	case upstream.ErrModelBlocked:
		return http.StatusBadRequest, "model_unavailable"
	case upstream.ErrWafBlock:
		return http.StatusServiceUnavailable, "upstream_waf_blocked"
	case upstream.ErrPromptTooLong:
		return http.StatusBadRequest, "prompt_too_long"
	case upstream.ErrImageInvalid:
		return http.StatusBadRequest, "image_invalid"
	case upstream.ErrUpstreamBusy:
		return http.StatusServiceUnavailable, "upstream_busy"
	case upstream.ErrModelBusy:
		return http.StatusTooManyRequests, "model_busy"
	case upstream.ErrUpstreamInfra:
		return http.StatusBadGateway, "upstream_infra_error"
	case upstream.ErrFetchTarget:
		return http.StatusBadGateway, "upstream_error"
	case upstream.ErrClient:
		switch status {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return http.StatusBadRequest, "upstream_request_rejected"
		case http.StatusUnauthorized, http.StatusForbidden:
			return http.StatusBadGateway, "upstream_credentials_exhausted"
		case http.StatusNotFound:
			return http.StatusBadGateway, "upstream_not_found"
		default:
			return http.StatusBadGateway, "upstream_error"
		}
	default:
		if status >= 500 {
			return http.StatusBadGateway, "upstream_server_error"
		}
		return http.StatusBadGateway, "upstream_error"
	}
}

// recordSearchUsage 记录一次客户端搜索请求（不是上游尝试）。
// 通过鉴权后的所有失败（参数校验/无号/上游失败）都计为失败；重试不重复计数。
func (h *Handler) recordSearchUsage(r *http.Request, started time.Time, meta searchResultMeta, ok bool) {
	if h.cfg.Usage == nil {
		return
	}
	realm := strings.TrimSpace(meta.Realm)
	if realm == "" {
		realm = "cn"
	}
	latency := time.Since(started).Milliseconds()
	if latency < 1 {
		latency = 1
	}
	keyID := ""
	if tr := requestTraceFrom(r); tr != nil {
		keyID = tr.keyID
	}
	h.cfg.Usage.Add(time.Now(), realm, meta.UID, usage.SearchModel, usage.Delta{
		LatencyMs:  latency,
		HasLatency: true,
		KeyID:      keyID,
	}, ok)
}
