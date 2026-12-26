// Package panel 内嵌式 Web 管理面板：账号池总览、单号运维（解冻/禁用/签到/
// 刷新余额/移除）、浏览器内 OAuth 添加账号（免重启热加载进池）、手动批量
// 签到/保活，以及运行日志环形缓冲（镜像 log 包与 chat 表格日志）。
//
// 设计约束：
//   - 前端 go:embed 单文件（index.html），无任何外部构建依赖，与二进制同体部署；
//   - 控制台鉴权与网关 api_key 解耦：password 模式用独立密码 + HttpOnly 会话
//     Cookie（见 auth.go）；legacy_api_key 仅作迁移/逃生；none 只适合隔离环境。
//     面板 HTML 本身无秘密，可匿名加载，秘密只发给 /panel/api/*；
//   - 不改写既有池语义：所有运维操作落到 pool 已有入口（Revive/Disable/Remove...），
//     添加账号走 auth.SaveAtomic + pool.Add，重启后与 auths/ 目录天然对齐。
package panel

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/apikeys"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
	"github.com/linguo2625469/workbuddy2api-panel/internal/channelstat"
	"github.com/linguo2625469/workbuddy2api-panel/internal/credithist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/creditline"
	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelavail"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pricing"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config 面板依赖（main 装配注入）。
type Config struct {
	Pool              *pool.Pool
	Upstream          *upstream.Client
	Scheduler         *scheduler.Scheduler // 手动触发签到/保活；nil 时对应接口返回 501
	AuthDir           string               // OAuth 登录完成后凭证落盘目录
	APIKeys           *apikeys.Store       // 网关多 API Key 仓库（与控制台认证完全解耦）
	EnvAPIKeyOverride bool                 // Live 为 nil 时的 env 覆盖标记回落
	ClearLegacyAPIKey func() error         // 清空 config.json 顶层 api_key 并刷新 livecfg
	APIKey            string               // 兼容网关 api_key；仅 legacy_api_key 模式用于控制台登录
	Auth              panelauth.Config     // 控制台独立鉴权（Live 为 nil 时的静态回落）
	SessionFile       string               // 控制台会话摘要持久化文件（data/panel-sessions.json）
	RedisMode         string               // "upstash" / "noop"，仅观测透出
	Version           string               // 面板版本号（展示用）

	// Live 运行期可变配置（在线改配置立即生效）。
	Live *livecfg.Holder

	// ConfigPath config.json 路径与加载器（配置页读写用）。
	// LoadConfig 返回解析后的配置对象（前端展示/校验用，具体类型由 main 注入的闭包决定）；
	// nil 时配置页返回 501。
	ConfigPath string
	LoadConfig func() (any, error)
	// SaveConfig 校验并落盘配置，返回需要重启才能生效的字段列表；随后由 main 注入的
	// ApplyConfig 闭包完成热生效（池参数/排程/密钥/脱敏）。error 时配置不写盘。
	SaveConfig func(raw []byte) (restartRequired []string, err error)

	// StickyCount 返回粘性会话绑定数；nil 时报告 0。
	StickyCount func() int

	// Usage 逐请求用量记录器（nil = 用量接口返回 501）。
	Usage *usage.Recorder
	// CreditPrice 实测积分单价账本（nil = credit_prices 接口返回 501）。
	// 只读展示：写入由 server 的 recordAttempt 完成，不参与选号/计费/credit-floor。
	CreditPrice *creditprice.Ledger
	// ModelAvail 模型实测可用性持久台账（nil = 仅依赖实时模型锁与窗口用量推断）。
	ModelAvail *modelavail.Ledger
	// Pricing 官方牌价表（面板「已省」折算数据源，nil = 折算未启用，接口照常 200）。
	// 只做展示：改价只影响面板数字，不参与选号/积分/credit-floor 任何决策。
	Pricing *pricing.Store
	// RequestLog 请求指标与归档（nil = 对应接口返回 501）。
	RequestLog *reqlog.Recorder
	// CreditHistory 积分变动账本（nil = 积分历史接口返回 501）。只读展示：
	// 留痕由余额查询路径（upstream.Client 的余额观察者）写入。
	CreditHistory *credithist.Ledger
	// CreditTrend 剩余积分走势采样账本（nil = credit_trend 接口返回 501）。
	// 采样由 scheduler 的余额刷新/签到结束回调写入（见 main 的接线），面板只读。
	CreditTrend *creditline.Ledger

	// ChannelStats 反代通道事件计数器（nil = 看板只显示请求/失败率与归档部分）。
	// 事件由网关决策点自增（见 internal/channelstat 的说明），面板只读。
	ChannelStats *channelstat.Ledger

	// ProbeFile 模型输出上限探测结果文件（scripts/probe_max_tokens.py --panel-out
	// 写入；空或文件不存在 = model_probes 端点返回空集，面板不显示任何实测标注）。
	// 只读展示：网关不解析、不依赖其内容做任何路由/出站决策。
	ProbeFile string

	// ModelsIDStyle 模型 ID 分隔符原始值（config models.id_style；Live 为 nil 的
	// 测试路径经 modelStyle() 解析后使用）。
	ModelsIDStyle string
	// ModelsRealmNamePrefix 模型 name 是否带域前缀（Live 为 nil 时的静态回落）。
	ModelsRealmNamePrefix bool
}

// Panel 管理面板 handler。挂载方式：外层 mux Handle("/panel/", panel)，
// 本 mux 的 pattern 均带 /panel 前缀（外层不做前缀剥离）。
type Panel struct {
	cfg     Config
	mux     *http.ServeMux
	started time.Time
	logs    *Ring

	// logins 进行中的 OAuth 设备授权会话（state → 会话信息）。
	// poll 成功或超时（loginTTL）后剔除；另有 maxPendingLogins 硬上限，
	// 防「反复点添加账号不完成登录」把表撑大（见 registerLoginLocked）。
	loginMu sync.Mutex
	logins  map[string]loginSession

	// sessions/limiter 控制台独立登录的会话表与失败限流（见 auth.go）。
	// sessions 只存 token 摘要；limiter 按客户端 IP 计数，重启即清零。
	authMu    sync.Mutex
	sessions  *panelauth.SessionStore
	limiter   *panelauth.Limiter
	limiterID string

	// accountMu 串行化账号文件的删除、登录落盘和导入落盘。accountDeletedAt
	// 记录本次进程内最后一次删号时刻，用来拦住删号前启动、删号后才完成的
	// 登录/导入，避免接口返回删号成功后又被旧会话重建。
	accountMu        sync.Mutex
	accountDeletedAt map[string]time.Time

	// taskMu/taskLocks 一键完成任务的 per-account 互斥：同一账号的任务动作
	// （单任务 / 全量）同时只允许一条在跑。重复点击直接返回 409"仍在执行"，
	// 而不是并发跑两遍浪费上游请求（动作虽幂等，expert 系每遍含 8 次真实对话）。
	// 不同账号之间不互斥（并行照旧）。TryLock 语义，锁条目常驻（账号数有界）。
	taskMu    sync.Mutex
	taskLocks map[string]*sync.Mutex

	// 任务中心执行队列（taskcenter.go）。
	queueOnce sync.Once
	q         *queueState

	// sweepRun 任务补领清扫单飞：上一轮未结束时（上游慢/账号多）跳过本轮，
	// 避免 15 分钟 ticker 与手动入口叠加出两批并发清扫。
	sweepRun sync.Mutex

	// degradeMu/degradeState 反代劣化看板的进程内状态源（server.Handler 的
	// degradeGate / systemModeGate 快照）。handler 在 panel 之后构造，故用
	// SetDegradeState 事后接线；未接线时看板显示「状态不可用」而不是编造。
	degradeMu    sync.RWMutex
	degradeState func() DegradeState

	// pkg* / vc* / scan* / nick* 面板全量扫描结果缓存与异步单飞状态：
	// GET 端点一律只读内存缓存，只有显式点击刷新才走异步单飞 + 串行抖动拉取。
	pkgMu       sync.Mutex
	pkgCache    []packageRow
	pkgAt       time.Time
	pkgScanning bool
	pkgDone     int
	pkgTotal    int
	pkgRun      batch.Coalescer

	vcMu       sync.Mutex
	vcCache    []voucherRow
	vcAt       time.Time
	vcScanning bool
	vcDone     int
	vcTotal    int
	vcRun      batch.Coalescer

	scanMu       sync.Mutex
	scanCache    []scanAccountItem
	scanPending  int
	scanAt       time.Time
	scanScanning bool
	scanDone     int
	scanTotal    int
	scanRun      batch.Coalescer

	nickMu       sync.Mutex
	nickScanning bool
	nickLastAt   time.Time
	nickByUID    map[string]time.Time
}

type packageRow struct {
	UID      string                   `json:"uid"`
	Nickname string                   `json:"nickname"`
	Realm    string                   `json:"realm"`
	Remain   int64                    `json:"remain"`
	Size     int64                    `json:"size"`
	Packages []upstream.CreditPackage `json:"packages"`
	Error    string                   `json:"error,omitempty"`
	// Baseline 标记这行是「缓存尚冷时用池内余额字段合成的基线行」，
	// 不是真实扫描结果（Packages 为 null）；前端据此提示「刷新后才出构成明细」。
	Baseline bool `json:"baseline,omitempty"`
}

type voucherRow struct {
	UID      string                   `json:"uid"`
	Nickname string                   `json:"nickname"`
	Vouchers []upstream.SchoolVoucher `json:"vouchers"`
	Err      string                   `json:"error,omitempty"`
}

type cacheMeta struct {
	FetchedAt time.Time `json:"fetched_at,omitempty"`
	Scanning  bool      `json:"scanning"`
	Done      int       `json:"done,omitempty"`
	Total     int       `json:"total,omitempty"`
}

