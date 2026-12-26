// Package server 暴露 OpenAI 兼容 HTTP 接口，内部驱动 pool 挑号 + upstream 转发。
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/apikeys"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
	"github.com/linguo2625469/workbuddy2api-panel/internal/channelstat"
	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/jsonraw"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelavail"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokrate"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config handler 依赖。
type Config struct {
	Pool      *pool.Pool
	Upstream  *upstream.Client
	APIKey    string         // 兼容网关静态密钥；空 = 未配置（与 Live 同时给出时 Live 优先）
	APIKeys   *apikeys.Store // 托管多 API Key 仓库（与控制台认证完全解耦）
	Version   string         // 运行版本，仅经 /healthz 的 X-Version 头暴露（非秘密）
	MaxRotate int            // 单请求最多换号次数，默认 3
	// Session 会话粘性路由器（可选；nil = 关闭粘性，纯 Pick 轮换）。
	Session *session.Router
	// StickyCount 返回当前粘性会话绑定数（供 /status）；nil 时报告 0。
	StickyCount func() int
	// RedisMode 观测字段（"upstash" / "noop"），供 /status 透出。
	RedisMode    string
	SoftCooldown time.Duration // 429/限流文案软冷却基数，默认 600s（连续触发指数退避，封顶 soft_rate_max）
	RefreshSkew  time.Duration // token 提前刷新窗口，默认 10m

	// VerifySessionOn401 401 先求证再计数（pool.verify_session_on_401）。
	// 运行期以 livecfg 快照为准（热生效）；此处供 Live 为 nil 的裸用/测试路径。
	// 零值 = 关闭（旧行为），生产由 main 注入配置默认值 true。
	VerifySessionOn401 bool
	// SessionVerifyInterval 同账号两次求证的最小间隔（pool.session_verify_interval）。
	// 运行期同样以 livecfg 为准；<=0 时由 upstream 回落内置默认 60s。
	SessionVerifyInterval time.Duration

	// Panel 管理面板 handler（可选；nil = 不挂载）。挂载在 /panel/ 前缀下，
	// 面板自带控制台登录（独立密码/会话或 legacy api_key）与内嵌静态资源，
	// 主路由只做转发。
	Panel http.Handler

	// Live 运行期可变配置（面板在线改 api_key / soft_rate / 脱敏开关时立即生效）。
	// nil 时回退静态字段（测试与裸用场景）。
	Live *livecfg.Holder

	// PromptMode "custom"（网关用自有提示词替换 system）/ "passthrough"（透传）。
	PromptMode string
	// PromptText custom 模式下注入的系统提示词文本（来自 config.PromptText）。
	PromptText string

	// SystemAsUserFallback 撞 11-128 通道校验时把 system 指令搬进 user 角色
	// 重发一次，并记住该段 system 原文（见 internal/prompt/system.go 与
	// internal/server/systemmode.go）。运行期以 livecfg 快照为准（热生效），
	// 此处供 Live 为 nil 的裸用/测试路径。
	SystemAsUserFallback bool

	// GlobalEnabled global realm 路由开关（config global.enabled，缺省 true）。
	// handler 侧第三道闸（与 main 注入 auth 开关、upstream.GlobalEnabled 呼应）：
	// false（显式逃生门）时即便 auth realm=global 也不提供 global: 模型名
	// （modelList 不列 global 名单）。
	GlobalEnabled bool

	// ModelsHidden 模型黑名单原始条目（config models.hidden；Live 为 nil 的
	// 裸用/测试路径经 loadLive() 归一化后使用）。
	ModelsHidden []string

	// ModelsIDStyle 模型列表 ID 分隔符原始值（config models.id_style；Live 为 nil
	// 的裸用/测试路径经 loadLive() 解析后使用）。
	ModelsIDStyle string
	// ModelsRealmNamePrefix 模型 name 是否带 "CN · " / "Global · " 前缀
	//（config models.realm_name_prefix；Live 为 nil 时的静态回落）。
	ModelsRealmNamePrefix bool

	// Usage 逐请求用量记录器（可选；nil = 不记录）。
	// 在 recordAttempt 这一唯一汇聚点调用，因此流式/非流式、成功/失败都会计入，
	// 且与 pool 的每账号累计器同源，两条口径不会漂移。
	Usage *usage.Recorder

	// CreditPrice 实测积分单价账本（可选；nil = 不记录）。
	// 同样在 recordAttempt 调用，只做观测/展示，不参与选号、计费或 credit-floor。
	CreditPrice *creditprice.Ledger

	// ModelAvail 模型实测可用性持久化台账（可选；nil = 不记录）。
	// 只做观测/展示，不参与路由或选号决策。
	ModelAvail *modelavail.Ledger

	// RequestLog 请求指标与脱敏 JSONL 归档（可选；nil = 不记录）。
	RequestLog *reqlog.Recorder

	// RecordClientInfo 是否在请求日志里记录调用来源（客户端 IP / User-Agent）。
	// 来自 logging.request_client_info（缺省 true）；关闭时 reqlog 事件的来源字段
	// 保持为空，归档与面板都不出现来源信息。
	RecordClientInfo bool

	// ModelCatalog 同名模型跨域回退（pool.cross_domain_model_fallback）的目录前置
	// 条件：报告某域目录里是否确有该模型。nil = 一律视为未知（不跨域）——目录未
	// 探测到时不猜，这是「另一域确有同名模型」这条前提的兜底。
	// 生产由 main 注入 upstream.Client.CatalogModelState；测试注入固定桩。
	ModelCatalog func(realm, model string) upstream.CatalogState

	// ChannelStats 反代通道事件计数器（internal/channelstat）。nil = 不统计。
	//
	// 与请求归档的分工：归档记**终态**（成功/失败），本计数器记**过程**
	// （11-128 被拦、system→user 搬移、限流、流中断…）。11-128 被救回后终态是
	// 200，归档里看不出上游拦过我们——那恰恰是反代通道劣化的核心信号。
	ChannelStats *channelstat.Ledger
}

// noteEvent 记一次通道事件（未注入计数器时零开销）。
func (h *Handler) noteEvent(kind channelstat.Kind) {
	if h.cfg.ChannelStats != nil && kind != "" {
		h.cfg.ChannelStats.Inc(kind)
	}
}

// noteKind 把上游分类映射成通道事件。
// 只记与「通道 / 配额 / 容量」相关的类型：请求级错误（参数错、上下文超长、
// 图片无效、账号故障）换任何账号都一样失败，与通道劣化无关，记了只会稀释信号。
//
// 用显式 switch 而不是 kind.String()：Kind 词表是独立命名空间（见
// internal/channelstat/kind.go），ErrKind 改名/新增时这里不会静默换桶。
func (h *Handler) noteKind(kind upstream.ErrKind) {
	switch kind {
	case upstream.ErrChannelRefused: // 11-128 通道校验（核心信号）
		h.noteEvent(channelstat.KindChannelRefused)
	case upstream.ErrContentBlocked: // 内容策略拦截
		h.noteEvent(channelstat.KindContentBlocked)
	case upstream.ErrModelBusy: // 14003 模型忙
		h.noteEvent(channelstat.KindModelBusy)
	case upstream.ErrUpstreamBusy: // 6021 渠道满载
		h.noteEvent(channelstat.KindUpstreamBusy)
	case upstream.ErrWafBlock: // 403 WAF
		h.noteEvent(channelstat.KindWafBlock)
	case upstream.ErrModelBlocked: // 11102 模型不可用
		h.noteEvent(channelstat.KindModelBlocked)
	case upstream.ErrSoftRate: // 429 软限流（含 6004 模型级限流）
		h.noteEvent(channelstat.KindSoftRate)
	case upstream.ErrHardCredit: // 402 余额不足
		h.noteEvent(channelstat.KindHardCredit)
	}
}

// rememberSystem 记住「必须伪装成 user」的 system 指纹，并累计**新学到的**条数。
//
// 只在首次学习时计数：成功路径的 Learn 同时承担「滑窗续期」职责，每次伪装
// 请求都会调一次——按调用次数计会把「同一个指纹用了一百次」记成学习一百次。
// 单锁完成判定 + 写入（Learn 返回是否新学），并发首学不会重复计数。
func (h *Handler) rememberSystem(key string) {
	if key == "" {
		return
	}
	if h.sysMode.Learn(key) && h.cfg.ChannelStats != nil {
		h.cfg.ChannelStats.AddLearned(1)
	}
}

// loadLive 返回当前运行期快照；Live 为 nil 时用静态字段合成。
func (h *Handler) loadLive() livecfg.Snapshot {
	if h.cfg.Live != nil {
		return h.cfg.Live.Load()
	}
	return livecfg.Snapshot{
		APIKey:                h.cfg.APIKey,
		SoftCooldown:          h.cfg.SoftCooldown,
		RecordClientInfo:      h.cfg.RecordClientInfo,
		HiddenModels:          livecfg.NormalizeHiddenModels(h.cfg.ModelsHidden),
		SystemAsUserFallback:  h.cfg.SystemAsUserFallback,
		ModelIDStyle:          modelid.StyleOf(h.cfg.ModelsIDStyle),
		RealmNamePrefix:       h.cfg.ModelsRealmNamePrefix,
		VerifySessionOn401:    h.cfg.VerifySessionOn401,
		SessionVerifyInterval: h.cfg.SessionVerifyInterval,
	}
}

// softCooldown 返回当前生效的软冷却基数（热改优先，<=0 回退默认）。
func (h *Handler) softCooldown() time.Duration {
	if d := h.loadLive().SoftCooldown; d > 0 {
		return d
	}
	if h.cfg.SoftCooldown > 0 {
		return h.cfg.SoftCooldown
	}
	return 600 * time.Second
}

// notFoundCooldown 上游 404 的固定短冷却时长。
// 与 SoftCooldown 分流的原因：404 是上游**偶发**路径缺失，不是"本账号在限流"，
// 若共用 soft_rate（600s 起 + 指数升级），一次偶发 404 会把好账号罚 10 分钟并逐次加倍。
// 故固定 60s 防雪崩即可，不随 soft_rate 配置、也不参与软退避指数。
const notFoundCooldown = 60 * time.Second

// 401 求证后的两档短冷却（都不是惩罚，只是别让同号在一秒内连环撞）。
const (
	// verifyAliveCooldown 求证=活（401 只是被边缘拦）后的短冷却：会话没死，
	// 但刚刚这一发确实被拦了，立刻重试大概率再撞，让号歇 30s。
	verifyAliveCooldown = 30 * time.Second
	// verifyInconclusiveCooldown 求证=无判词（网络/5xx/429，或网关把 refresh 也拦了）
	// 后的短冷却：不知道死没死，所以既不计数也不放行，歇 60s 再试。
	verifyInconclusiveCooldown = 60 * time.Second
)

// verifyOn401 当前是否启用「401 先求证」（livecfg 热改优先，回退静态字段）。
func (h *Handler) verifyOn401() bool {
	return h.loadLive().VerifySessionOn401
}

// maxChatBodyBytes 聊天请求体上限（含多模态内联 base64 图片）。
//
// 刻意宽松（64 MiB）：正常的大上下文不该被网关拦，这里只兜住「无上限 ReadAll
// 把进程内存打爆」这一类畸形/恶意请求。上限以内的超限判定仍交给上游（它的错误
// 分类更准）；只有越过这道安全网才由网关直接 413。
//
// var 而非 const：测试注入小上限用（与 wafIPWindow 同风格），生产恒 64 MiB。
var maxChatBodyBytes int64 = 64 << 20

// maxPreallocBodyBytes 已知 Content-Length 时的直接预分配上限（1 MiB）。
// 超过该阈值的大包或 chunked 包一律走定长分块读取（readLimitedSlabs），按实际收到的
// 字节增量分配，防止客户端伪造 `Content-Length: 64MiB` 却发送 0 字节触发盲目预分配 OOM。
const maxPreallocBodyBytes int64 = 1 << 20

// readBodyLimited 读请求体并施加 maxChatBodyBytes 上限。
// 超限返回 *http.MaxBytesError（调用方据此回 413 而不是 400）。
//
// 内存优化：
//   - Content-Length 已知且越限时设 Connection: close 并直接 413，不分配任何缓冲、不读体；
//   - Content-Length 已知且 ≤1 MiB 时一次性预分配 ContentLength+MinRead，消除 io.ReadAll 扩容；
//   - Content-Length >1 MiB 或 chunked（<0）走分块读取（首块 64 KiB，后续 512 KiB 定长块），
//     既严格按实收字节分配（免疫伪造 Content-Length 放大），又避免 io.ReadAll 32M→64M 翻倍过冲。
func readBodyLimited(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.ContentLength > maxChatBodyBytes {
		if w != nil {
			w.Header().Set("Connection", "close")
		}
		return nil, &http.MaxBytesError{Limit: maxChatBodyBytes}
	}
	mr := http.MaxBytesReader(w, r.Body, maxChatBodyBytes)
	if r.ContentLength == 0 {
		return io.ReadAll(mr)
	}
	if r.ContentLength > 0 && r.ContentLength <= maxPreallocBodyBytes {
		var buf bytes.Buffer
		buf.Grow(int(r.ContentLength) + bytes.MinRead)
		if _, err := buf.ReadFrom(mr); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return readLimitedSlabs(mr, r.ContentLength)
}

// readLimitedSlabs 按有界定长块（首块 8 KiB/64 KiB，后续 512 KiB）读取大包或未知长度请求体，
// 读完后一次性精确拼接。已知 declaredLen > 0 时将每块封顶到剩余字节并仅用 1 字节栈缓冲探测 EOF，
// 避免在块边界多分配一整块 512 KiB 空 slab。
func readLimitedSlabs(r io.Reader, declaredLen int64) ([]byte, error) {
	const (
		smallFirstSize = 8 * 1024
		largeFirstSize = 64 * 1024
		slabSize       = 512 * 1024
	)
	firstSize := smallFirstSize
	if declaredLen > maxPreallocBodyBytes {
		firstSize = largeFirstSize
	}
	first := make([]byte, firstSize)
	n, err := io.ReadFull(r, first)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return first[:n], nil
	}
	if err != nil {
		return nil, err
	}
	chunks := [][]byte{first[:n]}
	total := n
	for {
		if declaredLen > 0 && int64(total) >= declaredLen {
			// 已读满声明长度：用 1 字节栈数组探测是否确已 EOF（并触发 MaxBytesReader 越限检查）。
			var probe [1]byte
			m, perr := r.Read(probe[:])
			if m > 0 {
				b := make([]byte, m)
				copy(b, probe[:m])
				chunks = append(chunks, b)
				total += m
			}
			if perr == io.EOF {
				break
			}
			if perr != nil {
				return nil, perr
			}
			// 实际字节超出 declaredLen（容错）：继续按正常 slab 读至 EOF 或越限。
		}
		nextSize := slabSize
		if declaredLen > 0 {
			if rem := declaredLen - int64(total); rem > 0 && rem < int64(nextSize) {
				nextSize = int(rem)
			}
		}
		slab := make([]byte, nextSize)
		m, rerr := io.ReadFull(r, slab)
		if m > 0 {
			chunks = append(chunks, slab[:m])
			total += m
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
	}
	out := make([]byte, total)
	off := 0
	for _, c := range chunks {
		off += copy(out[off:], c)
	}
	return out, nil
}

// bodyTooLargeMsg 超限时的统一文案。
func bodyTooLargeMsg() string {
	if maxChatBodyBytes >= 1<<20 {
		return fmt.Sprintf("request body exceeds the gateway limit of %d MiB", maxChatBodyBytes>>20)
	}
	return fmt.Sprintf("request body exceeds the gateway limit of %d bytes", maxChatBodyBytes)
}

// ServiceName 网关身份标识。经 /healthz 响应体 service 字段与 X-Service 头同时透出：
// 宿主（如 workbuddy-switch 托管网关子进程）探测同端口的旧服务/其他服务时，对方即使
// 返回 2xx 也不带本标识，宿主据此可识别"假成功"。
const ServiceName = "workbuddy2api"

// Handler 主路由。
type Handler struct {
	cfg     Config
	mux     *http.ServeMux
	degrade degradeGate
	// wafIP WAF IP 级拦截状态机（fail-fast，wafip.go）：短窗多号 WAF 403 →
	// 激活期轮转遇 WAF 403 直接终止（不放大请求量）。进程内状态、重启清零。
	wafIP wafIPGate
	// sysMode system→user 伪装学习表（systemmode.go）：按 system 原文键记住
	// 「已被证实需要伪装」的提示词，后续同段 system 直接伪装出站，不再先撞 400。
	// 进程内状态、重启清零、24h 过期。
	sysMode systemModeGate
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second // 软限流基数（连续触发按指数退避放大）
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = 10 * time.Minute
	}
	if cfg.PromptMode == "" {
		cfg.PromptMode = "custom" // 缺省 custom：网关自有提示词
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux()}
	h.mux.HandleFunc("POST /v1/chat/completions", h.withAuth(h.chatCompletions))
	// 不再提供 POST /v1/responses：OpenAI Responses API 的协议转换不属于反代面板的
	// 职责，应由用户自己的网关（new-api / gpt-load 之类）在前面完成 responses→chat
	// 改写，再把请求打到 /v1/chat/completions。本网关只提供 chat 补全、搜索与抓取端点。
	// 联网搜索（Anthropic Messages 兼容形态，见 messages.go）。路径刻意不占用
	// /v1/messages——那是 Anthropic 模型对话的标准路径，留给未来的 chat 转发。
	h.mux.HandleFunc("POST /v1/search/messages", h.withAuthAnthropic(h.messages))
	h.mux.HandleFunc("POST /v1/search", h.withAuth(h.searchDirect))
	h.mux.HandleFunc("POST /v1/tools/search", h.withAuthDeepSeek(h.searchDeepSeek))
	// 网页抓取（DeepSeek Fetch API 兼容）：/v1/tools/fetch 为官方形状路径，
	// /v1/fetch 为旧 baseURL/别名路径，两者共用同一 handler 与上游 webfetch。
	h.mux.HandleFunc("POST /v1/tools/fetch", h.withAuthDeepSeek(h.fetchDeepSeek))
	h.mux.HandleFunc("POST /v1/fetch", h.withAuthDeepSeek(h.fetchDeepSeek))
	h.mux.HandleFunc("GET /v1/models", h.withAuth(h.models))
	h.mux.HandleFunc("GET /status", h.withAuth(h.status))
	h.mux.HandleFunc("GET /healthz", h.healthz)
	if cfg.Panel != nil {
		h.mux.Handle("/panel/", cfg.Panel) // /panel → /panel/ 由 ServeMux 自动重定向
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 所有主路由都生成关联 ID；未启用请求日志的鉴权/参数错误也要能追踪。
	requestID := reqlog.NewRequestID()
	w.Header().Set("X-Request-Id", requestID)
	r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, requestID))

	if h.cfg.RequestLog != nil && h.tracedRequest(r) {
		trace := &requestTrace{id: requestID, start: time.Now(), path: r.URL.Path}
		if isSearchPath(r.URL.Path) {
			// 搜索不是模型调用，但面板「模型」列空着无法区分这类流量；
			// 用产品名标注（与 chat 的 model 字段并列展示）。
			trace.model = searchToolLabel
		} else if isFetchPath(r.URL.Path) {
			trace.model = fetchToolLabel
		}
		if h.loadLive().RecordClientInfo {
			trace.captureClientInfo(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), requestTraceKey{}, trace))
		obs := &responseObserver{ResponseWriter: w}
		w.Header().Set("X-Request-Id", trace.id)
		h.cfg.RequestLog.Begin()
		defer func() {
			status := obs.status
			if status == 0 {
				status = http.StatusOK
			}
			h.cfg.RequestLog.Record(trace.event(status))
		}()
		h.mux.ServeHTTP(obs, r)
		return
	}
	h.mux.ServeHTTP(w, r)
}

