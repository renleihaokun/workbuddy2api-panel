// config.go 加载 JSON 配置 + 环境变量覆盖。
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/prompt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// PanelAuthConfig 控制台独立鉴权的 JSON 形态。
//
// 为什么和网关 api_key 分开：api_key 是给 /v1/* 客户端用的，控制台是管理员
// 入口。两者共用一个长期密钥时，任何拿到 api_key 的客户端都能读配置、删账号；
// 轮换 api_key 还会把控制台一起踢下线。
type PanelAuthConfig struct {
	// Mode 空串 = 迁移默认：有 api_key 走 legacy_api_key，否则 none。
	// 显式值：legacy_api_key / password / none。
	Mode string `json:"mode"`
	// PasswordHash pbkdf2-sha256$<iter>$<salt>$<hash>；password 模式下为空表示
	// “控制台尚未配置密码”，面板锁定但网关 API 照常。
	PasswordHash  string `json:"password_hash"`
	SessionTTL    string `json:"session_ttl"`     // 默认 "720h"（30 天）
	SessionIdle   string `json:"session_idle"`    // 默认 "0"（关闭空闲超时）
	CookieSecure  string `json:"cookie_secure"`   // auto / true / false
	LoginMaxFails int    `json:"login_max_fails"` // 默认 5，1-20
	LoginLockout  string `json:"login_lockout"`   // 默认 "15m"
}

