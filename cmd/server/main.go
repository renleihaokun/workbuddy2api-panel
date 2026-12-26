// main.go workbuddy2api 入口：加载配置、构建 pool、起调度器与 HTTP 服务。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/apikeys"
	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
	"github.com/linguo2625469/workbuddy2api-panel/internal/channelstat"
	"github.com/linguo2625469/workbuddy2api-panel/internal/credithist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/creditline"
	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/losslog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelavail"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panel"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pricing"
	"github.com/linguo2625469/workbuddy2api-panel/internal/redisstore"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/server"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// appVersion 网关版本（fork 版：面板 + 任务体系），透出到 /panel/api/overview。
//
// 1.42.0-panel 是**重要迁移版本**：内置的 OpenAI Responses API 兼容层
// （POST /v1/responses）已整体移除，该端点现在返回 404。升级步骤、回滚方式与
// 验证命令见 docs/releases.md。
// 1.45.0-panel 是重要迁移版本：上游反代信息强制零出站、凭据合并写、
// 状态文件失败重试与环境代理默认直连。
// 1.46.0-panel 增加三协议搜索入口、统一客户端错误契约与搜索用量面板。
// 1.47.0-panel 重构为编辑式数据账本：四工作区、行详情、预览/classic 路由。
// 1.47.1-panel 修复账号池 CN/Global 域色、单域/窄屏列布局与移动端操作列重叠。
// 1.47.2-panel 修复账号池内部滚动后右侧操作表头脱离、正文列与表头错位。
// 1.48.0-panel 将 v7 编辑式账本切为默认入口，补深链恢复、首屏主题与移动端收口。
// 1.49.0-panel 新增 DeepSeek Fetch 兼容抓取端点（/v1/tools/fetch、/v1/fetch）。
// 1.50.0-panel 面板 UI v8（账本 2.0）：视觉基础收口、账号池首屏上移与抽屉重做、总览与配置页优化、图标侧栏与预览自检。
// 1.51.0-panel 刷新新老模型能力与定价兜底：远端字段优先、空档位/明确 false 不被覆盖，补新模型与历史目录覆盖。
// 1.52.0-panel 重构模型与价格页（v8 全宽账本表 + 详情抽屉）、修复 Global 跨域比价并改为缓存命中价优先、新增持久化模型可用性账本。
// 1.52.1-panel 修复模型页厂商名显示上游内部短代号（如 "f"）的问题，改为规范化/按模型家族推断可读厂商名并支持中英文厂商搜索。
// 1.52.2-panel 聊天转发热路径零拷贝 JSON 重构（保留 64 MiB 请求体上限），消除多模态大请求 23×–30× 内存放大与长流期堆钉死，补充客户端断连短路与防伪造 Content-Length 分块读取。
const appVersion = "1.52.2-panel"

// configSaveMu 串行化面板并发保存，避免两个标签页各自基于旧文件合并后互相覆盖。
var configSaveMu sync.Mutex

// waitGroupHandler 让停机流程在 Shutdown 超时后仍能等待已进入的 handler 收尾。
// 新连接由 Shutdown 关闭；这里只统计已经进入 ServeHTTP 的请求。
type waitGroupHandler struct {
	next     http.Handler
	wg       *sync.WaitGroup
	mu       sync.Mutex
	stopping bool
}

func (h *waitGroupHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()
	h.next.ServeHTTP(w, r)
}

func (h *waitGroupHandler) stopAccepting() {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
}

// usagePathFor 由 state 文件路径推出用量文件路径：同目录、文件名 usage.json。
// 这样 config 里改 state_file 时用量数据跟着走，不需要额外配置项。
func usagePathFor(stateFile string) string { return stateSibling(stateFile, "usage.json") }

// stateSibling 返回与 state 文件同目录的指定文件名路径（相对路径场景回落当前目录）。
// usage.json（用量记录）与 output_probes.json（模型上限探测）共用本规则。
func stateSibling(stateFile, name string) string {
	dir := filepath.Dir(stateFile)
	if dir == "" || dir == "." {
		return name
	}
	return filepath.Join(dir, name)
}