// tracedRequest 判断该请求是否需要请求日志记账（指标 + JSONL 归档）。
//
// chat / 搜索 / 抓取共用同一份账本：三者同样消耗账号额度、同样会因上游/账号问题失败，
// 不记账等于在面板「请求记录」里完全看不见对应流量。
//
// /v1/responses 刻意**不在**这里：端点已移除，未注册路由回 404，但 reqlog 的
// isUpstreamPath 仍认这个路径（为了继续读历史归档里的旧事件）。一旦给这个 404
// 记账，旧客户端每次打过来都会归档一条 path=/v1/responses 的 4xx 事件，落进
// Upstreams["unknown"]，把面板的「上游标注率 / 不一致率」分母和「未标注」桶悄悄
// 撑大——看起来像"上游没报模型"，会把排障引到完全错误的方向。
func (h *Handler) tracedRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/v1/chat/completions" || isSearchPath(r.URL.Path) || isFetchPath(r.URL.Path)
}

// isSearchPath 判断是否为搜索端点。
func isSearchPath(path string) bool {
	switch path {
	case "/v1/search/messages", "/v1/search", "/v1/tools/search":
		return true
	default:
		return false
	}
}

// isFetchPath 判断是否为网页抓取端点。
func isFetchPath(path string) bool {
	switch path {
	case "/v1/tools/fetch", "/v1/fetch":
		return true
	default:
		return false
	}
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return h.withAuthUsing(next, httpauth.ExtractBearer, protocolOpenAI)
}

func (h *Handler) withAuthAnthropic(next http.HandlerFunc) http.HandlerFunc {
	return h.withAuthUsing(next, httpauth.ExtractAPIKey, protocolAnthropic)
}

func (h *Handler) withAuthDeepSeek(next http.HandlerFunc) http.HandlerFunc {
	return h.withAuthUsing(next, httpauth.ExtractBearer, protocolDeepSeek)
}

func (h *Handler) withAuthUsing(next http.HandlerFunc, extract func(*http.Request) (string, bool), protocol apiProtocol) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vk, ok := h.verifyAPIKeyWith(r, extract)
		if !ok {
			switch protocol {
			case protocolAnthropic:
				writeAnthropicError(w, r, http.StatusUnauthorized, "invalid_api_key", "api_key", "missing or invalid API key", "")
			case protocolDeepSeek:
				writeDeepSeekError(w, r, http.StatusUnauthorized, "invalid_api_key", "api_key", "missing or invalid API key", "", 0)
			default:
				writeOpenAIErrorParam(w, r, http.StatusUnauthorized, "invalid_api_key", "api_key", "missing or invalid API key")
			}
			return
		}
		if vk.ID != "" {
			if tr := requestTraceFrom(r); tr != nil {
				tr.keyID = vk.ID
				tr.keyName = vk.Name
			}
		}
		next(w, r)
	}
}

func (h *Handler) verifyAPIKey(r *http.Request) (apikeys.VerifiedKey, bool) {
	return h.verifyAPIKeyWith(r, httpauth.ExtractBearer)
}

func (h *Handler) verifyAPIKeyWith(r *http.Request, extract func(*http.Request) (string, bool)) (apikeys.VerifiedKey, bool) {
	live := h.loadLive()
	legacyKey := live.APIKey
	hasManaged := h.cfg.APIKeys != nil && h.cfg.APIKeys.HasAny()
	if !hasManaged && legacyKey == "" {
		return apikeys.VerifiedKey{}, true
	}
	tok, hasTok := extract(r)
	if !hasTok {
		if legacyKey != "" {
			_ = httpauth.VerifySecret("", legacyKey)
		}
		return apikeys.VerifiedKey{}, false
	}
	if h.cfg.APIKeys != nil {
		if vk, ok := h.cfg.APIKeys.VerifySecret(tok, time.Now()); ok {
			return vk, true
		}
	}
	if legacyKey != "" && httpauth.VerifySecret(tok, legacyKey) {
		if live.EnvAPIKeyOverride {
			return apikeys.VerifiedKey{ID: apikeys.EnvKeyID, Name: apikeys.EnvKeyName, Source: "env"}, true
		}
		return apikeys.VerifiedKey{ID: apikeys.LegacyConfigKeyID, Name: apikeys.LegacyConfigKeyName, Source: "config"}, true
	}
	return apikeys.VerifiedKey{}, false
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	// 用 ServableNow 判定：healthy>0 但全占满在途时 chat 会 503，探活必须同口径，
	// 否则负载均衡器会把流量持续打进无法受理的实例。
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	// realm_servable 域可服务维度：不改判活语义（存在性探活保持不变），
	// 只新增 CN/global 各自可达性供双域部署运维观察（任一域不可用单独告警）。
	realmServable := map[string]bool{
		"cn":     h.cfg.Pool.ServableForRealm("cn"),
		"global": h.cfg.Pool.ServableForRealm("global"),
	}
	// 恒无鉴权（负载均衡/编排探活只需 2xx/503 语义），身份靠 service 字段 + X-Service 头双保险。
	w.Header().Set("X-Service", ServiceName)
	if h.cfg.Version != "" {
		w.Header().Set("X-Version", h.cfg.Version)
	}
	writeJSON(w, status, map[string]any{
		"healthy":        healthy,
		"total":          total,
		"service":        ServiceName,
		"realm_servable": realmServable,
	})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	// cost_explore 探索台账（issue #136 §5 可观测性）：累计探索事件数 + 各
	// (域, 模型) 的最近探索时刻（键 "realm|model"）。与 accounts[].model_costs
	// 行对照即可读出「探索→毕业」全链路（单一事实来源，不做双表示）。零回归只增键。
	exploreEvents, exploreLast := h.cfg.Pool.CostExploreStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":       h.cfg.Pool.List(),
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
		// realm_totals 按域分组的计数汇总（双 realm 并存时运维一眼看到各域可用性）：
		// 只新增字段，既有 total/healthy/cooling/disabled/in_flight_full 汇总键不变（零回归）。
		"realm_totals": map[string]map[string]int{
			"cn":     countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("cn")),
			"global": countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("global")),
		},
		"sticky_sessions": sticky,
		"redis_mode":      redisMode,
		// model_locks 当前有未过期模型级限流的 (域, 模型) 全清单：账号池视图回答
		// 「哪些号不能用」，本键回答「哪些模型不能用、锁了几个号、还要锁多久」。
		// 与 ModelBlocked（请求失败时的单模型判定）互补；无锁时为 null。零回归只增键。
		"model_locks": h.cfg.Pool.ModelLockView(),
		// credit_floor 生效的积分保底值（0 = 关闭）。与 accounts[].credits +
		// model_costs 对照即可判定「某号为何对某模型不出票」。零值也显式写出
		// （运维口径：缺失会让人误以为没记录）。
		"credit_floor": h.cfg.Pool.CreditFloor(),
		// cost_explore 事件与 per-model 时间戳（时间值由 encoding/json 写 RFC3339）。
		"cost_explore": map[string]any{
			"events_total": exploreEvents,
			"per_model":    exploreLast,
		},
	})
}

// countsMapFrom 把 CountsDetailed 五元组打包成 /status 的域分组建模。
func countsMapFrom(total, healthy, cooling, disabled, inFlightFull int) map[string]int {
	return map[string]int{
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
	}
}

// dynamicModelsCache 动态模型缓存。
var dynamicModelsCache struct {
	sync.RWMutex
	ids      []upstream.ModelInfo
	fetched  time.Time // 最近一次成功拉取时间
	lastFail time.Time // 最近一次拉取失败时间（负缓存）
}

var dynamicModelsRun batch.Coalescer

const (
	// dynamicModelsTTL 模型目录缓存时长。曾是 1h；缩到 10min 对齐「面板实时、
	// API 缓存」的漂移痛点（PR #38 报告）：目录新增模型时面板立即可见，公开
	// /v1/models 最多滞后一个 TTL。再短就不值得——每次失效都是 2 次上游探测。
	dynamicModelsTTL        = 10 * time.Minute
	modelsFetchFailCooldown = 5 * time.Minute
)

// models 返回模型列表：纯动态（缓存 10min），失败/无号返回空列表（无静态兜底——
// 拉不出目录即意味着上游不可用，假名单只会让客户端选到 11102 的模型）。
//
// ID 写法由 models.id_style 决定（colon = cn:model，默认；slash = cn/model）。
// 查询参数 ?style=colon|slash 只覆盖**本次响应**的写法（调试/验证用，不落盘、不改
// 配置）；非法值直接 400 —— 静默忽略会让排障时误以为配置没生效。
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	snap := h.loadLive()
	style := snap.ModelIDStyle
	if q := strings.TrimSpace(r.URL.Query().Get("style")); q != "" {
		s, err := modelid.ParseStyle(q)
		if err != nil {
			writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "style", "style: "+err.Error())
			return
		}
		style = s
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   h.modelList(style, snap.RealmNamePrefix),
	})
}

// fmtCreditsPrefix 从上游 credits 原文提取倍率并格式化为 "[x0.05 credit]"。
// 上游格式不统一："x0.05 credits" / "x0.29" / "x0.00 credits" 等，
// 统一提取 x数字 部分，去 "credits" 后缀。
func fmtCreditsPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "credits")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "[" + s + " credit]"
}

// applyModelInfoFields 把上游模型对象全字段（ModelInfo）按「空值省略」写出规则
// 合入 /v1/models 条目：name/description/credits/tags/vendor/能力旗标/
// max_allowed_size/reasoning_effort/reasoning_summary。CN 动态分支与 global
// 探测命中分支共用（两域模型对象同构），保证输出字段集一致。
// 不覆盖 id/object/created/owned_by 及调用方先前写好的基础字段；上游未下发的
// 字段（零值）整体省略——不编造。credits 缺失时落静态快照参考价（realm 区分，
// 只做展示，不参与选号/计费）。
func applyModelInfoFields(entry map[string]any, realm string, mi upstream.ModelInfo) map[string]any {
	credits := upstream.CreditsListing(realm, mi.ID, mi.Credits)
	if mi.Name != "" {
		entry["name"] = mi.Name
	}
	if mi.Description != "" {
		// 积分倍率前缀：从 "x0.05 credits" / "x0.29" 等格式提取纯数字，
		// 统一为 "[x0.05 credit]" 前缀拼入 description，方便下游面板直接展示。
		if credits != "" {
			entry["description"] = fmtCreditsPrefix(credits) + " " + mi.Description
		} else {
			entry["description"] = mi.Description // descriptionZh 中文描述
		}
	}
	if credits != "" {
		entry["credits"] = credits // 积分倍率原文（如 "x0.05"），仅展示
		if mi.Credits == "" {
			entry["credits_reference"] = true
		}
	}
	if len(mi.Tags) > 0 {
		entry["tags"] = mi.Tags
	}
	if mi.Vendor != "" {
		entry["vendor"] = mi.Vendor
	}
	if mi.IsDefault {
		entry["is_default"] = true
	}
	if mi.SupportsImages {
		entry["supports_images"] = true // 多模态能力透出
	}
	if mi.SupportsReasoning {
		entry["supports_reasoning"] = true
		if mi.CanDisableThinking {
			entry["can_disable_thinking"] = true
		}
	}
	if mi.SupportsToolCall {
		entry["supports_tool_call"] = true
	}
	if mi.OnlyReasoning {
		entry["only_reasoning"] = true
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	if mi.ReasoningEffort != "" {
		entry["reasoning_effort"] = mi.ReasoningEffort
	}
	if mi.ReasoningSummary != "" {
		entry["reasoning_summary"] = mi.ReasoningSummary
	}
	return entry
}

// withRealmName 在 realmNamePrefix=true 且 name 非空时给模型展示名加域前缀。
//
// 为什么只动 name：id 是路由标识（改它会影响客户端已保存的配置），name 是纯展示
// 字段，且 Cherry Studio 会把服务端下发的 name 原样保留。两域同 id 的模型
// （如 deepseek-v4.1-flash）在模型选择器里否则完全同名，无法区分。
// 默认 false = 现有输出逐字节不变；name 为空时保持省略/空值，不编造。
func withRealmName(entry map[string]any, realm string, on bool) {
	if !on {
		return
	}
	name, ok := entry["name"].(string)
	if !ok || name == "" {
		return
	}
	entry["name"] = modelid.Label(realm) + " · " + name
}

// modelList 模型列表：CN 模型按 style 输出 "cn:<model>"（默认）或 "cn/<model>"；
// global.enabled=true 时追加 global 域名单（同风格）。
//
// style 只决定展示写法；models.hidden 的内部规范键恒为 "realm:bare"（modelid.Key），
// 因此换风格不会让黑名单失效（与 resolveModel 的解析/规范键口径对称）。
// realmNamePrefix 为 true 时在 name 前加 "CN · " / "Global · "，便于两域同 id 的
// 模型在保留服务端 name 的客户端里区分。
// 纯动态：动态拉取失败/无号 → 该域空列表，无静态兜底。
func (h *Handler) modelList(style modelid.Style, realmNamePrefix bool) []map[string]any {
	out := make([]map[string]any, 0)
	// models.hidden 黑名单：快照外提，避免逐条目重复 Load。
	hidden := h.loadLive().HiddenModels
	for _, mi := range h.fetchDynamicModels() {
		if _, ok := hidden[modelid.Key(modelid.RealmCN, mi.ID)]; ok {
			continue
		}
		resolved := upstream.ResolveModelCapabilities("cn", mi, mi.Efforts, mi.DefaultEffort)
		mi = resolved.Model
		entry := map[string]any{
			"id":       modelid.Format(style, modelid.RealmCN, mi.ID),
			"object":   "model",
			"created":  1753600000,
			"owned_by": "workbuddy",
		}
		// context_length / max_output_tokens 四级查找（upstream.model_catalog）：
		// 上游动态值（maxInputTokens/maxOutputTokens）权威 → 静态种子表 →
		// model.json 本地缓存 → models.dev 按需拉取（异步不阻塞本次响应，拉到后
		// 写 model.json 供下次命中）→ 1M 兜底 / max_output_tokens 省略。
		// 上游零值不再透出假 131072（误导 Codex/ZCode 等按 context_length 提前
		// 截断、白白丢上下文）。
		entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, h.cfg.Upstream.HTTP)
		if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, h.cfg.Upstream.HTTP); ok {
			entry["max_output_tokens"] = mo
		}
		// 上游模型对象全字段透出（name/描述/标签/倍率/能力旗标等，空值省略）。
		entry = applyModelInfoFields(entry, "cn", mi)
		withRealmName(entry, modelid.RealmCN, realmNamePrefix)
		// effort 能力透出——远端明确下发（含空数组）优先，字段缺失才落 CN 静态
		// 兜底表；无档位 → 省略字段。
		if len(resolved.Efforts) > 0 {
			entry["reasoning_supported_efforts"] = resolved.Efforts
			if resolved.DefaultEffort != "" {
				entry["reasoning_default_effort"] = resolved.DefaultEffort
			}
		}
		out = append(out, entry)
	}
	// global 模型名单：仅 GlobalEnabled=true 时列出（逃生门）。
	// 名单 = 纯动态探测结果（fetchGlobalModels，失败/无号 → 空）。
	if h.cfg.GlobalEnabled {
		// global 域 effort 能力三级查找：探测下发桶（权威）→ 静态兜底表 → 省略。
		// 先 fetchGlobalModels（内部探测并落 effort 桶），再按 id 取快照。
		globalIDs, globalAccount := h.fetchGlobalModels()
		// 探测对象形态的全字段条目（与 fetchGlobalModels 共享同一次探测缓存）：
		// 命中 id 才透出富字段；窄表/失败 → nil，按裸 ID 条目输出（不编造字段）。
		// globalAccount 为 nil（无 global 号）时返回 nil，跳过富字段映射。
		globalInfos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(globalAccount) {
			globalInfos[mi.ID] = mi
		}
		globalEfforts, globalDefaults := h.cfg.Upstream.GlobalEffortSnapshot()
		for _, id := range globalIDs {
			if _, ok := hidden[modelid.Key(modelid.RealmGlobal, id)]; ok {
				continue
			}
			entry := map[string]any{
				"id":       modelid.Format(style, modelid.RealmGlobal, id),
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			// context_length / max_output_tokens 四级查找（与 CN 动态分支同口径）。
			mi := globalInfos[id]
			mi.ID = id
			resolved := upstream.ResolveModelCapabilities("global", mi, globalEfforts[id], globalDefaults[id])
			mi = resolved.Model
			entry = applyModelInfoFields(entry, "global", mi)
			remoteCtx, remoteOut := mi.ContextWindow, mi.MaxTokens
			withRealmName(entry, modelid.RealmGlobal, realmNamePrefix)
			entry["context_length"] = upstream.ContextWindowListingV4(id, remoteCtx, h.cfg.Upstream.HTTP)
			if mo, ok := upstream.MaxOutputTokensListingV4(id, remoteOut, h.cfg.Upstream.HTTP); ok {
				entry["max_output_tokens"] = mo
			}
			if len(resolved.Efforts) > 0 {
				entry["reasoning_supported_efforts"] = resolved.Efforts
				if resolved.DefaultEffort != "" {
					entry["reasoning_default_effort"] = resolved.DefaultEffort
				}
			}
			out = append(out, entry)
		}
	}
	return out
}