// DegradeState 反代通道的当前状态（面板看板用；与请求路径同一口径）。
//
// 两类字段刻意分开命名：Active/Until/LearnedNow 是**进程内**状态（重启清零），
// LearnedTotal/DegradeLastAt 是**跨重启**累计（channelstat 账本）。看板必须能
// 区分二者，否则重启后的「0 条 / 未触发」会被读成「历史上从没发生过」。
type DegradeState struct {
	// Active 是否处于提示词降级期（内容拦截误报触发的 Degraded 中性提示词）。
	Active bool `json:"active"`
	// Until 降级期截止（次日 00:00 CST）；未触发时为零值。
	Until time.Time `json:"until,omitempty"`
	// LearnedNow 当前生效的「必须伪装成 user」指纹条数（进程内表，24h TTL）。
	LearnedNow int `json:"learned_now"`
	// LearnedTotal 累计学习次数（跨重启）。
	LearnedTotal int64 `json:"learned_total"`
	// DegradeLastAt 提示词降级最近一次触发时刻（跨重启；从未触发为零值）。
	DegradeLastAt time.Time `json:"degrade_last_at,omitempty"`
	// Mode 当前系统提示词模式（passthrough / custom / append）。
	Mode string `json:"mode"`
}

// SetDegradeState 挂载反代劣化状态回调（main 在 NewHandler 之后接线）。
func (p *Panel) SetDegradeState(fn func() DegradeState) {
	p.degradeMu.Lock()
	p.degradeState = fn
	p.degradeMu.Unlock()
}

// MarshalJSON 把零值时间序列化为「字段省略」而不是 0001-01-01T00:00:00Z。
//
// time.Time 是结构体，encoding/json 的 omitempty 对结构体不生效（结构体永远
// 不算「空」），直接下发会让前端把「从未触发」渲染成 01-01 07:36:42（JS 用
// 公元 1 年的历史时区偏移解析）。这里手写 wire 结构，零值干脆不带字段。
func (d DegradeState) MarshalJSON() ([]byte, error) {
	type wire struct {
		Active        bool   `json:"active"`
		Until         string `json:"until,omitempty"`
		LearnedNow    int    `json:"learned_now"`
		LearnedTotal  int64  `json:"learned_total"`
		DegradeLastAt string `json:"degrade_last_at,omitempty"`
		Mode          string `json:"mode"`
	}
	w := wire{
		Active:       d.Active,
		LearnedNow:   d.LearnedNow,
		LearnedTotal: d.LearnedTotal,
		Mode:         d.Mode,
	}
	if !d.Until.IsZero() {
		w.Until = d.Until.Format(time.RFC3339)
	}
	if !d.DegradeLastAt.IsZero() {
		w.DegradeLastAt = d.DegradeLastAt.Format(time.RFC3339)
	}
	return json.Marshal(w)
}

// currentDegradeState 读当前状态快照；未接线 → ok=false。
func (p *Panel) currentDegradeState() (DegradeState, bool) {
	p.degradeMu.RLock()
	fn := p.degradeState
	p.degradeMu.RUnlock()
	if fn == nil {
		return DegradeState{}, false
	}
	return fn(), true
}

// tryLockAccount 尝试锁定账号的任务执行；已在执行返回 false。
func (p *Panel) tryLockAccount(uid string) bool {
	p.taskMu.Lock()
	if p.taskLocks == nil {
		p.taskLocks = make(map[string]*sync.Mutex)
	}
	mu := p.taskLocks[uid]
	if mu == nil {
		mu = &sync.Mutex{}
		p.taskLocks[uid] = mu
	}
	p.taskMu.Unlock()
	return mu.TryLock()
}

// unlockAccount 释放账号任务锁（与 tryLockAccount 配对）。
func (p *Panel) unlockAccount(uid string) {
	p.taskMu.Lock()
	mu := p.taskLocks[uid]
	p.taskMu.Unlock()
	if mu != nil {
		mu.Unlock()
	}
}

// loginTTL 授权 URL 的最长有效期：超时的 state 直接回收，
// 防止"开了添加账号弹窗就走开"的会话永久滞留。
const loginTTL = 15 * time.Minute

// maxPendingLogins 待登录会话表的硬上限。
//
// 光靠 loginTTL 不够：过期清理只在**下一次** loginStart 时跑，而发起一条
// state 只需一次 POST——重复点「添加账号」却不完成登录，表就会一直长。
// 到上限后淘汰最旧的（它们最接近过期），内存始终有界。
const maxPendingLogins = 128

// registerLoginLocked 登记一条待登录会话：先清过期，再按需淘汰最旧，最后写入。
// 调用方必须已持 p.loginMu。
func (p *Panel) registerLoginLocked(state, realm string, now time.Time) {
	p.registerLoginSessionLocked(state, loginSession{created: now, realm: realm}, now)
}

// registerLoginSessionLocked 登记完整 loginSession（含 site / targetUID），并维持过期清理与容量上限。
// 调用方必须已持 p.loginMu。
func (p *Panel) registerLoginSessionLocked(state string, entry loginSession, now time.Time) {
	if entry.created.IsZero() {
		entry.created = now
	}
	for s, sess := range p.logins {
		if now.Sub(sess.created) > loginTTL {
			delete(p.logins, s)
		}
	}
	for len(p.logins) >= maxPendingLogins {
		oldestKey := ""
		var oldest time.Time
		for s, sess := range p.logins {
			if oldestKey == "" || sess.created.Before(oldest) {
				oldestKey, oldest = s, sess.created
			}
		}
		if oldestKey == "" {
			break // 表为空却仍满足 >= 上限：只可能是上限被配置成 0，防御性退出
		}
		delete(p.logins, oldestKey)
	}
	p.logins[state] = entry
}

// loginSession 进行中的 OAuth 会话：创建时刻 + realm + site + 可选重登目标 uid + 轮询并发控制。
//
// targetUID 非空表示这是「给某个已有账号重登」而不是「添加新账号」：
//   - realm/site 由该账号决定（不跟界面的国内/国际开关，否则会把国际版号写成 cn）；
//   - 扫回来的 uid 必须与它一致（否则等于又加了一个号，目标号纹丝未动）；
//   - 落盘走「就地合并」而不是重建（保留 device_token / proxy / weight 等手写键）。
type loginSession struct {
	created       time.Time
	realm         string            // "cn" / "global"，缺省 cn
	site          string            // "cn" / "intl" / "workbuddy"
	targetUID     string            // 非空 = 重登目标账号
	expectedByUID map[string]string // 登录开始时的磁盘 RT 快照
	expectedRT    string            // 重登目标的旧 RT
	processing    bool              // 防同 state 并发 poll 竞态
	lastMsg       string            // 上游状态文案变化才落日志
}

// New 构建面板。
func New(cfg Config) *Panel {
	if cfg.RedisMode == "" {
		cfg.RedisMode = "noop"
	}
	if cfg.Auth.Mode == "" {
		cfg.Auth.Mode = panelauth.ResolveMode("", cfg.APIKey)
	}
	cfg.Auth = panelauth.NormalizeConfig(cfg.Auth)
	p := &Panel{
		cfg:              cfg,
		mux:              http.NewServeMux(),
		started:          time.Now(),
		logs:             NewRing(500),
		logins:           map[string]loginSession{},
		accountDeletedAt: map[string]time.Time{},
		sessions:         panelauth.NewPersistentSessionStore(cfg.SessionFile, 128),
		limiter:          panelauth.NewLimiter(cfg.Auth.LoginMaxFails, cfg.Auth.LoginLockout),
		limiterID:        limiterKey(cfg.Auth),
	}
	p.routes()
	return p
}

// FlushSessions 在进程优雅退出前将控制台会话表刷入磁盘。
func (p *Panel) FlushSessions() {
	if p == nil {
		return
	}
	p.authMu.Lock()
	s := p.sessions
	p.authMu.Unlock()
	if s != nil {
		s.Flush()
	}
}

// StartRetry 启动控制台会话持久化失败后的后台重试。
func (p *Panel) StartRetry(ctx context.Context, interval time.Duration) {
	if p == nil {
		return
	}
	p.authMu.Lock()
	s := p.sessions
	p.authMu.Unlock()
	if s != nil {
		s.StartRetry(ctx, interval)
	}
}

// Logs 返回日志环形缓冲（main 经 MultiWriter 镜像 log 与 chat 表格日志进来）。
func (p *Panel) Logs() *Ring { return p.logs }