// Config 顶层配置。
type Config struct {
	Listen    string `json:"listen"`     // ":7863"
	APIKey    string `json:"api_key"`    // 空 = 不鉴权
	AuthDir   string `json:"auth_dir"`   // ./auths
	StateFile string `json:"state_file"` // ./data/state.json
	// DNSServers 出站解析用的 DNS 服务器（空 = 系统解析器）；也可用 WB2A_DNS 覆盖。
	// Android/magisk 模块里没有 /etc/resolv.conf，必须显式指定，否则解析全落本机 :53。
	DNSServers []string `json:"dns_servers,omitempty"`

	Panel struct {
		// PackageDetailLimit 积分构成页单账号默认展示的最近到期包数；<=0 回落 5。
		PackageDetailLimit int `json:"package_detail_limit"`
		// Auth 控制台独立登录（与网关 api_key 解耦）。
		Auth PanelAuthConfig `json:"auth"`
	} `json:"panel"`

	Logging struct {
		// RequestArchiveEnabled 请求元数据 JSONL 归档开关，缺省 true。
		RequestArchiveEnabled bool `json:"request_archive_enabled"`
		// RequestRetentionDays 归档保留天数，缺省 7；<=0 回落默认。
		RequestRetentionDays int `json:"request_retention_days"`
		// RequestArchiveMaxMB 归档总上限（MiB），缺省 100；<=0 回落默认。
		RequestArchiveMaxMB int `json:"request_archive_max_mb"`
		// RequestClientInfo 是否在请求日志（归档事件 + stdout 流水行 + 面板运行
		// 日志）里记录调用来源：客户端 IP 与 User-Agent。缺省 true。
		//
		// 为什么做成开关而不是恒开：来源信息是排查"谁在打网关"的第一手线索，
		// 但它比 token 计数敏感（IP 属个人信息），共享部署/多租户场景可能需要
		// 关掉。关闭后 Event.ClientIP/UserAgent 保持为空，归档里不出现该字段。
		// 热生效（经 livecfg 快照），无需重启。
		RequestClientInfo bool `json:"request_client_info"`
	} `json:"logging"`

	Server struct {
		// ReadTimeout 入站请求读取（含 body 上传）总时长上限（issue #100）。
		// http.Server 的 ReadTimeout 覆盖整个请求读取：大上下文/文件块请求经
		// 反代链转发时上传可超过旧固定值 60s，被掐后客户端拿到
		// 400 "read body: ... i/o timeout"。缺省 "300s"；"0" = 不限制
		//（慢速 body 可无限占用连接，自担风险）；改动需重启进程。
		ReadTimeout string `json:"read_timeout"` // "300s"；"0" = 不限制
	} `json:"server"`

	Cooldown struct {
		// hard_credit / err_threshold / err_cooldown 三个历史键已退役：
		// 硬冷却固定为次日 04:00（CooldownUntilTomorrow4AM），连续错误语义并入熔断器。
		// 旧 config 中的这些键因 JSON 未知字段而自然忽略，不报错。
		SoftRate string `json:"soft_rate"` // "600s"，软限流冷却基数
		// SoftRateMax 软冷却指数退避的封顶，默认 "2h"。
		// 空值回落默认，非法值报错（处理风格同 soft_rate）。
		SoftRateMax string `json:"soft_rate_max"` // "2h"
	} `json:"cooldown"`

	Schedule struct {
		CheckinHours   []int `json:"checkin_hours"`   // [9,21]
		TravelHours    []int `json:"travel_hours"`    // [9,21]
		ActivityHours  []int `json:"activity_hours"`  // [10]
		KeepaliveHours []int `json:"keepalive_hours"` // [22]
		BlackcatHours  []int `json:"blackcat_hours"`  // [23] 夜猫子窗口（23:00–08:00 计数）
		GrowthHours    []int `json:"growth_hours"`    // [1] 成长任务队列（Sequential 族每日零点解锁，01:00 自动扫描执行）
		// CheckinEnabled/TravelEnabled/ActivityEnabled/KeepaliveEnabled/BlackcatEnabled 显式禁用开关（缺省 true）。
		//
		// 为什么用独立 bool 而不是空数组/哨兵值表意"禁用"：
		//   - 空数组与 null 在老语义里已被"未配置 → 回落默认"占用，改判会静默翻转
		//     所有老 config 的行为（用户只想删掉一行，结果关掉了签到）；bool 缺省 true
		//     则对老配置零影响，向后完全兼容。
		//   - 开关与取值解耦：禁用时仍保留用户显式配的小时，重新启用无需补配。
		//   - 无需猜测哨兵（[-1] 之类），非法小时一律报错并提示改用本开关。
		// 旧 config 里的该键因 JSON 未知字段而自然忽略，不报错。
		CheckinEnabled   bool `json:"checkin_enabled"`   // 缺省 true；false = 关签到
		TravelEnabled    bool `json:"travel_enabled"`    // 缺省 true；false = 完全停猫猫旅行
		ActivityEnabled  bool `json:"activity_enabled"`  // 缺省 true；false = 停活跃上报
		KeepaliveEnabled bool `json:"keepalive_enabled"` // 缺省 true；false = 关 token 保活
		BlackcatEnabled  bool `json:"blackcat_enabled"`  // 缺省 true；false = 关夜猫子
		GrowthEnabled    bool `json:"growth_enabled"`    // 缺省 true；false = 关成长任务自动排程

		// IncludeDisabledInTasks 让「保号类」定时任务（签到 / 活跃上报 / token 保活 /
		// 余额刷新）对**已禁用（disabled）**的账号也执行。
		//
		// 为什么需要它：面板「禁用」的语义是「不再参与选号」（见面板确认文案），但这四类
		// 任务此前一律 `if st.Disabled { continue }`，等于把「停用流量」放大成「停止一切
		// 上游保号行为」——被禁用的号拿不到签到积分、不续 token、余额也不再刷新；而
		// ReenableIfCredits 明确不复活 disabled 账号（见 pool.state.go），于是签到这条唯一
		// 的自动回血路径也断了，账号只能靠人工「解冻」回来。
		//
		// 对「一次只放开一个号、用禁用做流量开关」的轮换用法（同 IP 多号防风控），闲置
		// 待命的号恰恰是最需要签到的那批——本开关即为该用法提供出口。
		//
		// 缺省 false = 保持既有行为，对老配置零影响。打开后禁用号仍会签到 / 保活，但
		// **依旧不参与选号**：pool 选号侧的 disabled 过滤不受本开关影响。
		IncludeDisabledInTasks bool `json:"include_disabled_in_tasks"`

		// 余额后台周期刷新：两次签到时点之间 credits 也能保持新鲜（面板/状态观测用）。
		// 解冻语义同签到（余额 > 0 的冷却账号自动解冻），但不做签到不刷 token。
		BalanceRefreshEnabled bool `json:"balance_refresh_enabled"` // 缺省 true；false = 关闭
		BalanceRefreshMinutes int  `json:"balance_refresh_minutes"` // 缺省 60；<=0 回落 60

		// 任务补领清扫（issue #174）：周期把「已达标但未领奖」的成长任务领掉——
		// 这条链路此前完全缺失（成长队列要求有自动动作、一键完成对达标任务直接跳过），
		// 导致积分长期卡在 2000/2100/2300 上不去 4000。
		// 只做 accept/claim 两条幂等请求，不跑任何行为链路。
		TaskSweepEnabled bool `json:"task_sweep_enabled"` // 缺省 true；false = 关闭
		TaskSweepMinutes int  `json:"task_sweep_minutes"` // 缺省 60；<=0 回落 60

		// QuietHours 高频周期轮询（余额后台刷新 / 任务补领清扫）的夜间静默窗口，
		// 格式 "HH:MM-HH:MM"（如 "00:00-08:00"）。三态：nil（键缺席）→ 默认 "00:00-08:00"；
		// "" 或 "off" → 关闭静默；不影响整点签到/保活/成长队列及面板手动触发。
		QuietHours *string `json:"quiet_hours"`

		// JitterMinutes 按账号的分钟级时刻抖动窗口（分钟）。
		//
		// 背景：排程时点（checkin_hours 等）只精确到小时，而网关出口只有一个 IP——
		// 不抖动时全部账号会在同一个整点做完全相同的动作（签到/上报/保活/夜猫子），
		// 上游不需要任何指纹就能把它们归到一起。抖动让每个账号落在该小时内的不同
		// 分钟：按 uid 稳定散列（跨重启不漂）、按自然日轮换。
		//
		// 三态：键缺席（nil）= 默认 45 分钟（新部署自带抖动）；显式 0 = 关闭；
		// 正值 = 该窗口。窗口不取 60，留余量避免尾部账号撞进下一小时。
		// nil 的默认值在 normalize 里落地（见那里的说明：scheduler 零值 = 不抖动）。
		JitterMinutes *int `json:"jitter_minutes"`

		// KeepaliveRenewBefore 定时保活的临期刷新阈值（如 "168h"=7 天）：
		// 只有 access_token 剩余有效期 <= 该值时才执行定时刷新；"0" 表示每次保活都刷新。
		// 默认 "168h"，避免每晚无条件对尚有数周/数月有效期的账号批量轮换 RT。
		KeepaliveRenewBefore string `json:"keepalive_renew_before"`
	} `json:"schedule"`

	Global struct {
		// Enabled global realm 路由开关。缺省 true：Realm() 正常把 realm=global/
		// domain=workbuddy.ai 的账号判为 global 并路由 global base/路径。
		// 显式 "enabled": false 关闭（逃生门，纯 CN 锁定：即便 auth 写了 realm=global
		// 也不路由，auth.Realm() 双保险的第一道闸）。纯 CN 部署行为不变：CN 账号
		// 恒判 cn，global base 只在 realm=global 的账号上被使用。
		Enabled bool `json:"enabled"`
		// ChatBase / BillingBase 国际版上游 base 覆盖；空 = 回落内置默认
		// https://www.workbuddy.ai（internal/upstream.defaultGlobalBase）。
		ChatBase    string `json:"chat_base"`
		BillingBase string `json:"billing_base"`
	} `json:"global"`

	CN struct {
		// ChatBase 国内版 chat/模型目录上游 base 覆盖；空 = 回落内置默认
		// https://copilot.tencent.com（internal/upstream.New 的 ChatBaseCN）。
		// copilot.tencent.com 对海外出口（如 Clash 全局 + TUN）的 TLS 握手直接复位，
		// CN 模型目录与对话全部 EOF；官方 WorkBuddy 桌面端已改用 https://www.workbuddy.cn，
		// 该域海外出口可达，/v2/chat/completions、/v3/config 与模型目录路径同构。
		ChatBase string `json:"chat_base"`
	} `json:"cn"`

	Upstream struct {
		// TimeoutSeconds 短 RPC（refresh/checkin/balance/FetchModels）总时长上限，默认 120。
		TimeoutSeconds int `json:"timeout_seconds"`
		// HeaderTimeoutSeconds 聊天 SSE 首字节前（响应头）上限；<=0 回落 TimeoutSeconds。
		HeaderTimeoutSeconds int `json:"header_timeout_seconds"`
		// IdleTimeoutSeconds 聊天 SSE 流中空闲上限（活跃吐数据续命不掐）；<=0 回落默认 300。
		IdleTimeoutSeconds int `json:"idle_timeout_seconds"`
		// UserAgent 出站 User-Agent 显式覆盖（非空时全路径生效，优先于默认三族 UA）。
		// 全部出站请求生效：chat/refresh/checkin/balance/report/travel/FetchModels。
		// 默认值已对齐官方 WorkBuddy 桌面形态，用户仍可配完全自定义值改写。
		UserAgent string `json:"user_agent"`
		// ClientVersion WorkBuddy 客户端版本段（出站 UA 的品牌段、X-IDE-Version 与登录端版本）。
		// 空 = 按账号 realm 取内置默认：CN 5.11.3 / global 5.11.7（与 loginsite 同源）。
		ClientVersion string `json:"client_version"`
		// CliVersion 出站 UA 中 `CLI/<ver>` 段的版本。空 = 按 realm 取默认
		// （CN 2.176.0 / global 2.176.0，随各分发包内置）。
		CliVersion string `json:"cli_version"`
		// ClientName 用量归属头取值（X-Product / X-IDE-Name / X-IDE-Type / X-IDE-Version）。
		// 空 = 旧行为 X-Product="SaaS" 不设 X-IDE-*；配 "WorkBuddy" 则四头跟随。
		ClientName string `json:"client_name"`
		// DeviceToken 设备风控 Token（X-Device-Token 头）全局兜底；空 = 不注入。
		// 每号 auth 文件的 device_token 键优先于本项。
		DeviceToken string `json:"device_token"`
		// DeviceTokenFile device token 文件路径兜底（宿主落盘的桌面端 token，5 分钟读取缓存）。
		DeviceTokenFile string `json:"device_token_file"`
		// PassthroughIP 已废弃：保留 JSON 字段仅用于兼容旧配置，normalize 会强制 false。
		// 任何入站反代头/客户端 IP 都不会再透传给上游。
		PassthroughIP bool `json:"passthrough_ip"`
		// EnvProxy 是否允许上游请求读取 HTTP(S)_PROXY。默认 false，避免环境里的
		// 反向代理/本地代理链把额外代理头带给上游；开启时只应指向可信正向代理。
		EnvProxy bool `json:"env_proxy"`
		// IdentityMode 出站身份实现模式（热生效）：
		//
		//   "capture"（缺省/空）→ 对齐真机抓包：不发 X-Machine-ID/X-Session-ID、
		//     UA 分 chat/RPC/billing 三族、带齐 x-stainless-*/X-Agent-*/baggage 等
		//     真机头族、会话 ID 用带连字符 UUIDv7。
		//   "legacy" → **逐字节还原改造前**的出站形态（自造设备头、Origin/Referer/
		//     Accept-Language 全覆盖、旧三段式 UA）。逃生门：上游若有意外反应，
		//     面板改一行即时回退，不必回滚二进制。
		//
		// 为什么留这条退路：capture 模式的所有口径来自同类项目的逆向结论，我们没有
		// 自己的抓包能本地自证，生产上必须能立刻回到已知可跑的形态。
		IdentityMode string `json:"identity_mode"`

		// LegacyCatalogProbe 是否在 /v3/config 目录探测中额外附带历史 UA
		// （CodeBuddyIDE/4.12.0、CLI/2.63.2）。默认 false（只用当前官方桌面 UA），
		// 避免用真实账号 Bearer 反复向服务端发出已暴露的非官方旧指纹。
		LegacyCatalogProbe bool `json:"legacy_catalog_probe"`
	} `json:"upstream"`

	Features struct {
		// SanitizeBlacklistFingerprints 出站请求体黑名单指纹脱敏（默认 true；false 完全还原）。
		SanitizeBlacklistFingerprints bool `json:"sanitize_blacklist_fingerprints"`
		// SystemAsUserFallback 撞 11-128 通道校验时把 system 指令搬进 user 角色
		// 重发一次，并记住该段 system 原文（默认 true；false = 只按既有轮转处理）。
		// 与指纹脱敏正交：脱敏改写内容，本开关只改 role 形态。
		SystemAsUserFallback bool `json:"system_as_user_fallback"`
	} `json:"features"`

	Models struct {
		// Hidden 不对外暴露的模型黑名单。裸名=两域都藏；"cn:xxx"/"global:xxx"=
		// 只藏该域；斜杠写法 "cn/xxx"/"global/xxx" 与冒号等价（大小写敏感）。
		// 生效点：GET /v1/models 列表过滤 + POST /v1/chat/completions 点名拒绝。
		// 面板保存后经 livecfg 热生效，无需重启。
		Hidden []string `json:"hidden"`
		// IDStyle 模型列表/面板输出的 ID 分隔符："colon"（默认，cn:model，既有协议，
		// 零回归）或 "slash"（cn/model）。斜杠写法是为 registry 驱动的客户端
		// （Cherry Studio 2.x 等）准备的：它们按 "/" 取末段匹配内置模型目录，
		// 冒号前缀无法命中，只能把模型降级成无元数据的自定义模型。
		// 只影响展示；请求侧始终同时接受两种写法与裸名（见 internal/modelid）。
		// 热生效（经 livecfg 快照），无需重启。
		IDStyle string `json:"id_style"`
		// RealmNamePrefix 为 true 时模型 name 前置 "CN · " / "Global · "，
		// 便于两域同 id 的模型在客户端（保留服务端 name 的）里区分。
		// 默认 false = 现有输出完全不变；热生效。
		RealmNamePrefix bool `json:"realm_name_prefix"`
	} `json:"models"`

	Prompt struct {
		// Mode passthrough（默认）= 透传客户端原始 system（降级重试仍会切到 Degraded）；
		// custom = 网关用自有系统提示词替换客户端 system/developer；
		// append = 两者并用：开头连续 system/developer 块后插网关 system，既有消息逐字不动（issue #129）。
		Mode string `json:"mode"` // "passthrough" / "custom" / "append"
		// File 提示词文件路径；空 = 内置默认 defaultprompt.md；
		// 路径非空但不可读 → 启动报错（fail fast，避免静默回落到内置默认）。
		File string `json:"file"`
	} `json:"prompt"`

	// PromptText 解析后的系统提示词文本（custom/append 模式使用）。
	PromptText string `json:"-"`

	Upstash struct {
		URL   string `json:"url"`   // 空 = 纯内存模式；支持完整 rediss:// URL 或 https://xxx.upstash.io host
		Token string `json:"token"` // url 非完整连接串时用于组装 rediss://default:<token>@<host>:6379
	} `json:"upstash"`

	Pool struct {
		Strategy          pool.RegionStrategies   `json:"strategy"`
		AccountOrder      pool.RegionAccountOrder `json:"account_order,omitempty"`
		MaxInFlight       int                     `json:"max_in_flight"`        // 单账号最大在途请求数，0 = 不限
		MaxInFlightGlobal int                     `json:"max_in_flight_global"` // global 域单账号在途上限（WAF 风控紧域压低并发），0 = 回落默认 2
		// BatchConcurrency 控制面批量任务的账号并发上限：余额刷新 / 任务补领清扫 /
		// 任务中心扫描等「按账号扇出」的任务，同一轮同时打上游的账号数。
		// 与 max_in_flight* 正交（后者只管数据面 chat/search 的单号在途）。
		// <=0 回落默认 1（严格串行），>8 钳到 8；面板保存后热生效（下一轮批量任务起效）。
		BatchConcurrency int `json:"batch_concurrency"`
		// BatchDelayMinMs / BatchDelayMaxMs 控制面批量任务相邻账号之间的随机停顿（毫秒）。
		// 缺席默认 800~2000ms；显式设为 0 可关闭间隔；面板保存后热生效。
		BatchDelayMinMs    *int   `json:"batch_delay_min_ms"`
		BatchDelayMaxMs    *int   `json:"batch_delay_max_ms"`
		BreakerThreshold   int    `json:"breaker_threshold"`    // 连续失败次数触发熔断，默认 3
		BreakerCooldown    string `json:"breaker_cooldown"`     // 基础熔断时长，默认 "30m"
		BreakerCooldownMax string `json:"breaker_cooldown_max"` // 指数退避封顶，默认 "6h"
		// 连败降权（issue #114）：ErrClient/传输层这类「不罚号」失败连续计数，达阈
		// 临时出池。与冷却/熔断并存取更长者不叠加。默认 5 次 / 10m。
		DegradeThreshold   int     `json:"degrade_threshold"`    // 连败次数触发降权，默认 5
		DegradeCooldown    string  `json:"degrade_cooldown"`     // 降权时长（固定，非指数退避），默认 "10m"
		DegradeCooldownMax string  `json:"degrade_cooldown_max"` // 降权时长的上限钳制，默认 "2h"（仅当 cooldown 超该值才钳制）
		IdleWeightPerHour  float64 `json:"idle_weight_per_hour"` // 闲置补偿：每小时未用 +0.5 权重
		IdleWeightMax      float64 `json:"idle_weight_max"`      // 闲置补偿封顶，默认 5.0
		// PreferExpiring 快过期积分加权开关，默认 true。开启且 expiring_soon 窗口内
		// 存在有效批次时，该账号选号权重 ×3（虚拟实例，见 pool 路由加权）；
		// 不按到期时间排序、与批次金额无关（issue #101 对齐实现口径）。
		// 关闭后完全不使用到期信息选号。
		PreferExpiring bool `json:"prefer_expiring"`
		// ExpiringSoon 快过期积分窗口（如 "168h"=7天）：签到/余额刷新时，到期时间在
		// 此窗口内的批次令账号命中上述 ×3 加权；窗口开大 → 命中账号变多、
		// 偏好被稀释。空/0 = 禁用该加权门槛。
		ExpiringSoon string `json:"expiring_soon"`
		// CostExploreInterval costTier 条件探索窗口（issue #136 方案 a′）：tier 0
		// 垄断层存在且 tier 1 有成员时，距上次探索 ≥ 窗口则本次 pick 生效层切
		// tier 1-only（探索=搭车改道，零新增上游请求；成功即毕业，失败走既有
		// 错误策略）。默认 "30m"（≤48 次/天/模型）；"0" 关停（完全回到现状行为）；
		// 空值回落默认。
		CostExploreInterval string `json:"cost_explore_interval"`
		// CreditFloor 积分保底：账号余额低于该值时，对实测收费模型（tier 2）不再
		// 参与选号——防止收费请求把余额打穿、连免费模型都 402 冷却到次日签到。
		// tier 0（免费）/ tier 1（无观测）不受限；签到回血越过 floor 自动恢复。
		// 默认 0 = 关闭；负值钳 0。
		CreditFloor int64 `json:"credit_floor"`
		// CrossDomainFallback 裸模型名跨域回退开关（issue #135），默认 false（零回归）。
		// 开启后：请求模型名不带 realm 前缀时，首选域（cn）选不到可用账号（账号级冷却/
		// 熔断/在途占满，或该域账号对这个模型 11102 后进入模型级负缓存）会自动改用
		// 另一域再选一次；显式 cn:/global: 前缀不受影响，行为与引入前完全一致。
		// 语义取舍：跨域会消耗另一个域的额度，属策略选择，故默认关闭、显式开启。
		CrossDomainFallback bool `json:"cross_domain_fallback"`
		// CrossDomainModelFallback 同名模型跨域回退开关，默认 false（零回归）。
		// 与 cross_domain_fallback 的区别：本开关对**显式 cn:/global: 前缀同样生效**，
		// 但要求「另一域目录里确有同名模型」（目录未探测到时不猜、不回退）。触发条件：
		// 本域对该模型整池不可服务（冷却/在途占满/模型级负缓存/积分保底），或本域目录
		// 明确没有该模型；且另一域此刻有可服务账号。cn↔global 双向，每请求最多切一次。
		// 两开关同开时，裸名沿用旧开关的宽松语义（不校验目录），显式前缀仍要求目录同名。
		CrossDomainModelFallback bool `json:"cross_domain_model_fallback"`
		// VerifySessionOn401 401 先求证再计数（默认 true）。
		// 开启：请求路径拿到 401 时先用 refresh 端点求证三态（活 / 死 / 无判词），
		// 只有「上游应用层明确拒绝」才计入 session dead（仍要连续 3 次才禁用）。
		// 关闭 = 旧行为（401 命中的 session dead 直接计数，不发求证请求）——回滚闸：
		// 出现异常时改成 false 即可完全退回，不必改代码。
		VerifySessionOn401 bool `json:"verify_session_on_401"`
		// SessionVerifyInterval 同账号两次求证的最小间隔（默认 "60s"）。
		// 窗口内复用上次结论——上游大面积 401（issue #215 那种）时，每个失败请求都去
		// 求证等于给刷新端点造风暴。<=0 回落默认。
		SessionVerifyInterval string `json:"session_verify_interval"`

		// BatchDeadThreshold 批量掉号风控闸门阈值：在 BatchDeadWindow 窗口内至少
		// 该数量的不同账号连续判 session_dead 时，自动暂停全部定时后台调度并告警。
		// 默认 3；显式 0 表示关闭闸门（负值钳 0）。
		BatchDeadThreshold int `json:"batch_dead_threshold"`
		// BatchDeadWindow 批量掉号闸门的滑动统计窗口，默认 "10m"。
		BatchDeadWindow string `json:"batch_dead_window"`
	} `json:"pool"`

	SessionSticky struct {
		Enabled    bool   `json:"enabled"`     // 默认 true
		TTL        string `json:"ttl"`         // 会话绑定 TTL，默认 "30m"
		GCInterval string `json:"gc_interval"` // 会话 GC 周期，默认 "5m"
	} `json:"session_sticky"`

	// 解析后
	SoftRateDur            time.Duration `json:"-"`
	SoftRateMaxDur         time.Duration `json:"-"`
	BreakerCooldownDur     time.Duration `json:"-"`
	BreakerCooldownMaxD    time.Duration `json:"-"`
	DegradeCooldownDur     time.Duration `json:"-"`
	DegradeCooldownMaxD    time.Duration `json:"-"`
	SessionTTL             time.Duration `json:"-"`
	SessionGCInterval      time.Duration `json:"-"`
	BalanceRefreshInterval time.Duration `json:"-"` // 0 = 不启动（enabled=false）
	TaskSweepInterval      time.Duration `json:"-"` // 0 = 不启动（task_sweep_enabled=false）
	ExpiringSoonDur        time.Duration `json:"-"`
	// CostExploreIntervalDur 解析后的 costTier 探索窗口（issue #136）；0 = 关停。
	CostExploreIntervalDur time.Duration `json:"-"`
	// SessionVerifyIntervalDur 解析后的 401 求证节流窗口（默认 60s）。
	SessionVerifyIntervalDur time.Duration `json:"-"`
	// ServerReadTimeoutDur 解析后的入站请求读取上限（issue #100）；0 = 不限制。
	ServerReadTimeoutDur time.Duration `json:"-"`
	// KeepaliveRenewBeforeDur 解析后的定时保活临期刷新阈值；0 = 总是刷新。
	KeepaliveRenewBeforeDur time.Duration `json:"-"`
	// BatchDeadWindowDur 解析后的批量掉号闸门窗口（默认 10m）。
	BatchDeadWindowDur time.Duration `json:"-"`
	// BatchDelayMinDur / BatchDelayMaxDur 解析后的控制面批量任务账号间随机停顿区间。
	BatchDelayMinDur time.Duration `json:"-"`
	BatchDelayMaxDur time.Duration `json:"-"`

	// PanelAuthRuntime 控制台鉴权解析结果（mode / hash / 会话 / 限流），
	// 由 normalizePanelAuth 填充；面板与 livecfg 只读这份。
	PanelAuthRuntime panelauth.Config `json:"-"`
	// EnvAPIKeyOverride 运行期 WB2A_API_KEY 是否覆盖了配置文件 api_key。
	EnvAPIKeyOverride bool `json:"-"`
}