// fetchGlobalModels 返回 global 模型名单（纯动态探测结果）及被探测账号。
// 缓存/失败回落封在 upstream.FetchGlobalModels（内部 1h + 5min 负缓存）。
// 本方法只负责"何时探测"：池中无 global 账号 → 空名单 + nil 账号（零上游调用）。
// 返回的 acct 供调用方在同一账号上取富 ModelInfo（FetchGlobalModelInfos 与
// FetchGlobalModels 共享缓存，不会触发第二次上游探测）。
// GlobalEnabled=false 时 modelList 已不进入本分支（逃生门在调用方 gate）。
func (h *Handler) fetchGlobalModels() ([]string, *auth.Auth) {
	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "global")
	if acct == nil {
		return nil, nil
	}
	return h.cfg.Upstream.FetchGlobalModels(acct), acct
}

// fetchDynamicModels 从第一个可用 CN 账号拉模型列表（含 contextWindow/maxTokens），
// 缓存 10min。
// 选号与 /panel/api/models 完全同口径（AvailableUIDsForRealm("cn") 首个 + AuthByUID），
// 而非 Pool.Pick()：Pick 无 realm 过滤，混合池里可能选中 global 号去打 CN 端点，
// 表现为偶发失败/面板与 /v1/models 两套目录（PR #38 报告并给出的选号修复）。
// 缓存 + 5min 负缓存按既有语义**保留**（#38 原案整体删除缓存被拒）：公开端点逐请求
// 实时拉取 = 每次 2 个上游探测，客户端周期性刷新模型列表会持续打上游；上游故障时
// 无冷却窗口，客户端重试即放大请求量——负缓存正是为此设计（见 handler_test 吸收
// 上游 9832283 的注释）；且 cachedModelsSnapshot（gateway_hint 判定）依赖缓存写入。
func (h *Handler) fetchDynamicModels() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out
	}
	// 失败负缓存：冷却期内不再请求上游。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		dynamicModelsCache.RUnlock()
		return nil
	}
	prevFetched := dynamicModelsCache.fetched
	dynamicModelsCache.RUnlock()

	// 若启动预热或面板手动刷新已填充了更近的 upstream CN 目录缓存，直接复用，避免重复探测。
	if cached, cAt := h.cfg.Upstream.CNModelsCached(dynamicModelsTTL); len(cached) > 0 && cAt.After(prevFetched) {
		dynamicModelsCache.Lock()
		dynamicModelsCache.ids = cached
		dynamicModelsCache.fetched = cAt
		dynamicModelsCache.lastFail = time.Time{}
		dynamicModelsCache.Unlock()
		return cached
	}

	var out []upstream.ModelInfo
	dynamicModelsRun.Do(func() {
		// 二次检查：Coalescer 排队期间前一位请求可能已拉完并写进缓存。
		dynamicModelsCache.RLock()
		if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
			out = dynamicModelsCache.ids
			dynamicModelsCache.RUnlock()
			return
		}
		if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
			dynamicModelsCache.RUnlock()
			return
		}
		dynamicModelsCache.RUnlock()

		uids := h.cfg.Pool.AvailableUIDsForRealm("cn")
		if len(uids) == 0 {
			return
		}
		acct := h.cfg.Pool.AuthByUID(uids[0])
		if acct == nil {
			return
		}
		infos, err := h.cfg.Upstream.FetchModels(acct)
		if err != nil || len(infos) == 0 {
			// 拉取失败只进负缓存（5min lastFail），不 NoteError：NoteError 喂的是 chat
			// 熔断器，models 端点偶发 5xx 跨界惩罚 chat 通道健康的账号；
			// models 拉取失败 ≠ 账号 chat 不可用。
			// 只在真正打上游失败时记一行（负缓存期内前面已直接 return，不会刷屏）：
			// 此前这里静默，CN 域不可达时 /v1/models 只剩 global 模型却毫无线索。
			if err == nil {
				err = fmt.Errorf("models api returned empty list")
			}
			log.Printf("WARN: [server] /v1/models: CN 模型目录拉取失败（%s 内不再重试，cn: 模型暂不列出）: %v",
				modelsFetchFailCooldown, err)
			dynamicModelsCache.Lock()
			dynamicModelsCache.lastFail = time.Now()
			dynamicModelsCache.Unlock()
			return
		}
		dynamicModelsCache.Lock()
		dynamicModelsCache.ids = infos
		dynamicModelsCache.fetched = time.Now()
		dynamicModelsCache.lastFail = time.Time{} // 成功则清空负缓存
		dynamicModelsCache.Unlock()
		out = infos
	})
	return out
}

// cachedModelsSnapshot 只读模型目录缓存（TTL 内快照）；缓存冷/空 → nil。
// 不发起任何上游调用（hint 判定用：错误路径加一次 FetchModels 网络调用既拖慢
// 错误响应、又污染上游调用语义）。
func cachedModelsSnapshot() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if len(dynamicModelsCache.ids) == 0 || time.Since(dynamicModelsCache.fetched) >= dynamicModelsTTL {
		return nil
	}
	return dynamicModelsCache.ids
}