func (p *Panel) routes() {
	p.mux.HandleFunc("GET /panel/{$}", p.index)
	p.mux.HandleFunc("GET /panel/preview", p.previewRedirect)
	p.mux.HandleFunc("GET /panel/preview/{$}", p.previewRedirect)
	p.mux.HandleFunc("GET /panel/classic", p.classicRedirect)
	p.mux.HandleFunc("GET /panel/classic/{$}", p.classicIndex)
	p.mux.HandleFunc("GET /panel/assets/{path...}", p.webAsset)
	p.mux.HandleFunc("GET /panel/classic/{path...}", p.classicAsset)
	p.mux.HandleFunc("GET /panel/app.js", p.appScript)
	p.mux.HandleFunc("GET /panel/controls.css", p.controlsStyle)
	p.mux.HandleFunc("GET /panel/controls.js", p.controlsScript)
	p.mux.HandleFunc("GET /panel/mobile.css", p.mobileStyle)
	p.mux.HandleFunc("GET /panel/mobile.js", p.mobileScript)
	// 控制台登录：state/login/logout 必须公开（登录前没有会话）；
	// 其余 /panel/api/* 全部经 withAuth。
	p.mux.HandleFunc("GET /panel/api/auth/state", p.authState)
	p.mux.HandleFunc("POST /panel/api/auth/login", p.authLogin)
	p.mux.HandleFunc("POST /panel/api/auth/logout", p.authLogout)
	p.mux.HandleFunc("POST /panel/api/auth/password", p.withAuth(p.authPassword))
	p.mux.HandleFunc("GET /panel/api/overview", p.withAuth(p.overview))
	p.mux.HandleFunc("GET /panel/api/logs", p.withAuth(p.logsHandler))
	p.mux.HandleFunc("GET /panel/api/request_metrics", p.withAuth(p.requestMetrics))
	p.mux.HandleFunc("GET /panel/api/request_logs", p.withAuth(p.requestLogs))
	p.mux.HandleFunc("GET /panel/api/credit_history", p.withAuth(p.creditHistory))
	p.mux.HandleFunc("GET /panel/api/credit_trend", p.withAuth(p.creditTrend))
	p.mux.HandleFunc("GET /panel/api/channel_health", p.withAuth(p.channelHealth))
	p.mux.HandleFunc("GET /panel/api/models", p.withAuth(p.models))
	p.mux.HandleFunc("POST /panel/api/models/refresh", p.withAuth(p.modelsRefresh))
	p.mux.HandleFunc("POST /panel/api/models/availability/clear", p.withAuth(p.modelsAvailabilityClear))
	p.mux.HandleFunc("POST /panel/api/login/start", p.withAuth(p.loginStart))
	p.mux.HandleFunc("GET /panel/api/login/poll", p.withAuth(p.loginPoll))
	p.mux.HandleFunc("GET /panel/api/login/regions", p.withAuth(p.loginRegions))
	p.mux.HandleFunc("POST /panel/api/import/cockpit", p.withAuth(p.importCockpit))
	// 单号运维入口（needs_relogin 的两条出路）：
	//   refresh → 手动刷一次 token，立刻知道「还能不能自愈」；
	//   relogin/start → 给这个 uid 发一张码，扫回来就地改写并自动解禁。
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/refresh", p.withAuth(p.accountRefresh))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/relogin/start", p.withAuth(p.accountReloginStart))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/revive", p.withAuth(p.accountRevive))
	p.mux.HandleFunc("POST /panel/api/pool/resume-gate", p.withAuth(p.poolResumeGate))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/disable", p.withAuth(p.accountDisable))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/pause", p.withAuth(p.accountPause))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/resume", p.withAuth(p.accountResume))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/checkin", p.withAuth(p.accountCheckin))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/balance", p.withAuth(p.accountBalance))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/remove", p.withAuth(p.accountRemove))
	p.mux.HandleFunc("GET /panel/api/accounts/{uid}/tasks", p.withAuth(p.accountTasks))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/tasks/accept", p.withAuth(p.accountTaskAccept))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/tasks/accept_all", p.withAuth(p.taskAcceptAll))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/tasks/claim", p.withAuth(p.accountTaskClaim))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/tasks/auto", p.withAuth(p.accountTaskAuto))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/tasks/auto_all", p.withAuth(p.accountTaskAutoAll))
	p.mux.HandleFunc("GET /panel/api/tasks/scan", p.withAuth(p.tasksScanCached))
	p.mux.HandleFunc("POST /panel/api/tasks/scan_all", p.withAuth(p.tasksScanAll))
	p.mux.HandleFunc("POST /panel/api/tasks/run_queue", p.withAuth(p.tasksRunQueue))
	p.mux.HandleFunc("GET /panel/api/tasks/queue", p.withAuth(p.tasksQueueStatus))
	p.mux.HandleFunc("GET /panel/api/school/vouchers", p.withAuth(p.schoolVouchers))
	p.mux.HandleFunc("POST /panel/api/school/vouchers/refresh", p.withAuth(p.schoolVouchersRefresh))
	p.mux.HandleFunc("POST /panel/api/checkin_all", p.withAuth(p.checkinAll))
	p.mux.HandleFunc("POST /panel/api/travel_all", p.withAuth(p.travelAll))
	p.mux.HandleFunc("POST /panel/api/activity_all", p.withAuth(p.activityAll))
	p.mux.HandleFunc("POST /panel/api/keepalive_all", p.withAuth(p.keepaliveAll))
	p.mux.HandleFunc("POST /panel/api/balance_all", p.withAuth(p.balanceAll))
	p.mux.HandleFunc("POST /panel/api/nicknames/sync", p.withAuth(p.nicknamesSync))
	p.mux.HandleFunc("GET /panel/api/packages", p.withAuth(p.packages))
	p.mux.HandleFunc("POST /panel/api/packages/refresh", p.withAuth(p.packagesRefresh))
	p.mux.HandleFunc("GET /panel/api/usage", p.withAuth(p.usage))
	p.mux.HandleFunc("POST /panel/api/usage/save", p.withAuth(p.usageSave))
	p.mux.HandleFunc("GET /panel/api/credit_prices", p.withAuth(p.creditPrices))
	p.mux.HandleFunc("GET /panel/api/model_probes", p.withAuth(p.modelProbes))
	p.mux.HandleFunc("GET /panel/api/config", p.withAuth(p.getConfig))
	p.mux.HandleFunc("POST /panel/api/config", p.withAuth(p.saveConfig))
	p.mux.HandleFunc("GET /panel/api/keys", p.withAuth(p.keysList))
	p.mux.HandleFunc("POST /panel/api/keys", p.withAuth(p.keysCreate))
	p.mux.HandleFunc("POST /panel/api/keys/{id}/update", p.withAuth(p.keysUpdate))
	p.mux.HandleFunc("POST /panel/api/keys/{id}/delete", p.withAuth(p.keysDelete))
	p.mux.HandleFunc("POST /panel/api/keys/clear_legacy", p.withAuth(p.keysClearLegacy))
	p.mux.HandleFunc("GET /panel/api/compensation", p.withAuth(p.compensation))
	p.mux.HandleFunc("POST /panel/api/compensation/scan", p.withAuth(p.compensationScan))
	p.mux.HandleFunc("POST /panel/api/accounts/{uid}/compensation", p.withAuth(p.accountCompensationClaim))
	p.mux.HandleFunc("POST /panel/api/compensation_all", p.withAuth(p.compensationAll))
}