// defaultJitterMinutes 账号时刻抖动的默认窗口（分钟）。
// 与 internal/scheduler.DefaultJitterMinutes 同值——这里独立声明是为了不把
// 配置包反向耦合到调度实现上（两处都改才算改，单测会钉住）。
const defaultJitterMinutes = 45

// defaultQuietHours 高频周期后台任务的默认夜间静默窗口。
const defaultQuietHours = scheduler.DefaultQuietHours

// Default 默认配置。
func Default() *Config {
	c := &Config{
		Listen:    ":7863",
		APIKey:    "",
		AuthDir:   "./auths",
		StateFile: "./data/state.json",
	}
	c.Cooldown.SoftRate = "600s"
	c.Cooldown.SoftRateMax = "2h"
	c.Server.ReadTimeout = "300s"
	c.Panel.PackageDetailLimit = 5
	// 控制台鉴权默认值：mode 留空（迁移期按 api_key 推导），其余参数先给安全默认。
	// 不在这里默认 password：老配置升级后仍要能用原 api_key 登录一次，再在面板里
	// 一键设独立密码；显式 password 的部署由 config.example.json / 文档引导。
	c.Panel.Auth.SessionTTL = "720h"
	c.Panel.Auth.SessionIdle = "0"
	c.Panel.Auth.CookieSecure = panelauth.CookieSecureAuto
	c.Panel.Auth.LoginMaxFails = panelauth.DefaultLoginMaxFails
	c.Panel.Auth.LoginLockout = "15m"
	c.Logging.RequestArchiveEnabled = true
	c.Logging.RequestRetentionDays = 7
	c.Logging.RequestArchiveMaxMB = 100
	// 缺省 true 靠显式赋值实现（同 Schedule 开关）：JSON 里键缺席时字段保留此值，
	// 只有显式 false 才关闭来源记录。
	c.Logging.RequestClientInfo = true
	c.Schedule.CheckinHours = []int{9, 21}
	c.Schedule.TravelHours = []int{9, 21}
	c.Schedule.ActivityHours = []int{10}
	c.Schedule.KeepaliveHours = []int{22}
	c.Schedule.BlackcatHours = []int{23}
	c.Schedule.GrowthHours = []int{1}
	// 开关「缺省 true」靠这几行实现：Load 先取 Default() 再 json.Unmarshal 覆盖，
	// 键缺席（或为 null）时字段原样保留 true，只有显式 false 才关。
	c.Schedule.CheckinEnabled = true
	c.Schedule.GrowthEnabled = true
	c.Schedule.TravelEnabled = true
	c.Schedule.ActivityEnabled = true
	c.Schedule.KeepaliveEnabled = true
	c.Schedule.BlackcatEnabled = true
	c.Schedule.BalanceRefreshEnabled = true
	c.Schedule.BalanceRefreshMinutes = 60
	c.Schedule.TaskSweepEnabled = true
	c.Schedule.TaskSweepMinutes = 60
	quietDef := defaultQuietHours
	c.Schedule.QuietHours = &quietDef
	// 账号时刻抖动默认 45 分钟：24 个号共用一个出口 IP，不抖动就会同刻同动作。
	jitterDef := defaultJitterMinutes
	c.Schedule.JitterMinutes = &jitterDef
	c.Schedule.KeepaliveRenewBefore = "168h"
	c.Upstream.TimeoutSeconds = 120
	// HeaderTimeoutSeconds/IdleTimeoutSeconds 默认 0（未设置态），回落见 normalize()。
	c.Upstream.HeaderTimeoutSeconds = 0
	c.Upstream.IdleTimeoutSeconds = 0
	// Global.Enabled 缺省 true（纯 CN 行为不变：CN 账号恒判 cn，global base 不被使用）；
	// ChatBase/BillingBase 缺省空（回落内置默认）。
	c.Global.Enabled = true
	c.Features.SanitizeBlacklistFingerprints = true
	// system→user 伪装重试默认开启：上游开始按 system 来源拦指纹后，这是不换客户端
	// 就能继续用的唯一兜底；关闭即完全回到「撞 11-128 就轮转 / 报 400」的旧行为。
	c.Features.SystemAsUserFallback = true
	c.Prompt.Mode = "passthrough" // 缺省 passthrough：透传客户端原始 system（对齐上游；custom 由用户显式选择）
	// 模型 ID 输出风格缺省 colon：与历史输出逐字节一致（slash 需显式开启）。
	c.Models.IDStyle = string(modelid.StyleColon)
	c.Pool.Strategy = pool.RegionStrategies{Domestic: pool.WeightedRandom, International: pool.WeightedRandom}
	c.Pool.MaxInFlight = 3
	// MaxInFlightGlobal 缺省 2：global 域 WAF 风控更紧，压低单号并发（WAF 403 修复
	// P1-1）；0/负数 normalize 回落默认（与 max_in_flight 的 0=不限语义不同，分档键
	// 的 0 没有合理语义，回退分档默认最稳）。
	c.Pool.MaxInFlightGlobal = 2
	// BatchConcurrency 缺省 1（严格串行）：避免同出口 IP 下多号同时打同一类接口暴露特征；
	// 相邻账号默认叠加 800~2000ms 随机停顿，高容忍用户仍可显式调高。
	batchDelayMin := 800
	batchDelayMax := 2000
	c.Pool.BatchConcurrency = batch.Default
	c.Pool.BatchDelayMinMs = &batchDelayMin
	c.Pool.BatchDelayMaxMs = &batchDelayMax
	c.Pool.BreakerThreshold = 3
	c.Pool.BreakerCooldown = "30m"
	c.Pool.BreakerCooldownMax = "6h"
	c.Pool.DegradeThreshold = 5
	c.Pool.DegradeCooldown = "10m"
	c.Pool.DegradeCooldownMax = "2h"
	c.Pool.IdleWeightPerHour = 0.5
	c.Pool.IdleWeightMax = 5.0
	c.Pool.PreferExpiring = true
	// 401 先求证（默认开启）：本次改动的核心行为，也是唯一的回滚闸——
	// JSON 显式写 false 才退回旧行为。
	c.Pool.VerifySessionOn401 = true
	c.Pool.SessionVerifyInterval = "60s"
	c.Pool.BatchDeadThreshold = 3
	c.Pool.BatchDeadWindow = "10m"
	c.Pool.ExpiringSoon = "168h" // 快过期窗口默认 7 天：官方活动奖励积分多在两周内过期
	// costTier 探索默认 30m（issue #136：垄断破除 + 搭车改道零新增请求）；"0" 关停。
	c.Pool.CostExploreInterval = "30m"
	c.SessionSticky.Enabled = true
	c.SessionSticky.TTL = "30m"
	c.SessionSticky.GCInterval = "5m"
	return c
}