func recordInterruptedEarly(r *http.Request) {
	st := newChatStatWithModel(time.Now(), "-", false)
	st.status = http.StatusOK
	st.outcome = reqlog.OutcomeInterrupted
	if tr := requestTraceFrom(r); tr != nil {
		tr.stat = st
		st.clientIP, st.userAgent = tr.clientIP, tr.userAgent
	}
	st.done()
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	// 客户端在读体前已断连：直接短路，不分配读缓冲、不排空连接、不切分 JSON。
	if r.Context().Err() != nil {
		recordInterruptedEarly(r)
		return
	}
	// 请求体走 maxChatBodyBytes 安全网（64 MiB）：不再无限读内存，但也不做
	// 精细的「按内容判定超限」——那部分语义仍交上游（其错误分类更准）。#41 的
	// 截断防御语义保留在读错误路径：读 body 出错就地 400/413，不把半截 JSON
	// 喂上游 unmarshal 报 unexpected EOF 冤枉罚号。
	body, err := readBodyLimited(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOpenAIError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", bodyTooLargeMsg())
			return
		}
		if r.Context().Err() != nil {
			recordInterruptedEarly(r)
			return
		}
		writeOpenAIError(w, r, http.StatusBadRequest, "invalid_request", "read body: "+err.Error())
		return
	}
	// 客户端在读体过程中断连：不再花 CPU/内存切分 20–64 MiB JSON 或改写请求体。
	if r.Context().Err() != nil {
		recordInterruptedEarly(r)
		return
	}
	rawObj, err := jsonraw.SplitObject(body)
	if err != nil {
		writeOpenAIError(w, r, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	var peek struct {
		Stream bool
		Model  string
	}
	if rawStream, ok := rawObj["stream"]; ok && !jsonraw.IsNull(rawStream) {
		v, good := jsonraw.UnmarshalBool(rawStream)
		if !good {
			writeOpenAIError(w, r, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		peek.Stream = v
	}
	if rawModel, ok := rawObj["model"]; ok && !jsonraw.IsNull(rawModel) {
		v, good := jsonraw.UnmarshalString(rawModel)
		if !good {
			writeOpenAIError(w, r, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		peek.Model = v
	}
	if len(peek.Model) > maxModelFieldBytes {
		writeOpenAIError(w, r, http.StatusBadRequest, "invalid_request", "model field is too long")
		return
	}
	var rawMsgs []json.RawMessage
	hasRawMsgs := false
	if mr, ok := rawObj["messages"]; ok && jsonraw.FirstByte(mr) == '[' {
		if parsed, err := jsonraw.SplitArrayTrusted(mr); err == nil {
			rawMsgs = parsed
			hasRawMsgs = true
		}
	}

	// 工具名名单：上游在没有 tools 的请求里会把工具调用吐成原生标记文本
	// （见 upstream/dsml.go），修复层用它做严格判定。名单来自「本请求声明的 tools」
	// 与「会话历史里出现过的工具名」两个来源——实测 tools 声明会在中转环节丢失，
	// 只认前者会让修复层在最需要它的场景下失效。
	// 在提示词/模型名改写之前取（那些改写不动 tools / messages[].tool_calls 子树）。
	declaredTools := upstream.ToolNameAllowlistObject(rawObj, rawMsgs)

	// realm 前缀解析（D6）：model 名可能带 "[realm:]" 前缀。剥出 realm + bareModel，
	// bareModel 用于选号/粘性/出站 body 重写（前缀是网关侧路由协议，上游只认裸名）。
	// 裸名 → ("cn", 原串)，CN 现状零回归。
	realm, bareModel, realmExplicit := resolveModelDetail(peek.Model)
	modelRate := ""
	if h.cfg.Upstream != nil {
		modelRate = h.cfg.Upstream.ModelRate(realm, bareModel)
	}
	// 跨域回退有两套开关（语义见 cmd/server/config.go 的 pool 段）：
	//   legacy：裸名 + pool.cross_domain_fallback —— issue #135 原语义，不校验目录；
	//   model ：pool.cross_domain_model_fallback —— 显式 cn:/global: 前缀也参与，
	//           但要求另一域目录里确有同名模型（目录未探测到 = 不猜、不回退）。
	// 两开关同开时，裸名沿用 legacy 的宽松语义（requireCatalog=false）。
	legacyRealmFallback := !realmExplicit && h.cfg.Pool.CrossDomainFallback()
	modelRealmFallback := bareModel != "" && h.cfg.Pool.CrossDomainModelFallback()
	switchAllowed := legacyRealmFallback || modelRealmFallback
	requireCatalog := modelRealmFallback && !legacyRealmFallback
	// pickRealm 本轮实际选号域；跨域后固定为另一域，每请求最多切一次（防 ping-pong）。
	pickRealm := realm
	realmSwitched := false
	// catalogState 读目录快照（只读、零上游调用）；未注入一律 Unknown。
	catalogState := func(r string) upstream.CatalogState {
		if h.cfg.ModelCatalog == nil {
			return upstream.CatalogUnknown
		}
		return h.cfg.ModelCatalog(r, bareModel)
	}
	// otherHasModel 另一域是否满足「确有同名模型」这条前提（未要求校验时恒真）。
	otherHasModel := func(r string) bool {
		return !requireCatalog || catalogState(r) == upstream.CatalogPresent
	}
	// canSwitch 主动换域：另一域此刻有可服务账号，且（本域目录明确没有该模型 或
	// 本域对该模型整池不可服务）。目录缺模型这条优先——它能把「本域注定 11102」
	// 的请求在第一次上游调用之前就改道，而不是先撞满 MaxRotate 次。
	canSwitch := func(from string) bool {
		if !switchAllowed || realmSwitched {
			return false
		}
		to := otherRealm(from)
		if h.cfg.Pool.ServableForModelRealm(bareModel, to) == 0 || !otherHasModel(to) {
			return false
		}
		if catalogState(from) == upstream.CatalogAbsent {
			return true
		}
		return h.cfg.Pool.ServableForModelRealm(bareModel, from) == 0
	}

	// 请求级统计：出口即打一行表格日志（任何路径都会走到）。
	st := newChatStatWithModel(time.Now(), peek.Model, peek.Stream)
	// 请求声明的域先落统计（选中账号后覆盖为实际服务域）：面板「反代劣化」看板
	// 按域切分时，连「一个号都没选到」的失败也有归属，不会掉进未知桶。
	st.realm = realm
	if tr := requestTraceFrom(r); tr != nil {
		tr.stat = st
		// 来源在 ServeHTTP 入口采集（此时才知道开关与请求头），此处转交给统计对象，
		// 让 stdout 流水行与归档事件共用同一份来源值，两处不会漂移。
		st.clientIP, st.userAgent = tr.clientIP, tr.userAgent
	}
	defer st.done()

	// models.hidden 黑名单：点名调用直接拒绝，不打上游、不占选号。
	// 与 /v1/models 的列表过滤对称（只藏列表不够，知道名字仍可硬调）。
	if _, hide := h.loadLive().HiddenModels[modelid.Key(realm, bareModel)]; hide {
		writeOpenAIErrorHint(w, r, http.StatusBadRequest, "model_unavailable",
			"model is hidden by gateway configuration, try another model", "")
		st.status = http.StatusBadRequest
		st.outcome = reqlog.OutcomeHTTPError
		return
	}

	tried := map[string]bool{}
	// clientGone 客户端在本请求中途断连：不罚号、不记失败归因，循环后直接返回。
	clientGone := false
	var lastErr error
	// modelBlock 记录本次是否因「模型级冷却」而选不到号（下方 acct==nil 分支填充）。
	// 默认零值 Blocked=false = 按既有的"没有可用账号"口径报错。
	var modelBlock pool.ModelBlockStatus

	// 会话粘性：从请求体提取会话键并解析绑定号（找不到/无效则 stickyUID 为空，走普通轮换）。
	// ExtractKey 与粘性开关解耦（issue #35 侧）：关闭粘性时会话头族的聚合主键仍按
	// 会话级（RequestIDForKey(sessKey)），不悄悄退化成轮级——提取本身与粘性无关。
	sessKey := session.ExtractKeyObject(rawObj, rawMsgs)
	stickyUID := ""
	if h.cfg.Session != nil && sessKey != "" {
		// 按模型解析：绑定号在**当前模型**被 6004 限额时视为不可用 → 重新分配，
		// 而不是钉在限额号上反复失败（"限额后换不动号"的正解）。
		resolve := h.cfg.Session.ResolveForModel
		if h.cfg.Pool.StrategyForRealm(realm) != pool.WeightedRandom {
			resolve = h.cfg.Session.LookupForModel
		}
		if uid, ok := resolve(sessKey, peek.Model); ok {
			stickyUID = uid
		}
	}

	// 轮级聚合键：按 body 里最后一条 user 消息派生（同轮内所有上游调用同键，
	// 换 user 消息换键）。#170 起带会话键的客户端也统一走轮级（对齐官方桌面 CLI
	// 的 X-Conversation-Request-ID 轮级语义——TraceStartHook 每次 USER_PROMPT_SUBMIT
	// 清空重生成），故不再限 sessKey=="" 才计算；sessKey 由下方派生处以复合键方式
	// 入键（防不同会话同轮文本互撞）。
	// 必须在下方 prompt.Rewrite 之前取——改写会动 messages 内容，之后取会让键漂移。
	turnKey := session.TurnKeyMessages(rawMsgs)

	// gateway_hint 判定所需的请求形态（image_url part）：在改写前取（与 turnKey
	// 同理）。11133「模型不支持图片」指向的前提。
	reqHasImage := hasImagePartMessages(rawMsgs)

	// 在途租约：成功选中即占名额；函数出口（含成功 return 与 panic）统一释放。
	var heldUID string
	defer func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
		}
	}()
	releaseHeld := func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
			heldUID = ""
		}
	}
	// unbindSticky 解绑当前会话粘性号（stickyUID 非空时）。供「粘性号不可用/被抢」与 fail 共用。
	// 幂等：stickyUID 已空则空操作；不会误解绑其他轮的绑定。仅当 Session != nil 时 stickyUID 才会非空。
	unbindSticky := func() {
		if stickyUID != "" {
			h.cfg.Session.Unbind(sessKey)
			stickyUID = ""
		}
	}
	// fail 在轮转失败分支统一：释放租约 + 若失败号正是粘性号则解绑（下次请求重新分配）。
	fail := func(uid string) {
		releaseHeld()
		if stickyUID != "" && uid == stickyUID {
			unbindSticky()
		}
	}
	// ttfb 首 token 等待（仅流式有观测；非流式传 0 = 无观测，速率不扣减）。
	// 显式入参而不是读 st.ttfb：后者在流式分支里是**调用之后**才赋值的，
	// 靠顺序传递会让将来重排代码时静默把速率算回旧的错口径。
	recordAttempt := func(uid string, delta pool.TokenUsageDelta, credit float64, hasCredit bool, started time.Time, ttfb time.Duration) {
		st.attempts++
		if delta.HasPromptTokens {
			st.promptTokens = delta.PromptTokens
		}
		if delta.HasCompletionTokens {
			st.completionTokens = delta.CompletionTokens
		}
		if delta.HasTotalTokens {
			st.totalTokens = delta.TotalTokens
		} else if delta.HasPromptTokens || delta.HasCompletionTokens {
			st.totalTokens = st.promptTokens + st.completionTokens
		}
		delta.Model = bareModel
		if delta.Model == "" {
			delta.Model = peek.Model
		}
		latency := time.Since(started)
		latencyMs := latency.Milliseconds()
		if latencyMs < 1 {
			latencyMs = 1
		}
		delta.HasLatencyMs = true
		delta.LatencyMs = latencyMs

		// HasCompletionTokens 是「本次有没有 token 观测」的独立判断，与速率怎么算
		// 无关，所以留在调用点；速率本身的边界（TTFB 缺失/超界）收在 tokensPerSecond。
		if delta.HasCompletionTokens {
			if tps, ok := tokensPerSecond(delta.CompletionTokens,
				time.Duration(latencyMs)*time.Millisecond, ttfb); ok {
				delta.HasTokensPerSecond = true
				delta.TokensPerSecond = tps
			}
		}
		h.cfg.Pool.RecordTokenUsage(uid, delta)

		realm := "cn"
		if a, ok := h.cfg.Pool.Status(uid); ok && a.Realm != "" {
			realm = a.Realm
		}

		// 实测积分单价观测：与 usage 同源、同一汇聚点，但独立账本、独立文件。
		// 只统计上游确实回了 credit 的样本；没有 credit 的尝试只计覆盖率。
		if h.cfg.CreditPrice != nil && delta.Model != "" {
			prompt := int64(0)
			if delta.HasPromptTokens && delta.PromptTokens > 0 {
				prompt = delta.PromptTokens
			}
			completion := int64(0)
			if delta.HasCompletionTokens && delta.CompletionTokens > 0 {
				completion = delta.CompletionTokens
			}
			h.cfg.CreditPrice.Observe(creditprice.Sample{
				Time: time.Now(), Realm: realm, Model: delta.Model,
				PromptTokens: prompt, CompletionTokens: completion,
				CacheHitTokens: st.cacheHit, CacheMissTokens: st.cacheMiss,
				HasCacheTokens: st.hasCache,
				Credit:         credit, HasCredit: hasCredit,
			})
		}

		// 用量时序记录。ok 以「上游是否给了 usage」判定：空 delta 意味着这次尝试
		// 没拿到任何 token 统计（传输错误 / >=400 / 解析失败），计为失败尝试。
		// 失败也计入请求数——否则重试放大在「用量」视图里看不见。
		if h.cfg.Usage != nil {
			keyID := ""
			if tr := requestTraceFrom(r); tr != nil {
				keyID = tr.keyID
			}
			h.cfg.Usage.Add(time.Now(), realm, uid, delta.Model, usage.Delta{
				PromptTokens:     delta.PromptTokens,
				HasPromptTokens:  delta.HasPromptTokens,
				CompletionTokens: delta.CompletionTokens,
				HasCompletion:    delta.HasCompletionTokens,
				TotalTokens:      delta.TotalTokens,
				HasTotal:         delta.HasTotalTokens,
				Credit:           credit,
				HasCredit:        hasCredit,
				HasCacheTokens:   st.hasCache,
				CacheHitTokens:   st.cacheHit,
				CacheMissTokens:  st.cacheMiss,
				ModelRate:        modelRate,
				LatencyMs:        delta.LatencyMs,
				HasLatency:       delta.HasLatencyMs,
				TokensPerSecond:  delta.TokensPerSecond,
				HasTPS:           delta.HasTokensPerSecond,
				KeyID:            keyID,
			}, delta.HasTotalTokens || delta.HasCompletionTokens || delta.HasPromptTokens)
		}
	}

	// 系统提示词改写（出站前、轮转前；每个请求一次）。
	//   - custom：用自有提示词替换客户端 system/developer（从源头消灭 system 指纹误报）。
	//   - append：开头连续 system/developer 块后插自有提示词，既有消息逐字不动
	//     （客户端项目规范/工具约定与网关提示词并用，issue #129）。
	//   - passthrough + 降级期：换 Degraded 中性提示词直达，不再先撞 400。
	//   - passthrough / append 非降级期：透传客户端原始 system（append 则再插一条网关 system）。
	// 降级裁决：append 在降级期退化为 replace（Rewrite(Degraded)）——append 带
	// 指纹原文重试是确定性再撞墙，replace 是一次性最小抢救（issue #129 设计 §4）。
	// 改写/搬移/降级的状态机集中在 channelAdapt（channel.go），这里只留调用点。
	adapt := newChannelAdapt(h, st)
	rawMsgs, hasRawMsgs = adapt.RewritePromptMessages(rawMsgs, hasRawMsgs)

	// outbound model 名重写为 bareModel（D6）：realm 前缀是网关侧路由协议，
	// 上游不认前缀（global 账号也请求裸模型名）。裸名或仅前缀空裸名时不改写。
	if bareModel != "" && bareModel != peek.Model {
		if encodedModel, err := jsonraw.MarshalString(bareModel); err == nil {
			rawObj["model"] = encodedModel
		}
	}

	// 会话头族（issue #35）：后台按 X-Conversation-Request-ID（对话轮级）聚合请求，
	// 官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID。此处**轮转
	// 循环外**生成一次，循环内每次出站原样复用 → 换号/重试/降级全部同 ID，后台不再
	// 碎片化（此前网关一个都不发，上游按 HTTP 请求逐条记账，同一对话几十上百个
	// RequestID）。
	//   - conversationID：body 提取（仅作为派生输入，upstream 边界加盐，不原样出站）；
	//   - conversationRequestID：入站 X-Conversation-Request-ID 透传优先，否则按
	//     粘性 key 进程内稳定生成；粘性 key 也空时走轮级兜底（TurnKey/TurnRequestID），
	//     无 user 消息时退化成本请求级随机——轮转内捕获一次即共享；
	//   - messageID 在 ChatHeaders 内每条消息生成（消息级独立，无需外部可见）。
	// ConversationID uses the client dialog id only as a stable derivation input.
	// Clients that have none (Anthropic / Claude Code traffic) fall back to the
	// session key, otherwise the upstream prompt_cache_key degrades into one
	// constant per account and every client on that account ends up sharing a
	// single, constantly evicted prefix-cache slot.
	convID := session.ResolveConversationIDObject(rawObj)
	if convID == "" {
		convID = sessKey
	}
	chatMeta := upstream.ChatMeta{ConversationID: convID}
	if v := r.Header.Get("X-Conversation-Request-ID"); v != "" {
		chatMeta.ConversationRequestID = v
	} else if turnKey != "" && sessKey != "" {
		// 轮级复合键：sessKey 入键防跨会话同轮文本互撞（#170 统一轮级）。
		chatMeta.ConversationRequestID = session.TurnRequestID(sessKey + ":" + turnKey)
	} else if turnKey != "" {
		// 无会话键客户端：纯轮级键（既有兜底语义不变，存量会话键值零漂移）。
		chatMeta.ConversationRequestID = session.TurnRequestID(turnKey)
	} else if sessKey != "" {
		// 残留空态兜底（无 user 消息/无可签名内容）：会话级聚合，好于请求级随机。
		chatMeta.ConversationRequestID = session.RequestIDForKey(sessKey)
	} else {
		// 无会话键也无轮级键：请求级随机（轮转内捕获一次即共享）。
		chatMeta.ConversationRequestID = session.TurnRequestID("")
	}
	// 入站 trace / conversation header 由 upstream 边界统一加盐派生；
	// 这里不把任何反代 trace 原样带入 ChatMeta。

	// system→user 伪装（层 1/2/3）：上游把 system 来源的指纹判成「非官方渠道」
	// 返回 11-128 时，把 system 指令搬进 user 角色在同一请求内重发一次。同一段
	// system 原文被证实需要伪装后记入 sysMode，下次直接以伪装形态出站，不再先撞
	// 一次 400（层 3）。只影响出站 body 的 role 形态：会话头族/粘性键/用量口径
	// 均已在上方确定，不参与伪装。
	//   层 1：首次（未学习）原样发，system 仍是 system；
	//   层 2：撞 11-128 → 同账号、同请求内伪装重发一次（见下）；
	//   层 3：成功后记住该段 system，后续请求直接走伪装；
	//   层 4：伪装后仍被拒 → 立即 400 + hint 终止，只试一次不循环。
	rawMsgs, hasRawMsgs = adapt.ApplyLearnedMessages(rawMsgs, hasRawMsgs)

	for i := 0; i < h.cfg.MaxRotate; i++ {
		if r.Context().Err() != nil {
			clientGone = true
			st.outcome = reqlog.OutcomeInterrupted
			st.status = http.StatusOK
			break
		}
		// 选号：粘性号优先（PickByUIDForModel 已校验该模型可用性 + 在途未满），否则普通轮换。
		var acct *auth.Auth
		if stickyUID != "" {
			acct = h.cfg.Pool.PickByUIDForModel(stickyUID, bareModel)
			// 允许跨域时粘性号可以落在任一域（回退成功后绑定的是另一域的账号，下一轮
			// 不该被 realm 校验立刻解绑）；粘性绑定是按模型解析的，能绑上就说明该模型
			// 在这个域上确实成功过。
			if acct == nil || (realm != "" && acct.Realm() != realm && !switchAllowed) {
				// 粘性号在当前模型不可用（冷却/占满/该模型被 6004 限额）或 realm 不符 → 解绑，
				// 本次回落普通轮换。
				unbindSticky()
				acct = nil
			}
		}
		if acct == nil {
			// 主动换域（同名模型跨域回退）：本域目录明确没有该模型，或该模型在本域
			// 整池不可服务，而另一域有可服务号且确有同名模型。
			if canSwitch(pickRealm) {
				from := pickRealm
				pickRealm = otherRealm(from)
				realmSwitched = true
				log.Printf("INFO: [server] model realm fallback model=%s %s -> %s (catalog=%s servable=%d/%d)",
					bareModel, from, pickRealm, catalogState(from),
					h.cfg.Pool.ServableForModelRealm(bareModel, from),
					h.cfg.Pool.ServableForModelRealm(bareModel, pickRealm))
			}
			// 模型感知 + realm 感知选号：模型非空时启用 6004 模型级冷却豁免
			// （healthyForModel），realm 谓词过滤跨域账号。
			acct = h.cfg.Pool.PickExcludingForRealm(tried, bareModel, pickRealm)
			if acct == nil && switchAllowed && !realmSwitched && otherHasModel(otherRealm(pickRealm)) {
				// 该域本轮已选不出号（并发抢名额/轮换耗尽/整池冷却）→ 另一域再试一次，
				// 保持尽力而为语义；试到了才真正切换，避免把「另一域也没号」变成
				// 一次无意义的域改写。tried 已记录失败号，轮转仍由 MaxRotate 封顶。
				if alt := h.cfg.Pool.PickExcludingForRealm(tried, bareModel, otherRealm(pickRealm)); alt != nil {
					from := pickRealm
					pickRealm = otherRealm(from)
					realmSwitched = true
					acct = alt
					log.Printf("INFO: [server] model realm fallback model=%s %s -> %s (opportunistic)",
						bareModel, from, pickRealm)
				}
			}
		}
		if acct == nil {
			st.status = http.StatusServiceUnavailable
			// 记下"是不是模型级阻塞"。选号返回 nil 有两种完全不同的成因：
			//   (a) 池子真的没有可用号（账号级冷却/在途占满/积分保底）；
			//   (b) 号都在，但每个号都对这个模型处于模型级冷却（11102/11158/6004）。
			// 两者此前都报 no_healthy_account，导致「模型不可用」被读成「号全挂了」。
			// 在这里取一次快照，供下方错误构造区分（issue #102 附带发现 1）。
			// 以实际参与本轮选号的 pickRealm 判定模型级阻塞：若已发生跨域切换，不能
			// 再用源域的 6004 冷却掩盖目标域的选号失败或误报 model_unavailable。
			modelBlock = h.cfg.Pool.ModelBlockedForRealm(bareModel, pickRealm)
			break
		}
		st.uid = acct.UID
		// 同步昵称：请求流水行只写 uid8 时无法直观看是哪一号，昵称随本次选号带入日志行。
		st.nick = acct.Nickname
		// 实际服务域（可能与请求声明的域不同）+ 跨域回退标记：面板看板按真实域
		// 统计，回退命中单独计数。
		st.realm = acct.Realm()
		if acct.Realm() != realm {
			st.fallback = true
		}
		if switchAllowed && h.cfg.Upstream != nil && acct.Realm() != realm {
			// 跨域回退命中：按实际服务域取积分倍率，用量/账本记的是真实域口径，
			// 而不是请求前缀声明的域。
			modelRate = h.cfg.Upstream.ModelRate(acct.Realm(), bareModel)
		}
		tried[acct.UID] = true

		// 占用在途名额：Pick 已跳过满额账号，此处 CAS 兜底并发抢名额的竞态。
		if !h.cfg.Pool.Acquire(acct.UID) {
			// 若被抢的正是粘性号，立即解绑并回落普通轮换，避免下一轮仍撞同一个
			// 满载粘性号再浪费一次 PickByUID 往返（语义与 fail()/PickByUID-nil 的解绑一致）。
			if stickyUID != "" && acct.UID == stickyUID {
				unbindSticky()
			}
			if !rotateBackoff(i, r.Context()) {
				// 客户端已断连：换号重试无意义，终止轮转走末端错误透传。
				break
			}
			continue // 最后一个名额被并发抢走 → 换号
		}
		heldUID = acct.UID

		// token 临近过期 → 先 refresh（失败冷却换号）。
		// RT 已被判死的号跳过预刷新：明知会失败还每个请求撞一次刷新端点，只是给上游
		// 多一个异常信号；AT 真过期后自然走 401 求证 → 计数 → 判死。
		if acct.NeedsRefresh(h.cfg.RefreshSkew) && !h.cfg.Pool.RefreshTokenDead(acct.UID) {
			refreshOK := true
			if err := h.cfg.Upstream.RefreshToken(acct); err != nil {
				refreshOK = false
				lastErr = err
				var ue *upstream.Error
				isDead := errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead
				if isDead {
					// RT 判死但 AT 可能仍有效：不计数（见 handleRefreshSessionDead）。
					h.handleRefreshSessionDead(acct)
				} else {
					h.cfg.Pool.NoteError(acct.UID)
				}
				// RT 死了、但 AT 还没过期 → 继续用当前 AT 发这一发请求：这个号现在
				// 还能干活，换号只是浪费一次轮转（同类实测过 refresh 恒死、chat 全 200
				// 的账号）。AT 已过期或非 session-dead 失败才换号重试。
				if !isDead || !upstream.AccessUsableWithoutRefresh(acct) {
					fail(acct.UID)
					if !rotateBackoff(i, r.Context()) {
						break // ctx 取消：终止轮转（refresh 失败换号退避）
					}
					continue
				}
			}
			if refreshOK {
				if err := acct.SaveAtomic(); err != nil {
					// 刷新成功但落盘失败：下次启动会用旧 token，必须暴露
					log.Printf("ERR: [server] chat refresh acct=%s: save auth failed: %v", logfmt.Label(acct.UID, acct.Nickname), err)
				}
			}
		}

		// 客户端 IP 只进本地日志，绝不传给上游；上游请求头由 outbound.GuardTransport
		// 再剥一次反代头，形成双保险。
		attemptStarted := time.Now()
		rc, status, respBody, terr := h.cfg.Upstream.ChatStreamContextObject(r.Context(), acct, rawObj, rawMsgs, hasRawMsgs, chatMeta)
		// 分类信封一次成型：upstream 已在错误路径返回 *upstream.Error（Kind +
		// Retry-After 头解析）。传输层错误（非 *Error）走抖动换号分支；防御分支
		// （terr 为 nil 但 status>=400，如 ErrNone 兜底）回落本地 Classify，双保险。
		var uerr *upstream.Error
		if errors.As(terr, &uerr) {
			status = uerr.Status
		}
		// system→user 搬移重试（层 2）：只看「身份句被拒」这一类 11-128——结构性
		// 拒绝（首条不是 system、缺会话 id）搬了也没用，直接跳过。同账号、同请求内
		// 重发一次；不罚号、不退避、不占换号名额（inline 重发，MaxRotate=1 也能重试）。
		// 只做一次：adapt.sysConverted 置位后，再撞 11-128 走下方终止分支（层 4）。
		if r.Context().Err() == nil && hasRawMsgs {
			if moved, ok := adapt.TrySystemAsUserMessages(rawMsgs, status, respBody, uerr); ok {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				rawMsgs = moved
				hasRawMsgs = true
				log.Printf("INFO: [server] channel refused acct=%s model=%s -> systemAsUser retry (sys=%s)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, systemModeKeyShort(adapt.sysKey))
				attemptStarted = time.Now()
				rc, status, respBody, terr = h.cfg.Upstream.ChatStreamContextObject(r.Context(), acct, rawObj, rawMsgs, hasRawMsgs, chatMeta)
				uerr = nil
				if errors.As(terr, &uerr) {
					status = uerr.Status
				}
			}
		}
		if uerr == nil && terr != nil {
			// 上游超时 / 停滞：**不换号、不罚号**。
			//
			// 超时不是账号的问题：同一份请求换到别的号，撞上的是同一个慢上游，
			// 只会把客户端拖到 MaxRotate × header_timeout（部署值 600s 时最坏
			// 约半小时），期间还给一串健康号喂连败计数。此前全仓没有任何超时
			// 识别，超时和"网络抖动"共用同一条换号路径。
			//
			// 判定三态：net.Error.Timeout()（ResponseHeaderTimeout / Client.Timeout）、
			// 显式 deadline（DeadlineExceeded / os.ErrDeadlineExceeded）、以及
			// **客户端仍在但 ctx 被取消**——那只能是我们自己的空闲看门狗掐的流，
			// 也就是上游停滞。客户端主动断连时 r.Context() 已取消，走下面的断连分支。
			if isUpstreamTimeout(terr, r.Context().Err() != nil) {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				st.fail("timeout")
				h.noteEvent(channelstat.KindTimeout)
				lastErr = fmt.Errorf("%w: %v", errUpstreamTimeout, terr)
				log.Printf("WARN: [server] upstream timeout acct=%s: %v (rotation stopped, account not penalized)",
					logfmt.Label(acct.UID, acct.Nickname), terr)
				break
			}
			// 客户端已断连：上游调用被 ctx 取消，不是账号/上游的问题。只结束轮转，
			// 不罚号、不喂连败、不记失败归因（人已走，没有可服务的对象）。
			// 此前这里落到下面的「网络抖动」分支：5 次 Ctrl-C 就把健康号连败降权
			// 10 分钟，且归档记一条 transport_error。
			if r.Context().Err() != nil {
				clientGone = true
				st.outcome = reqlog.OutcomeInterrupted
				st.status = http.StatusOK
				break
			}
			// 网络层抖动：只换号，不喂熔断计数（传输层错误对连续失败连坐熔断过于严苛）。
			// 连败兜底（issue #114）：喂连败计数——连不上上游是「不知道原因的失败」，
			// 连败 N 次临时出池，单次/偶发不罚（NoteFailures 内部达阈才动作）。
			// 上游 client 已打 transport error 日志。
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（传输层错误换号退避）
			}
			continue
		}
		if status >= 400 {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = status
			var kind upstream.ErrKind
			if uerr != nil {
				kind = uerr.Kind
			} else {
				kind = upstream.Classify(status, string(respBody))
				uerr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
			}
			// 通道事件：每次失败尝试按上游分类记一次（11-128 / 限流 / 容量 / WAF /
			// 模型不可用…）。请求级错误（参数错、上下文超长、图片无效）不算通道劣化，
			// 由 noteKind 过滤掉——它们换任何账号都会一样失败，与通道无关。
			h.noteKind(kind)
			// 学习（层 3）：伪装后通道校验不再被拒（任何非 11-128 的结果都说明
			// 通道过了）→ 记住这段 system 原文。反向不学：伪装后仍是 11-128 说明
			// 指纹在 assistant/tool 历史里搬不走，记下来只会让后续请求白走伪装。
			adapt.RememberOnPass(kind)
			// 内容拦截误报（passthrough/append 模式首遇）：判定为 system 指纹误报，
			// 触发降级到次日 00:00 CST，换 Degraded 中性提示词同请求内重试（append
			// 降级重试同样退化为 replace——原文在场只会确定性再撞 400）。
			// 第二次仍被拦（用户内容本身触发审核）→ 回内容防火墙错误（见下分支）。
			// 内容问题非账号问题：applyErrorPolicy 不罚账号（见 ErrContentBlocked 分支）。
			if outMsgs, ok := adapt.TryDegradedMessages(rawMsgs, hasRawMsgs, kind); ok {
				rawMsgs = outMsgs
				hasRawMsgs = true
				// 记下本次内容拦截：若循环耗尽（MaxRotate=1 或抢不到号），末端要回
				// 400 content_blocked，而不是把确定的内容拦截报成 503 无号可用。
				lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
				delete(tried, acct.UID) // 单账号池也能拿到重试机会（降级重试占一次名额）
				releaseHeld()
				log.Printf("content-blocked (likely fingerprint false positive) -> degraded prompt retry")
				continue
			}
			if kind == upstream.ErrContentBlocked {
				// 内容命中网关内容防火墙：立即回客户端，**不轮转**——换任何账号都会撞同一
				// 审核，轮转纯属浪费时间。不罚账号（ErrContentBlocked 分支无冷却/熔断/NoteError）。
				// error-passthrough：message 装上游 body 原文（code/msg/requestId 原样），
				// 不再改写成网关固定文案——客户端必须看到真实错误才能排查。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					// 空 body 兜底：无上游原文可透传，保留可读分类文案（不编造原文）。
					msg = "content blocked by upstream content firewall"
				}
				writeOpenAIErrorHint(w, r, http.StatusBadRequest, "content_blocked", msg,
					h.hintOf(upstream.ErrContentBlocked, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrContentBlocked.String())
				return
			}
			// 11115「prompt is too long」：立即透传上游原文回客户端，**不罚号不轮转**
			// ——上下文超限是请求的问题（同一 body 换任何号都超限，白扔健康号配额；
			// 与 WAF IP fail-fast 同哲学：确定与账号无关的错误直接终止轮转）。
			// applyErrorPolicy ErrPromptTooLong 分支零动作，fail 只释放租约。
			// message 装上游 body 原文（含真实 token 数与上限值——上游原文是最有价值
			// 的错误信息，客户端必须看到，禁止固定词覆盖）。
			if kind == upstream.ErrPromptTooLong {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				writeOpenAIErrorHint(w, r, http.StatusBadRequest, "prompt_too_long", promptTooLongMessage(string(respBody)),
					h.hintOf(upstream.ErrPromptTooLong, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrPromptTooLong.String())
				return
			}
			// 图片格式/数据无效：立即透传上游原文回客户端，不罚号不轮转。
			// 同一 body 换账号仍是同样的解析结果，轮转只会放大无效请求。
			if kind == upstream.ErrImageInvalid {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "image request was rejected by upstream"
				}
				writeOpenAIErrorHint(w, r, http.StatusBadRequest, "image_invalid", msg,
					h.hintOf(upstream.ErrImageInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrImageInvalid.String())
				return
			}
			// 请求体解析失败（11101）：与 11115 / 图片无效同一哲学——同一 body 换任何
			// 账号都是同样的解析结果，轮转只会放大无效请求（每号一次上游调用 +
			// rotateBackoff 占用在途名额）。更要紧的是：继续轮转后末端会落到
			// 「其余保持 503」，把确定失败的请求伪装成"账号不可用、稍后再试"，
			// 客户端于是对必然失败的请求无限重试。立即透传上游原文回 400。
			if kind == upstream.ErrBadParams {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "chat request body was rejected by upstream"
				}
				writeOpenAIErrorHint(w, r, http.StatusBadRequest, "bad_params", msg,
					h.hintOf(upstream.ErrBadParams, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrBadParams.String())
				return
			}
			// 14003「Model busy」模型级拥塞：**不罚号不轮转**，立即回 429 + Retry-After。
			// 与 6021 同哲学、不同语义：6021 是渠道队列满载（503 语义），14003 是
			// 「这个模型忙，换模型或稍后再试」——属于限流，客户端应读 Retry-After 重试。
			// 为什么不能按账号级软限流处置：换号对模型级拥塞完全无效（2026-11-03 实案
			// 139 次换号重试 100% 复现同一 429），而逐号冷却 soft_rate=600s 会在 11 分钟
			// 内关停 7/7 账号、把窗口可用率打到 21%；上游自述只需等 30 秒。
			if kind == upstream.ErrModelBusy {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "upstream model is busy (14003); switch models or retry after the indicated delay"
				}
				w.Header().Set("Retry-After", strconv.Itoa(int(modelBusyRetryAfter(uerr)/time.Second)))
				writeOpenAIErrorHint(w, r, http.StatusTooManyRequests, "model_busy", msg,
					h.hintOf(upstream.ErrModelBusy, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusTooManyRequests
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrModelBusy.String())
				return
			}
			// 6021「queue.full.title」渠道级容量满载：**不罚号不轮转**，立即透传
			// 上游原文回客户端（503 + upstream_busy）。上游集群排队打满时换任何
			// 账号都撞同一堵墙——按限流处置会逐号软冷却，实测 2 秒绞杀整池健康号
			// （2026-10-15 实案），且换号白撞把无效请求放大 MaxRotate 倍。客户端
			// 按 SDK 退避重试即可；等待窗口过去渠道恢复即成功。
			if kind == upstream.ErrUpstreamBusy {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "upstream capacity is full (queue.full); retry after a short wait"
				}
				writeOpenAIErrorHint(w, r, http.StatusServiceUnavailable, "upstream_busy", msg,
					h.hintOf(upstream.ErrUpstreamBusy, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeHTTPError
				st.fail(upstream.ErrUpstreamBusy.String())
				return
			}
			// 11-128 通道校验/系统指纹拒绝（层 4）：已在上面尝试过一次 system→user
			// 伪装（若有可转换内容）。仍被拒说明指纹不在 system 里可搬走的位置，
			// 换号必然同样失败 → 立即终止轮转，只试一次、不循环，末端 400 透传原文。
			if kind == upstream.ErrChannelRefused {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
				break
			}
			// lastErr 携带完整 body（uerr.Msg 在 upstream 侧截断 200 字符，透传语义
			// 要求原文全量）+ Kind/RetryAfter（末端映射与冷却时长共用）。
			lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
			h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
			fail(acct.UID)
			// WAF IP 级 fail-fast（优先于 rotateBackoff 退避——IP 级拦截时退避无意义）：
			// 该次 WAF 403 喂入 IP 级状态机，若激活（短窗多号命中，IP 被拦而非账号）
			// 则立即终止轮转——继续换号只会把请求放大 MaxRotate 倍打同一出口 IP，
			// 加重风控。账号级软冷却已在上方 applyErrorPolicy 照常记账。
			if kind == upstream.ErrWafBlock && h.wafIP.noteWaf(acct.UID) {
				break
			}
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（分类错误换号退避）
			}
			continue
		}
		// 学习（层 3，成功路径）：伪装后这一跳真的成功了 → 同样记住这段 system。
		// 已学习的键在这里刷新 TTL（滑窗：还在用的提示词不因过期被重新撞一次 400）。
		adapt.RememberOnPass(upstream.ErrNone)
		// 成功判定与粘性绑定一律**延后到这一跳真正成功之后**（见下方流式/非流式分支）：
		// 上游「200 已开流 + 一帧 error」是真实形态（6004 限流、内容拦截、审核），
		// 此前在读第一帧之前就 NoteSuccess + 清 11102 负缓存 + 绑粘性 → 被限流的号
		// 记成健康、粘性把会话钉死在它身上，后续每一轮都打同一个限流号。
		if peek.Stream {
			// 流式透传不会再重试或读取原始请求体：立刻解除对 20–64 MiB 入站缓冲的引用，
			// 让 GC 在长流输出期间及时回收，避免并发长流把大量旧请求体钉死在堆上。
			body = nil
			rawObj = nil
			rawMsgs = nil
			// 流式：透传结束后立即关闭上游 body，避免 defer 在轮转场景下堆积 fd。
			st.status = http.StatusOK
			stats := newChatStatsReaderSince(rc, st.start)
			// gateway_hint（SSE）：成功状态 200 已开流，中途 error 帧透传时附加
			// hint 字段（hintFn 惰性求值——正常流零开销，只有真撞到 error 帧才
			// 组装请求上下文做判定）。
			// errFrame：上游 error 帧原文（观察者旁路采集），用于流尾的账号处置。
			var errFrame string
			// 标记修复：上游在没有 tools 的请求里会把工具调用吐成原生标记文本，
			// 这里在透传前还原成 delta.tool_calls（见 upstream/dsml.go）。
			// 第二个参数为 true = 名单为空时启用弱判定——tools 声明在链路上丢失是
			// 实测最常见的泄漏成因，只做严格判定等于对主场景不设防。
			repair := upstream.NewMarkupRepair(declaredTools, true)
			sErr := upstream.StreamHint(w, stats, upstream.FrameHintFunc(func() upstream.HintContext {
				return h.hintContext(bareModel, reqHasImage)
			}), upstream.WithErrorFrameObserver(func(payload string) { errFrame = payload }),
				upstream.WithMarkupRepair(repair))
			switch {
			case upstream.IsEmptyStreamError(sErr):
				// 上游 200 但空流（0 有效帧）：StreamHint 已写 error 帧 + [DONE]
				// 兜底（HTTP 头已发出只能 200），但这是上游缺陷不是成功——日志/
				// 状态收敛到 502 观测，与非流式 Aggregate 空流→502 upstream_parse
				// 同语义（此前 `_ =` 吞错把失败流记成 200，运维看到假成功）。
				// 只认 IsEmptyStreamError：客户端断连的写失败不误标（人已走，
				// 502 观测没有意义）。
				st.status = http.StatusBadGateway
				st.outcome = reqlog.OutcomeStreamError
				st.fail("empty_stream")
				h.noteEvent(channelstat.KindEmptyStream)
				log.Printf("WARN: [server] stream acct=%s model=%s: empty upstream stream (200+0 frames)", logfmt.Label(acct.UID, acct.Nickname), bareModel)
			case errFrame != "":
				// 上游以 error 帧报错（6004 限流 / 内容拦截 / 审核）：按帧内容分类并
				// 处置账号——**不记成功、不清 11102 负缓存、不绑粘性**。此前这些动作
				// 在流开始前就做了，于是一个正在限流的号被当成健康号，粘性还会把
				// 整个会话钉在它身上，后续每轮都失败。
				kind := upstream.FrameKind(errFrame)
				h.applyErrorPolicy(acct.UID, kind, errFrame, bareModel, nil)
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeStreamError
				errKind := kind.String()
				if kind == upstream.ErrNone {
					// 判不出分类的 error 帧：归档归 stream_error，不要制造 "none" 分类
					// （事件表里没有对应标签，读起来像 bug）。
					errKind = "stream_error"
				}
				st.fail(errKind)
				// 通道事件：流内 11-128 / 限流 / 内容拦截同样计入——这类拒绝发生在
				// 已经 200 之后，归档里是 stream_error，看板不数就永远看不见。
				h.noteKind(kind)
				h.noteEvent(channelstat.KindStreamError)
				log.Printf("WARN: [server] stream acct=%s model=%s: upstream error frame kind=%s payload=%s",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, kind, logfmt.Truncate(errFrame, 200))
			case sErr != nil:
				if upstream.IsUpstreamReadError(sErr) {
					// 读上游失败（不是客户端断连）：客户端拿到的是失败流，账本
					// 也必须记失败——否则面板显示成功、账号还绑了粘性。
					st.status = http.StatusBadGateway
					st.outcome = reqlog.OutcomeStreamError
					st.fail("stream_read_error")
					h.noteEvent(channelstat.KindStreamReadError)
					log.Printf("WARN: [server] stream acct=%s model=%s: upstream read error: %v",
						logfmt.Label(acct.UID, acct.Nickname), bareModel, sErr)
					break
				}
				// 客户端写失败（断连）：上游帧无恙，账号健康——账号侧照常记成功
				// （与 default 同语义），请求日志归为 Interrupted（人已走，未完成）。
				// 清掉前一轮失败分类：否则归档会同时记 Interrupted 和一条旧 err_kind。
				st.outcome = reqlog.OutcomeInterrupted
				st.succeed()
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if h.cfg.ModelAvail != nil {
					h.cfg.ModelAvail.ObserveSuccess(acct.Realm(), bareModel, time.Now())
				}
				if sessKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(sessKey, acct.UID)
				}
			default:
				// 真成功：这一跳读完且上游没有报错，才记成功并让粘性跟上。
				st.outcome = reqlog.OutcomeSuccess
				st.succeed()
				h.cfg.Pool.NoteSuccess(acct.UID)
				// 11102 负缓存清命：该账号该模型实测成功，立即解除避让（不必等 TTL 到期）。
				// BlockModelClear 按 "11102" reason 前缀识别，只清 11102 条目、不碰 6004 独立冷却。
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if h.cfg.ModelAvail != nil {
					h.cfg.ModelAvail.ObserveSuccess(acct.Realm(), bareModel, time.Now())
				}
				// 粘性跟随最终成功号：本轮成功的账号成为该会话的粘性绑定（覆盖旧绑定）。
				// 若 sticky 号失败、轮换到别的号成功，这里把会话重绑到新号，多轮对话下一跳不再随机抽。
				if sessKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(sessKey, acct.UID)
				}
			}
			credit, hasCredit := stats.Credit()
			if hit, miss, ok := stats.CacheTokens(); ok {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
			recordAttempt(acct.UID, stats.Usage(), credit, hasCredit, attemptStarted, stats.TTFB())
			st.route = stats.Route()
			// WARN 信号放 recordAttempt 之后：st.promptTokens 此时才是本次的观测值。
			if st.hasCache {
				if cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss) {
					h.noteEvent(channelstat.KindCacheMiss)
				}
			}
			if n := repair.Converted(); n > 0 {
				// 修复命中：上游本来会把工具调用吐成正文标记，这里已还原成 tool_calls。
				// 打一行便于运维确认「这次不再空转」以及统计发生率。
				log.Printf("INFO: [server] stream acct=%s model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, n, len(declaredTools))
			} else if m := repair.Seen(); m > 0 {
				// 识别到标记却没还原：说明判定没过（工具名不合规 / 块内夹带正文 /
				// 参数畸形）。单独记一行，排障时能一眼区分「没识别到」与「识别到但拒绝」。
				log.Printf("WARN: [server] stream acct=%s model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, m, len(declaredTools))
			}
			st.ttfb = stats.TTFB()
			// usage 缺失时保留 chatStat.toks 的 -1 哨兵（观测缺失 → 显示 "-"），
			// 不写入零值——否则「没观测到 usage」被伪造成「测得 0 token」，
			// 与非流式走 completionTokens 返回 -1 的口径不一致。
			if toks, hasUsage := stats.Tokens(); hasUsage {
				st.toks = toks
			}
			// 成本账本：末帧 usage 带 credit 与 token 总数时记录实测单价，
			// 供下次选号把免费/便宜的号排在前面。
			if hasCredit {
				st.credit = credit
				st.hasCredit = true
				if total, tok := stats.TotalTokens(); tok && total > 0 {
					h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
				}
			}
			rc.Close()
			return
		}
		resp, route, err := upstream.AggregateWithMeta(rc)
		rc.Close()
		if err != nil {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			var ue *upstream.Error
			if errors.As(err, &ue) {
				// 上游 200 + error 帧（Aggregate 已识别并上抛）：按分类处置账号。
				// 可重试类（6004/账号故障/5xx/硬额度）继续换号；请求级错误立即回。
				// 通道事件与流式路径同口径：同样的 11-128/限流/内容拦截，流式会计、
				// 非流式也必须计（否则同一类劣化在两种 wire 形态下统计不一致）。
				h.noteKind(ue.Kind)
				h.applyErrorPolicy(acct.UID, ue.Kind, upstreamBody(ue), bareModel, ue)
				fail(acct.UID)
				if terminalUpstreamError(ue.Kind) {
					status, code := upstreamErrorStatus(ue.Kind)
					hint := h.hintOf(ue.Kind, upstreamBody(ue), bareModel, reqHasImage, ue)
					if ue.Kind == upstream.ErrModelBusy {
						writeOpenAIErrorHintRetry(w, r, status, code, ue.Msg, hint, modelBusyRetryAfter(ue))
					} else {
						writeOpenAIErrorHint(w, r, status, code, ue.Msg, hint)
					}
					st.status = status
					st.outcome = reqlog.OutcomeHTTPError
					st.fail(ue.Kind.String())
					return
				}
				lastErr = &upstream.Error{Kind: ue.Kind, Status: http.StatusOK, Msg: ue.Msg, Raw: ue.Raw, RetryAfter: ue.RetryAfter}
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 上游流解析失败：客户端还没看到任何输出，回 502 并告知原因。
			writeOpenAIError(w, r, http.StatusBadGateway, "upstream_parse", err.Error())
			st.status = http.StatusBadGateway
			st.outcome = reqlog.OutcomeHTTPError
			st.fail("upstream_parse")
			return
		}
		// 标记修复（非流式）：把正文里的原生工具调用标记还原成 message.tool_calls。
		// 只在「没有结构化 tool_calls」且「finish_reason 为 stop」时生效（见 dsml.go）；
		// 名单为空时走弱判定（tools 声明在中转环节丢失是常态）。
		mrepair := upstream.RepairAggregatedResponse(resp, declaredTools, true)
		if n := mrepair.Converted(); n > 0 {
			log.Printf("INFO: [server] non-stream model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
				bareModel, n, len(declaredTools))
		} else if m := mrepair.Seen(); m > 0 {
			log.Printf("WARN: [server] non-stream model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
				bareModel, m, len(declaredTools))
		}
		credit, total, hasCredit := usageCreditTotal(resp)
		if usage, ok := resp["usage"].(map[string]any); ok {
			if hit, miss, okC := cacheTokensFromUsage(usage); okC {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
		}
		recordAttempt(acct.UID, usageDeltaFromResponse(resp), credit, hasCredit, attemptStarted, 0)
		st.route = route
		if st.hasCache {
			if cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss) {
				h.noteEvent(channelstat.KindCacheMiss)
			}
		}
		writeJSON(w, http.StatusOK, resp)
		st.status = http.StatusOK
		st.outcome = reqlog.OutcomeSuccess
		st.succeed()
		st.toks = completionTokens(resp)
		// 非流式同理：聚合成功（无 error 帧、非空流）才算这一跳成功，事后才记成功/绑粘性。
		h.cfg.Pool.NoteSuccess(acct.UID)
		h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
		if h.cfg.ModelAvail != nil {
			h.cfg.ModelAvail.ObserveSuccess(acct.Realm(), bareModel, time.Now())
		}
		if sessKey != "" && h.cfg.Session != nil {
			h.cfg.Session.Bind(sessKey, acct.UID)
		}
		// 成本账本（非流式）：从聚合响应的 usage 取 credit 与 token 总数。
		if hasCredit {
			st.credit = credit
			st.hasCredit = true
			h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
		}
		return
	}
	// 客户端中途断连：上游调用被 ctx 取消，不是账号/上游问题。没有可服务的对象，
	// 不写响应、不记失败归因（trace 已记 Interrupted，见传输层断连分支）。
	if clientGone {
		return
	}
	// 末端错误透传（error-passthrough）：上游返回的错误原样透传，不再规范化成固定文案。
	// 上游返回（*upstream.Error）→ error.message 装**上游 body 原文**（code/msg/
	// requestId 原样保留）。HTTP 状态码按 OpenAI 兼容口径映射类别：ErrSoftRate → 429
	// （限流语义、客户端应等待重试），其余保持 503。本地调度类错误（无可用账号/
	// 传输层抖动/非上游返回的 lastErr）→ 保留自有文案 no_healthy_account（本地错误
	// 没有上游原文可透传，不编造）。
	status := http.StatusServiceUnavailable
	code := "no_healthy_account"
	msg := "all accounts are temporarily unavailable, please retry later"
	var retryAfter time.Duration
	var ue *upstream.Error
	// 上游超时：轮转已在传输层分支止损（见 isUpstreamTimeout），这里给一条**能区分**
	// 的文案，别混进"没有可用账号"——两者的排查方向完全不同。
	if errors.Is(lastErr, errUpstreamTimeout) {
		status = http.StatusGatewayTimeout
		code = "upstream_timeout"
		msg = "upstream timed out: rotation stopped (another account would hit the same slow upstream), please retry later"
	} else if lastErr != nil && !errors.As(lastErr, &ue) {
		// 非上游业务信封：连接失败/解析前的传输层错误。
		status = http.StatusBadGateway
		code = "upstream_unavailable"
		msg = "upstream is unreachable; check the gateway network/proxy configuration and retry later"
	}
	// gateway_hint（末端透传）：上游错误按 Kind + 原文 + 请求形态判定；本地调度类
	// 错误（无上游原文）固定 no_healthy_account hint。
	hint := upstream.NoHealthyAccountHint()
	// upstreamMsgPassed 记录 error.message 是否已被上游原文占据：模型级阻塞分支
	// 据此决定要不要覆盖 msg（上游原文优先，含 requestId）。
	upstreamMsgPassed := false
	if errors.As(lastErr, &ue) {
		hint = h.hintOf(ue.Kind, upstreamBody(ue), bareModel, reqHasImage, ue)
		// system→user 伪装已尝试仍被拒：指纹在 assistant/tool 历史里搬不走，
		// 给可操作指向（不改写上游原文 message，只并列补充 gateway_hint）。
		if ue.Kind == upstream.ErrChannelRefused && adapt.SysConverted() {
			hint += "; the system prompt was moved into a user message but the request was still rejected — the fingerprint is likely in assistant/tool history; trim those messages or keep fingerprint sanitizing enabled"
		}
		switch ue.Kind {
		case upstream.ErrHardCredit, upstream.ErrSessionDead, upstream.ErrAccountFault:
			status = http.StatusBadGateway
			code = "upstream_credentials_exhausted"
			msg = "upstream account pool has no usable credentials; relogin or add credits before retrying"
		case upstream.ErrNotFound:
			status = http.StatusBadGateway
			code = "upstream_not_found"
			msg = "upstream endpoint returned 404; check the configured upstream base URL"
		case upstream.ErrServer:
			status = http.StatusBadGateway
			code = "upstream_server_error"
			msg = "upstream returned a server error; retry after a short wait"
		case upstream.ErrClient:
			if ue.Status == http.StatusBadRequest || ue.Status == http.StatusUnprocessableEntity {
				status = http.StatusBadRequest
				code = "upstream_request_rejected"
			} else if ue.Status == http.StatusUnauthorized || ue.Status == http.StatusForbidden {
				status = http.StatusBadGateway
				code = "upstream_credentials_exhausted"
			} else if ue.Status == http.StatusNotFound {
				status = http.StatusBadGateway
				code = "upstream_not_found"
			} else {
				status = http.StatusBadGateway
				code = "upstream_error"
			}
		case upstream.ErrContentBlocked:
			// 降级重试已排队但循环耗尽（MaxRotate=1 / 抢不到号）：这是确定的
			// 内容拦截，换号无意义，回 400 而不是 503「无号可用」。
			status = http.StatusBadRequest
			code = "content_blocked"
		case upstream.ErrSoftRate:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			msg = "rate limited: all accounts are cooling down, please wait a moment and try again"
			if ue.RetryAfter > 0 {
				retryAfter = ue.RetryAfter
			}
		case upstream.ErrWafBlock:
			status = http.StatusServiceUnavailable
			if h.wafIP.active() {
				// IP 级拦截措辞（fail-fast 终止路径）：网关出口 IP 被 WAF 拦截、
				// 轮转已止损、窗口过后自动解除。客户端提前重试无意义（换号不换 IP）；
				// 有上游原文时原文优先（下方统一）。
				code = "waf_ip_blocked"
				msg = "waf ip-level block: upstream firewall is blocking the gateway IP, rotation stopped; retry after the block window expires"
			} else {
				code = "upstream_waf_blocked"
				msg = "upstream WAF rejected the request; the account pool is cooling down"
			}
			if ue.RetryAfter > 0 {
				retryAfter = ue.RetryAfter
			}
		case upstream.ErrUpstreamBusy:
			// 6021 queue.full 渠道级容量满载（防御路径：正常已在轮转循环内
			// fail-fast 拦截）。503 + 可重试语义——上游原文（下方统一透传）
			// 含 requestId，客户端按 SDK 退避重试即可。
			code = "upstream_busy"
			msg = "upstream capacity is full (queue.full); retry after a short wait"
		case upstream.ErrModelBusy:
			// 14003 模型级拥塞（防御路径：正常已在轮转循环内 fail-fast 拦截）。
			// 429 + 可重试语义：客户端读 Retry-After 后重试，或直接换模型。
			// 上游原文（下方统一透传）含 requestId 与 retry_policy，优先保留。
			status = http.StatusTooManyRequests
			code = "model_busy"
			msg = "upstream model is busy (14003); switch models or retry after the indicated delay"
			retryAfter = modelBusyRetryAfter(ue)
		case upstream.ErrUpstreamInfra:
			// 502001 上游内部鉴权失败：502 Bad Gateway + 可重试语义。不罚号、不熔断，
			// 由客户端按 SDK 退避重试（上游恢复即自愈）。
			status = http.StatusBadGateway
			code = "upstream_infra_error"
			msg = "upstream infrastructure error (502001); retry after a short wait"
		case upstream.ErrModelBlocked:
			// 11102「该后端无此模型」：上游原文（下方统一透传）已经写清了原因，但
			// code 此前停在默认的 no_healthy_account —— 那是"服务端过载"的语义，
			// 客户端据此会不断重试（#81 里就是 503 → 客户端自动重试 5 次），而真正
			// 该做的是换个模型。用 400 + 明确的 code 把不可重试的性质讲清楚。
			code = "model_unavailable"
			status = http.StatusBadRequest
		case upstream.ErrChannelRefused:
			// 11128 通道校验失败：全池轮转后仍被拒说明是请求形状/通道指纹问题，
			// 用 400 + channel_refused 明确透传，避免伪装成 503 no_healthy_account。
			code = "channel_refused"
			status = http.StatusBadRequest
		}
		if s := strings.TrimSpace(ue.Msg); s != "" {
			// 上游原文优先：透传 code/msg/requestId，不拼接本地前缀。
			msg = s
			upstreamMsgPassed = true
		}
	}
	// 模型级阻塞覆盖上面的通用文案（放在最后 = 优先级最高）。
	//
	// 6004/6000 是模型级限流：全池都锁住时仍是**可重试**语义，返回 429；
	// 11102/11158 才是确定性模型不可用，返回 400。把两者都压成 400 会让客户端
	// 把“等一会儿可能恢复”误读成“请求参数错了”。
	// MaxRotate 很小（例如 1）时，最后一次上游 6004/11102 之后没有下一轮
	// 选号机会，不能只靠 acct==nil 分支填充 modelBlock；这里按最终域补一次
	// 快照，保证“全池模型不可用”的语义仍能覆盖最后一跳。仅在最后一跳属于
	// 模型级分类或根本没有上游错误时补判，避免用模型冷却掩盖真实的 5xx/传输故障。
	finalModelError := lastErr == nil
	var finalUE *upstream.Error
	if errors.As(lastErr, &finalUE) {
		finalModelError = finalUE.Kind == upstream.ErrSoftRate || finalUE.Kind == upstream.ErrModelBlocked
	}
	if !modelBlock.Blocked && bareModel != "" && finalModelError {
		modelBlock = h.cfg.Pool.ModelBlockedForRealm(bareModel, pickRealm)
	}
	if modelBlock.Blocked {
		hint = fmt.Sprintf("model_blocked: %d account(s) cooling down this model", modelBlock.Count)
		// mixed 状态下 Until 可能来自不可用的 11102/11158 条目；对可重试的
		// 429 只展示限流条目的最早解锁时间，避免 hint 与 Retry-After 矛盾。
		hintUntil := modelBlock.Until
		if modelBlock.Kind == pool.ModelBlockMixed {
			hintUntil = modelBlock.RateLimitUntil
		}
		if !hintUntil.IsZero() {
			hint += "; earliest unblock at " + hintUntil.Format(time.RFC3339)
		}
		if s := strings.TrimSpace(modelBlock.Reason); s != "" {
			hint += "; upstream: " + s
		}
		switch modelBlock.Kind {
		case pool.ModelBlockRateLimit, pool.ModelBlockMixed:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			if !upstreamMsgPassed {
				msg = "model is rate-limited on every account in this realm; retry after the earliest unblock or switch models"
			}
			// 混合阻塞时 Until 可能来自不可用的 11102/11158 条目；
			// 只有 6004/6000 的限流解锁时间才适合作为 Retry-After。
			retryUntil := modelBlock.RateLimitUntil
			if retryUntil.IsZero() && modelBlock.Kind == pool.ModelBlockRateLimit {
				retryUntil = modelBlock.Until
			}
			if !retryUntil.IsZero() {
				retryAfter = time.Until(retryUntil)
			}
		case pool.ModelBlockUnavailable:
			status = http.StatusBadRequest
			code = "model_unavailable"
			if !upstreamMsgPassed {
				msg = "model is unavailable on every account; switch to another model"
			}
		default:
			status = http.StatusServiceUnavailable
			code = "no_healthy_account"
			if !upstreamMsgPassed {
				msg = "model is temporarily unavailable and no healthy account can serve it"
			}
		}
	}
	// 归一化失败分类（面板「反代劣化」看板按它分桶）：末端透传给客户端的那一类
	// 才是归因——上游分类优先，其次本地合成类（超时 / 传输层 / 无号）。
	switch {
	case errors.As(lastErr, &ue):
		st.fail(ue.Kind.String())
	case errors.Is(lastErr, errUpstreamTimeout):
		st.fail("timeout")
	case modelBlock.Blocked && (modelBlock.Kind == pool.ModelBlockRateLimit || modelBlock.Kind == pool.ModelBlockMixed):
		st.fail(upstream.ErrSoftRate.String())
	case modelBlock.Blocked && modelBlock.Kind == pool.ModelBlockUnavailable:
		st.fail(upstream.ErrModelBlocked.String())
	case modelBlock.Blocked:
		st.fail("no_healthy_account")
	case lastErr != nil:
		// 传输层错误（连不上上游，没有分类信封）：与「号全挂了」区分开。
		st.fail("transport_error")
	default:
		// 一个号都没选到（账号级冷却/在途占满/积分保底），且没有任何上游错误。
		st.fail("no_healthy_account")
	}
	if retryAfter > 0 {
		writeOpenAIErrorHintRetry(w, r, status, code, msg, hint, retryAfter)
	} else {
		writeOpenAIErrorHint(w, r, status, code, msg, hint)
	}
	st.status = status
	st.outcome = reqlog.OutcomeHTTPError
}

// tokensPerSecond 计算吐字速率（token/s），返回 (速率, 是否有意义)。
//
// 分母用「生成耗时」= 端到端耗时 - 首 token 等待（TTFB），不是端到端耗时。
//
// 为什么要减：不减的话，首 token 等待越长、报告速率被压得越低。同一模型换个
// 上游或网络，TTFB 从 0.3s 涨到 2s，速率能凭空掉一半——读起来像"模型变慢了"，
// 其实只是排队久了。issue #34 报的正是这个，维护者也确认「速率计算时并没有减去
// 首token到达时间」。
//
// ttfb<=0 表示没有观测：非流式回复天然没有「首个 data 帧」（日志里那一列记的是
// "-"）。此时不猜、不扣——凭空假定一个 TTFB 会把分母推向零、把速率抬成虚高，
// 比不扣更糟。只有真测到才扣。
//
// 同理，ttfb 不小于总耗时时（时钟粒度、或 TTFB 落在计时终点之后）退回端到端耗时，
// 避免零/负分母。token 数为负哨兵值（-1 = 观测缺失）时返回 false。
//
// 扣除后不足 minGenWindow 也退回端到端（issue #127）：ttfb 量的是「首个 SSE 帧
// 到达」，当上游把整个响应攒到最后一次性下发（假流式/中间层攒批刷新——首帧与
// 末帧几乎同时到）时，total−ttfb 只剩几毫秒，拿它当分母会把几百 token 除成
// 上万 tok/s 的幻数。这种形态下「生成时长」根本不可测，诚实的分母只有端到端。
//
// 用量账本（handler）与控制台流水行（logging.go）都走这一个函数：两处各算一遍时
// 口径漂移过一次（流水行漏扣 TTFB、与面板数字对不上），共用是防再次分叉的唯一办法。
func tokensPerSecond(completionTokens int64, total, ttfb time.Duration) (float64, bool) {
	return tokrate.TokensPerSecond(completionTokens, total, ttfb)
}

// promptTooLongMessage 11115 透传 message：上游 body 原文（含真实 token 数/
// 上限值/requestId，客户端自行排查）；空 body 兜底为可读分类短文案（不编造原文）。
func promptTooLongMessage(body string) string {
	if strings.TrimSpace(body) == "" {
		return "prompt is too long"
	}
	return body
}

// usageCreditTotal 从聚合响应取 usage.credit 与 total_tokens（成本台账非流式入口）。
// 任一字段缺失/非法 → ok=false（不记录）。
func usageCreditTotal(resp map[string]any) (credit float64, total int, ok bool) {
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return 0, 0, false
	}
	c, _ := usage["credit"].(float64)
	t, _ := usage["total_tokens"].(float64)
	if t <= 0 {
		return 0, 0, false
	}
	return c, int(t), true
}

// rotateBackoff 轮转间指数退避 + 抖动（WAF 403 修复 P0-2）：第 i 次轮转失败
// （continue 换号前）等待 backoffAfter(i)（500ms·2^i 封顶 8s，±25% 抖动），
// ctx 取消（客户端断连/优雅停机）返回 false——调用方立即终止轮转（客户端已走，
// 换号重试无意义）。退避是「换号前歇一下」让上游频控窗口滑过；正常单号请求
// （首次成功）不经过本函数，零开销。
func rotateBackoff(i int, ctx context.Context) bool {
	d := backoffAfter(i)
	if d <= 0 {
		return ctx.Err() == nil
	}
	if !sleepCtx(ctx, d) {
		log.Printf("WARN: [server] rotate backoff aborted: ctx cancelled")
		return false
	}
	return true
}

// errUpstreamTimeout 上游超时的哨兵：末端出口据此给出与「没号可用」可区分的文案。
var errUpstreamTimeout = errors.New("upstream timeout")

// isUpstreamTimeout 判断这一跳的失败是否属于「上游超时 / 停滞」。超时不是账号的
// 问题，换号注定白换（同一份请求撞同一个慢上游），必须止损：不轮转、不罚号。
// 三态判定见传输层错误分支的注释。
func isUpstreamTimeout(err error, clientGone bool) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	return !clientGone && errors.Is(err, context.Canceled)
}

// penalizeSessionDead 处置一次「会话失效」信号（chat 401 路径）。
//
// 为什么不能直接 Disable（issue #215 现场）：上游 401 有两种成因——会话真被注销，
// 或网关/边缘的瞬时拦截——两者响应体一模一样。直接按次数的旧实现把十个号里的七个
// 踢出池，睡一觉又自己好了。判据只能是拿 refresh 端点问一次（见
// upstream.VerifySession 的三态）。
//
// 三态处置：
//   - 活：清连续计数 + 30s 短冷却（本次被拦，重试大概率还撞）；
//   - 死：交给 NoteSessionDead 计数（连续 3 次才禁用）——不在这里直接杀号；
//   - 无判词：不计数也不放行，60s 短冷却（不知道死没死，不能当判词用）。
//
// status 只认 401：12153 混在其他状态码里（极少）时保留旧行为，不发求证。
func (h *Handler) penalizeSessionDead(uid string, a *auth.Auth, status int) {
	if h.verifyOn401() && status == http.StatusUnauthorized && a != nil && h.cfg.Upstream != nil {
		switch h.cfg.Upstream.VerifySession(a) {
		case upstream.SessionAlive:
			h.cfg.Pool.ClearSessionDead(uid)
			h.cfg.Pool.Cooldown(uid, pool.CoolSoft, verifyAliveCooldown, "401 transient (session verified alive)")
			return
		case upstream.SessionDead:
			// 上游应用层明确拒绝：落到下面统一计数（仍需连续 3 次）。
		default:
			h.cfg.Pool.Cooldown(uid, pool.CoolSoft, verifyInconclusiveCooldown, "401 unverified (refresh inconclusive)")
			return
		}
	}
	h.cfg.Pool.NoteSessionDead(uid)
}

// handleRefreshSessionDead 处置「请求前/搜索前刷新失败且分类为 session dead」。
//
// 与 chat 401 的区别：这里的 401 来自 refresh 端点，且 access token 可能仍然有效。
// 此时不该计数——RT 死了不等于账号不可用（同类实测过 refresh 恒回 12153、chat 全 200
// 的账号），连续三次保活就会把一个能干活的号禁掉。正确处置是记下凭证层事实
// （MarkRefreshTokenDead），让面板提醒趁 AT 没过期重登。
//
// 也不再发一次求证请求：refresh 刚刚就被应用层拒绝（ErrSessionDead 只由带业务信封的
// 12153 触发），再问一次既浪费又可能双花 RT。
func (h *Handler) handleRefreshSessionDead(a *auth.Auth) {
	if a == nil {
		return
	}
	// 凭证层事实：RT 已被上游判死（无论 AT 是否还有效，这条都成立）。
	h.cfg.Pool.MarkRefreshTokenDead(a.UID)
	if upstream.AccessUsableWithoutRefresh(a) {
		log.Printf("INFO: [server] %s refresh token 已失效但 access token 仍有效（至 %s），对话继续可用，建议尽快重登",
			logfmt.Label(a.UID, a.Nickname), time.Unix(a.ExpiresAtValue(), 0).Format("2006-01-02"))
		return
	}
	h.cfg.Pool.NoteSessionDead(a.UID)
}

// applyErrorPolicy 按错误分类对账号施加冷却/禁用/熔断策略（最终版状态机）。
// kind 是唯一权威分类（来自 upstream.Classify / ChatStreamContext 的 *Error 信封），
// 此处不再按原始 status 二次判断。仅在 chatCompletions 轮转循环内调用：内容拦截
// 会立即 400 返回，其余种类 continue 换号（continue 前由 rotateBackoff 退避）。
//
// 十条路径，各司其职：
//   - ErrHardCredit → CooldownUntilTomorrow4AM：即时硬冷却到次日 04:00（等签到恢复）。
//   - ErrSoftRate → 优先对齐上游重置墙钟（带「将在 … 重置」时 6004/6000 走模型级
//     豁免、其余走账号级，均不指数堆加）；无重置时间才走有界退避。冷却时长优先采信
//     Retry-After 头（uerr.RetryAfter，body 文案墙钟之外的头形态来源）。
//   - ErrWafBlock → 账号级软冷却：**不 Disable**——WAF 403 是 IP/指纹维频控信号，
//     罚过即走、到期自愈。时长优先 Retry-After 头；缺失按 wafCooldownBase(60s)
//     起 · softStreak 指数、封顶 soft_rate_max 的既有 CooldownSoftRate 有界退避。
//     基数经 jitterDur 抖动（防多账号同相位冷却到期再聚团）。
//   - ErrNotFound → Cooldown(CoolSoft, notFoundCooldown 固定 60s)：短冷却防雪崩。
//   - ErrSessionDead → 401 求证三态（penalizeSessionDead）：活=30s 短冷却、死=连续计数、
//     无判词=60s 短冷却；连续 3 次确证才禁用（需人工重登），不再一次就杀号。
//   - ErrContentBlocked → 不罚账号；passthrough 首遇触发降级重试，最终仍拦则回 400。
//   - ErrBadParams → 不罚账号，且与 ErrPromptTooLong/ErrImageInvalid 同待遇：
//     调用方在轮转循环内即刻 400 透传原文终止（换号必然同样失败）。
//   - ErrPromptTooLong → 11115：请求的问题不是账号的问题。零动作（不冷却/不熔断/
//     不 NoteError、不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrImageInvalid → 图片格式/数据无效：请求的问题不是账号的问题（同一 body
//     换任何号都会得到相同的解析错误）。零动作（不冷却/不熔断/不 NoteError、
//     不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrModelBlocked → BlockModelBackoff：(账号, 模型) 11102/11158 负缓存避让。
//   - ErrServer → NoteError：喂单一连续失败计数器 fails + 累计错误 errTotal，
//     达到 breakerThreshold 触发熔断（指数退避）。
//   - 其他（default：ErrClient/ErrNone）→ 只换号不罚（防雪崩），不喂熔断；ErrClient
//     额外喂连败计数（NoteFailures，issue #114）：未知 4xx 连败 N 次临时出池。
//
// body 仅在 ErrSoftRate/ErrAccountFault 分支用于解析重置时间/分野；model 为请求
// 携带的模型名。uerr 是 ChatStreamContext 返回的分类信封（可携带 RetryAfter）；
// 零值/防御路径下为 nil，冷却时长回落既有计算。
func (h *Handler) applyErrorPolicy(uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) {
	switch kind {
	case upstream.ErrHardCredit:
		// 402 + 余额关键词即积分耗尽：同步冷却到次日 04:00（签到任务 09/21 点恢复），
		// 不需要异步核查（冗余）。立即换号。
		h.cfg.Pool.CooldownUntilTomorrow4AM(uid, "余额不足")
	case upstream.ErrSoftRate:
		// 统一对齐上游重置时间：只要 body 带「将在 … 重置」，无论业务 code 是
		// 6004/6000 还是 11140 rate-limiting 等形态，都精确冷却到该墙钟、绝不指数堆加。
		//   - 模型级（6004/6000）→ CooldownSoftForModel：写 modelCooldowns[model]，切模型豁免。
		//   - 账号级（其余 code，或拿不到模型名）→ CooldownSoftRate：写账号级 until，
		//     不产生模型豁免。
		// model 为空（如搜索端点的错误路径）时不写模型台账：modelCooldowns[""] 会被
		// modelExempt 当成有效模型豁免、在面板留一行空模型，退账号级冷却更安全。
		modelRateLimited := model != "" && upstream.IsModelRateLimit(body)
		if resetAt, ok := upstream.ParseRateReset(body); ok {
			if modelRateLimited {
				h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), resetAt, model, upstream.ModelRateLimitReason(body))
				return
			}
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), resetAt, "429 rate limit")
			return
		}
		// body 无重置文案但带 Retry-After 头 → 冷却到该时刻（不做指数堆加）。
		// 头优先于「有界退避」，但低于 body 重置文案（文案是上游更权威的口径）。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), time.Now().Add(uerr.RetryAfter), "429 rate limit (retry-after)")
			if modelRateLimited {
				h.cfg.Pool.RecordModelRateLimitAudit(uid, model, upstream.ModelRateLimitReason(body)+" (reset unknown)")
			}
			return
		}
		// 无重置时间 → 账号级有界退避（soft_rate 基数起、softStreak 翻倍、封顶
		// soft_rate_max；已在冷却中的兜底探测不翻倍）。基数取 h.softCooldown()
		// （热改优先），管理面板改 soft_rate 后立即生效。
		h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), time.Time{}, "429 rate limit")
		if modelRateLimited {
			h.cfg.Pool.RecordModelRateLimitAudit(uid, model, upstream.ModelRateLimitReason(body)+" (reset unknown)")
		}
	case upstream.ErrWafBlock:
		// WAF 403（无业务信封拦截形态）。软冷却复用 CooldownSoftRate 家族：基数
		// wafCooldownBase（60s，抖动后落 [45s,75s]）、softStreak 指数升级、封顶
		// soft_rate_max、冷却中兜底探测不翻倍——全部继承既有语义。
		// Retry-After 头优先（WAF 拦截页可能带该头）。不 Disable。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Now().Add(uerr.RetryAfter), "waf 403 block (retry-after)")
			return
		}
		h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "waf 403 block")
	case upstream.ErrSessionDead:
		// 401 不直接杀号：先按开关求证三态（见 penalizeSessionDead）。只有「上游
		// 应用层明确拒绝」才计数，且连续 sessionDeadThreshold 次才禁用；求证=活则
		// 只做 30s 短冷却，求证=无判词则 60s 短冷却不计数。
		// uerr 为 nil（防御路径）时 status=0，走旧口径的连续计数。
		status := 0
		if uerr != nil {
			status = uerr.Status
		}
		h.penalizeSessionDead(uid, h.cfg.Pool.AuthByUID(uid), status)
	case upstream.ErrNotFound:
		// 404 短冷却（软冷却），防雪崩。固定 notFoundCooldown，不随 soft_rate 退避：
		// 偶发路径缺失不是限流信号，不该按限流惩罚升级。
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, notFoundCooldown, "upstream 404")
	case upstream.ErrAccountFault:
		// 账号级授权/配额故障按业务码分野（口径与 Classify 一致）：
		//   - 11140 + "request illegal" → 账号被上游限制（异常行为/风控）：硬禁用。
		//     解除只能由用户在 WorkBuddy 官方渠道申诉，重登无效（issue 1849 结论）。
		//   - 14017（trial not activated）→ register 未完成，补完 register 后可能自愈，
		//     **保持软冷却**（禁用会让用户补完 register 后仍无法用）。
		// 注意 11128 的 msg 同为 "request illegal"，但那是通道校验失败，已在
		// Classify 分流到 ErrChannelRefused，走不到这里。
		if upstream.IsAccountRestricted(body) {
			h.cfg.Pool.DisableWithKind(uid, "account restricted by upstream (11140 request illegal); appeal in WorkBuddy (submit feedback) to lift the restriction", pool.DisableKindBanned)
			return
		}
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.softCooldown(), "account fault (14017)")
	case upstream.ErrChannelRefused:
		// 11128 通道校验失败（上游判定请求可能不是官方客户端发出，displayMsg 就是
		// 「请求被拦截，请重新发送」）。账号本身健康——官方客户端可正常使用同一账号，
		// 这不是账号级故障，**不罚账号**（无冷却/熔断/NoteFailures）。与
		// ErrContentBlocked 同待遇，由轮转继续尝试（换号不改变通道指纹，若全池同错
		// 会把上游原文透传给客户端，提示排查客户端指纹）。
	case upstream.ErrFetchTarget:
		// 15021/15022：上游抓取服务按目标域路由策略拒绝或目标不可达。同一域换号
		// 结果一致，账号本身健康，**不罚账号**；是否换域由抓取执行器按显式/默认域
		// 决定（默认 CN 可回退 Global）。
	case upstream.ErrServer:
		// 5xx 上游故障：Classify 已把 ≥500 判为 ErrServer，在此喂熔断计数（不再手写 status>=500）。
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrContentBlocked:
		// 内容策略拦截（误报）：内容问题非账号问题，不罚账号（无冷却/熔断/NoteError）。
		// passthrough 模式由 chatCompletions 内降级重试处理；custom 模式本不会到此分支。
	case upstream.ErrPromptTooLong:
		// 11115「prompt is too long」：请求的问题不是账号的问题（同一 body 换任何
		// 号都超限）。零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked 待遇），
		// chatCompletions 已直接透传原文返回不轮转——该分支只为文档完备。
	case upstream.ErrImageInvalid:
		// 图片格式/数据无效：请求的问题不是账号的问题（同一 body 换任何号都会
		// 得到相同解析错误）。零动作，chatCompletions 已 fail-fast 透传。
	case upstream.ErrBadParams:
		// 请求体解析失败（400 + Unmarshal chat params failed / 11101）：发给上游的 body
		// 有问题（网关侧不再截断，均为客户端畸形 JSON）。换了账号照样 400，
		// 不罚账号（无冷却/熔断/NoteError，同 ErrContentBlocked 待遇）；chatCompletions
		// 已 fail-fast 400 透传原文、终止轮转——「换号可能有不同模型权限」属 11102
		// （ErrModelBlocked）的分类域，与本类无关。
	case upstream.ErrUpstreamBusy:
		// 6021「queue.full.title」渠道级容量满载：账号余额健康、未限流、session 未死，
		// 换号也撞同一堵墙。零动作（不冷却/不熔断/不 NoteError/不喂连败，同
		// ErrContentBlocked 待遇）；chatCompletions 已 fail-fast 503 透传原文、
		// 终止轮转——该分支只为文档完备。
	case upstream.ErrModelBusy:
		// 14003「Model busy」模型级拥塞：账号余额、凭证、其它模型全部正常，只是这个
		// 模型此刻排队。零动作（不冷却/不熔断/不 NoteError/不 NoteFailures）——
		// 账号本身没有任何问题，罚它就是 2026-11-03 那次「11 分钟关停全池」的根因。
		// chatCompletions 已 fail-fast 429 + Retry-After 终止轮转，该分支只为文档完备。
	case upstream.ErrUpstreamInfra:
		// 10000 + extError 502001「Upstream authentication failed」：上游内部到模型
		// 后端的鉴权失败（HTTP 500），与本地账号凭证无关（本地失效是 401 + 12153）。
		// **不喂熔断器**是这里唯一且关键的处置：ErrServer 路径连续 3 次就熔断 30 分钟，
		// 而这类失败对所有账号同时成立，按账号记账等于把上游故障放大成整池宕机。
		// 仍照常换号（个别连接抖动可能自愈），但不记账、不冷却。
	case upstream.ErrModelBlocked:
		// 11102「该后端无此模型」/11158「该账号类型无此模型权限」：
		// (账号, 模型) 负缓存避让。复用 modelCooldowns 机制（与 6004 同域），
		// 选号侧 healthyForModel 对该账号自动避开该模型。
		// 立即换号（本轮 continue），该账号该模型冷却，下次选号避开。
		reason := upstream.ModelBlockReasonFor(body)
		h.cfg.Pool.BlockModelBackoff(uid, model, reason)
		if h.cfg.ModelAvail != nil {
			realm := modelid.RealmCN
			if a := h.cfg.Pool.AuthByUID(uid); a != nil {
				realm = a.Realm()
			}
			h.cfg.ModelAvail.ObserveBlocked(realm, model, reason, time.Now())
		}
	default:
		// 其余（ErrClient/ErrNone）：只换号不罚（防雪崩），不喂熔断。
		// ErrClient（未知 4xx）喂连败计数（issue #114）：连续 N 次该形态失败 →
		// 账号临时出池（NoteFailures 达阈降权），单次/偶发不罚（不误伤）。ErrNone
		// 到这里属防御路径（status>=400 但分类成功），语义不明不喂。
		//
		// 例外：401 补一手求证。线上绝大多数 401 是网关/边缘的 HTML 页（无业务信封，
		// 归 ErrClient）——它与会话真失效的响应长得一模一样，光看响应体分不出来。
		// 求证=死则记一次 session dead（仍要连续 3 次才禁用）；求证=活/无判词则完全
		// 维持旧行为（不冷却、不罚号）：只增加识别能力，不改变可用性口径。
		if kind == upstream.ErrClient {
			if uerr != nil && uerr.Status == http.StatusUnauthorized {
				h.verifyBare401(uid)
			}
			h.cfg.Pool.NoteFailures(uid)
		}
	}
}