// ServeHTTP 统一入口：先写安全响应头再分发，保证页面、静态资源、API
// 与 401 错误响应全都带上（API 也可能在浏览器里被直接打开）。
func (p *Panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	// 面板 API 响应含账号池/配置等敏感数据，禁止浏览器与中间层缓存。
	if strings.HasPrefix(r.URL.Path, "/panel/api/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	p.mux.ServeHTTP(w, r)
}

// apiKey 当前生效密钥（Live 优先，回落静态字段）。
// 仅 legacy_api_key 模式与网关 /v1 鉴权使用；password 模式下控制台不认它。
func (p *Panel) apiKey() string {
	if p.cfg.Live != nil {
		return p.cfg.Live.Load().APIKey
	}
	return p.cfg.APIKey
}

// expiringSoonWindow 返回调度器当前生效的快过期路由窗口；测试面板无调度器时返回 0。
func (p *Panel) expiringSoonWindow() time.Duration {
	if p.cfg.Scheduler == nil {
		return 0
	}
	return p.cfg.Scheduler.ExpiringSoonWindow()
}

// poolExpiryBuckets 把 upstream 的按日到期批次转换为 pool 结构。两个包字段同构，
// 手工转换是为了不让底层 pool 反向依赖 upstream。
func poolExpiryBuckets(in []upstream.ExpiryBucket) []pool.ExpiryBucket {
	if len(in) == 0 {
		return nil
	}
	out := make([]pool.ExpiryBucket, len(in))
	for i, b := range in {
		out[i] = pool.ExpiryBucket{Date: b.Date, ExpireAt: b.ExpireAt, Remain: b.Remain}
	}
	return out
}

// ---------------------------------------------------------------------------
// 只读接口
// ---------------------------------------------------------------------------

// overview 总览：池计数 + 每账号状态 + 面板元信息。
func (p *Panel) overview(w http.ResponseWriter, r *http.Request) {
	// 用 WithPaused 而不是 CountsDetailed：后者把暂停号并进 disabled（/status 的
	// 「不可用」口径），而概况卡片要分开展示（issue #125）。
	total, healthy, cooling, disabled, paused, inFlightFull := p.cfg.Pool.CountsDetailedWithPaused()
	sticky := 0
	if p.cfg.StickyCount != nil {
		sticky = p.cfg.StickyCount()
	}
	out := map[string]any{
		"version":         p.cfg.Version,
		"uptime_sec":      int(time.Since(p.started).Seconds()),
		"auth_required":   p.authConfig().Mode != panelauth.ModeNone,
		"auth_mode":       string(p.authConfig().Mode),
		"redis_mode":      p.cfg.RedisMode,
		"sticky_sessions": sticky,
		"total":           total,
		"healthy":         healthy,
		"cooling":         cooling,
		"disabled":        disabled,
		"paused":          paused,
		"in_flight_full":  inFlightFull,
		// needs_relogin 是「只能靠重登恢复」的账号数（disabled 且死因 session_dead）。
		// 单独给一个数：它和 disabled 的处置完全不同（重登 vs 申诉 vs 解冻），
		// 混在 disabled 里运维看不出该做什么。
		"needs_relogin": p.cfg.Pool.NeedsReloginCount(),
		"accounts":      p.cfg.Pool.List(),
		// model_locks 模型级限流全清单（哪些模型不能用、锁了几个号、还要锁多久）：
		// 与 accounts 的账号池视图互补，前端「模型锁池」表直接渲染。无锁时为 null。
		"model_locks": p.cfg.Pool.ModelLockView(),
		// batch_dead_gate 批量掉号风控闸门状态（触发时定时任务暂停，避免扩大损失）。
		"batch_dead_gate": p.cfg.Pool.BatchDeadGateStatus(),
		// 到期提醒快照的节奏与年龄：界面轮询是 5 秒级，但卡片数据只随余额后台刷新
		// 更新（默认每 5 分钟）——把这两个数透出，前端才能如实标注「x 分钟前更新」。
		"balance_refresh_sec":  p.balanceRefreshSec(),
		"balance_refreshed_at": p.balanceRefreshedAt(),
		"packages_cache":       p.packagesMeta(),
		"vouchers_cache":       p.vouchersMeta(),
		"tasks_scan":           p.tasksScanMeta(),
		"nicknames_sync":       p.nicknamesMeta(),
	}
	if p.cfg.Scheduler != nil {
		out["tasks"] = p.cfg.Scheduler.TasksStatus()
		cs := p.cfg.Scheduler.CompensationCached()
		out["compensation_cache"] = cacheMeta{
			FetchedAt: cs.FetchedAt,
			Scanning:  cs.Scanning,
			Done:      cs.Done,
			Total:     cs.Total,
		}
	}
	if p.cfg.Upstream != nil {
		if until := p.cfg.Upstream.RefreshPausedUntil(); !until.IsZero() {
			out["refresh_paused_until"] = until
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// poolResumeGate 手动复位批量掉号风控闸门并恢复定时后台任务。
func (p *Panel) poolResumeGate(w http.ResponseWriter, r *http.Request) {
	p.cfg.Pool.ResetBatchDeadGate()
	if p.cfg.Scheduler != nil {
		p.cfg.Scheduler.SetBatchPaused(false, "panel resume")
	}
	log.Printf("panel: 已手动复位批量掉号闸门并恢复定时后台任务")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"batch_dead_gate": p.cfg.Pool.BatchDeadGateStatus(),
	})
}

// balanceRefreshSec 余额后台刷新间隔（秒）；无调度器/未开启时为 0。
func (p *Panel) balanceRefreshSec() int {
	if p.cfg.Scheduler == nil {
		return 0
	}
	return int(p.cfg.Scheduler.BalanceInterval() / time.Second)
}

// balanceRefreshedAt 最近一次后台余额刷新完成时刻；无调度器或尚未跑过为零值。
func (p *Panel) balanceRefreshedAt() time.Time {
	if p.cfg.Scheduler == nil {
		return time.Time{}
	}
	return p.cfg.Scheduler.BalanceRefreshedAt()
}

// logsHandler 返回日志环形缓冲快照（时间升序，含频道标记 chat/task/sys 与分频道计数）。
// 支持可选查询参数 ch (all|chat|task|sys)、q (关键词包含匹配)、level (all|warn|err)。
func (p *Panel) logsHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ch := strings.TrimSpace(q.Get("ch"))
	if ch == "" {
		ch = "all"
	}
	needle := strings.ToLower(strings.TrimSpace(q.Get("q")))
	level := strings.TrimSpace(q.Get("level"))
	raw := p.logs.SnapshotChannel(ch)
	out := make([]LogEntry, 0, len(raw))
	for _, e := range raw {
		if needle != "" && !strings.Contains(strings.ToLower(e.Text), needle) {
			continue
		}
		if level == "err" && !isLogErr(e.Text) {
			continue
		}
		if level == "warn" && !isLogErr(e.Text) && !isLogWarn(e.Text) {
			continue
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": out,
		"counts":  p.logs.Counts(),
	})
}

func isLogErr(text string) bool {
	low := strings.ToLower(text)
	for _, kw := range []string{"error", "failed", "失败", "错误", "panic", "fatal"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isLogWarn(text string) bool {
	low := strings.ToLower(text)
	for _, kw := range []string{"warn", "冷却", "熔断", "限流", "429", "timeout", "超时"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// requestMetrics 返回进程内请求指标、最近 100 条与归档状态。
func (p *Panel) requestMetrics(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	writeJSON(w, http.StatusOK, p.cfg.RequestLog.Snapshot())
}

// requestLogs 从 JSONL 归档分页读取最近请求；limit 默认 200、最大 1000。
// 支持按 outcome/account/model/client_ip/user_agent/key/q/realm/err_kind/status 过滤
// 与 from/to 时间区间（闭区间，unix 秒或 RFC3339）及 offset 分页。
func (p *Panel) requestLogs(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	q := r.URL.Query()
	limit := 200
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			offset = n
		}
	}
	if offset > reqlog.MaxArchiveOffset {
		writeErr(w, http.StatusBadRequest, "offset exceeds maximum")
		return
	}
	status := 0
	if v := q.Get("status"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			status = n
		}
	}
	res, err := p.cfg.RequestLog.ReadArchivePage(limit, offset, reqlog.Filter{
		Outcome:           q.Get("outcome"),
		Account:           q.Get("account"),
		Model:             q.Get("model"),
		UpstreamModel:     q.Get("upstream_model"),
		ModelMismatchOnly: q.Get("model_mismatch") == "1" || q.Get("model_mismatch") == "true",
		ClientIP:          q.Get("client_ip"),
		UserAgent:         q.Get("user_agent"),
		Key:               q.Get("key"),
		Query:             q.Get("q"),
		Realm:             q.Get("realm"),
		ErrKind:           q.Get("err_kind"),
		Status:            status,
		From:              parseTimeParam(q.Get("from")),
		To:                parseTimeParam(q.Get("to")),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows := res.Entries
	// 空结果回 []（而不是 JSON null）：前端把 null 与"归档关闭"混在一起会走错分支，
	// 显示成不满足筛选条件的最近请求。
	if rows == nil {
		rows = []reqlog.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":  rows,
		"limit":    res.Limit,
		"offset":   res.Offset,
		"total":    res.Total,
		"has_more": res.HasMore,
	})
}

// creditHistory 返回积分变动流水（新的在前），供「运行日志 → 积分历史」展示。
// limit 默认 200、上限 1000（与 requestLogs 同口径）；支持 uid 精确过滤、q 模糊搜索、
// dir (in/out) 方向过滤与 offset 分页。
func (p *Panel) creditHistory(w http.ResponseWriter, r *http.Request) {
	if p.cfg.CreditHistory == nil {
		writeErr(w, http.StatusNotImplemented, "credit history not available")
		return
	}
	qp := r.URL.Query()
	limit := 200
	if v := qp.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := 0
	if v := qp.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			offset = n
		}
	}
	uid := qp.Get("uid")
	needle := strings.ToLower(strings.TrimSpace(qp.Get("q")))
	dir := strings.TrimSpace(qp.Get("dir"))
	nicks := p.nicknames()
	all := p.cfg.CreditHistory.Read(0)
	matched := make([]map[string]any, 0, len(all))
	for _, e := range all {
		if uid != "" && e.UID != uid {
			continue
		}
		if dir == "in" && e.Delta <= 0 {
			continue
		}
		if dir == "out" && e.Delta >= 0 {
			continue
		}
		nick := nicks[e.UID]
		if needle != "" &&
			!strings.Contains(strings.ToLower(e.UID), needle) &&
			!strings.Contains(strings.ToLower(nick), needle) {
			continue
		}
		matched = append(matched, map[string]any{
			"time":    e.Time,
			"uid":     e.UID,
			"account": nick,
			"delta":   e.Delta,
			"before":  e.Before,
			"after":   e.After,
		})
	}
	total := len(matched)
	out := []map[string]any{}
	hasMore := false
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		out = matched[offset:end]
		hasMore = end < total
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":  out,
		"limit":    limit,
		"offset":   offset,
		"total":    total,
		"has_more": hasMore,
	})
}

// nicknames 池内 uid → 昵称映射（仅展示用，不含任何凭证）。
func (p *Panel) nicknames() map[string]string {
	nicks := map[string]string{}
	if p.cfg.Pool == nil {
		return nicks
	}
	for _, s := range p.cfg.Pool.List() {
		if s.Nickname != "" {
			nicks[s.UID] = s.Nickname
		}
	}
	return nicks
}

// modelStyle 返回当前生效的模型 ID 写法与名称前缀开关。
//
// 运行期以 livecfg 快照为准（面板保存配置后立即热生效）；快照缺失（测试/裸用）
// 时回落静态字段，缺省 colon + 不前缀，与 /v1/models 的兜底口径一致。
func (p *Panel) modelStyle() (modelid.Style, bool) {
	if p.cfg.Live != nil {
		s := p.cfg.Live.Load()
		return s.ModelIDStyle, s.RealmNamePrefix
	}
	return modelid.StyleOf(p.cfg.ModelsIDStyle), p.cfg.ModelsRealmNamePrefix
}

// hiddenModels 当前生效的模型黑名单（规范键 realm:bare，与 /v1/models 同源）。
// 运行期以 livecfg 快照为准；快照缺失（测试/裸用）返回 nil = 不隐藏。
func (p *Panel) hiddenModels() map[string]struct{} {
	if p.cfg.Live == nil {
		return nil
	}
	return p.cfg.Live.Load().HiddenModels
}

// filterHiddenModels 按 models.hidden 过滤一批模型，返回可见项与被藏条数。
//
// 抽成纯函数是为了能直接对"裸名藏两域 / cn: 只藏该域 / 换 id_style 不失效"这几条
// 边界做单测——面板 handler 要起账号池 + 上游 stub，成本远高于本函数的价值。
// realm 用 modelid.RealmCN / RealmGlobal；hidden 为 nil 时原样返回。
func filterHiddenModels(hidden map[string]struct{}, realm string, infos []upstream.ModelInfo) ([]upstream.ModelInfo, int) {
	if len(hidden) == 0 {
		return infos, 0
	}
	out := make([]upstream.ModelInfo, 0, len(infos))
	hiddenN := 0
	for _, mi := range infos {
		if _, hide := hidden[modelid.Key(realm, mi.ID)]; hide {
			hiddenN++
			continue
		}
		out = append(out, mi)
	}
	return out, hiddenN
}

// models 读取共享模型目录缓存（零上游请求），供模型目录与用量倍率预热无负担展示；
// 真正触发上游重探仅限显式 POST /panel/api/models/refresh。
func (p *Panel) models(w http.ResponseWriter, r *http.Request) {
	cnInfos, cnAt := p.cfg.Upstream.CNModelsCached(0)
	var glInfos []upstream.ModelInfo
	var glAt time.Time
	if p.cfg.Upstream != nil && p.cfg.Upstream.GlobalEnabled {
		glInfos, glAt = p.cfg.Upstream.GlobalModelInfosCached(0)
	}
	fetchedAt := cnAt
	if glAt.After(fetchedAt) {
		fetchedAt = glAt
	}
	out, hiddenCount := p.assemblePanelModels(cnInfos, glInfos)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"models":       out,
		"availability": p.modelAvailabilitySnapshot(),
		"hidden_count": hiddenCount,
		"cached":       true,
		"fetched_at":   fetchedAt,
	})
}

const panelModelsRefreshCooldown = 60 * time.Second