// Load 从文件读，再用 WB2A_* env 覆盖。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		// 目录检查：Docker bind mount 在宿主机文件缺失时会静默创建同名目录，
		// 直接 ReadFile 会报 "Incorrect function" 之类晦涩错误，这里给出可操作提示。
		if st, statErr := os.Stat(path); statErr == nil && st.IsDir() {
			return nil, fmt.Errorf("config %s 是目录而非文件——"+
				"Docker 部署时若宿主机缺少 config.json，bind mount 会创建同名目录。"+
				"请先 `cp config.example.json config.json` 或删除该目录（程序会自动生成配置）", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if _, err := ParseConfigInto(raw, c); err != nil {
			return nil, err
		}
	}
	applyEnv(c)
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseConfigInto 把 JSON 覆盖到 c 上并 normalize（不做 env、不读文件）。
// 面板保存配置走这条路径：与 Load 完全同一套解析/校验逻辑，避免两处漂移。
func ParseConfigInto(raw []byte, c *Config) (*Config, error) {
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseConfig 基于默认值解析一段配置 JSON（等价于 Load 的文件分支，但不读环境变量）。
func ParseConfig(raw []byte) (*Config, error) {
	return ParseConfigInto(raw, Default())
}

// WriteDefault 在 path 落一份推荐配置（首次运行自动生成，双击即开免手工复制样例）。
// 值取自 Default()（含超时/熔断/签到排程等推荐值），api_key 用 crypto/rand 随机生成：
// 安全默认优于示例占位符（listen 绑定 0.0.0.0，空 key 会把网关裸暴露给局域网）。
// 返回生成的 key 供调用方/测试使用；生产启动日志不再打印 key 明文。
// 已存在时经 O_EXCL 原子拒绝，绝不改写用户配置。
func WriteDefault(path string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("gen api_key: %w", err)
	}
	key := "sk-" + base64.RawURLEncoding.EncodeToString(raw)
	c := Default()
	c.APIKey = key
	_ = c.normalize() // Default() 全合法，normalize 仅补齐 header/idle 超时的展示值
	out, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal config: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("mkdir config dir: %w", err)
		}
	}
	// O_EXCL 原子拒绝覆盖：即使调用方漏判"不存在"，也绝不悄悄改写用户已有配置。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(out); err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	return key, nil
}