func main() {
	cfgPath := flag.String("config", "config.json", "配置文件路径（默认当前目录 config.json；不存在时自动生成推荐配置）")
	hashPassword := flag.Bool("hash-password", false, "从标准输入读取一行控制台密码，输出 PBKDF2 哈希后退出")
	tlsProbe := flag.String("tls-probe", "", "诊断模式：连接 host:port 并打印 TLS 版本/密钥交换/证书链后退出")
	tlsProbeInsecure := flag.Bool("tls-probe-insecure", false, "配合 -tls-probe：跳过证书校验（自签源站诊断用）")
	flag.Parse()

	if *hashPassword {
		runHashPassword()
		return
	}
	if *tlsProbe != "" {
		runTLSProbe(*tlsProbe, *tlsProbeInsecure)
		return
	}
	log.Printf("go runtime: %s", runtime.Version())

	cfg, err := Load(*cfgPath)
	if err != nil {
		// errors.Is 才能看穿 Load 里 fmt.Errorf("%w") 的包装；os.IsNotExist 不行。
		if errors.Is(err, fs.ErrNotExist) {
			// 首次运行：目录下没有配置 → 自动落一份推荐配置（含随机 api_key）再加载。
			// 双击 exe / 裸跑 docker 即开，无需先手工复制样例。
			// 密钥只写入 config.json（0600），日志不再打印明文，避免 journald /
			// docker logs 长期留一份可直接使用的凭据。
			if _, werr := WriteDefault(*cfgPath); werr == nil {
				log.Printf("config %s 不存在，已生成推荐配置（密钥已写入该文件，请打开查看或自行修改）", *cfgPath)
				cfg, err = Load(*cfgPath)
			}
			if err != nil {
				// 生成失败（目录只读等）：退回纯默认 + env（旧行为兜底），不阻塞启动。
				log.Printf("config %s not found (auto-generate failed), using defaults+env: %v", *cfgPath, err)
				cfg, err = Load("")
			}
		}
		if err != nil {
			log.Fatalf("load config: %v", err)
		}
	}

	auths, err := auth.LoadDir(cfg.AuthDir)
	if err != nil {
		log.Fatalf("load auths: %v", err)
	}
	log.Printf("loaded %d account(s) from %s", len(auths), cfg.AuthDir)

	// redisstore：未配置/连接失败 → Noop（纯内存模式，一切功能照常）。
	store := redisstore.New(cfg.Upstash.URL, cfg.Upstash.Token)

	p := pool.New(cfg.StateFile)
	// 停机序：先 pool.Close()（最后一次 Flush → SaveState 已提交到 store），
	// 再 store.Close() 排空在途异步写（最后一笔 Redis 镜像必须写完才关连接）。
	defer func() {
		p.Close()
		_ = store.Close()
	}()
	p.SetStore(store)
	p.RestoreFromSnapshot() // 择新恢复：Redis 快照比本地新才采用，否则本地优先
	p.SyncToDir(auths)      // 与 auths 目录对齐：新账号加入、已删除文件账号剔除（状态保留）

	// 熔断器 + 在途上限（含 global 分档）+ 连败降权 + 闲置补偿调优（从 config 注入，
	// 非正值回退默认）。
	p.SetBreaker(cfg.Pool.BreakerThreshold, cfg.BreakerCooldownDur, cfg.BreakerCooldownMaxD)
	p.SetMaxInFlight(cfg.Pool.MaxInFlight)
	p.SetMaxInFlightGlobal(cfg.Pool.MaxInFlightGlobal) // global 域 WAF 风控分档（P1-1）
	p.SetBatchConcurrency(cfg.Pool.BatchConcurrency)   // 控制面批量任务账号并发上限
	p.SetBatchDelay(cfg.BatchDelayMinDur, cfg.BatchDelayMaxDur)
	p.SetDegrade(cfg.Pool.DegradeThreshold, cfg.DegradeCooldownDur, cfg.DegradeCooldownMaxD)
	p.SetSoftRateMax(cfg.SoftRateMaxDur)                 // 软冷却指数退避封顶（soft_rate_max，默认 2h）
	p.SetCostExploreInterval(cfg.CostExploreIntervalDur) // costTier 探索窗口（issue #136，默认 30m；0 关停）
	p.SetCreditFloor(cfg.Pool.CreditFloor)               // 积分保底（默认 0 = 关闭）
	p.SetWeights(cfg.Pool.IdleWeightPerHour, cfg.Pool.IdleWeightMax)
	p.SetPreferExpiring(cfg.Pool.PreferExpiring)
	p.SetCrossDomainFallback(cfg.Pool.CrossDomainFallback)           // 裸名跨域回退（issue #135，默认关闭）
	p.SetCrossDomainModelFallback(cfg.Pool.CrossDomainModelFallback) // 同名模型跨域回退（默认关闭）
	p.SetBatchDeadGate(cfg.Pool.BatchDeadThreshold, cfg.BatchDeadWindowDur)
	_ = p.SetScheduling(cfg.Pool.Strategy, cfg.Pool.AccountOrder)

	// 会话粘性路由（可配关闭）。
	var sessRouter *session.Router
	redisMode := "noop"
	if _, ok := store.(redisstore.Noop); !ok {
		redisMode = "upstash"
	}
	if cfg.SessionSticky.Enabled {
		sessRouter = session.New(session.Config{
			TTL:        cfg.SessionTTL,
			GCInterval: cfg.SessionGCInterval,
			Store:      store,
			Available:  p.AvailableUIDs,
			// realm 感知闭包：带前缀模型名按 realm 过滤可用账号（跨 realm 不泄漏）；
			// 裸名走 cn（现状零回归）。闭包内部 resolveModel 剥前缀，再按 realm 过滤。
			AvailableForModel: realmAwareAvailableForModel(p),
		})
		sessRouter.LoadFromStore() // 启动时从 Redis 恢复粘性（读操作仅此处）
		sessRouter.StartGC()
		defer sessRouter.StopGC()
	}
	sessCount := func() int {
		if sessRouter != nil {
			return sessRouter.Count()
		}
		return 0
	}

	up := upstream.New()
	up.SetEnvProxy(cfg.Upstream.EnvProxy)

	// 积分保底的「收费」兜底判据：接上游模型目录的积分倍率表。本地实测台账无观测
	// 时用它判收费——否则「没学过」恒等于「放行」，高价新模型会把触底号一笔打穿
	// （kimi-k3-1 实案：全池无观测 → 保底全放行 → 两笔打穿并硬冷却到次日 04:00）。
	// 位于 up 装配之后：倍率表由探测下发，闭包每次调用读实时快照。
	p.SetModelRateOf(func(realm, model string) string { return up.ModelRate(realm, model) })

	// 短 RPC 总时长上限（refresh/checkin/balance/FetchModels），语义不变。
	up.HTTP.Timeout = time.Duration(cfg.Upstream.TimeoutSeconds) * time.Second
	// 401 求证的同号节流窗口（config pool.session_verify_interval，热改见 saveConfig）。
	// 装配期先注入一次：否则首轮请求会先用 upstream 内置默认（60s）——值相同，
	// 但显式注入让"配置即真相"这条链完整。
	up.SetSessionVerifyInterval(cfg.SessionVerifyIntervalDur)
	// 聊天 SSE 首字节前（响应头）上限：cfg 已 normalize（缺省回落 timeout_seconds）。
	up.SetResponseHeaderTimeout(time.Duration(cfg.Upstream.HeaderTimeoutSeconds) * time.Second)
	// 聊天 SSE 流中空闲上限（S3 空闲监控读取）。
	up.IdleTimeout = time.Duration(cfg.Upstream.IdleTimeoutSeconds) * time.Second
	up.SanitizeFingerprints.Store(cfg.Features.SanitizeBlacklistFingerprints)
	// 出站 UA 与归属头（issue #42 + 上游同步）：
	// UserAgent 非空则完全覆盖；ClientVersion/CliVersion 缺省对齐官方形态；
	// ClientName 非空时 chat 路径注入 X-IDE-* 四头（用量归因对齐官方桌面端）。
	up.UserAgent = cfg.Upstream.UserAgent
	up.ClientVersion = cfg.Upstream.ClientVersion
	up.CliVersion = cfg.Upstream.CliVersion
	up.ClientName = cfg.Upstream.ClientName
	up.DeviceToken = cfg.Upstream.DeviceToken
	up.DeviceTokenFile = cfg.Upstream.DeviceTokenFile
	up.SetLegacyCatalogProbe(cfg.Upstream.LegacyCatalogProbe)
	// 出站身份模式（capture 对齐真机 / legacy 逐字节还原改造前）。
	// normalize 已校验过枚举，这里解析不会失败。
	if mode, err := upstream.ParseIdentityMode(cfg.Upstream.IdentityMode); err == nil {
		up.SetIdentityMode(mode)
		if mode == upstream.ModeLegacy {
			log.Printf("出站身份：legacy 模式（还原改造前形态，非默认）")
		}
	}
	// global realm 路由（config global 段）：上游侧开关（第一道闸）+ base 覆盖；
	// auth 侧开关（auth.SetGlobalEnabled）是第二道闸，两者同 config global.enabled。
	up.GlobalEnabled = cfg.Global.Enabled
	up.ChatBaseGlobal = cfg.Global.ChatBase
	up.BillingBaseGlobal = cfg.Global.BillingBase
	applyCNChatBase(up, cfg)
	auth.SetGlobalEnabled(cfg.Global.Enabled)
	// DNS：Android 没有 /etc/resolv.conf，Go 的纯 Go 解析器会退回 127.0.0.1/::1，
	// 于是查任何域名都变成"连本机 53 端口"（dial tcp: lookup copilot.tencent.com
	// on [::1]:53: connection refused）。配了 dns_servers / WB2A_DNS 就显式指定。
	if len(cfg.DNSServers) > 0 {
		d := upstream.NewDNSDialer(cfg.DNSServers)
		up.SetDNSDialer(d)
		// 推送 webhook / Upstash 镜像等走 http.DefaultTransport，一并换掉
		if t, ok := http.DefaultTransport.(*http.Transport); ok {
			t.DialContext = d.DialContext
		}
		log.Printf("DNS: 出站解析用 %v（不走系统 /etc/resolv.conf）", cfg.DNSServers)
	}
	// model.json 本地缓存接线（context_length/max_output_tokens 四级查找链第 3 级）：
	// 数据目录与 state.json 同风格（Docker volume 持久化路径）。首次缺失/损坏自动
	// 回落仓库内嵌种子；models.dev 按需拉取成功后原子写回。
	upstream.SetModelCatalogPath(stateSibling(cfg.StateFile, "model.json"))

	sch := scheduler.New(scheduler.Config{
		Pool:           p,
		Upstream:       up,
		CheckinHours:   cfg.Schedule.CheckinHours,
		TravelHours:    cfg.Schedule.TravelHours,
		ActivityHours:  cfg.Schedule.ActivityHours,
		KeepaliveHours: cfg.Schedule.KeepaliveHours,
		BlackcatHours:  cfg.Schedule.BlackcatHours,
		GrowthHours:    cfg.Schedule.GrowthHours,
		// 快过期积分优先消耗：签到/余额刷新按此窗口分桶（issue:积分过期）。
		ExpiringSoonWindow: cfg.ExpiringSoonDur,
		CheckinDisabled:    !cfg.Schedule.CheckinEnabled,
		TravelDisabled:     !cfg.Schedule.TravelEnabled,
		ActivityDisabled:   !cfg.Schedule.ActivityEnabled,
		KeepaliveDisabled:  !cfg.Schedule.KeepaliveEnabled,
		BlackcatDisabled:   !cfg.Schedule.BlackcatEnabled,
		GrowthDisabled:     !cfg.Schedule.GrowthEnabled,
		// 保号类四任务是否覆盖禁用账号（缺省 false = 禁用即跳过，保持既有行为）。
		IncludeDisabledInTasks: cfg.Schedule.IncludeDisabledInTasks,
		// 按账号的分钟级抖动窗口：单出口 IP 下让各账号错开整点（nil = 默认 45）。
		JitterMinutes: cfg.Schedule.JitterMinutes,
		// 夜间静默窗口：仅暂停高频余额刷新与任务补领清扫（"" = 关闭）。
		QuietHours: *cfg.Schedule.QuietHours,
		// 定时保活临期刷新阈值（默认 168h=7d；0 = 总是刷新）。
		KeepaliveRenewBefore: cfg.KeepaliveRenewBeforeDur,
		BatchDelayMin:        cfg.BatchDelayMinDur,
		BatchDelayMax:        cfg.BatchDelayMaxDur,
	})
	lossLogPath := stateSibling(cfg.StateFile, "account-loss.jsonl")
	lossLog := losslog.New(lossLogPath)
	p.SetLossObserver(func(ev pool.LossEvent) {
		lossLog.Record(losslog.EntryFromAuth(ev.Event, ev.UID, ev.Reason, ev.Auth))
	})
	log.Printf("[losslog] 账号失效台账：%s", lossLogPath)
	if cfg.Pool.BatchDeadThreshold > 0 {
		log.Printf("[pool] 批量失活熔断阈值：%s 内 %d 个账号", cfg.Pool.BatchDeadWindow, cfg.Pool.BatchDeadThreshold)
	}
	p.SetBatchDeadTripHook(func(count int, window time.Duration) {
		sch.SetBatchPaused(true, fmt.Sprintf("%s 内 %d 个账号判 session_dead", window, count))
	})
	switch {
	case !cfg.Schedule.CheckinEnabled:
		log.Printf("签到已禁用（schedule.checkin_enabled=false）")
	default:
		log.Printf("签到已启用：%v 点（签到 + 余额查询解冻）", cfg.Schedule.CheckinHours)
	}
	switch {
	case !cfg.Schedule.TravelEnabled:
		log.Printf("猫猫旅行已禁用（schedule.travel_enabled=false）")
	default:
		log.Printf("猫猫旅行已启用：%v 点（独立排程：领养 / 派出 / 领奖）", cfg.Schedule.TravelHours)
	}
	switch {
	case !cfg.Schedule.ActivityEnabled:
		log.Printf("活跃上报已禁用（schedule.activity_enabled=false）")
	default:
		log.Printf("活跃上报已启用：%v 点（每日 1 次，点亮连登 + 解锁 first_buddy）", cfg.Schedule.ActivityHours)
	}
	if !cfg.Schedule.KeepaliveEnabled {
		log.Printf("token 保活已禁用（schedule.keepalive_enabled=false）")
	} else {
		log.Printf("token 保活已启用：%v 点（临期阈值 keepalive_renew_before=%s）", cfg.Schedule.KeepaliveHours, cfg.Schedule.KeepaliveRenewBefore)
	}
	switch {
	case !cfg.Schedule.BlackcatEnabled:
		log.Printf("夜猫子已禁用（schedule.blackcat_enabled=false）")
	default:
		log.Printf("夜猫子已启用：%v 点（23:00–08:00 窗口 glm-5.2 对话补足）", cfg.Schedule.BlackcatHours)
	}
	switch {
	case !cfg.Schedule.BalanceRefreshEnabled:
		log.Printf("余额后台刷新已禁用（schedule.balance_refresh_enabled=false）")
	case cfg.BalanceRefreshInterval > 0:
		log.Printf("余额后台刷新：每 %s（签到时点照常额外刷新）", cfg.BalanceRefreshInterval)
	}
	switch {
	case !cfg.Schedule.TaskSweepEnabled:
		log.Printf("任务补领清扫已禁用（schedule.task_sweep_enabled=false）")
	case cfg.TaskSweepInterval > 0:
		log.Printf("任务补领清扫：每 %s（补领已达标未领的成长任务奖励）", cfg.TaskSweepInterval)
	}
	if cfg.Schedule.IncludeDisabledInTasks {
		log.Printf("保号任务覆盖禁用账号（schedule.include_disabled_in_tasks=true）：手动禁用号仍签到 / 活跃 / 保活 / 刷新余额，session_dead/banned 终态号始终跳过（不参与选号）")
	}
	if *cfg.Schedule.QuietHours != "" {
		log.Printf("高频轮询夜间静默窗口：%s（余额刷新与任务补领清扫在窗口内休眠；签到/保活/成长队列与手动触发不受影响）", *cfg.Schedule.QuietHours)
	} else {
		log.Printf("高频轮询夜间静默窗口已关闭（schedule.quiet_hours=off）")
	}
	// 模型 ID 展示风格：slash 时为 registry 驱动的客户端（Cherry Studio 等）服务；
	// 只改列表/面板展示，请求侧两种写法永远都接受，出站仍只发裸名。
	if cfg.Models.IDStyle == string(modelid.StyleSlash) {
		log.Printf("[models] 模型列表使用斜杠写法 cn/model（models.id_style=slash；仅影响 /v1/models 与面板显示）")
	}

	// 管理面板日志镜像：标准 log（stderr）与 chat 表格日志（stdout）双路复制进
	// 面板环形缓冲，供 /panel/api/logs 读取；控制台输出行为完全不变。
	// live 承载可热改字段（api_key/soft_rate/脱敏开关），面板保存配置时在线替换。
	live := livecfg.New(livecfg.Snapshot{
		APIKey:                cfg.APIKey,
		EnvAPIKeyOverride:     cfg.EnvAPIKeyOverride,
		PanelAuth:             cfg.PanelAuthRuntime,
		SoftCooldown:          cfg.SoftRateDur,
		SanitizeFingerprints:  cfg.Features.SanitizeBlacklistFingerprints,
		SystemAsUserFallback:  cfg.Features.SystemAsUserFallback,
		RecordClientInfo:      cfg.Logging.RequestClientInfo,
		HiddenModels:          livecfg.NormalizeHiddenModels(cfg.Models.Hidden),
		ModelIDStyle:          modelid.StyleOf(cfg.Models.IDStyle),
		RealmNamePrefix:       cfg.Models.RealmNamePrefix,
		VerifySessionOn401:    cfg.Pool.VerifySessionOn401,
		SessionVerifyInterval: cfg.SessionVerifyIntervalDur,
	})
	// 用量记录器：与 state 文件同目录，随 state_file 配置一起搬移。
	// datapath 由 state 文件路径推出，避免再加一个配置项。
	usagePath := usagePathFor(cfg.StateFile)
	rec := usage.New(usagePath)
	rec.Start()
	defer rec.Stop()
	log.Printf("[usage] 逐请求用量记录已启用: %s (%s)", usagePath, rec.Describe())

	// 官方牌价表（面板「已省」折算，只做展示）：与 usage.json 同目录、同一条
	// state_file 推导规则，不新增配置项。文件缺失 = 用内置种子牌价（正常形态），
	// 手改 prices.json 后面板刷新即生效（Store 按 mtime 热重载）。
	pricesPath := stateSibling(cfg.StateFile, "prices.json")
	prices := pricing.NewStore(pricesPath)
	if m := prices.Meta(); m.Enabled {
		log.Printf("[pricing] 官方牌价 %d 个模型（来源 %s，快照 %s，文件 %s）；峰谷价：%v",
			m.Models, m.Source, m.Updated, pricesPath, m.PeakModels)
		if m.Error != "" {
			log.Printf("[pricing] 牌价文件加载失败（沿用上一版）：%s", m.Error)
		}
	}

	// 请求指标始终启用；JSONL 归档只写脱敏元数据，写盘失败不影响聊天请求。
	requestLog := reqlog.New(reqlog.Config{
		Dir:           stateSibling(cfg.StateFile, "request-logs"),
		Enabled:       cfg.Logging.RequestArchiveEnabled,
		RetentionDays: cfg.Logging.RequestRetentionDays,
		MaxBytes:      int64(cfg.Logging.RequestArchiveMaxMB) << 20,
	})
	defer requestLog.Close()
	rs := requestLog.Snapshot().Archive
	if rs.Enabled {
		log.Printf("[reqlog] 请求指标已启用；JSONL 归档 %s（保留 %d 天，上限 %d MiB）",
			rs.Dir, cfg.Logging.RequestRetentionDays, cfg.Logging.RequestArchiveMaxMB)
	} else {
		log.Printf("[reqlog] 请求指标已启用；JSONL 归档已关闭")
	}

	// 实测积分单价账本：逐请求存充分统计量，面板据此反推输入/缓存/输出三档
	// 积分单价。只做观测展示，不参与选号/计费/credit-floor；文件与 state 同目录，
	// 不新增配置项。账本为空时从最近 N 天请求归档回填一次，首次上线立刻有曲线。
	creditPricePath := stateSibling(cfg.StateFile, "credit-prices.json")
	creditPrice := creditprice.New(creditPricePath)
	if creditPrice.Len() == 0 {
		days := cfg.Logging.RequestRetentionDays
		if days <= 0 {
			days = 7
		}
		from := time.Now().AddDate(0, 0, -days)
		start := time.Now()
		n, err := requestLog.ScanArchive(from, time.Time{}, 500_000, func(e reqlog.Event) {
			if e.Model == "" {
				return
			}
			hasCache := e.CacheKnown || e.CacheHitTokens > 0 || e.CacheMissTokens > 0
			creditPrice.Observe(creditprice.Sample{
				Time: e.Time, Realm: e.Realm, Model: e.Model,
				PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens,
				CacheHitTokens: e.CacheHitTokens, CacheMissTokens: e.CacheMissTokens,
				HasCacheTokens: hasCache,
				Credit:         e.Credit, HasCredit: e.HasCredit,
			})
		})
		if err != nil {
			log.Printf("[creditprice] 从请求归档回填失败（继续用现有账本）: %v", err)
		} else {
			log.Printf("[creditprice] 从请求归档回填 %d 个事件（自 %s，耗时 %v）",
				n, from.Format("2006-01-02 15:04"), time.Since(start).Round(time.Millisecond))
			if n >= 500_000 {
				log.Printf("[creditprice] 回填达到 50 万条上限，更早的事件未回填（曲线仍会按新请求更新）")
			}
		}
	}
	creditPrice.Rollup(time.Now())
	creditPrice.Start()
	defer creditPrice.Stop()
	log.Printf("[creditprice] 实测积分单价已启用: %s (%s)", creditPricePath, creditPrice.Describe())

	// 模型实测可用性台账：跨重启保留各 (域, 模型) 的成功与 11158/11102 拒答结论，
	// 解决内存最近 100 条滑动窗口和 6-24h 临时负缓存过期后 Global 模型掉回「待验证」的问题。
	modelAvailPath := stateSibling(cfg.StateFile, "model-availability.json")
	modelAvail := modelavail.New(modelAvailPath)
	if !modelAvail.LoadedFromDisk() && modelAvail.Len() == 0 {
		backfillStart := time.Now()
		usageSeeded := make(map[string]struct{})
		for _, st := range rec.ModelSuccessStats() {
			modelAvail.ObserveSuccessBatch(st.Realm, st.Model, st.Successes, st.LastAt)
			sr, sm, explicit := modelid.Split(st.Model)
			r := strings.ToLower(strings.TrimSpace(st.Realm))
			m := strings.TrimSpace(st.Model)
			if explicit {
				if r == "" {
					r = sr
				}
				m = sm
			}
			if r != modelid.RealmGlobal {
				r = modelid.RealmCN
			}
			if m != "" {
				usageSeeded[r+"\x00"+m] = struct{}{}
			}
		}
		scanned, err := requestLog.ScanArchive(time.Time{}, time.Time{}, 500_000, func(e reqlog.Event) {
			if e.Path != reqlog.AggregateUpstreamPath && e.Path != reqlog.AggregateResponsesPath {
				return
			}
			if e.Model == "" || e.Model == "(unknown)" {
				return
			}
			if e.OK || e.Outcome == reqlog.OutcomeSuccess {
				sr, sm, explicit := modelid.Split(e.Model)
				r := strings.ToLower(strings.TrimSpace(e.Realm))
				m := strings.TrimSpace(e.Model)
				if explicit {
					if r == "" {
						r = sr
					}
					m = sm
				}
				if r != modelid.RealmGlobal {
					r = modelid.RealmCN
				}
				if _, seen := usageSeeded[r+"\x00"+m]; seen {
					modelAvail.ObserveSuccessTime(e.Realm, e.Model, e.Time)
				} else {
					modelAvail.ObserveSuccess(e.Realm, e.Model, e.Time)
				}
			} else if e.ErrKind == "model_blocked" {
				modelAvail.ObserveBlocked(e.Realm, e.Model, "model_blocked", e.Time)
			}
		})
		if err != nil {
			log.Printf("[modelavail] 从请求归档回填失败（继续用现有台账）: %v", err)
		}
		now := time.Now()
		for _, lock := range p.ModelLockView() {
			if lock.State != "locked" {
				continue
			}
			modelAvail.ObserveBlocked(lock.Realm, lock.Model, lock.Reason, now)
		}
		modelAvail.Flush()
		log.Printf("[modelavail] 首次回填完成（扫描 %d 条归档事件，耗时 %v）", scanned, time.Since(backfillStart).Round(time.Millisecond))
	}
	modelAvail.Start()
	defer modelAvail.Stop()
	log.Printf("[modelavail] 模型可用性台账已启用: %s (%s)", modelAvailPath, modelAvail.Describe())

	// 积分历史：把每次真实查到的余额与上一次比对，变动即留痕（新账号首次只建
	// 基线）。挂载在余额查询路径上（upstream 的余额观察者），签到 / 活跃上报 /
	// 旅行 / 保活 / 面板手动刷新全覆盖——上游只在少数渠道落金额日志，比对余额
	// 是唯一可靠的口径。与 state/usage/request-logs 同目录，随 state_file 搬移。
	creditHist := credithist.New(stateSibling(cfg.StateFile, "credit-history.json"), 2000)
	up.SetCreditObserver(creditHist.Observe)
	log.Printf("[credithist] 积分历史已启用: %s", stateSibling(cfg.StateFile, "credit-history.json"))

	// 积分走势：余额后台刷新 / 签到结束时采样一次「全池剩余积分合计 + 分域合计」，
	// 落盘成一条时间线供面板折线图。与 credithist 的分工：后者记「谁变了多少」
	// （逐账号变动流水），前者记「整池还剩多少」（可画趋势）。同目录、随 state 搬移。
	creditTrend := creditline.New(stateSibling(cfg.StateFile, "credit-trend.json"), 0)
	// 落盘是 30 分钟节流（见 creditline.flushEvery）：优雅停机时把内存里还没到
	// 窗口的采样点刷下去，避免每次重启都丢最近半小时的走势。
	defer creditTrend.Flush()
	sch.SetCreditTrendHook(func() {
		pnt := creditline.Snapshot(p.List())
		// 空池不落点：否则会画出一条从 0 开始的假曲线（重启后池还没加载完也会触发）。
		if pnt.Accounts == 0 {
			return
		}
		creditTrend.Add(pnt)
	})
	log.Printf("[creditline] 积分走势采样已启用: %s（余额刷新/签到结束后落点）",
		stateSibling(cfg.StateFile, "credit-trend.json"))

	// 反代通道事件计数器：把「上游拦了几次、我们用什么手段救回来」按小时累计，
	// 落盘后跨重启保留。与请求归档的分工见 internal/channelstat 的包注释。
	channelStats := channelstat.New(stateSibling(cfg.StateFile, "channel-stats.json"))
	channelStats.Start()
	defer channelStats.Stop()
	// 上游改写（developer→system 归一、指纹清洗）经回调上报；未注入时零开销。
	up.SetChannelEvents(channelStats.IncN)
	log.Printf("[channelstat] 反代通道事件计数器已启用: %s", stateSibling(cfg.StateFile, "channel-stats.json"))

	keyStorePath := stateSibling(cfg.StateFile, "api-keys.json")
	keyStore := apikeys.NewStore(keyStorePath)
	keyStore.Start()
	defer keyStore.Stop()

	pn := panel.New(panel.Config{
		Pool:              p,
		Usage:             rec,
		Pricing:           prices,
		CreditPrice:       creditPrice,
		ModelAvail:        modelAvail,
		RequestLog:        requestLog,
		Upstream:          up,
		Scheduler:         sch,
		AuthDir:           cfg.AuthDir,
		APIKeys:           keyStore,
		EnvAPIKeyOverride: cfg.EnvAPIKeyOverride,
		ClearLegacyAPIKey: func() error {
			_, err := saveConfig([]byte(`{"api_key":""}`), *cfgPath, live, p, up, sch)
			return err
		},
		APIKey:      cfg.APIKey,
		Auth:        cfg.PanelAuthRuntime,
		SessionFile: stateSibling(cfg.StateFile, "panel-sessions.json"),
		RedisMode:   redisMode,
		StickyCount: sessCount,
		Version:     appVersion,
		Live:        live,
		// 模型上限探测数据（scripts/probe_max_tokens.py --panel-out 写入）：
		// 与 state 文件同目录，缺省 data/output_probes.json。
		ProbeFile:  stateSibling(cfg.StateFile, "output_probes.json"),
		ConfigPath: *cfgPath,
		LoadConfig: func() (any, error) {
			return Load(*cfgPath)
		},
		SaveConfig: func(raw []byte) ([]string, error) {
			return saveConfig(raw, *cfgPath, live, p, up, sch)
		},
		// 积分历史账本（只读展示；写入由上面的余额观察者完成）。
		CreditHistory: creditHist,
		// 积分走势采样账本（只读展示；写入由上面的 scheduler 回调完成）。
		CreditTrend: creditTrend,
		// 反代通道事件计数器（只读展示；写入由网关决策点与上游改写回调完成）。
		ChannelStats: channelStats,
		// 列表 ID 风格与名称前缀：运行期以 livecfg 快照为准（热生效），此处供
		// Live 为 nil 的测试路径。
		ModelsIDStyle:         cfg.Models.IDStyle,
		ModelsRealmNamePrefix: cfg.Models.RealmNamePrefix,
	})
	// 成长任务队列每日自动执行（与「执行全部待办」同管线）：Sequential 族零点解锁后
	// 无需手动扫描；hook 返回即启动（异步执行），已在跑时内部跳过。
	sch.SetGrowthHook(pn.RunGrowthQueueOnce)
	// 清扫回调返回统计汇总（测试/日志可观测），调度器 hook 只要求 func()：
	// 这里收掉返回值——汇总已由 panel 侧内部日志输出；定时清扫走带 401 中止信号的 hook。
	sch.SetTaskSweepHook(func() { pn.RunTaskSweepOnce() })
	sch.SetTaskSweepScheduledHook(func() bool { return pn.RunTaskSweepScheduled().Aborted401 })
	log.SetOutput(io.MultiWriter(os.Stderr, pn.Logs()))
	server.SetChatLogOutput(io.MultiWriter(os.Stdout, pn.Logs()))

	h := server.NewHandler(server.Config{
		Pool:         p,
		Upstream:     up,
		Version:      appVersion,
		APIKey:       cfg.APIKey,
		APIKeys:      keyStore,
		Session:      sessRouter,
		StickyCount:  sessCount,
		RedisMode:    redisMode,
		SoftCooldown: cfg.SoftRateDur,
		// 401 求证（pool.verify_session_on_401）与节流窗口：运行期以 livecfg 为准，
		// 这里同时填静态值，供 Live 为 nil 的裸用/测试路径。
		VerifySessionOn401:    cfg.Pool.VerifySessionOn401,
		SessionVerifyInterval: cfg.SessionVerifyIntervalDur,
		Panel:                 pn,
		Live:                  live,
		Usage:                 rec,
		CreditPrice:           creditPrice,
		ModelAvail:            modelAvail,
		RequestLog:            requestLog,
		PromptMode:            cfg.Prompt.Mode,
		PromptText:            cfg.PromptText,
		// system→user 伪装重试开关；运行期以 livecfg 为准，这里供 Live 为 nil 的
		// 裸用/测试路径拿到同一缺省值。
		SystemAsUserFallback: cfg.Features.SystemAsUserFallback,
		// 来源记录开关经 livecfg 热生效；此处同时填静态字段，供 Live 为 nil 的
		// 裸用/测试路径拿到同一缺省值。
		RecordClientInfo: cfg.Logging.RequestClientInfo,
		// handler 侧第三道闸（global realm）：false（显式逃生门）时不列 global: 模型名。
		GlobalEnabled: cfg.Global.Enabled,
		// 模型黑名单原始条目；运行期以 livecfg 快照为准（热生效），此处供
		// Live 为 nil 的裸用/测试路径。
		ModelsHidden: cfg.Models.Hidden,
		// 列表 ID 风格与名称前缀：运行期以 livecfg 快照为准（热生效），此处供
		// Live 为 nil 的裸用/测试路径。
		ModelsIDStyle:         cfg.Models.IDStyle,
		ModelsRealmNamePrefix: cfg.Models.RealmNamePrefix,
		// 同名模型跨域回退的目录判据：每域最近一次成功探测的模型名快照
		// （upstream/catalog.go，只读、零上游调用）。
		ModelCatalog: up.CatalogModelState,
		// 反代通道事件计数器（11-128 / 搬移 / 限流 / 流中断…，与请求终态无关）。
		ChannelStats: channelStats,
	})
	panel.SetLoginEnvProxy(cfg.Upstream.EnvProxy)

	// 反代劣化看板的「当前状态」源：degradeGate / systemModeGate 都是 handler 的
	// 进程内私有状态，面板在 handler 之前构造，故此处事后接线（同 SetGrowthHook 风格）。
	// 进程内字段与跨重启累计字段一并给出，看板据此区分「本进程」与「历史累计」。
	pn.SetDegradeState(func() panel.DegradeState {
		st := h.ChannelState()
		return panel.DegradeState{
			Active:        st.Active,
			Until:         st.Until,
			LearnedNow:    st.LearnedNow,
			LearnedTotal:  st.LearnedTotal,
			DegradeLastAt: st.DegradeLastAt,
			Mode:          st.Mode,
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pn.StartRetry(ctx, 30*time.Second)
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		sch.Run(ctx)
	}()
	sch.StartBalanceRefresh(ctx, cfg.BalanceRefreshInterval)
	sch.StartTaskSweep(ctx, cfg.TaskSweepInterval)

	// 启动即预热并周期刷新模型目录与积分倍率表：倍率/目录只在 FetchModels / RefreshGlobalModelInfos
	// 成功时写入，若长时间无人访问 /v1/models 或面板模型页，catalogTTL 过期会让
	// CatalogModelState 回落 CatalogUnknown，进而阻断跨域模型回退（cross_domain_model_fallback）。
	// 异步执行：不阻塞监听启动；失败仅记日志，3h 周期循环会持续保活。
	go startModelCatalogRefresh(ctx, up, p, modelCatalogRefreshInterval, modelCatalogRefreshCooldown)

	var handlerWG sync.WaitGroup
	trackedHandler := &waitGroupHandler{next: h, wg: &handlerWG}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           trackedHandler,
		ReadHeaderTimeout: 30 * time.Second,
		// ReadTimeout 覆盖整个请求读取（含 body 上传）：防慢速 body 拖死连接。
		// 请求体受 64 MiB 安全网限制。缺省 300s（issue #100：旧固定
		// 60s 会掐掉大上下文/文件块经反代链的慢速上传，客户端收到
		// 400 "read body: ... i/o timeout"）；server.read_timeout="0" 显式关闭。
		// 改动需重启进程。
		ReadTimeout: cfg.ServerReadTimeoutDur,
		// IdleTimeout keep-alive 空闲连接回收：配合 chat 出站 ctx 传播防连接泄漏堆积。
		// 注意：SSE 流式响应期间连接非空闲，不受此项掐断；不设全局 WriteTimeout
		// （长流式生成合法时长可达数分钟，全局 WriteTimeout 会误杀在途 SSE）。
		IdleTimeout: 120 * time.Second,
	}
	defer pn.FlushSessions()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		up.SetShuttingDown(true)
		trackedHandler.stopAccepting()
		// 覆盖一次正在 refresh 的 HTTP handler（30s 网络 + 落盘重试）以及
		// 最长等待 refresh 跨进程锁的删号请求，避免进程在轮换后、落盘前退出。
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("http graceful shutdown: %v", err)
			// 超时后先 Close 取消仍在读 SSE 的连接，避免长流把 handlerWG
			// 拖成无界等待；refresh 使用自己的 30s/7s 网络超时，仍给 10s
			// 余量把最后一张 RT 落盘。systemd 的 TimeoutStopSec 是最终兜底。
			_ = srv.Close()
			done := make(chan struct{})
			go func() {
				handlerWG.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				log.Printf("http handlers still active after shutdown timeout; exiting")
			}
		}
	}()

	totKeys, enKeys := keyStore.Counts()
	if keyStore.PersistBlocked() {
		log.Printf("ERROR: [apikeys] 密钥文件读取/解析失败，已进入写入保护与 fail-closed 鉴权模式（托管密钥校验一律返回 401，仅兼容 api_key 若非空仍可用），请修复或从备份恢复。")
	} else if cfg.APIKey == "" && totKeys == 0 {
		log.Printf("WARN: 未配置网关 API Key（api_key 为空且无托管密钥）—— /v1/* 与 /status 不鉴权，任何能访问 %s 的人都能调用接口。"+
			"请在面板「API 密钥」新建密钥或设置 api_key。", cfg.Listen)
	} else if cfg.APIKey == "" && totKeys > 0 && enKeys == 0 {
		log.Printf("WARN: 托管 API Key 共 %d 把但当前全部已停用（且无兼容 api_key）—— 网关 /v1/* 与 /status 将一律返回 401（fail-closed）直至至少启用一把密钥。", totKeys)
	}
	logPanelAuth(cfg)
	log.Printf("workbuddy2api listening on %s (managed_keys=%d/%d, legacy_api_key=%v)，管理面板 http://127.0.0.1%s/panel/",
		cfg.Listen, enKeys, totKeys, cfg.APIKey != "", panelListenPath(cfg.Listen))
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
	// ListenAndServe 返回不代表在途 handler 已退出；必须等 Shutdown 完成，
	// 否则可能在 SaveAtomicLocked 尚未结束时进入 defer flush / 进程退出。
	<-shutdownDone
	// HTTP 停止后不再接收新请求；等定时任务、手动批量任务和周期刷新把在途凭证写回，
	// 再由 defer 按 逆序 flush pool/usage/API key/会话/Redis。
	<-schedDone
	sch.Wait()
	log.Printf("bye")
}