// modelsRefresh 面板「刷新模型」显式探测入口：CN/Global 共用 60s 防抖冷却与 Coalescer 单飞，
// 且两域与双端点顺序探测，绝不在页面切页时穿透打上游。
func (p *Panel) modelsRefresh(w http.ResponseWriter, r *http.Request) {
	var (
		cnInfos   []upstream.ModelInfo
		glInfos   []upstream.ModelInfo
		fetchErrs []string
	)
	if uids := p.cfg.Pool.AvailableUIDsForRealm("cn"); len(uids) > 0 {
		if acct := p.cfg.Pool.AuthByUID(uids[0]); acct != nil {
			infos, err := p.cfg.Upstream.RefreshCNModels(acct, panelModelsRefreshCooldown)
			if err != nil {
				fetchErrs = append(fetchErrs, "cn: "+err.Error())
			} else {
				cnInfos = infos
			}
		}
	}
	if p.cfg.Upstream != nil && p.cfg.Upstream.GlobalEnabled {
		if uids := p.cfg.Pool.AvailableUIDsForRealm("global"); len(uids) > 0 {
			if acct := p.cfg.Pool.AuthByUID(uids[0]); acct != nil {
				if len(cnInfos) > 0 || len(fetchErrs) > 0 {
					if gap := p.batchSubDelay(); gap > 0 {
						time.Sleep(gap)
					}
				}
				infos := p.cfg.Upstream.RefreshGlobalModelInfos(acct, panelModelsRefreshCooldown)
				if len(infos) == 0 {
					fetchErrs = append(fetchErrs, "global: 上游未返回可用模型")
				} else {
					glInfos = infos
				}
			}
		}
	}

	out, hiddenCount := p.assemblePanelModels(cnInfos, glInfos)
	if len(out) == 0 {
		if len(fetchErrs) > 0 {
			writeErr(w, http.StatusBadGateway, "fetch models: "+strings.Join(fetchErrs, "; "))
			return
		}
		if hiddenCount == 0 {
			writeErr(w, http.StatusServiceUnavailable, "没有可用账号：请先在面板添加账号再查询")
			return
		}
	}
	_, cnAt := p.cfg.Upstream.CNModelsCached(0)
	_, glAt := p.cfg.Upstream.GlobalModelInfosCached(0)
	fetchedAt := cnAt
	if glAt.After(fetchedAt) {
		fetchedAt = glAt
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"models":       out,
		"availability": p.modelAvailabilitySnapshot(),
		"hidden_count": hiddenCount,
		"cached":       false,
		"fetched_at":   fetchedAt,
	})
}

type modelAvailabilityView struct {
	State         string     `json:"state"`
	Source        string     `json:"source,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	SuccessCount  int64      `json:"success_count,omitempty"`
	DeniedCount   int64      `json:"denied_count,omitempty"`
	MissingCount  int64      `json:"missing_count,omitempty"`
	BlockedCount  int64      `json:"blocked_count,omitempty"`
	Servable      int        `json:"servable,omitempty"`
	Locked        int        `json:"locked,omitempty"`
	Total         int        `json:"total,omitempty"`
	UnlockAt      *time.Time `json:"unlock_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LastBlockedAt *time.Time `json:"last_blocked_at,omitempty"`
}

func nonZeroTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	cp := t
	return &cp
}

// modelAvailabilitySnapshot 合并实时锁池（高优先级）与持久可用性台账，
// 返回以 "realm:model" 为键的权威观测状态供「模型与价格」页展示。
func (p *Panel) modelAvailabilitySnapshot() map[string]modelAvailabilityView {
	out := map[string]modelAvailabilityView{}
	if p.cfg.ModelAvail != nil {
		for k, e := range p.cfg.ModelAvail.Snapshot() {
			out[k] = modelAvailabilityView{
				State:         string(e.Verdict),
				Source:        "ledger",
				Reason:        e.Reason,
				SuccessCount:  e.SuccessCount,
				DeniedCount:   e.DeniedCount,
				MissingCount:  e.MissingCount,
				BlockedCount:  e.BlockedCount,
				LastSuccessAt: nonZeroTimePtr(e.LastSuccessAt),
				LastBlockedAt: nonZeroTimePtr(e.LastBlockedAt),
			}
		}
	}
	if p.cfg.Pool != nil {
		for _, lock := range p.cfg.Pool.ModelLockView() {
			realm := lock.Realm
			if realm != modelid.RealmGlobal {
				realm = modelid.RealmCN
			}
			k := realm + ":" + lock.Model
			cur := out[k]
			state := "limited"
			switch lock.State {
			case "partial":
				state = "partial"
			case "starved":
				state = "starved"
			default:
				switch modelavail.ClassifyBlockReason(lock.Reason) {
				case modelavail.VerdictDenied:
					state = "denied"
				case modelavail.VerdictMissing:
					state = "missing"
				default:
					state = "limited"
				}
			}
			cur.State = state
			cur.Source = "lock"
			if strings.TrimSpace(lock.Reason) != "" {
				cur.Reason = strings.TrimSpace(lock.Reason)
			}
			cur.Servable = lock.Servable
			cur.Locked = lock.Locked
			cur.Total = lock.Total
			cur.UnlockAt = nonZeroTimePtr(lock.UnlockAt)
			out[k] = cur
		}
	}
	return out
}

// modelsAvailabilityClear 重置单个 (域, 模型) 的持久化可用性台账并清除 pool 内
// 该模型的 11102/11158 负缓存（不动 6004 限流），便于账号升级或上游放开权限后立即复测。
func (p *Panel) modelsAvailabilityClear(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Realm string `json:"realm"`
		Model string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		writeErr(w, http.StatusBadRequest, "model is required")
		return
	}
	realm := strings.ToLower(strings.TrimSpace(body.Realm))
	if splitRealm, bare, explicit := modelid.Split(model); explicit {
		if realm != "" && realm != splitRealm {
			writeErr(w, http.StatusBadRequest, "realm conflicts with model prefix")
			return
		}
		if realm == "" {
			realm = splitRealm
		}
		model = strings.TrimSpace(bare)
	}
	if model == "" {
		writeErr(w, http.StatusBadRequest, "model is required")
		return
	}
	if realm == "" {
		realm = modelid.RealmCN
	}
	if realm != modelid.RealmCN && realm != modelid.RealmGlobal {
		writeErr(w, http.StatusBadRequest, "realm must be cn or global")
		return
	}
	ledgerCleared := false
	if p.cfg.ModelAvail != nil {
		ledgerCleared = p.cfg.ModelAvail.Clear(realm, model)
	}
	locksCleared := 0
	if p.cfg.Pool != nil {
		locksCleared = p.cfg.Pool.BlockModelClearRealm(realm, model)
	}
	log.Printf("panel: 重置模型可用性状态 realm=%q model=%q ledger=%v locks=%d", realm, model, ledgerCleared, locksCleared)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"ledger_cleared": ledgerCleared,
		"locks_cleared":  locksCleared,
		"availability":   p.modelAvailabilitySnapshot(),
	})
}

func (p *Panel) assemblePanelModels(cnInfos, glInfos []upstream.ModelInfo) ([]map[string]any, int) {
	out := make([]map[string]any, 0, len(cnInfos)+len(glInfos))
	style, namePrefix := p.modelStyle()
	hidden := p.hiddenModels()
	hiddenCount := 0
	if len(cnInfos) > 0 {
		visible, hid := filterHiddenModels(hidden, modelid.RealmCN, cnInfos)
		hiddenCount += hid
		for _, mi := range visible {
			out = append(out, panelModelEntry(style, namePrefix, "cn", mi, mi.Efforts, mi.DefaultEffort, p.cfg.Upstream.HTTP))
		}
	}
	if p.cfg.Upstream != nil && p.cfg.Upstream.GlobalEnabled && len(glInfos) > 0 {
		efforts, defaults := p.cfg.Upstream.GlobalEffortSnapshot()
		visible, hid := filterHiddenModels(hidden, modelid.RealmGlobal, glInfos)
		hiddenCount += hid
		for _, mi := range visible {
			out = append(out, panelModelEntry(style, namePrefix, "global", mi, efforts[mi.ID], defaults[mi.ID], p.cfg.Upstream.HTTP))
		}
	}
	return out, hiddenCount
}

// panelModelEntry 构造单个模型条目（两域共用）：id 按 style 拼 realm 前缀
// （调用值即显示值），context_length / max_output_tokens 走四级查找链，能力与
// effort 走 ResolveModelCapabilities（远端优先、缺字段才兜底）——与 /v1/models
// 同一口径，两侧不再漂移。
//
// 同时下发 realm/model 两个结构化字段：前端（筛选、可用性、探测标注）不再
// 依赖从 ID 字符串里 split 出域，换冒号/斜杠写法时不会连带失效。
// realmNamePrefix=true 时 name 前置 "CN · " / "Global · "（仅展示，空 name 不编造）。
func panelModelEntry(style modelid.Style, realmNamePrefix bool, realm string, mi upstream.ModelInfo, remoteEfforts []string, remoteDefault string, httpc *http.Client) map[string]any {
	resolved := upstream.ResolveModelCapabilities(realm, mi, remoteEfforts, remoteDefault)
	mi = resolved.Model
	name := mi.Name
	if realmNamePrefix && name != "" {
		name = modelid.Label(realm) + " · " + name
	}
	entry := map[string]any{
		"id":                   modelid.Format(style, realm, mi.ID),
		"realm":                realm,
		"model":                mi.ID,
		"name":                 name,
		"default_effort":       resolved.DefaultEffort,
		"supported_efforts":    resolved.Efforts,
		"can_disable_thinking": mi.CanDisableThinking,
		"supports_reasoning":   mi.SupportsReasoning,
		"supports_images":      mi.SupportsImages,
		"description":          mi.Description,
		"tags":                 mi.Tags,
		"vendor":               mi.Vendor,
		"is_default":           mi.IsDefault,
		"supports_tool_call":   mi.SupportsToolCall,
		"only_reasoning":       mi.OnlyReasoning,
		"reasoning_effort":     mi.ReasoningEffort,
		"reasoning_summary":    mi.ReasoningSummary,
	}
	// 牌价：远端原文优先；上游没下发时才落 2026-11-20 官方客户端快照参考价，
	// 并标记 credits_reference 供前端/排障区分「实时价」与「参考价」。
	if credits := upstream.CreditsListing(realm, mi.ID, mi.Credits); credits != "" {
		entry["credits"] = credits
		if mi.Credits == "" {
			entry["credits_reference"] = true
		}
	}
	// 限时优惠（modelPromotions）：credits 是牌价，promo_* 是当前生效折扣
	//（WorkBuddy 客户端显示的就是这个生效价）。前端据此显示「生效价+标签+划线牌价」。
	if mi.PromoFactor != nil {
		entry["promo_factor"] = *mi.PromoFactor
		entry["promo_credits"] = mi.PromoCredits
	}
	if mi.PromoLabel != "" {
		entry["promo_label"] = mi.PromoLabel
	}
	if mi.PromoNote != "" {
		entry["promo_note"] = mi.PromoNote
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, httpc)
	if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, httpc); ok {
		entry["max_output_tokens"] = mo
	}
	return entry
}