// applyCredentialEnv 把安全敏感的环境变量覆盖到配置副本。
//
// 只覆盖 API 密钥；控制台鉴权（panel.auth.*）刻意不支持环境变量——它必须和
// config.json 的面板热保存保持一致，否则「面板改密码」会被 env 静默覆盖。
// 返回是否发生了覆盖，供 saveConfig 决定是否重新 normalize / 告警。
func applyCredentialEnv(c *Config) bool {
	v := strings.TrimSpace(os.Getenv("WB2A_API_KEY"))
	if v == "" {
		c.EnvAPIKeyOverride = false
		return false
	}
	c.APIKey = v
	c.EnvAPIKeyOverride = true
	return true
}

func applyEnv(c *Config) {
	if v := os.Getenv("WB2A_LISTEN"); v != "" {
		c.Listen = v
	}
	if v := os.Getenv("WB2A_AUTH_DIR"); v != "" {
		c.AuthDir = v
	}
	if v := os.Getenv("WB2A_STATE_FILE"); v != "" {
		c.StateFile = v
	}
	applyCredentialEnv(c)
	if v := os.Getenv("WB2A_SOFT_RATE"); v != "" {
		c.Cooldown.SoftRate = v
	}
	if v := os.Getenv("WB2A_SOFT_RATE_MAX"); v != "" {
		c.Cooldown.SoftRateMax = v
	}
	if v := os.Getenv("WB2A_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.TimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_HEADER_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.HeaderTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_IDLE_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.IdleTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_USER_AGENT"); v != "" {
		c.Upstream.UserAgent = v
	}
	if v := os.Getenv("WB2A_CLIENT_VERSION"); v != "" {
		c.Upstream.ClientVersion = v
	}
	if v := os.Getenv("WB2A_CLI_VERSION"); v != "" {
		c.Upstream.CliVersion = v
	}
	if v := os.Getenv("WB2A_CLIENT_NAME"); v != "" {
		c.Upstream.ClientName = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN"); v != "" {
		c.Upstream.DeviceToken = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN_FILE"); v != "" {
		c.Upstream.DeviceTokenFile = v
	}
	if v := os.Getenv("WB2A_PASSTHROUGH_IP"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Upstream.PassthroughIP = b
		}
	}
	if v := os.Getenv("WB2A_ENV_PROXY"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Upstream.EnvProxy = b
		}
	}
	if v := os.Getenv("WB2A_SANITIZE_FINGERPRINTS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Features.SanitizeBlacklistFingerprints = b
		}
	}
	if v := os.Getenv("WB2A_PROMPT_MODE"); v != "" {
		c.Prompt.Mode = v
	}
	if v := os.Getenv("WB2A_PROMPT_FILE"); v != "" {
		c.Prompt.File = v
	}
	if v := os.Getenv("WB2A_EXPIRING_SOON"); v != "" {
		c.Pool.ExpiringSoon = v
	}
	if v := os.Getenv("WB2A_PREFER_EXPIRING"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Pool.PreferExpiring = b
		}
	}
	if v := os.Getenv("WB2A_DNS"); v != "" {
		c.DNSServers = splitCSV(v)
	}
}