const (
	// modelCatalogRefreshInterval / modelCatalogRefreshCooldown 后台周期保活模型目录
	// 与积分倍率表的频率与防抖窗口：小于 catalogTTL（6h），
	// 确保整夜无 /v1/models 流量时跨域模型回退依然持有有效目录快照，同时大幅压低后台探测频次。
	modelCatalogRefreshInterval = 3 * time.Hour
	modelCatalogRefreshCooldown = 2 * time.Hour
	// maxWarmAccountsPerRealm 单域预热/保活最多顺延尝试的账号数：首号失败时容错到下一号，
	// 同时避免上游全区 5xx 时一次打遍全池。
	maxWarmAccountsPerRealm = 2
)

func nextCatalogRefreshWait(interval time.Duration) time.Duration {
	if interval < time.Minute {
		return interval
	}
	delta := interval * 15 / 100
	return batch.RandomDelay(interval-delta, interval+delta)
}

// startModelCatalogRefresh 启动立即预热各域模型目录与倍率表，并按 interval（含 ±15% 抖动）周期刷新。
func startModelCatalogRefresh(ctx context.Context, up *upstream.Client, p *pool.Pool, interval, cooldown time.Duration) {
	warmModelRatesWithCooldown(ctx, up, p, cooldown)
	if interval <= 0 {
		return
	}
	for {
		timer := time.NewTimer(nextCatalogRefreshWait(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if p != nil && p.BatchDeadGateStatus().Tripped {
				continue
			}
			warmModelRatesWithCooldown(ctx, up, p, cooldown)
		}
	}
}

// warmModelRates 启动预热各域模型积分倍率表与名字快照（供积分保底与跨域模型回退判定）。
func warmModelRates(ctx context.Context, up *upstream.Client, p *pool.Pool) {
	warmModelRatesWithCooldown(ctx, up, p, modelCatalogRefreshCooldown)
}

func warmModelRatesWithCooldown(ctx context.Context, up *upstream.Client, p *pool.Pool, cooldown time.Duration) {
	// 预热不得拖住进程退出：ctx 取消（SIGINT/SIGTERM）时立刻放弃剩余域。
	if ctx.Err() != nil || up == nil || p == nil {
		return
	}
	// CN：优先选首个可用账号，失败时顺延至第 2 个可用账号（RefreshCNModels 带单飞与防抖）。
	if uids := p.AvailableUIDsForRealm("cn"); len(uids) > 0 {
		var lastErr error
		okCN := false
		tried := 0
		for _, uid := range uids {
			if ctx.Err() != nil || tried >= maxWarmAccountsPerRealm {
				break
			}
			a := p.AuthByUID(uid)
			if a == nil {
				continue
			}
			tried++
			if _, err := up.RefreshCNModels(a, cooldown); err != nil {
				lastErr = err
				continue
			}
			log.Printf("[upstream] warm model rates: cn ok")
			okCN = true
			break
		}
		if !okCN && lastErr != nil {
			log.Printf("WARN: [upstream] warm model rates (cn): %v", lastErr)
		}
	}
	// global：必须走 RefreshGlobalModelInfos（cooldown < 3h 周期），绕开 FetchGlobalModelInfos
	// 的 1h 内存缓存命中早退（早退不会刷新 storeCatalogNames 时间戳）；首号失败顺延第 2 号。
	if up.GlobalEnabled && ctx.Err() == nil {
		if uids := p.AvailableUIDsForRealm("global"); len(uids) > 0 {
			okGL := false
			tried := 0
			for _, uid := range uids {
				if ctx.Err() != nil || tried >= maxWarmAccountsPerRealm {
					break
				}
				a := p.AuthByUID(uid)
				if a == nil {
					continue
				}
				tried++
				if infos := up.RefreshGlobalModelInfos(a, cooldown); len(infos) > 0 {
					log.Printf("[upstream] warm model rates: global ok (%d models)", len(infos))
					okGL = true
					break
				}
			}
			if !okGL && tried > 0 {
				log.Printf("WARN: [upstream] warm model rates (global): empty model list")
			}
		}
	}
}

// panelListenPath 从 listen 地址提取 ":port" 形式，用于启动日志拼面板 URL
// （":7863" 或 "0.0.0.0:7863" → ":7863"；异常输入原样返回）。
func panelListenPath(listen string) string {
	for i := len(listen) - 1; i >= 0; i-- {
		if listen[i] == ':' {
			return listen[i:]
		}
	}
	return listen
}

// logPanelAuth 启动时把控制台鉴权模式说清楚：legacy/none 都要显式告警，
// password 缺 hash 要给出恢复命令（面板锁定但网关 API 不受影响）。
func logPanelAuth(cfg *Config) {
	a := cfg.PanelAuthRuntime
	switch a.Mode {
	case panelauth.ModePassword:
		if a.PasswordHash == "" {
			log.Printf("ERROR: 面板鉴权为 password，但 panel.auth.password_hash 为空 —— 控制台已锁定（网关 API 照常）。" +
				"运行 `./wb2api -hash-password` 生成哈希并填入 config.json；紧急回退可改 legacy_api_key（需 api_key 非空）或 none。")
			return
		}
		idleLabel := "关闭"
		if a.SessionIdle > 0 {
			idleLabel = a.SessionIdle.String()
		}
		log.Printf("面板鉴权: 独立控制台密码（会话 %s / 空闲 %s；api_key 不再用于控制台）", a.SessionTTL, idleLabel)
	case panelauth.ModeLegacyAPIKey:
		log.Printf("WARN: 面板鉴权为 legacy_api_key —— 控制台仍复用 api_key，持有网关密钥即可改配置/删账号。" +
			"登录面板后到「控制台安全」设置独立密码即可完成解耦。")
	case panelauth.ModeNone:
		log.Printf("WARN: 面板鉴权为 none —— 任何能访问 %s 的人都能打开控制台。只适合完全隔离的本机环境。", cfg.Listen)
	default:
		log.Printf("WARN: 面板鉴权模式未知（%q），控制台将按锁定处理", a.Mode)
	}
}

// saveConfig 面板保存配置：校验 → 落盘 → 热应用 → 返回需重启的字段列表。
//
// 热生效范围（设计取舍）：
//   - api_key / cooldown.soft_rate / features.sanitize_blacklist_fingerprints → livecfg 快照
//   - pool.* → pool.SetBreaker/SetMaxInFlight/SetMaxInFlightGlobal/SetBatchConcurrency/SetSoftRateMax/SetWeights/SetCostExploreInterval/SetPreferExpiring/SetCreditFloor
//   - schedule.* → scheduler.Reconfigure/SetBalanceInterval/SetExpiringSoonWindow
//
// 需重启（涉及监听地址、HTTP client 超时、auth_dir 等装配期依赖）：
//   - listen / auth_dir / state_file / upstream.* / upstash.* / session_sticky.*（TTL 类）
//
// 落盘用"先写 tmp 再 rename"原子替换，且优先保留磁盘上的原始 JSON 结构（只改
// 面板表单覆盖到的键），避免把用户手写的注释性字段/未知键洗掉——这里直接整体
// 序列化校验后的配置，未知键在 json.Unmarshal 时已丢失，故先合并原始 map。
func saveConfig(raw []byte, path string, live *livecfg.Holder, p *pool.Pool, up *upstream.Client, sch *scheduler.Scheduler) ([]string, error) {
	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	// 1) 解析原始 JSON 为 map（保留用户手写的未知键），再叠加面板提交的键。
	oldRaw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read current config: %w", err)
	}
	var cur, incoming map[string]any
	if err := json.Unmarshal(oldRaw, &cur); err != nil {
		return nil, fmt.Errorf("current config is not valid JSON (refusing to overwrite): %w", err)
	}
	if cur == nil {
		return nil, fmt.Errorf("current config is not a JSON object")
	}
	if err := json.Unmarshal(raw, &incoming); err != nil {
		return nil, fmt.Errorf("parse submitted config: %w", err)
	}
	merged := mergeConfigMaps(cur, incoming)

	// 2) 校验（与启动同一套 Default+normalize），失败直接返回、不落盘。
	// 环境变量是运行期的最高优先级覆盖层：盘上 api_key 为空、env 里设了 key 的
	// 部署，ParseConfig 会因“legacy 但 api_key 为空”先报错，保存也会把 live
	// 凭据置空。这里只给“解析副本”注入 env key，落盘仍用未注入的 merged，
	// 避免把环境变量写进 config.json。
	newCfg, err := parseSavedConfig(merged)
	if err != nil {
		return nil, err
	}
	// 兼容旧配置迁移：passthrough_ip 已废弃，落盘时一并改成 false；否则回滚到
	// 旧二进制后仍可能从磁盘读到 true 并重新开启透传。
	upstreamMap, ok := merged["upstream"].(map[string]any)
	if !ok {
		upstreamMap = map[string]any{}
		merged["upstream"] = upstreamMap
	}
	upstreamMap["passthrough_ip"] = false

	// 3) 落盘（原子替换：随机 tmp + fsync + rename；bind-mount 单文件 EBUSY 时退回原地写）。
	out, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	tmp := tmpFile.Name()
	cleanupTmp := func() { _ = os.Remove(tmp) }
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return nil, fmt.Errorf("write config: %w", err)
	}
	if _, err := tmpFile.Write(out); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTmp()
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		// A single-file Docker bind mount cannot be renamed over its mount
		// target (Linux returns EBUSY / "device or resource busy"). Keep the
		// atomic path for regular files, but update the mounted file in place
		// for this specific deployment shape.
		if !errors.Is(err, syscall.EBUSY) {
			cleanupTmp()
			return nil, fmt.Errorf("replace config: %w", err)
		}
		f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
		if openErr != nil {
			_ = os.Remove(tmp)
			return nil, fmt.Errorf("replace config (bind mount fallback): %w", openErr)
		}
		_, writeErr := f.Write(out)
		if writeErr == nil {
			writeErr = f.Sync()
		}
		closeErr := f.Close()
		// 写失败时保留 tmp（挂载文件已被 O_TRUNC 破坏，tmp 里是完整新内容，
		// 可手工恢复）；写成功才清理。
		if writeErr != nil {
			return nil, fmt.Errorf("replace config (bind mount fallback, 完整新内容保留在 %s): %w", tmp, writeErr)
		}
		_ = os.Remove(tmp)
		if closeErr != nil {
			return nil, fmt.Errorf("replace config (bind mount fallback): %w", closeErr)
		}
	}
	// rename 已经落到目录项上；补一次目录 fsync，掉电时与账本落盘同口径。
	atomicfile.SyncDir(filepath.Dir(path))

	// 4) 热应用：能立即生效的字段全部应用，并列出仍需重启的字段。
	live.Store(livecfg.Snapshot{
		APIKey:                newCfg.APIKey,
		EnvAPIKeyOverride:     newCfg.EnvAPIKeyOverride,
		PanelAuth:             newCfg.PanelAuthRuntime,
		SoftCooldown:          newCfg.SoftRateDur,
		SanitizeFingerprints:  newCfg.Features.SanitizeBlacklistFingerprints,
		SystemAsUserFallback:  newCfg.Features.SystemAsUserFallback,
		RecordClientInfo:      newCfg.Logging.RequestClientInfo,
		HiddenModels:          livecfg.NormalizeHiddenModels(newCfg.Models.Hidden),
		ModelIDStyle:          modelid.StyleOf(newCfg.Models.IDStyle),
		RealmNamePrefix:       newCfg.Models.RealmNamePrefix,
		VerifySessionOn401:    newCfg.Pool.VerifySessionOn401,
		SessionVerifyInterval: newCfg.SessionVerifyIntervalDur,
	})
	up.SanitizeFingerprints.Store(newCfg.Features.SanitizeBlacklistFingerprints)
	// 401 求证的节流窗口热生效：验证是失败路径上的额外上游调用，必须能不改进程就收紧/放宽。
	up.SetSessionVerifyInterval(newCfg.SessionVerifyIntervalDur)
	// 出站身份模式热生效：面板改完立刻切，不需要重启（逃生门必须即时可用）。
	if mode, err := upstream.ParseIdentityMode(newCfg.Upstream.IdentityMode); err == nil {
		up.SetIdentityMode(mode)
	}
	up.SetLegacyCatalogProbe(newCfg.Upstream.LegacyCatalogProbe)
	// 其余上游身份字段（UA 覆盖 / 版本段）通过 atomic.Pointer 热更新，无数据竞争：
	// 版本号或 UA 错了能立刻改，且登录端即时同步。
	up.SetIdentityOverrides(
		newCfg.Upstream.UserAgent,
		newCfg.Upstream.ClientVersion,
		newCfg.Upstream.CliVersion,
		newCfg.Upstream.ClientName,
	)
	up.SetEnvProxy(newCfg.Upstream.EnvProxy)
	panel.SetLoginEnvProxy(newCfg.Upstream.EnvProxy)
	p.SetBreaker(newCfg.Pool.BreakerThreshold, newCfg.BreakerCooldownDur, newCfg.BreakerCooldownMaxD)
	p.SetMaxInFlight(newCfg.Pool.MaxInFlight)
	p.SetMaxInFlightGlobal(newCfg.Pool.MaxInFlightGlobal)
	p.SetBatchConcurrency(newCfg.Pool.BatchConcurrency) // 批量并发上限热生效（下一轮起效）
	p.SetBatchDelay(newCfg.BatchDelayMinDur, newCfg.BatchDelayMaxDur)
	p.SetDegrade(newCfg.Pool.DegradeThreshold, newCfg.DegradeCooldownDur, newCfg.DegradeCooldownMaxD)
	p.SetSoftRateMax(newCfg.SoftRateMaxDur)
	p.SetCostExploreInterval(newCfg.CostExploreIntervalDur) // costTier 探索窗口热生效（0 关停）
	p.SetCreditFloor(newCfg.Pool.CreditFloor)               // 积分保底热生效（0 = 关闭）
	p.SetWeights(newCfg.Pool.IdleWeightPerHour, newCfg.Pool.IdleWeightMax)
	p.SetPreferExpiring(newCfg.Pool.PreferExpiring)
	p.SetCrossDomainFallback(newCfg.Pool.CrossDomainFallback)           // 裸名跨域回退热生效（issue #135）
	p.SetCrossDomainModelFallback(newCfg.Pool.CrossDomainModelFallback) // 同名模型跨域回退热生效
	p.SetBatchDeadGate(newCfg.Pool.BatchDeadThreshold, newCfg.BatchDeadWindowDur)
	_ = p.SetScheduling(newCfg.Pool.Strategy, newCfg.Pool.AccountOrder)
	sch.SetExpiringSoonWindow(newCfg.ExpiringSoonDur)
	sch.Reconfigure(
		newCfg.Schedule.CheckinHours, newCfg.Schedule.TravelHours,
		newCfg.Schedule.ActivityHours, newCfg.Schedule.KeepaliveHours, newCfg.Schedule.BlackcatHours,
		newCfg.Schedule.GrowthHours,
		!newCfg.Schedule.CheckinEnabled, !newCfg.Schedule.TravelEnabled,
		!newCfg.Schedule.ActivityEnabled, !newCfg.Schedule.KeepaliveEnabled, !newCfg.Schedule.BlackcatEnabled,
		!newCfg.Schedule.GrowthEnabled)
	sch.SetBalanceInterval(newCfg.BalanceRefreshInterval)
	sch.SetTaskSweepInterval(newCfg.TaskSweepInterval)
	sch.SetIncludeDisabledInTasks(newCfg.Schedule.IncludeDisabledInTasks)
	sch.SetJitterMinutes(newCfg.Schedule.JitterMinutes)
	_ = sch.SetQuietHours(*newCfg.Schedule.QuietHours)
	sch.SetKeepaliveRenewBefore(newCfg.KeepaliveRenewBeforeDur)
	sch.SetBatchDelay(newCfg.BatchDelayMinDur, newCfg.BatchDelayMaxDur)

	return restartRequiredFields(newCfg), nil
}