// modelProbes 返回模型输出上限的探测结果（scripts/probe_max_tokens.py --panel-out
// 写入的契约文件），供前端在「模型与档位」的实测列做风险标注。
//
// 设计边界：纯只读透传——文件缺失/未配置返回空集（面板退化为无标注，与历史行为
// 一致），网关自身不解析字段语义、不据此做任何路由或出站决策；上游改了限制后
// 重跑一次工具、下次查询即刷新，无需重启网关。
func (p *Panel) modelProbes(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"probes": map[string]json.RawMessage{}, "exists": false}
	if p.cfg.ProbeFile == "" {
		writeJSON(w, http.StatusOK, out)
		return
	}
	raw, err := os.ReadFile(p.cfg.ProbeFile)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, out)
			return
		}
		writeErr(w, http.StatusInternalServerError, "read probes: "+err.Error())
		return
	}
	var f struct {
		Version int                        `json:"version"`
		Probes  map[string]json.RawMessage `json:"probes"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		writeErr(w, http.StatusBadGateway, "parse probes: "+err.Error())
		return
	}
	if f.Probes == nil {
		f.Probes = map[string]json.RawMessage{}
	}
	out["probes"] = f.Probes
	out["exists"] = true
	if fi, err := os.Stat(p.cfg.ProbeFile); err == nil {
		out["updated_at"] = fi.ModTime().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------------------
// 账号运维
// ---------------------------------------------------------------------------

// accountRevive 手动复活：清禁用 + 冷却 + 熔断（运维口径无条件恢复）。
func (p *Panel) accountRevive(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	p.cfg.Pool.Revive(uid)
	log.Printf("panel: revive uid=%s（人工清除禁用/冷却/熔断）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountRefresh 手动刷新单个账号的 token（面板「刷新」按钮 / 运维诊号）。
//
// 返回体把「还能不能自愈」直接讲清楚，不让用户对着 500 猜：
//   - ok=true：刷新成功，凭证已落盘（RT 已轮换，不写回等于下次重启就死）。
//   - ok=false + needs_relogin=true：上游明确拒绝刷新 —— 只能重登；其中
//     access_usable=true 表示 AT 还没过期、对话暂时仍可用（趁早重登）。
//   - ok=false + needs_relogin=false：网络/5xx/429 等无判词失败，稍后再试即可。
//
// 与「保活/请求路径自动刷新」的关系：这是唯一由人触发的刷新入口，语义上等同
// 一次强制保活，不改任何开关。
func (p *Panel) accountRefresh(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	if a.RefreshTokenValue() == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "needs_relogin": true,
			"message": "该账号没有 refreshToken（只能重新登录）",
		})
		return
	}
	if err := p.cfg.Upstream.RefreshToken(a); err != nil {
		var ue *upstream.Error
		isDead := errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead
		if !isDead {
			p.cfg.Pool.NoteKeepalive(uid, "error")
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "needs_relogin": false,
				"message": "刷新失败（网络/上游抖动，可稍后重试）：" + err.Error(),
			})
			return
		}
		// 上游明确拒绝：记凭证层事实；AT 还活着就只提醒、不计数。
		p.cfg.Pool.MarkRefreshTokenDead(uid)
		usable := upstream.AccessUsableWithoutRefresh(a)
		msg := "refresh token 已被上游作废，只能重新登录"
		if usable {
			p.cfg.Pool.NoteKeepalive(uid, "skipped_rt_dead")
			msg = "refresh token 已失效，但 access token 仍有效至 " +
				time.Unix(a.ExpiresAtValue(), 0).Format("2006-01-02") + "；建议尽快重登"
		} else {
			p.cfg.Pool.NoteKeepalive(uid, "error")
			p.cfg.Pool.NoteSessionDead(uid)
		}
		log.Printf("panel: refresh uid=%s 被上游判死（access_usable=%v）", uid, usable)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "needs_relogin": true, "access_usable": usable, "message": msg,
		})
		return
	}
	// 刷新成功 = 会话未死的实证：清计数与 RT 判死标记，再把新凭证落盘。
	p.cfg.Pool.ClearSessionDead(uid)
	p.cfg.Pool.ClearRefreshTokenDead(uid)
	p.cfg.Pool.NoteKeepalive(uid, "renewed")
	if err := a.SaveAtomic(); err != nil {
		writeErr(w, http.StatusInternalServerError, "refreshed in memory but persist failed: "+err.Error())
		return
	}
	exp := time.Unix(a.ExpiresAtValue(), 0)
	log.Printf("panel: refresh uid=%s 成功（access token 至 %s）", uid, exp.Format("2006-01-02 15:04"))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "needs_relogin": false,
		"expires_at": exp.UTC().Format(time.RFC3339),
		"message":    "刷新成功",
	})
}

// accountDisable 人工禁用（不再参与选号，需面板 revive 或重登恢复）。
func (p *Panel) accountDisable(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	p.cfg.Pool.DisableWithKind(uid, "manual disable (panel)", pool.DisableKindManual)
	log.Printf("panel: disable uid=%s（人工禁用）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountPause 暂停选号：账号退出选号候选，但**照常参与**签到 / 活跃上报 / 保活 /
// 余额刷新。与 disable 的区别：不写 reason、不清冷却域、不重置计数——账号是「临时
// 让位」而非「判死」，点「恢复选号」即可立刻回到池子（无需重登或解冻）。
func (p *Panel) accountPause(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if !p.cfg.Pool.Pause(uid) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: pause uid=%s（暂停选号，保号任务照常）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountResume 解除暂停选号（幂等，对未暂停账号为空操作）。
func (p *Panel) accountResume(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if !p.cfg.Pool.Resume(uid) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: resume uid=%s（恢复参与选号）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountCheckin 单号签到：DailyCheckin + 余额查询解冻（已签到等业务错误不阻塞余额刷新），
// 与 scheduler.RunCheckinNow 的单号语义一致。
func (p *Panel) accountCheckin(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	checkinMsg := ""
	checkinDone := false
	// 企业版无签到体系（上游 400 code 10001「企业账号不支持该操作」）：不发起该调用，
	// 端点退化为「刷新额度」——企业额度走 get-enterprise-user-usage 口径（见 upstream）。
	// 前端对企业号不渲染「签到」按钮；此处是 API 侧防御（外部脚本/旧缓存前端仍可能调用）。
	if a.IsEnterprise() {
		checkinMsg = "企业账号无签到体系（已跳过签到，仅刷新额度）"
	} else if err := p.cfg.Upstream.DailyCheckin(a); err != nil {
		checkinMsg = err.Error() // "今天已签到"等业务错误照常查余额
		// 幂等拒绝同样是「今日已签」，标记后按钮显示「已签」。
		if upstream.IsAlreadyCheckin(err) {
			p.cfg.Pool.NoteCheckinResult(uid, "already")
			checkinDone = true
		} else {
			p.cfg.Pool.NoteCheckinResult(uid, "error")
		}
	} else {
		p.cfg.Pool.NoteCheckinResult(uid, "ok")
		checkinDone = true
	}
	resp := map[string]any{"ok": true, "checkin_done": checkinDone}
	if a.IsEnterprise() {
		resp["enterprise"] = true
	}
	if checkinMsg != "" {
		resp["checkin_message"] = checkinMsg
	}
	remain, total, expiring, earliestAt, earliestRemaining, buckets, err := p.cfg.Upstream.UserResourceSnapshot(a, p.expiringSoonWindow())
	if err != nil {
		resp["balance_error"] = err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	p.cfg.Pool.ReenableIfCredits(uid, remain, total)
	p.cfg.Pool.SetCreditsSnapshot(uid, pool.CreditsSnapshot{
		Remain:            remain,
		Total:             total,
		Expiring:          expiring,
		EarliestAt:        earliestAt,
		EarliestRemaining: earliestRemaining,
		ExpiryBuckets:     poolExpiryBuckets(buckets),
	})
	resp["credits"] = remain
	resp["credits_total"] = total
	log.Printf("panel: checkin uid=%s msg=%q credits=%d/%d", uid, checkinMsg, remain, total)
	writeJSON(w, http.StatusOK, resp)
}

// accountBalance 单号余额刷新：更新余额与到期快照，不触碰冷却状态。
func (p *Panel) accountBalance(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	remain, total, expiring, earliestAt, earliestRemaining, buckets, err := p.cfg.Upstream.UserResourceSnapshot(a, p.expiringSoonWindow())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "user resource: "+err.Error())
		return
	}
	p.cfg.Pool.SetCreditsSnapshot(uid, pool.CreditsSnapshot{
		Remain:            remain,
		Total:             total,
		Expiring:          expiring,
		EarliestAt:        earliestAt,
		EarliestRemaining: earliestRemaining,
		ExpiryBuckets:     poolExpiryBuckets(buckets),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credits": remain, "credits_total": total})
}

// accountRemove 移除账号：先在跨进程锁内删 auth 文件，再出池。
// 顺序不能反：若先出池而文件删除等待 refresh 超时，接口会返回假成功，
// 重启后该账号又会从残留文件复活。
func (p *Panel) accountRemove(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	// 与登录/导入落盘共用同一把锁：删号先完成文件删除并登记删除时刻，
	// 之后拿到锁的旧登录/导入会看到“删除发生在操作开始之后”而放弃重建。
	p.accountMu.Lock()
	defer p.accountMu.Unlock()
	a := p.cfg.Pool.AuthByUID(uid)
	st, ok := p.cfg.Pool.Status(uid)
	if !ok || a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	// 删除会永久丢掉凭证（不可逆，重来要人再扫一次码）。凭证看起来还活着时要求
	// 显式 force=1 —— 手滑点「移除」是这条路上最贵的误操作。判据用本地状态
	// （disabled / RT 判死），零上游调用，不给删除路径增加网络依赖。
	if !st.Disabled && !st.RefreshTokenDead && r.URL.Query().Get("force") != "1" {
		writeErr(w, http.StatusConflict,
			"该账号凭证看起来仍有效：移除会永久删除 auth 文件（不可逆）。确需移除请带 force=1")
		return
	}
	// 标记删除后，新的 refresh 会在消费 RT 前退出；已经在跑的 refresh 由
	// RemoveFileWithLock 等它释放跨进程锁并要求其完成后落盘。
	authDir := p.cfg.AuthDir
	if authDir == "" && a.FilePath != "" {
		authDir = filepath.Dir(a.FilePath)
	}
	files, err := auth.FindFilesByUID(authDir, uid)
	if err != nil {
		a.SetRemoving(false)
		writeErr(w, http.StatusInternalServerError, "scan auth files: "+err.Error())
		return
	}
	if len(files) == 0 && a.FilePath != "" {
		files = []string{a.FilePath}
	}
	if a.FilePath != "" {
		a.SetRemoving(true)
	}
	if err := auth.RemoveFilesWithLock(files); err != nil {
		a.SetRemoving(false)
		log.Printf("panel: remove uid=%s（auth 文件删除失败，账号保留在池中: %v）", uid, err)
		writeErr(w, http.StatusInternalServerError, "remove auth file: "+err.Error())
		return
	}
	// 文件已删后才登记。此时任何 created 早于本时刻的登录/导入都不得再
	// 用内存里的新凭证把同一 uid 写回来；删号失败则不会走到这里。
	if p.accountDeletedAt == nil {
		p.accountDeletedAt = map[string]time.Time{}
	}
	p.accountDeletedAt[uid] = time.Now()
	if removed := p.cfg.Pool.Remove(uid); removed != nil {
		// 文件已删，保持 removing=true：在途请求持有的旧对象也不得再刷新/复活文件。
		removed.SetRemoving(true)
	}
	log.Printf("panel: remove uid=%s（已出池并删除凭证文件）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountDeletedAfterLocked 判断 uid 是否在 since 之后被成功删除。
// 调用方必须持有 accountMu。
func (p *Panel) accountDeletedAfterLocked(uid string, since time.Time) bool {
	t, ok := p.accountDeletedAt[uid]
	return ok && t.After(since)
}

// ---------------------------------------------------------------------------
// 批量任务
// ---------------------------------------------------------------------------

// checkinAll 手动触发全量签到（异步执行，进度看日志区/账号状态变化）。
// started=false 表示上一轮签到仍在执行、本次触发被单飞跳过（前端据此如实提示）。
func (p *Panel) checkinAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartCheckin()
	msg := "全部签到已开始，结果见日志"
	if !started {
		msg = "上一轮签到仍在执行，本次已跳过"
	}
	log.Printf("panel: 手动全量签到触发：started=%v", started)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started, "message": msg})
}

// travelAll 手动触发全量猫猫旅行巡检（异步执行）。
func (p *Panel) travelAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartTravel()
	msg := "旅行巡检已开始（含领养链路），结果见日志"
	if !started {
		msg = "上一轮旅行巡检仍在执行，本次已跳过"
	}
	log.Printf("panel: 手动全量旅行巡检触发：started=%v", started)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started, "message": msg})
}

// activityAll 手动触发全量活跃上报（异步执行；点亮连登 + 解锁领养前置）。
func (p *Panel) activityAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartActivity()
	msg := "活跃上报已开始，结果见日志"
	if !started {
		msg = "上一轮活跃上报仍在执行，本次已跳过"
	}
	log.Printf("panel: 手动全量活跃上报触发：started=%v", started)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started, "message": msg})
}

// keepaliveAll 手动触发全量 token 保活（异步执行）。
func (p *Panel) keepaliveAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartKeepalive()
	msg := "全部保活已开始，结果见日志"
	if !started {
		msg = "上一轮保活仍在执行，本次已跳过"
	}
	log.Printf("panel: 手动全量保活触发：started=%v", started)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started, "message": msg})
}

// balanceAll 异步单飞触发全量刷新余额（默认严格串行+随机抖动），立即返回当前运行态与进度。
// 不再连带发一轮浏览器 UA 的 /console/account 全池昵称同步（昵称改为显式低频触发 POST /panel/api/nicknames/sync）。
func (p *Panel) balanceAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartBalanceRefreshNow()
	st := p.cfg.Scheduler.TasksStatus().Balance
	msg := "全量余额刷新已启动（串行防探测节奏），结果将在下方自动更新"
	if !started {
		msg = "余额刷新正在进行中，已合并到当前轮次"
	}
	log.Printf("panel: 手动全量余额刷新触发：started=%v", started)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"started": started,
		"balance": st,
		"message": msg,
	})
}

// nicknamesSync 显式低频同步账号昵称（异步单飞，默认跳过 24h 内已同步过的账号，?force=1 强制重查）。
func (p *Panel) nicknamesSync(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	p.nickMu.Lock()
	if p.nickScanning {
		last := p.nickLastAt
		p.nickMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"started":  false,
			"scanning": true,
			"last_at":  last,
			"message":  "昵称同步正在进行中",
		})
		return
	}
	p.nickScanning = true
	p.nickMu.Unlock()

	go func() {
		defer func() {
			p.nickMu.Lock()
			p.nickScanning = false
			p.nickLastAt = time.Now()
			p.nickMu.Unlock()
		}()
		p.syncNicknames(force)
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"started":  true,
		"scanning": true,
		"message":  "昵称同步已开始（跳过近期已同步账号）",
	})
}

// compensation 读取最近一次补偿活动扫描的缓存快照与进度（只读，零上游请求）。
func (p *Panel) compensation(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	snap := p.cfg.Scheduler.CompensationCached()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"accounts":   snap.Rows,
		"fetched_at": snap.FetchedAt,
		"scanning":   snap.Scanning,
		"done":       snap.Done,
		"total":      snap.Total,
		"cached":     true,
	})
}

// compensationScan 显式触发补偿活动异步单飞扫描（面板「检查」按钮用）。
func (p *Panel) compensationScan(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	started := p.cfg.Scheduler.StartCompensationScan()
	snap := p.cfg.Scheduler.CompensationCached()
	msg := "补偿状态检查已启动（串行扫描中）"
	if !started {
		msg = "补偿状态检查正在进行中"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"started":    started,
		"accounts":   snap.Rows,
		"fetched_at": snap.FetchedAt,
		"scanning":   snap.Scanning,
		"done":       snap.Done,
		"total":      snap.Total,
		"message":    msg,
	})
}

// accountCompensationClaim 单号领取补偿：查状态 → 待领才领（幂等）。
// 领完顺带刷一次余额，面板上的积分数字立即反映到账。
func (p *Panel) accountCompensationClaim(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	uid := r.PathValue("uid")
	res, err := p.cfg.Scheduler.ClaimCompensationFor(uid)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if res.Claimed {
		p.refreshCreditsQuiet(uid)
	}
	// ok 反映「是否拿到确定结论」：error 非空即 false。注意前端 api() 只看
	// HTTP 状态码，这个字段是给日志/调用方看的，真正的分流依据是 result.error。
	writeJSON(w, http.StatusOK, map[string]any{"ok": res.Error == "", "result": res})
}

// compensationAll 手动全量领取补偿（逐号查状态后领取；账号间叠加随机间隔，回写缓存免全池重扫）。
func (p *Panel) compensationAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	results := p.cfg.Scheduler.ClaimCompensationNow()
	claimedIdx := 0
	for _, res := range results {
		if res.Claimed {
			if claimedIdx > 0 {
				if d := p.batchPaceDelay(); d > 0 {
					time.Sleep(d)
				}
			}
			claimedIdx++
			p.refreshCreditsQuiet(res.UID)
		}
	}
	summary := scheduler.SummarizeCompensation(results)
	log.Printf("panel: 手动全量补偿领取完成 合计=%d 领取=%d(+%dc) 跳过=%d 失败=%d",
		summary.Total, summary.Claimed, summary.Credit, summary.Skipped, summary.Errored)
	// ok=false 表示有账号没拿到确定结论；前端据此提示「查询失败」而不是
	// 「没有待领补偿」——两者语义完全相反，不能混。
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      summary.OK(),
		"summary": summary,
		"results": results,
	})
}

// b2i bool → int（汇总计数用）。
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// refreshCreditsQuiet 领取成功后刷新该号余额，失败不影响领取结果回传。
//
// 失败只记日志不返回：领取本身已经成功并落到上游，余额刷新失败只是展示滞后，
// 前端紧接着还会拉一次 overview。静默吞掉会让「积分没变」看起来像没领到。
func (p *Panel) refreshCreditsQuiet(uid string) {
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		return
	}
	remain, total, expiring, earliestAt, earliestRemaining, buckets, err :=
		p.cfg.Upstream.UserResourceSnapshot(a, p.expiringSoonWindow())
	if err != nil {
		log.Printf("panel: compensation 后刷新余额失败 uid=%s: %v", uid, err)
		return
	}
	p.cfg.Pool.SetCreditsSnapshot(uid, pool.CreditsSnapshot{
		Remain:            remain,
		Total:             total,
		Expiring:          expiring,
		EarliestAt:        earliestAt,
		EarliestRemaining: earliestRemaining,
		ExpiryBuckets:     poolExpiryBuckets(buckets),
	})
}

const nicknameSyncTTL = 24 * time.Hour

// syncNicknames 昵称同步（仅显式触发）：逐号拉 /console/account（受 Pool 串行/间隔闸门约束），
// 默认跳过 24h 内已同步且未过期的账号，避免每次刷余额把全池账号发往 web 域指纹。
func (p *Panel) syncNicknames(force bool) {
	type job struct {
		uid string
		a   *auth.Auth
	}
	var jobs []job
	p.nickMu.Lock()
	if p.nickByUID == nil {
		p.nickByUID = make(map[string]time.Time)
	}
	now := time.Now()
	for _, st := range p.cfg.Pool.List() {
		if st.Disabled {
			continue
		}
		if !force {
			if last, ok := p.nickByUID[st.UID]; ok && now.Sub(last) < nicknameSyncTTL && strings.TrimSpace(st.Nickname) != "" {
				continue
			}
		}
		if a := p.cfg.Pool.AuthByUID(st.UID); a != nil && a.AccessTokenValue() != "" {
			jobs = append(jobs, job{uid: st.UID, a: a})
		}
	}
	p.nickMu.Unlock()
	if len(jobs) == 0 {
		return
	}
	var (
		mu      sync.Mutex
		updated int
		failed  int
	)
	// 并发上限与账号间停顿走 pool 闸门（与余额刷新/任务清扫共享同一闸门）。
	p.cfg.Pool.BatchForEach(len(jobs), func(k int) {
		j := jobs[k]
		nick, err := p.cfg.Upstream.FetchAccountProfile(j.a)
		if err != nil {
			mu.Lock()
			failed++
			mu.Unlock()
			return
		}
		p.nickMu.Lock()
		p.nickByUID[j.uid] = time.Now()
		p.nickMu.Unlock()
		if p.cfg.Pool.SetNickname(j.uid, nick) {
			mu.Lock()
			updated++
			mu.Unlock()
		}
	})
	if updated > 0 || failed > 0 {
		log.Printf("panel: 昵称同步：更新 %d 个，失败 %d 个（未变化不计数）", updated, failed)
	}
}

func (p *Panel) batchPaceDelay() time.Duration {
	if p.cfg.Pool == nil {
		return 0
	}
	minD, maxD := p.cfg.Pool.BatchDelay()
	if minD <= 0 && maxD <= 0 {
		return 0
	}
	return batch.RandomDelay(minD, maxD)
}

func (p *Panel) batchSubDelay() time.Duration {
	d := p.batchPaceDelay()
	if d <= 0 {
		return 0
	}
	gap := batch.RandomDelay(200*time.Millisecond, 500*time.Millisecond)
	if gap > d {
		return d
	}
	return gap
}

func (p *Panel) nicknamesMeta() map[string]any {
	p.nickMu.Lock()
	defer p.nickMu.Unlock()
	return map[string]any{
		"scanning": p.nickScanning,
		"last_at":  p.nickLastAt,
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// parseUsageWindow 把 from/to/hours 解析成统一窗口。用量与实测积分价格共用，
// 避免两个接口对「今天 / 近 3 天 / 全部历史」的口径漂移。窗口三选一：
//   - from/to（unix 秒）：显式区间，用于「今天」与「自定义」——区间由浏览器按
//     本地时区算好再发，服务端时区与浏览器不一致时「今天」才不会被算错；
//   - hours：滚动窗口（默认 72，上限 1440=60 天）；显式 hours=0 表示全部历史
//     （含 90 天前折叠出的日桶）；
//   - 都不给：等同于 hours=72（保持旧调用方行为）。
func parseUsageWindow(r *http.Request) usage.Window {
	q := r.URL.Query()
	win := usage.Window{}
	win.From = parseTimeParam(q.Get("from"))
	win.To = parseTimeParam(q.Get("to"))
	if win.From.IsZero() && win.To.IsZero() {
		win.Hours = 72
		if v := q.Get("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				win.Hours = n
			}
		}
		if win.Hours > 1440 {
			win.Hours = 1440
		}
	}
	win.FoldHoursOver72h = q.Get("series_granularity") == "auto"
	return win
}

// usage 返回逐请求用量聚合；统计窗口见 parseUsageWindow。
func (p *Panel) usage(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Usage == nil {
		writeErr(w, http.StatusNotImplemented, "usage recorder not available")
		return
	}
	win := parseUsageWindow(r)
	// 昵称仅用于展示，取自池快照（不含任何凭证）。
	nicks := p.nicknames()
	var currentRate func(realm, model string) string
	if p.cfg.Upstream != nil {
		currentRate = p.cfg.Upstream.ModelRate
	}
	// 官方牌价表：每次取当前快照（Store 内部按 mtime 脏检查，改 prices.json 即生效）。
	// nil 时快照里 pricing.enabled=false，面板显示「牌价未启用」而不是 0 元。
	var prices *pricing.Table
	if p.cfg.Pricing != nil {
		prices = p.cfg.Pricing.Current()
	}
	snap := p.cfg.Usage.SnapshotWindowPricing(win, nicks, currentRate, prices)
	if len(snap.ByKey) > 0 && p.cfg.APIKeys != nil {
		for i := range snap.ByKey {
			id := snap.ByKey[i].Key
			if name, ok := p.cfg.APIKeys.NameByID(id); ok {
				snap.ByKey[i].Extra = name
			} else {
				snap.ByKey[i].Extra = "已吊销密钥"
			}
		}
	}
	writeJSON(w, http.StatusOK, snap)
}

// parseTimeParam 解析时间查询参数：unix 秒（前端默认）或 RFC3339（便于手工调
// 接口/写脚本）。空串与非法值都返回零值 = 该侧不设界，不报错——区间参数是可选
// 增强，拼错一个 from 不该让整页用量打不开。
func parseTimeParam(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return time.Time{}
		}
		// 兼容秒与毫秒（前端可能直接把 Date.now() 传上来）。
		if n > 1e12 {
			return time.UnixMilli(n)
		}
		return time.Unix(n, 0)
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", v, time.Local); err == nil {
		return t
	}
	return time.Time{}
}

// usageSave 立即把内存中的用量桶落盘（正常由后台 30s 防抖刷新负责）。
func (p *Panel) usageSave(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Usage == nil {
		writeErr(w, http.StatusNotImplemented, "usage recorder not available")
		return
	}
	p.cfg.Usage.Save()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *Panel) packagesMeta() cacheMeta {
	p.pkgMu.Lock()
	defer p.pkgMu.Unlock()
	return cacheMeta{
		FetchedAt: p.pkgAt,
		Scanning:  p.pkgScanning,
		Done:      p.pkgDone,
		Total:     p.pkgTotal,
	}
}

// packages 只读返回积分包构成缓存快照（零上游请求），供切换「积分构成」页或刷新页面时秒开；
// 缓存尚冷时仅用池内已有余额字段合成基线列表（不跳过/不触达禁用账号），显式刷新走 packagesRefresh。
// 冷缓存合成行与响应顶层都用 baseline 标记，前端可据此区分「基线估算」与「真实扫描结果」。
func (p *Panel) packages(w http.ResponseWriter, r *http.Request) {
	p.pkgMu.Lock()
	rows := make([]packageRow, len(p.pkgCache))
	copy(rows, p.pkgCache)
	at := p.pkgAt
	scanning := p.pkgScanning
	done := p.pkgDone
	total := p.pkgTotal
	p.pkgMu.Unlock()

	if at.IsZero() {
		for _, s := range p.cfg.Pool.List() {
			if s.Disabled {
				continue
			}
			rows = append(rows, packageRow{
				UID:      s.UID,
				Nickname: s.Nickname,
				Realm:    s.Realm,
				Remain:   s.Credits,
				Size:     s.CreditsTotal,
				Baseline: true,
			})
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Remain > rows[j].Remain })
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"accounts":   rows,
		"cached":     true,
		"baseline":   at.IsZero(),
		"fetched_at": at,
		"scanning":   scanning,
		"done":       done,
		"total":      total,
	})
}

// packagesRefresh 显式异步单飞触发全池（启用账号）积分明细刷新。
func (p *Panel) packagesRefresh(w http.ResponseWriter, r *http.Request) {
	started := p.startPackagesRefresh()
	meta := p.packagesMeta()
	msg := "积分构成明细扫描已开始（串行防探测节奏）"
	if !started {
		msg = "积分构成明细正在扫描中"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"started":    started,
		"scanning":   meta.Scanning,
		"done":       meta.Done,
		"total":      meta.Total,
		"fetched_at": meta.FetchedAt,
		"message":    msg,
	})
}

func (p *Panel) startPackagesRefresh() bool {
	p.pkgMu.Lock()
	if p.pkgScanning {
		p.pkgMu.Unlock()
		return false
	}
	p.pkgScanning = true
	p.pkgDone = 0
	p.pkgTotal = 0
	p.pkgMu.Unlock()

	go func() {
		p.pkgRun.Do(func() {
			p.refreshPackagesSync()
		})
	}()
	return true
}

// refreshPackagesSync 真正向启用账号拉取积分包明细，严格跳过禁用账号，结果降序缓存。
func (p *Panel) refreshPackagesSync() []packageRow {
	var active []pool.Status
	for _, s := range p.cfg.Pool.List() {
		if s.Disabled {
			continue
		}
		active = append(active, s)
	}
	out := make([]packageRow, len(active))
	p.pkgMu.Lock()
	p.pkgScanning = true
	p.pkgDone = 0
	p.pkgTotal = len(active)
	p.pkgMu.Unlock()

	p.cfg.Pool.BatchForEachProgress(len(active), func(i int) {
		s := active[i]
		it := packageRow{UID: s.UID, Nickname: s.Nickname, Realm: s.Realm}
		a := p.cfg.Pool.AuthByUID(s.UID)
		if a == nil {
			it.Error = "account not loaded"
			out[i] = it
			return
		}
		packs, remain, size, err := p.cfg.Upstream.CreditPackages(a)
		if err != nil {
			it.Error = err.Error()
			out[i] = it
			return
		}
		it.Packages = packs
		it.Remain = remain
		it.Size = size
		out[i] = it
	}, func(done, total int) {
		p.pkgMu.Lock()
		p.pkgDone = done
		p.pkgTotal = total
		p.pkgMu.Unlock()
	})

	sort.SliceStable(out, func(i, j int) bool { return out[i].Remain > out[j].Remain })
	cached := make([]packageRow, len(out))
	copy(cached, out)
	p.pkgMu.Lock()
	p.pkgCache = cached
	p.pkgAt = time.Now()
	p.pkgScanning = false
	p.pkgDone = len(active)
	p.pkgTotal = len(active)
	p.pkgMu.Unlock()
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}