func (c *Config) normalize() error {
	var err error
	if c.Upstream.PassthroughIP {
		log.Printf("WARN: upstream.passthrough_ip 已废弃并被强制关闭：客户端 IP/反代头绝不透传给上游")
		c.Upstream.PassthroughIP = false
	}
	if c.Upstream.EnvProxy {
		log.Printf("WARN: upstream.env_proxy=true：仅允许可信正向代理；反向代理可能自行追加代理头")
	}
	if c.Pool.Strategy, err = c.Pool.Strategy.Normalize(); err != nil {
		return fmt.Errorf("pool.strategy: %w", err)
	}
	if c.Panel.PackageDetailLimit <= 0 {
		c.Panel.PackageDetailLimit = 5
	}
	if c.Logging.RequestRetentionDays <= 0 {
		c.Logging.RequestRetentionDays = 7
	}
	if c.Logging.RequestArchiveMaxMB <= 0 {
		c.Logging.RequestArchiveMaxMB = 100
	}
	// 入站读取上限（issue #100）：空值回落默认 300s；"0" 合法（不限制）；
	// 负值无语义，fail fast（静默钳 0 会把保护悄悄关掉）。
	if c.Server.ReadTimeout == "" {
		c.Server.ReadTimeout = "300s"
	}
	if c.ServerReadTimeoutDur, err = time.ParseDuration(c.Server.ReadTimeout); err != nil {
		return fmt.Errorf("server.read_timeout: %w", err)
	}
	if c.ServerReadTimeoutDur < 0 {
		return fmt.Errorf("server.read_timeout: 负时长 %q 无意义", c.Server.ReadTimeout)
	}
	if c.SoftRateDur, err = time.ParseDuration(c.Cooldown.SoftRate); err != nil {
		return fmt.Errorf("cooldown.soft_rate: %w", err)
	}
	// 空值回落默认 2h（Default() 已置值；此兜底覆盖显式 "" 与 Default() 被绕过的场景）。
	if c.Cooldown.SoftRateMax == "" {
		c.Cooldown.SoftRateMax = "2h"
	}
	if c.SoftRateMaxDur, err = time.ParseDuration(c.Cooldown.SoftRateMax); err != nil {
		return fmt.Errorf("cooldown.soft_rate_max: %w", err)
	}
	if c.BreakerCooldownDur, err = time.ParseDuration(c.Pool.BreakerCooldown); err != nil {
		return fmt.Errorf("pool.breaker_cooldown: %w", err)
	}
	if c.BreakerCooldownMaxD, err = time.ParseDuration(c.Pool.BreakerCooldownMax); err != nil {
		return fmt.Errorf("pool.breaker_cooldown_max: %w", err)
	}
	if c.DegradeCooldownDur, err = time.ParseDuration(c.Pool.DegradeCooldown); err != nil {
		return fmt.Errorf("pool.degrade_cooldown: %w", err)
	}
	if c.DegradeCooldownMaxD, err = time.ParseDuration(c.Pool.DegradeCooldownMax); err != nil {
		return fmt.Errorf("pool.degrade_cooldown_max: %w", err)
	}
	if c.SessionTTL, err = time.ParseDuration(c.SessionSticky.TTL); err != nil {
		return fmt.Errorf("session_sticky.ttl: %w", err)
	}
	if c.SessionGCInterval, err = time.ParseDuration(c.SessionSticky.GCInterval); err != nil {
		return fmt.Errorf("session_sticky.gc_interval: %w", err)
	}
	// 快过期窗口：空 = 禁用（ExpiringSoonDur 0）；非空必须可解析（拼写错误 fail fast）。
	if c.Pool.ExpiringSoon != "" {
		if c.ExpiringSoonDur, err = time.ParseDuration(c.Pool.ExpiringSoon); err != nil {
			return fmt.Errorf("pool.expiring_soon: %w", err)
		}
	}
	if c.ExpiringSoonDur < 0 {
		c.ExpiringSoonDur = 0
		c.Pool.ExpiringSoon = "0"
	}
	// costTier 探索窗口（issue #136）：空值回落默认 30m（Default 已置；此兜底覆盖
	// 显式 ""）；"0" 是合法值（关停，完全回到现状行为），不回落；负值钳 0 同关停
	//（"−5m" 无合理语义）。
	if c.Pool.CostExploreInterval == "" {
		c.Pool.CostExploreInterval = "30m"
	}
	if c.CostExploreIntervalDur, err = time.ParseDuration(c.Pool.CostExploreInterval); err != nil {
		return fmt.Errorf("pool.cost_explore_interval: %w", err)
	}
	if c.CostExploreIntervalDur < 0 {
		c.CostExploreIntervalDur = 0
	}
	// 401 求证节流窗口：空值回落默认 60s；<=0 同样回落（"0" 若当作「每次都求证」
	// 会把刷新端点变成风暴中心，这个值没有合理的「关停」语义——要关停请用
	// pool.verify_session_on_401=false）。
	if c.Pool.SessionVerifyInterval == "" {
		c.Pool.SessionVerifyInterval = "60s"
	}
	if c.SessionVerifyIntervalDur, err = time.ParseDuration(c.Pool.SessionVerifyInterval); err != nil {
		return fmt.Errorf("pool.session_verify_interval: %w", err)
	}
	if c.SessionVerifyIntervalDur <= 0 {
		c.SessionVerifyIntervalDur = 60 * time.Second
		c.Pool.SessionVerifyInterval = "60s"
	}
	// 批量掉号风控闸门：threshold 负值钳 0（0 = 关闭）；window 空回落 "10m"，<=0 报错。
	if c.Pool.BatchDeadThreshold < 0 {
		c.Pool.BatchDeadThreshold = 0
	}
	if c.Pool.BatchDeadWindow == "" {
		c.Pool.BatchDeadWindow = "10m"
	}
	if c.BatchDeadWindowDur, err = time.ParseDuration(c.Pool.BatchDeadWindow); err != nil {
		return fmt.Errorf("pool.batch_dead_window: %w", err)
	}
	if c.BatchDeadWindowDur <= 0 {
		return fmt.Errorf("pool.batch_dead_window: 必须为正时长，收到 %q", c.Pool.BatchDeadWindow)
	}
	// 积分保底：负值钳 0（= 关闭）。0 是合法默认（关闭），无需空值回落。
	if c.Pool.CreditFloor < 0 {
		c.Pool.CreditFloor = 0
	}
	if c.Pool.BreakerThreshold <= 0 {
		c.Pool.BreakerThreshold = 3
	}
	// 连败降权参数缺省归一（非法/未设置回落默认，与 breaker_threshold 同风格）。
	if c.Pool.DegradeThreshold <= 0 {
		c.Pool.DegradeThreshold = 5
	}
	if c.Pool.DegradeCooldown == "" {
		c.Pool.DegradeCooldown = "10m"
	}
	if c.Pool.DegradeCooldownMax == "" {
		c.Pool.DegradeCooldownMax = "2h"
	}
	// global 在途分档：0/负数视为未设置回落默认 2（WAF 403 修复 P1-1）。
	if c.Pool.MaxInFlightGlobal <= 0 {
		c.Pool.MaxInFlightGlobal = 2
	}
	// 批量并发：0/负数回落默认 1（严格串行），>8 钳到 8（不报错，与 max_in_flight_global 同风格）。
	c.Pool.BatchConcurrency = batch.Normalize(c.Pool.BatchConcurrency)
	c.normalizeBatchDelay()
	if c.Pool.IdleWeightPerHour <= 0 {
		c.Pool.IdleWeightPerHour = 0.5
	}
	if c.Pool.IdleWeightMax <= 0 {
		c.Pool.IdleWeightMax = 5.0
	}
	if c.Upstream.TimeoutSeconds <= 0 {
		c.Upstream.TimeoutSeconds = 120
	}
	// header 缺省回落 timeout（保"首字节前换号"既有语义）；idle 缺省走内置大值。
	// 任务书约定：0 一律视为"未设置"走默认，真正的"禁用"留待后续（避免歧义）。
	if c.Upstream.HeaderTimeoutSeconds <= 0 {
		c.Upstream.HeaderTimeoutSeconds = c.Upstream.TimeoutSeconds
	}
	if c.Upstream.IdleTimeoutSeconds <= 0 {
		c.Upstream.IdleTimeoutSeconds = 300
	}
	if !strings.HasPrefix(c.Listen, ":") && !strings.Contains(c.Listen, ":") {
		c.Listen = ":" + c.Listen
	}
	// 空数组与 null 反序列化后覆盖掉 Default() 的排程值（键缺席才保留），在此补齐。
	// 空 = 未配置 → 回落默认；「禁用」一律走 *_enabled=false，两者互不混淆。
	if len(c.Schedule.CheckinHours) == 0 {
		c.Schedule.CheckinHours = []int{9, 21}
	}
	if len(c.Schedule.TravelHours) == 0 {
		c.Schedule.TravelHours = []int{9, 21}
	}
	if len(c.Schedule.ActivityHours) == 0 {
		c.Schedule.ActivityHours = []int{10}
	}
	if len(c.Schedule.KeepaliveHours) == 0 {
		c.Schedule.KeepaliveHours = []int{22}
	}
	if len(c.Schedule.BlackcatHours) == 0 {
		c.Schedule.BlackcatHours = []int{23}
	}
	if len(c.Schedule.GrowthHours) == 0 {
		c.Schedule.GrowthHours = []int{1}
	}
	// 余额后台刷新：启用时 minutes<=0 回落默认 60；关闭时 interval 保持 0（不启动）。
	if c.Schedule.BalanceRefreshEnabled {
		if c.Schedule.BalanceRefreshMinutes <= 0 {
			c.Schedule.BalanceRefreshMinutes = 60
		}
		c.BalanceRefreshInterval = time.Duration(c.Schedule.BalanceRefreshMinutes) * time.Minute
	}
	// 任务补领清扫：启用时 minutes<=0 回落默认 60；关闭时 interval 保持 0（不启动）。
	if c.Schedule.TaskSweepEnabled {
		if c.Schedule.TaskSweepMinutes <= 0 {
			c.Schedule.TaskSweepMinutes = 60
		}
		c.TaskSweepInterval = time.Duration(c.Schedule.TaskSweepMinutes) * time.Minute
	}
	// 夜间静默窗口：nil（键缺席）→ 默认 "00:00-08:00"；"" / "off" → ""（关闭）；非法格式 fail fast。
	if c.Schedule.QuietHours == nil {
		def := defaultQuietHours
		c.Schedule.QuietHours = &def
	} else {
		qw, err := scheduler.ParseQuietHours(*c.Schedule.QuietHours)
		if err != nil {
			return err
		}
		norm := qw.String()
		c.Schedule.QuietHours = &norm
	}
	// 模型列表 ID 风格：空串回落 colon（老配置零影响）；非法值 fail fast，
	// 不静默回落——拼错的配置静默生效会让用户以为切了风格其实没切。
	if style, err := modelid.ParseStyle(c.Models.IDStyle); err != nil {
		return fmt.Errorf("models.id_style: %w", err)
	} else {
		c.Models.IDStyle = string(style)
	}
	// 出站身份模式：空串回落 capture；非法值 fail fast（同上纪律——静默回落
	// 会让「配了 legacy 却没生效」变成一次危险的误判）。
	if _, err := upstream.ParseIdentityMode(c.Upstream.IdentityMode); err != nil {
		return err
	}
	// 抖动窗口：nil（键缺席）→ 默认 45 分钟；显式 0 = 关闭；负值按 0 处理。
	//
	// 默认值在这里落地而不是放在 scheduler 包：scheduler 的零值 Config 必须表示
	// 「不抖动」，否则测试/手工构造的调度器会凭空获得 45 分钟窗口，把既有的
	// 整点排程推演全部带偏。生产路径一定经过 normalize，所以线上默认仍是 45。
	//
	// 45 与 scheduler.DefaultJitterMinutes 同值（两处都改了才算改；单测
	// cmd/server 的 TestJitterMinutesTriState 会钉住这里的口径）。
	if c.Schedule.JitterMinutes == nil {
		def := defaultJitterMinutes
		c.Schedule.JitterMinutes = &def
	} else if *c.Schedule.JitterMinutes < 0 {
		zero := 0
		c.Schedule.JitterMinutes = &zero
	}
	// 定时保活临期刷新阈值：空回落 "168h"（7 天）；"0" = 每次保活都刷新；负值报错。
	if c.Schedule.KeepaliveRenewBefore == "" {
		c.Schedule.KeepaliveRenewBefore = "168h"
	}
	if c.KeepaliveRenewBeforeDur, err = time.ParseDuration(c.Schedule.KeepaliveRenewBefore); err != nil {
		return fmt.Errorf("schedule.keepalive_renew_before: %w", err)
	}
	if c.KeepaliveRenewBeforeDur < 0 {
		return fmt.Errorf("schedule.keepalive_renew_before: 负时长 %q 无意义", c.Schedule.KeepaliveRenewBefore)
	}
	if err := c.validateScheduleHours(); err != nil {
		return err
	}
	if err := c.normalizePanelAuth(); err != nil {
		return err
	}
	return c.normalizePrompt()
}