// applyCNChatBase 把 config cn.chat_base 装配进上游 client；空则保留内置默认，
// 老配置（无 cn 段）行为不变。
func applyCNChatBase(up *upstream.Client, cfg *Config) {
	if cfg.CN.ChatBase != "" {
		up.ChatBaseCN = cfg.CN.ChatBase
	}
}

// restartRequiredFields 返回本次改动中无法热生效、需要重启进程的字段名。
// 恒返回完整清单中的"与当前进程装配期依赖相关"的项——面板据此提示用户。
func restartRequiredFields(c *Config) []string {
	var out []string
	// 这些字段在进程内被监听地址/HTTP client/目录句柄等装配期对象捕获。
	if c.Listen != "" {
		out = append(out, "listen")
	}
	if c.AuthDir != "" {
		out = append(out, "auth_dir")
	}
	if c.StateFile != "" {
		out = append(out, "state_file")
	}
	out = append(out, "upstream.timeout_seconds", "upstream.header_timeout_seconds", "upstream.idle_timeout_seconds")
	// upstream.user_agent / client_version / cli_version / client_name 在 saveConfig 里
	// 就地热写进 upstream client（见 saveConfig 的 hot-apply 段），identity_mode /
	// legacy_catalog_probe 也各有 Set 方法热生效——它们都不在重启清单里。
	// 设备 token 只在装配期写进 client，改完需重启；passthrough_ip 已废弃且强制关闭。
	out = append(out, "upstream.device_token", "upstream.device_token_file")
	// cn.chat_base 同样只在装配期写进 up.ChatBaseCN（请求路径并发读取，不做热改）。
	out = append(out, "cn.chat_base")
	// prompt.* 只在装配期写进 Handler（main.go 的 PromptMode/PromptText），
	// 运行期不再读配置：面板改完必须重启，否则会谎称"立即生效"。
	out = append(out, "prompt.mode", "prompt.file")
	// global.* 与 dns_servers 在装配期写进 upstream/auth（域开关、base、自定义
	// resolver）；运行期不读配置，改完需重启。
	out = append(out, "global.enabled", "global.chat_base", "global.billing_base", "dns_servers")
	if c.Upstash.URL != "" || c.Upstash.Token != "" {
		out = append(out, "upstash")
	}
	// session_sticky.enabled 决定启动时是否建 store（main.go）；TTL/GC 只在装配期读取。
	out = append(out, "session_sticky.enabled", "session_sticky.ttl", "session_sticky.gc_interval")
	out = append(out, "logging.request_archive_enabled", "logging.request_retention_days", "logging.request_archive_max_mb")
	out = append(out, "server.read_timeout")
	return out
}