// verifyBare401 对「裸 401」（无业务信封的网关拦截页）补一次求证。
//
// 只认 Dead：Alive（401 只是被边缘拦）与 Inconclusive（网络/5xx/网关把 refresh
// 也拦了）都不改变旧行为——不冷却、不罚号，由轮转继续服务。求证本身按账号 60s
// 节流（upstream.VerifySession 内部），401 风暴下不会放大成刷新风暴。
func (h *Handler) verifyBare401(uid string) {
	if !h.verifyOn401() || h.cfg.Upstream == nil {
		return
	}
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		return
	}
	if h.cfg.Upstream.VerifySession(a) == upstream.SessionDead {
		h.cfg.Pool.NoteSessionDead(uid)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// upstreamBody 返回用于分类/hint 的上游原始错误体；HTTP 状态错误没有 Raw 时
// 回落 Msg。
func upstreamBody(ue *upstream.Error) string {
	if ue == nil {
		return ""
	}
	if strings.TrimSpace(ue.Raw) != "" {
		return ue.Raw
	}
	return ue.Msg
}

// upstreamErrorStatus 把「请求级终态」上游错误映射成 (HTTP 状态, 客户端可识别
// 的 code)；仅用于 200+error 帧的 terminal 分支（轮转耗尽仍沿用既有 503 契约）。
func upstreamErrorStatus(kind upstream.ErrKind) (int, string) {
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
	default:
		return http.StatusBadGateway, "upstream_error"
	}
}