// normalizePanelAuth 解析控制台鉴权：模式、PBKDF2 哈希、会话时长、Cookie 策略、
// 登录限流参数。规则：
//   - 空 mode：有 api_key → legacy_api_key（旧行为），否则 none；
//   - 显式 legacy_api_key 但 api_key 为空 → 报错（否则等于无凭据放行）；
//   - 显式 password 但 hash 为空 → 合法但锁定（不能因为控制台没配密码让网关启动失败）；
//   - 非法 mode / cookie_secure / 时长 / hash 格式 → fail fast。
func (c *Config) normalizePanelAuth() error {
	configured, err := panelauth.ParseMode(c.Panel.Auth.Mode)
	if err != nil {
		return err
	}
	mode := configured
	if mode == "" {
		mode = panelauth.ResolveMode("", c.APIKey)
	}
	if mode == panelauth.ModeLegacyAPIKey && c.APIKey == "" {
		return fmt.Errorf("panel.auth.mode=legacy_api_key 但 api_key 为空；请设置 api_key，或改用 none / password")
	}

	// 空串 = 未配置 → 回落默认；与项目其他时长字段保持同一风格。
	ttlStr := strings.TrimSpace(c.Panel.Auth.SessionTTL)
	if ttlStr == "" {
		ttlStr = "720h"
		c.Panel.Auth.SessionTTL = ttlStr
	}
	idleStr := strings.TrimSpace(c.Panel.Auth.SessionIdle)
	if idleStr == "" {
		idleStr = "0"
		c.Panel.Auth.SessionIdle = idleStr
	}
	lockoutStr := strings.TrimSpace(c.Panel.Auth.LoginLockout)
	if lockoutStr == "" {
		lockoutStr = "15m"
		c.Panel.Auth.LoginLockout = lockoutStr
	}
	ttl, err := time.ParseDuration(ttlStr)
	if err != nil {
		return fmt.Errorf("panel.auth.session_ttl: %w", err)
	}
	idle, err := time.ParseDuration(idleStr)
	if err != nil {
		return fmt.Errorf("panel.auth.session_idle: %w", err)
	}
	lockout, err := time.ParseDuration(lockoutStr)
	if err != nil {
		return fmt.Errorf("panel.auth.login_lockout: %w", err)
	}
	if ttl <= 0 || lockout <= 0 {
		return fmt.Errorf("panel.auth.session_ttl / login_lockout 必须为正时长")
	}
	if idle < 0 {
		return fmt.Errorf("panel.auth.session_idle: 不能为负时长")
	}
	cfg := panelauth.NormalizeConfig(panelauth.Config{
		Mode:          mode,
		PasswordHash:  strings.TrimSpace(c.Panel.Auth.PasswordHash),
		SessionTTL:    ttl,
		SessionIdle:   idle,
		CookieSecure:  strings.TrimSpace(c.Panel.Auth.CookieSecure),
		LoginMaxFails: c.Panel.Auth.LoginMaxFails,
		LoginLockout:  lockout,
	})
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.SessionIdle != idle {
		// idle > ttl 时把钳制结果写回，避免面板回显一个运行时并不生效的值。
		c.Panel.Auth.SessionIdle = cfg.SessionIdle.String()
	}
	c.PanelAuthRuntime = cfg
	if c.Panel.Auth.CookieSecure == "" {
		c.Panel.Auth.CookieSecure = cfg.CookieSecure
	}
	if c.Panel.Auth.LoginMaxFails <= 0 {
		c.Panel.Auth.LoginMaxFails = cfg.LoginMaxFails
	}
	if configured != "" {
		c.Panel.Auth.Mode = string(mode)
	}
	return nil
}