// mergeConfigMaps 把 incoming 深合并进 cur（原地），返回 cur。
// 对嵌套对象逐键覆盖而不是整体替换：面板表单只提交它管理的键，
// 未提交的兄弟键（含用户手写的未知键）保持原样。
// parseSavedConfig 解析“盘上配置 + 面板提交”合并后的 map。
// WB2A_API_KEY 只注入解析副本，不进入落盘 JSON；这样 legacy 模式 + 盘上
// api_key 为空 + env key 的部署也能正常保存配置，且 live 不会丢 key。
func parseSavedConfig(merged map[string]any) (*Config, error) {
	parseMap := merged
	envOverride := false
	if envKey := strings.TrimSpace(os.Getenv("WB2A_API_KEY")); envKey != "" {
		parseMap = make(map[string]any, len(merged)+1)
		for k, v := range merged {
			parseMap[k] = v
		}
		parseMap["api_key"] = envKey
		envOverride = true
		log.Printf("WARN: WB2A_API_KEY 覆盖了面板保存的 api_key；运行时以环境变量为准（盘上值保留）")
	}
	cfg, err := ParseConfig(mergedJSON(parseMap))
	if err != nil {
		return nil, err
	}
	cfg.EnvAPIKeyOverride = envOverride
	return cfg, nil
}

func mergeConfigMaps(cur, incoming map[string]any) map[string]any {
	for k, v := range incoming {
		if inMap, ok := v.(map[string]any); ok {
			if curMap, ok := cur[k].(map[string]any); ok {
				cur[k] = mergeConfigMaps(curMap, inMap)
				continue
			}
		}
		cur[k] = v
	}
	return cur
}

// mergedJSON 把合并后的 map 序列化回 JSON（供 ParseConfig 校验）。
func mergedJSON(m map[string]any) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		return []byte("{}")
	}
	return b
}