// terminalUpstreamError 报告该错误是否「请求级、换号也无意义」——立即回客户端；
// 其余分类（限流/账号故障/余额/服务端）继续轮转换号。
//
// 已知限制：200+error 帧路径不做 HTTP 400 路径的内容拦截 degrade 重试与 11-128
// SystemAsUser 同号重试——那两条路径依赖原始请求体重写与同号重放，Aggregate 之后
// 已没有可复用的请求上下文；这里只做分类透传。见 README「错误分类与账号处置」。
func terminalUpstreamError(kind upstream.ErrKind) bool {
	switch kind {
	case upstream.ErrContentBlocked, upstream.ErrPromptTooLong, upstream.ErrImageInvalid,
		upstream.ErrBadParams, upstream.ErrChannelRefused, upstream.ErrUpstreamBusy,
		upstream.ErrModelBusy:
		return true
	default:
		return false
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// modelBusyRetryAfter 返回回给客户端的 Retry-After 时长：优先采信上游明示值
// （14003 把 retry_after 写在 body 的 retry_policy 里，由 ParseRetryAfterBody
// 解析进 uerr.RetryAfter），缺失时回落上游在此码上惯用的 30s。
// 绝不回落到本地 soft_rate：那正是「30 秒变 600 秒」20 倍放大的来源。
func modelBusyRetryAfter(uerr *upstream.Error) time.Duration {
	if uerr != nil && uerr.RetryAfter > 0 {
		return uerr.RetryAfter
	}
	return 30 * time.Second
}

// wafCooldownBase WAF 403 软冷却基数（建议 60s 起；抖动 ±25% 后落 [45s,75s]，
// 实际进入 CooldownSoftRate 后再按 softStreak 指数、封顶 soft_rate_max）。
// 与 SoftCooldown 分流的原因：WAF 403 是 IP/指纹维频控，信号比 429「账号级限流」轻
// （账号本身健康），但比 404 重（带粘性会连环）；60s 级的快速避让已足够让频控窗口
// 滑过。抖动复用 backoff.go jitterDur（单一来源）。
const wafCooldownBase = 60 * time.Second

// hasImagePart 报告聊天请求体是否携带多模态 image_url part（OpenAI 兼容形态
// messages[].content[] {type:"image_url"}）。畸形/其他形态一律 false（hint 侧
// 宁缺勿滥：判不出带图就不给「模型不支持图片」指向）。
func hasImagePart(body []byte) bool {
	if !bytes.Contains(body, []byte("image_url")) && !bytes.Contains(body, []byte(`\u`)) {
		return false
	}
	obj, err := jsonraw.SplitObject(body)
	if err != nil {
		return false
	}
	mr, ok := obj["messages"]
	if !ok || jsonraw.FirstByte(mr) != '[' {
		return false
	}
	msgs, err := jsonraw.SplitArrayTrusted(mr)
	if err != nil {
		return false
	}
	return hasImagePartMessages(msgs)
}

// hasImagePartMessages 从已切分的 messages 切片零拷贝检测是否存在 image_url part。
func hasImagePartMessages(msgs []json.RawMessage) bool {
	for _, rawMsg := range msgs {
		if !bytes.Contains(rawMsg, []byte("image_url")) && !bytes.Contains(rawMsg, []byte(`\u`)) {
			continue
		}
		if jsonraw.FirstByte(rawMsg) != '{' {
			continue
		}
		m, err := jsonraw.SplitObjectTrusted(rawMsg)
		if err != nil {
			continue
		}
		cRaw, ok := m["content"]
		if !ok || jsonraw.FirstByte(cRaw) != '[' {
			continue
		}
		parts, err := jsonraw.SplitArrayTrusted(cRaw)
		if err != nil {
			continue
		}
		for _, p := range parts {
			if jsonraw.FirstByte(p) != '{' {
				continue
			}
			pf, err := jsonraw.SplitObjectTrusted(p)
			if err != nil {
				continue
			}
			if t, ok := jsonraw.UnmarshalString(pf["type"]); ok && t == "image_url" {
				return true
			}
		}
	}
	return false
}

// hintContext 组装 chatCompletions 的 gateway_hint 判定上下文：请求裸模型名 +
// 是否带图 + 模型目录 supports_images 声明（目录未收录 → ModelInCatalog=false，
// 不做「不支持」判定，防查不到误判）。仅错误路径调用（成功请求零开销）。
//
// 目录查询只读既有缓存快照（cachedModelsSnapshot），**不触发上游拉取**：错误路径
// 加一次 FetchModels 网络调用既拖慢错误响应、又污染上游调用语义（错误风暴时放大
// 请求量——与 WAF IP fail-fast 的「不放大请求量」哲学相悖）。缓存冷（最近 10min 未
// 拉过）→ ModelInCatalog=false，11133 退中性 hint（宁缺勿滥，不编造能力事实）。
func (h *Handler) hintContext(bareModel string, hasImage bool) upstream.HintContext {
	ctx := upstream.HintContext{Model: bareModel, HasImage: hasImage}
	if bareModel == "" {
		return ctx
	}
	for _, mi := range cachedModelsSnapshot() {
		if mi.ID == bareModel {
			ctx.ModelInCatalog = true
			ctx.ModelSupportsImages = upstream.ResolveModelCapabilities("cn", mi, mi.Efforts, mi.DefaultEffort).Model.SupportsImages
			return ctx
		}
	}
	return ctx
}

// hintOf 末端错误透传的统一 hint 入口：kind + 上游原文 + 请求上下文 →
// gateway_hint 文案（upstream.GatewayHint 单一事实来源）。uerr 为 nil 时回落
// body 原文判定（防御路径）。transport 层错误（lastErr 非 *upstream.Error 且
// 上游没回 body）→ 无 hint（不编造）。
func (h *Handler) hintOf(kind upstream.ErrKind, body, bareModel string, hasImage bool, uerr *upstream.Error) string {
	msg := body
	if uerr != nil {
		// hint 需要完整 body（code/requestId 才能命中 11133/11135 等判定）；
		// Msg 只是给客户端看的可读 message，不能替代 Raw。
		if strings.TrimSpace(uerr.Raw) != "" {
			msg = uerr.Raw
		} else if uerr.Msg != "" {
			msg = uerr.Msg
		}
	}
	return upstream.GatewayHint(kind, msg, h.hintContext(bareModel, hasImage))
}