// normalizeBatchDelay 归一把控制面批量任务账号间随机停顿区间：缺席默认 800~2000ms，
// 负值按 0（显式关闭）处理，max<min 时自动对齐。
func (c *Config) normalizeBatchDelay() {
	const (
		defMinMs = 800
		defMaxMs = 2000
	)
	if c.Pool.BatchDelayMinMs == nil {
		v := defMinMs
		c.Pool.BatchDelayMinMs = &v
	} else if *c.Pool.BatchDelayMinMs < 0 {
		v := 0
		c.Pool.BatchDelayMinMs = &v
	}
	if c.Pool.BatchDelayMaxMs == nil {
		v := defMaxMs
		if *c.Pool.BatchDelayMinMs > v {
			v = *c.Pool.BatchDelayMinMs
		}
		c.Pool.BatchDelayMaxMs = &v
	} else if *c.Pool.BatchDelayMaxMs < 0 {
		v := 0
		c.Pool.BatchDelayMaxMs = &v
	}
	if *c.Pool.BatchDelayMaxMs < *c.Pool.BatchDelayMinMs {
		if *c.Pool.BatchDelayMaxMs == 0 {
			v := 0
			c.Pool.BatchDelayMinMs = &v
		} else {
			v := *c.Pool.BatchDelayMinMs
			c.Pool.BatchDelayMaxMs = &v
		}
	}
	c.BatchDelayMinDur = time.Duration(*c.Pool.BatchDelayMinMs) * time.Millisecond
	c.BatchDelayMaxDur = time.Duration(*c.Pool.BatchDelayMaxMs) * time.Millisecond
}

// normalizePrompt 校验 prompt.mode 并按 file 加载提示词文本（custom/append 模式）。
//
// mode 非法（非 passthrough/custom/append）启动报错，避免静默回落到某一分支；
// custom/append 模式下 file 非空但不可读 → 报错（fail fast），file 空 → 用内置默认
// （两模式共用同一加载路径，PromptText 均非空）。
// passthrough 模式不加载文本（透传客户端原始 system，文本在降级时用 prompt.Degraded）。
func (c *Config) normalizePrompt() error {
	switch m := strings.ToLower(strings.TrimSpace(c.Prompt.Mode)); m {
	case "", "passthrough":
		c.Prompt.Mode = "passthrough"
	case "custom":
		c.Prompt.Mode = "custom"
	case "append":
		c.Prompt.Mode = "append"
	default:
		return fmt.Errorf("prompt.mode: %q 不是合法值（passthrough / custom / append）", c.Prompt.Mode)
	}
	if c.Prompt.Mode == "custom" || c.Prompt.Mode == "append" {
		text, err := prompt.Load(c.Prompt.Mode, c.Prompt.File)
		if err != nil {
			return err
		}
		c.PromptText = text
	}
	return nil
}

// validateScheduleHours 校验排程小时落在 0-23。
//
// 为什么不用 `[-1]` 之类的哨兵值表意"禁用"：非法小时被静默吞掉时，用户以为关掉了签到，
// 实际可能被当成另一个整点照常执行；这里直接快速失败，并在错误信息里指向正确的开关
// （checkin_enabled / keepalive_enabled），避免用户靠猜哨兵值来配。
func (c *Config) validateScheduleHours() error {
	if err := checkHourRange("schedule.checkin_hours", "checkin_enabled", c.Schedule.CheckinHours); err != nil {
		return err
	}
	if err := checkHourRange("schedule.travel_hours", "travel_enabled", c.Schedule.TravelHours); err != nil {
		return err
	}
	if err := checkHourRange("schedule.activity_hours", "activity_enabled", c.Schedule.ActivityHours); err != nil {
		return err
	}
	if err := checkHourRange("schedule.keepalive_hours", "keepalive_enabled", c.Schedule.KeepaliveHours); err != nil {
		return err
	}
	if err := checkHourRange("schedule.blackcat_hours", "blackcat_enabled", c.Schedule.BlackcatHours); err != nil {
		return err
	}
	return checkHourRange("schedule.growth_hours", "growth_enabled", c.Schedule.GrowthHours)
}

func checkHourRange(field, switchKey string, hours []int) error {
	for _, h := range hours {
		if h < 0 || h > 23 {
			return fmt.Errorf("%s: %d 不是合法小时（0-23）；如要关闭该任务请设 schedule.%s=false", field, h, switchKey)
		}
	}
	return nil
}

// splitCSV 逗号分隔 → 去空白、丢空项（WB2A_DNS 用）。
func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
