// Package scheduler 定时任务：签到 / 活跃上报 / 猫猫旅行 / token keepalive 四类独立排程。
// 签到成功后重新查余额，余额 > 0 的冷却账号自动解冻。
package scheduler

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// Config 调度器依赖。
//
// 任务开关用「禁用」命名而非「启用」：零值 Config 即四类任务都启用（hours 回落默认），
// 与引入开关前的行为逐字一致（老调用方/老测试无需改动）。
type Config struct {
	Pool           *pool.Pool
	Upstream       *upstream.Client
	CheckinHours   []int // 默认 [9, 21]
	TravelHours    []int // 默认 [9,21]：一趟派出 + 一趟领奖闭环
	ActivityHours  []int // 默认 [10]
	KeepaliveHours []int // 默认 [22]
	BlackcatHours  []int // 默认 [23]：夜猫子（23:00–08:00 计数窗口）
	GrowthHours    []int // 默认 [1]：成长任务队列（Sequential 族每日零点解锁一环，
	// 01:00 自动扫描+执行；避开零点整防解锁竞态）

	// KeepaliveRenewBefore 保活的临期刷新阈值：AT 剩余有效期大于该值时跳过刷新
	// （0 = 每次保活都刷新，保持测试与零值 Config 既有行为；默认由装配层设为 168h=7d）。
	// 定时保活与面板手动「全部保活」统一受此阈值与「坏 RT 跳过」保护；单号强刷保留独立接口。
	KeepaliveRenewBefore time.Duration

	// BatchDelayMin / BatchDelayMax 批量任务相邻账号之间的随机停顿区间；
	// 零值代表测试/手工构造时不额外等待（生产装配层默认注入 800~2000ms）。
	BatchDelayMin time.Duration
	BatchDelayMax time.Duration

	// ExpiringSoonWindow 快过期积分窗口：签到/余额刷新查余额时，把到期时间
	// <= now+window 的套餐余额标记为"快过期"（pool 据此做最早到期优先，见
	// entry.creditsEarliestExpiry）。<=0 时不做路由门槛；展示仍使用完整逐包数据。
	ExpiringSoonWindow time.Duration

	// CheckinDisabled 显式关闭签到排程（对应 config 的 schedule.checkin_enabled=false）。
	// 禁用后不再有任何签到时点。旅行不再搭签到便车（已剥离为独立排程）。
	CheckinDisabled bool
	// TravelDisabled 显式关闭猫猫旅行排程（schedule.travel_enabled=false）。
	TravelDisabled bool
	// ActivityDisabled 显式关闭活跃上报排程（schedule.activity_enabled=false）。
	ActivityDisabled bool
	// KeepaliveDisabled 显式关闭 token 保活排程（schedule.keepalive_enabled=false）。
	KeepaliveDisabled bool
	// BlackcatDisabled 显式关闭夜猫子排程（schedule.blackcat_enabled=false）。
	BlackcatDisabled bool
	// GrowthDisabled 显式关闭成长任务自动排程（schedule.growth_enabled=false）。
	GrowthDisabled bool

	// IncludeDisabledInTasks 让「保号类」四任务（签到 / 活跃上报 / token 保活 / 余额刷新）
	// 对已禁用（disabled）的账号也执行（schedule.include_disabled_in_tasks）。
	// 缺省 false = 保持「禁用的跳过」既有语义；打开后禁用号照常签到保号，但**仍不参与
	// 选号**——pool.pick 侧的 disabled 过滤与本开关无关。
	IncludeDisabledInTasks bool

	// JitterMinutes 按账号的分钟级时刻抖动窗口（schedule.jitter_minutes）。
	//
	// 为什么需要：网关出口 IP 只有一个，而排程只精确到小时——不抖动的话 24 个
	// 账号会在同一个整点做完全相同的动作（签到/上报/保活/夜猫子），这是比 HTTP
	// 头更直接的关联特征。抖动让每个账号落在该小时内的不同分钟，按 uid 稳定
	// 散列、按自然日轮换。
	//
	// 三态语义（用指针区分「没配」与「配了 0」）：
	//   - nil（键缺席）→ 默认 DefaultJitterMinutes（45），新部署自带抖动；
	//   - 0（显式配置）→ 关闭抖动，回到整点同时打（与引入前逐秒一致）；
	//   - >0 → 该窗口分钟数。
	//
	// 窗口刻意不取 60，留余量避免尾部账号撞进下一小时（例如 checkin_hours
	// 同时含 9 和 21 时两轮不互相侵入）。
	JitterMinutes *int

	// GrowthHook 成长任务队列执行回调（panel.RunGrowthQueueOnce：扫描全部账号
	// 待办并执行，与面板「执行全部待办」按钮同管线）。调度器只管时点不管实现——
	// panel 在 scheduler 之后构造，用 SetGrowthHook 事后挂载；nil 时到点跳过。
	GrowthHook func()

	// TaskSweepHook 任务补领清扫回调（panel.RunTaskSweepOnce：把「已达标未领」
	// 的任务奖励领掉，不跑任何行为链路）。与 GrowthHook 同款延迟挂载；nil 时
	// ticker 到点跳过。见 issue #174：成长队列与「一键完成」都不负责这条补领链路。
	TaskSweepHook func()

	// TaskSweepScheduledHook 定时任务补领清扫回调（返回本轮是否因连续 401 而提前中止）。
	// 挂载后由 StartTaskSweep 优先调用，用于触发保护性指数退避；未挂载时回落 TaskSweepHook。
	TaskSweepScheduledHook func() bool

	// QuietHours 夜间静默窗口（如 "00:00-08:00"，空串/"off"=关闭）。
	// 仅暂停高频周期轮询（余额后台刷新与任务补领清扫）；不影响整点签到/保活/成长队列
	// 以及面板手动触发。零值 Config 默认不开启，保持既有单测语义。
	QuietHours string

	// CreditTrendHook 积分走势采样回调（main 注入：读池快照 → creditline.Add）。
	// 每轮余额刷新与每轮签到结束后各调一次——这两条路径都会把权威余额写回池，
	// 采样点因此总是「刚刷新过的那份余额」。与 GrowthHook 同款延迟挂载；nil 时跳过。
	CreditTrendHook func()
}

// Scheduler 调度器。
type Scheduler struct {
	cfg Config

	// mu/adoptTried 领养当日失败记录：uid → 自然日（CST）。门槛未达的账号当日不再重试，
	// 避免同日多趟对上游重试轰炸；进程重启即清零（无需持久化）。
	mu         sync.Mutex
	adoptTried map[string]string

	// ledger 抖动轮次的「已执行」台账：保证抖动续跑期间一个账号只执行一次
	// （见 jitter.go 的 firedMarker / shouldFire）。
	ledger slotLedger

	// schedMu 保护排程参数（时点/开关）；Reconfigure 可在运行期热改（面板保存配置时调用）。
	// rearmSchedule/rearmBalance/rearmSweep 是「排程已变，立即重算」通知：Run 与
	// 各周期循环各自消费，分别用独立 channel（同 channel 被多个 select 消费会丢信号）。
	schedMu       sync.Mutex
	rearmSchedule chan struct{}
	rearmBalance  chan struct{}
	rearmSweep    chan struct{}

	// balanceInterval 余额刷新间隔（纳秒，0=暂停）。atomic 读写：执行循环每轮读当前值，
	// SetBalanceInterval 可任意时刻热改（面板保存配置）。
	balanceInterval atomic.Int64

	// sweepInterval 任务补领清扫间隔（纳秒，0=暂停）。语义同 balanceInterval：
	// SetTaskSweepInterval 可热改（面板保存配置后下一轮生效）。
	sweepInterval atomic.Int64

	// lastBalanceRefresh 最近一次后台余额刷新的完成时刻（Unix 纳秒，0=尚未跑过）。
	// 供面板「到期提醒」标注数据年龄：卡片展示的是这份快照，必须让年龄可读，
	// 否则界面 5 秒轮询会让人误以为数据也是 5 秒级新鲜。
	lastBalanceRefresh atomic.Int64

	// 批量任务单飞：同一任务同一时刻只允许一轮，避免「定时器 + 面板按钮」或
	// 重复点击把同一批账号打两遍。
	//   - balanceRun 用 Coalescer 合并：手动刷新恰逢后台在跑时等它结束（数据就是
	//     刚查回来那份），不重复打上游；
	//   - 其余四个任务用 TryLock 跳过：动作幂等但重复跑纯属浪费配额，直接让
	//     后来者拿到 false / 打一行跳过日志。
	balanceRun   batch.Coalescer
	balanceAsync sync.Mutex
	checkinRun   sync.Mutex
	travelRun    sync.Mutex
	activityRun  sync.Mutex
	keepaliveRun sync.Mutex
	blackcatRun  sync.Mutex

	// batchDelayConfigured / batchDelayMin / batchDelayMax 控制账号间随机停顿节拍（热生效）。
	batchDelayConfigured atomic.Bool
	batchDelayMin        atomic.Int64
	batchDelayMax        atomic.Int64

	// 任务实时运行态与补偿结果缓存（供面板 overview/compensation 纯只读轮询与展示进度）。
	progressMu sync.Mutex
	taskStates TasksStatusSnapshot
	compMu     sync.Mutex
	compCache  []CompensationRow
	compAt     time.Time
	compActive bool
	compDone   int
	compTotal  int
	compRun    sync.Mutex

	// batchPaused 批量掉号风控闸门触发后暂停所有定时后台调度（手动按钮仍可用）。
	batchPaused atomic.Bool

	// quietWindow 夜间静默窗口（schedMu 保护，支持运行期热改）。
	quietWindow QuietWindow
	// slot401 按「排程小时+任务」记录 401 账号集合，用于抖动窗口内跨分钟保留熔断状态。
	slot401 slot401Tracker
	// balanceBackoffStreak / sweepBackoffStreak 周期任务遇到连续 401 中止后的保护性退避连击数。
	balanceBackoffStreak atomic.Int32
	sweepBackoffStreak   atomic.Int32
	// nowFunc 时钟注入点（nil 时使用 time.Now，仅单测注入确定时间）。
	nowFunc func() time.Time

	// bg 跟踪后台任务，停机时先等它们收尾再 flush 状态/凭证。
	bg sync.WaitGroup
}

// Wait 等待已启动的后台任务收尾；调用方应在停止 HTTP 与取消 ctx 后调用。
func (s *Scheduler) Wait() {
	if s != nil {
		s.bg.Wait()
	}
}

// DefaultBatch401AbortThreshold 单轮/单槽位后台任务连续遇到 401 的提前中止阈值。
const DefaultBatch401AbortThreshold = 3

// TaskRunState 单个后台/全量任务的运行态与进度摘要（供面板轮询显示，不触发上游）。
type TaskRunState struct {
	Running   bool      `json:"running"`
	Done      int       `json:"done,omitempty"`
	Total     int       `json:"total,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// TasksStatusSnapshot 五类主要全量任务的运行态汇总。
type TasksStatusSnapshot struct {
	Checkin   TaskRunState `json:"checkin"`
	Travel    TaskRunState `json:"travel"`
	Activity  TaskRunState `json:"activity"`
	Keepalive TaskRunState `json:"keepalive"`
	Balance   TaskRunState `json:"balance"`
}

// New 构建。
func New(cfg Config) *Scheduler {
	if len(cfg.CheckinHours) == 0 {
		cfg.CheckinHours = []int{9, 21}
	}
	if len(cfg.TravelHours) == 0 {
		cfg.TravelHours = []int{9, 21}
	}
	if len(cfg.ActivityHours) == 0 {
		cfg.ActivityHours = []int{10}
	}
	if len(cfg.KeepaliveHours) == 0 {
		cfg.KeepaliveHours = []int{22}
	}
	if len(cfg.BlackcatHours) == 0 {
		cfg.BlackcatHours = []int{23}
	}
	s := &Scheduler{
		cfg:           cfg,
		adoptTried:    make(map[string]string),
		rearmSchedule: make(chan struct{}, 1),
		rearmBalance:  make(chan struct{}, 1),
		rearmSweep:    make(chan struct{}, 1),
	}
	if cfg.BatchDelayMin > 0 || cfg.BatchDelayMax > 0 {
		s.SetBatchDelay(cfg.BatchDelayMin, cfg.BatchDelayMax)
	}
	if qw, err := ParseQuietHours(cfg.QuietHours); err == nil {
		s.quietWindow = qw
	}
	return s
}

func (s *Scheduler) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

func (s *Scheduler) quietWindowCopy() QuietWindow {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.quietWindow
}

// SetQuietHours 热更新夜间静默窗口（空串/"off"=关闭），立即重算高频周期循环。
func (s *Scheduler) SetQuietHours(spec string) error {
	qw, err := ParseQuietHours(spec)
	if err != nil {
		return err
	}
	s.schedMu.Lock()
	s.quietWindow = qw
	s.schedMu.Unlock()
	poke(s.rearmBalance)
	poke(s.rearmSweep)
	return nil
}

// shouldSkipDisabledInTask 判定账号是否应被「保号类」任务跳过：
//   - 未禁用（含 paused 暂停选号账号）→ 永远执行；
//   - session_dead（待重登）或 banned（封禁）→ 即使 includeDisabled=true 也始终跳过，
//     避免用已吊销凭证全天候高频撞上游 401；
//   - manual 人工禁用或旧未分型禁用 → 由 includeDisabled 决定。
func shouldSkipDisabledInTask(st pool.Status, includeDisabled bool) bool {
	if !st.Disabled {
		return false
	}
	if st.DisabledKind == pool.DisableKindSessionDead || st.DisabledKind == pool.DisableKindBanned {
		return true
	}
	return !includeDisabled
}

// ExpiringSoonWindow 返回当前快过期路由窗口（读取时与热配置写在 schedMu 下同步）。
func (s *Scheduler) ExpiringSoonWindow() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.ExpiringSoonWindow
}

// SetExpiringSoonWindow 热更新快过期路由窗口。窗口变化时清空池内旧快照，避免在下一轮
// 余额刷新覆盖前，继续用旧窗口得出的最早到期顺序选号。
func (s *Scheduler) SetExpiringSoonWindow(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	changed := s.cfg.ExpiringSoonWindow != d
	s.cfg.ExpiringSoonWindow = d
	poolRef := s.cfg.Pool
	s.schedMu.Unlock()
	if changed && poolRef != nil {
		poolRef.ClearExpiringSnapshots()
	}
}

// Reconfigure 热更新排程参数（面板保存配置后调用）：改时点/开关并通知运行中的循环重算。
// 空 hours 视为「未配置」保留原值（与 config.normalize 的回落语义一致）。
// SetGrowthHook 挂载/替换成长任务队列回调（panel 构造晚于 scheduler，事后接线）。
func (s *Scheduler) SetGrowthHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.GrowthHook = fn
	s.schedMu.Unlock()
}

// includeDisabledInTasks 返回保号类任务是否应覆盖禁用账号（配置快照，供循环开头取一次）。
func (s *Scheduler) includeDisabledInTasks() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.IncludeDisabledInTasks
}

// SetIncludeDisabledInTasks 热更新「保号类任务是否覆盖禁用账号」
// （schedule.include_disabled_in_tasks）。
// 用独立 setter 而非并入 Reconfigure：后者已有 12 个位置参数，继续追加会让调用点难以
// 校对；本开关语义独立（只影响账号过滤，不影响时点），单独设值更清晰。
func (s *Scheduler) SetIncludeDisabledInTasks(v bool) {
	s.schedMu.Lock()
	s.cfg.IncludeDisabledInTasks = v
	s.schedMu.Unlock()
}

// jitterMinutes 当前生效的按账号抖动窗口（分钟）。<=0 表示关闭。
//
// 三态：nil（未配置）→ 使用 Config.JitterMinutes 的**装配层默认值**。注意这里
// 不硬编码默认数字：默认值由 main 在装配时写入（config.schedule.jitter_minutes
// 的缺省），这样零值 Config（测试、手工构造）就是「不抖动」，与引入抖动前的
// 行为逐秒一致——否则测试用的 &Scheduler{cfg: Config{...}} 会凭空获得抖动，
// 既有排程推演用例全部失真。
func (s *Scheduler) jitterMinutes() int {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.cfg.JitterMinutes == nil {
		return 0
	}
	return *s.cfg.JitterMinutes
}

// SetJitterMinutes 热更新按账号抖动窗口（schedule.jitter_minutes）。
// nil = 关闭（零值语义）；显式 0 同样关闭。默认值由装配层显式传入。
func (s *Scheduler) SetJitterMinutes(v *int) {
	s.schedMu.Lock()
	s.cfg.JitterMinutes = v
	s.schedMu.Unlock()
}

// keepaliveRenewBefore 返回当前定时保活的临期刷新阈值（<=0 表示总是刷新）。
func (s *Scheduler) keepaliveRenewBefore() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.KeepaliveRenewBefore
}

// SetKeepaliveRenewBefore 热更新保活的临期刷新阈值（schedule.keepalive_renew_before）。
func (s *Scheduler) SetKeepaliveRenewBefore(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	s.cfg.KeepaliveRenewBefore = d
	s.schedMu.Unlock()
}

// SetBatchDelay 热更新调度器各批量循环的账号间随机停顿区间 [min, max]；
// 显式传入 (0, 0) 会覆盖内置包级延迟。
func (s *Scheduler) SetBatchDelay(min, max time.Duration) {
	if min < 0 {
		min = 0
	}
	if max < min {
		max = min
	}
	s.batchDelayMin.Store(int64(min))
	s.batchDelayMax.Store(int64(max))
	s.batchDelayConfigured.Store(true)
}

// paceDelay 返回账号间随机停顿时长：优先用配置注入窗口，未配置时回落 [fallback, 2.5*fallback]。
func (s *Scheduler) paceDelay(fallback time.Duration) time.Duration {
	if s.batchDelayConfigured.Load() {
		return batch.RandomDelay(time.Duration(s.batchDelayMin.Load()), time.Duration(s.batchDelayMax.Load()))
	}
	if fallback <= 0 {
		return 0
	}
	return batch.RandomDelay(fallback, fallback*5/2)
}

// subStepDelay 返回同账号多个相邻步骤（如签到后紧接连登任务）间的短随机停顿；
// 仅在启用了账号间延迟时生效，测试零延迟路径返回 0。
func (s *Scheduler) subStepDelay() time.Duration {
	d := s.paceDelay(0)
	if d <= 0 {
		return 0
	}
	gap := batch.RandomDelay(200*time.Millisecond, 500*time.Millisecond)
	if gap > d {
		return d
	}
	return gap
}

func (s *Scheduler) taskStatePtr(kind string) *TaskRunState {
	switch kind {
	case "checkin":
		return &s.taskStates.Checkin
	case "travel":
		return &s.taskStates.Travel
	case "activity":
		return &s.taskStates.Activity
	case "keepalive":
		return &s.taskStates.Keepalive
	case "balance":
		return &s.taskStates.Balance
	default:
		return nil
	}
}

func (s *Scheduler) beginTask(kind string, total int) {
	s.progressMu.Lock()
	if st := s.taskStatePtr(kind); st != nil {
		st.Running = true
		st.Done = 0
		st.Total = total
		st.UpdatedAt = time.Now()
	}
	s.progressMu.Unlock()
}

func (s *Scheduler) setTaskTotal(kind string, total int) {
	s.progressMu.Lock()
	if st := s.taskStatePtr(kind); st != nil {
		st.Total = total
		st.UpdatedAt = time.Now()
	}
	s.progressMu.Unlock()
}

func (s *Scheduler) stepTask(kind string, done int) {
	s.progressMu.Lock()
	if st := s.taskStatePtr(kind); st != nil {
		st.Done = done
		st.UpdatedAt = time.Now()
	}
	s.progressMu.Unlock()
}

func (s *Scheduler) endTask(kind string) {
	s.progressMu.Lock()
	if st := s.taskStatePtr(kind); st != nil {
		st.Running = false
		st.UpdatedAt = time.Now()
	}
	s.progressMu.Unlock()
}

func (s *Scheduler) isTaskRunning(kind string) bool {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	if st := s.taskStatePtr(kind); st != nil {
		return st.Running
	}
	return false
}

// TasksStatus 返回五类全量任务的当前在途状态与进度（纯内存读取）。
func (s *Scheduler) TasksStatus() TasksStatusSnapshot {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	return s.taskStates
}

// SetBatchPaused 暂停或恢复全部定时后台任务（批量掉号闸门触发时由 pool hook 置 true，
// 人工核查后经面板恢复置 false；不影响手动按钮触发）。
func (s *Scheduler) SetBatchPaused(paused bool, reason string) {
	prev := s.batchPaused.Swap(paused)
	if !paused {
		s.balanceBackoffStreak.Store(0)
		s.sweepBackoffStreak.Store(0)
		poke(s.rearmBalance)
		poke(s.rearmSweep)
	}
	if paused && !prev {
		log.Printf("WARN: [scheduler] 定时后台任务已暂停（%s）；手动触发仍可用，确认安全后请在面板恢复", reason)
	} else if !paused && prev {
		log.Printf("INFO: [scheduler] 定时后台任务已恢复（%s）", reason)
	}
}

// BatchPaused 报告定时后台任务是否因风控闸门处于暂停状态。
func (s *Scheduler) BatchPaused() bool {
	return s.batchPaused.Load()
}

func (s *Scheduler) Reconfigure(checkinHours, travelHours, activityHours, keepaliveHours, blackcatHours, growthHours []int,
	checkinDisabled, travelDisabled, activityDisabled, keepaliveDisabled, blackcatDisabled, growthDisabled bool) {
	s.schedMu.Lock()
	if len(checkinHours) > 0 {
		s.cfg.CheckinHours = checkinHours
	}
	if len(travelHours) > 0 {
		s.cfg.TravelHours = travelHours
	}
	if len(activityHours) > 0 {
		s.cfg.ActivityHours = activityHours
	}
	if len(keepaliveHours) > 0 {
		s.cfg.KeepaliveHours = keepaliveHours
	}
	if len(blackcatHours) > 0 {
		s.cfg.BlackcatHours = blackcatHours
	}
	if len(growthHours) > 0 {
		s.cfg.GrowthHours = growthHours
	}
	s.cfg.CheckinDisabled = checkinDisabled
	s.cfg.TravelDisabled = travelDisabled
	s.cfg.ActivityDisabled = activityDisabled
	s.cfg.KeepaliveDisabled = keepaliveDisabled
	s.cfg.BlackcatDisabled = blackcatDisabled
	s.cfg.GrowthDisabled = growthDisabled
	s.schedMu.Unlock()
	poke(s.rearmSchedule)
	poke(s.rearmBalance)
}

// poke 非阻塞发一次唤醒信号（已有待处理信号则忽略，语义等价）。
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// nextFire 返回 now 之后最近的一个整点触发时间；hours 为本地小时（0-23）。
func nextFire(now time.Time, hours []int) time.Time {
	var earliest time.Time
	for _, h := range hours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		if !t.After(now) {
			t = t.Add(24 * time.Hour)
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// taskKind 调度任务类型。
type taskKind int

const (
	taskCheckin taskKind = iota
	taskTravel
	taskActivity
	taskKeepalive
	taskBlackcat
	taskGrowth
)

// nextWake 返回 now 之后最近的唤醒时刻，以及该时刻需要执行的全部任务。
// 多类任务若配到同一小时（如签到与旅行都含 9），该时刻多类任务需一并执行。
// 已显式禁用的任务不进候选（nextFire 对其零值返回零时间，nextWake 再跳过零时点）。
// 排程参数在 schedMu 下快照，与 Reconfigure 的并发写隔离。
func (s *Scheduler) nextWake(now time.Time) (time.Time, []taskKind) {
	// 抖动续跑：若「现在」正处在某个任务的小时窗口内（[h:00, h:jitter)），
	// 下一跳设为「1 分钟后」继续补 tick。
	//
	// 为什么必须有它：抖动把各账号的时刻摊到该小时内的不同分钟，而排程本身
	// 只在该小时整点唤醒一次——不续跑的话，被摊到 h:07 的账号在整点那一轮
	// 因「未到点」被跳过，之后调度器直接排到下一天，它当天就永远不执行了。
	// 有了续跑，调度器在窗口内每分钟醒一次，逐批把到点的账号放出去；
	// 窗口结束后 nextFire 自然给出下一个整点，续跑随之停止（不会无限循环）。
	//
	// 注意续跑是**叠加**在排程时点之上的：baseNextWake 保持「下一个排程时点」
	// 的原有语义（测试与手工排演都依赖它），续跑只在本轮窗口真正生效时提前
	// 唤醒。两者取更早者。
	next, kinds := s.baseNextWake(now)
	if at, jk := s.jitterContinuation(now); !at.IsZero() && (next.IsZero() || at.Before(next)) {
		return at, jk
	}
	return next, kinds
}

// baseNextWake 返回下一个**排程时点**（小时整点）与届时该跑的任务种类。
// 保持引入抖动前的原有语义：不受抖动窗口影响。
func (s *Scheduler) baseNextWake(now time.Time) (time.Time, []taskKind) {
	s.schedMu.Lock()
	checkinHours, keepaliveHours, blackcatHours := s.cfg.CheckinHours, s.cfg.KeepaliveHours, s.cfg.BlackcatHours
	travelHours, activityHours := s.cfg.TravelHours, s.cfg.ActivityHours
	checkinOff, keepaliveOff, blackcatOff := s.cfg.CheckinDisabled, s.cfg.KeepaliveDisabled, s.cfg.BlackcatDisabled
	growthHours, growthOff := s.cfg.GrowthHours, s.cfg.GrowthDisabled
	travelOff, activityOff := s.cfg.TravelDisabled, s.cfg.ActivityDisabled
	s.schedMu.Unlock()

	type slot struct {
		at   time.Time
		kind taskKind
	}
	var slots []slot
	if !checkinOff {
		slots = append(slots, slot{nextFire(now, checkinHours), taskCheckin})
	}
	if !travelOff {
		slots = append(slots, slot{nextFire(now, travelHours), taskTravel})
	}
	if !activityOff {
		slots = append(slots, slot{nextFire(now, activityHours), taskActivity})
	}
	if !keepaliveOff {
		slots = append(slots, slot{nextFire(now, keepaliveHours), taskKeepalive})
	}
	if !blackcatOff {
		slots = append(slots, slot{nextFire(now, blackcatHours), taskBlackcat})
	}
	if !growthOff {
		slots = append(slots, slot{nextFire(now, growthHours), taskGrowth})
	}
	var earliest time.Time
	for _, sl := range slots {
		if sl.at.IsZero() {
			continue
		}
		if earliest.IsZero() || sl.at.Before(earliest) {
			earliest = sl.at
		}
	}
	if earliest.IsZero() {
		return time.Time{}, nil
	}
	var kinds []taskKind
	for _, sl := range slots {
		if !sl.at.IsZero() && sl.at.Equal(earliest) {
			kinds = append(kinds, sl.kind)
		}
	}
	return earliest, kinds
}

// jitterContinuation 报告「抖动窗口内是否需要再补一轮」，返回下一次唤醒时刻
// 与本轮要派发的任务种类；不在窗口内返回零时间。
//
// 只对受抖动影响的控制面按账号扇出任务生效（签到 / 活跃上报 / 保活 / 旅行 / 夜猫子）——
// 成长队列是独立异步入口，不吃账号级抖动。
func (s *Scheduler) jitterContinuation(now time.Time) (time.Time, []taskKind) {
	window := s.jitterMinutes()
	if window <= 0 || window >= 60 {
		return time.Time{}, nil // 未开抖动（或窗口畸形）→ 不续跑，保持原行为
	}

	s.schedMu.Lock()
	type taskHours struct {
		hours []int
		off   bool
		kind  taskKind
	}
	tasks := []taskHours{
		{s.cfg.CheckinHours, s.cfg.CheckinDisabled, taskCheckin},
		{s.cfg.TravelHours, s.cfg.TravelDisabled, taskTravel},
		{s.cfg.ActivityHours, s.cfg.ActivityDisabled, taskActivity},
		{s.cfg.KeepaliveHours, s.cfg.KeepaliveDisabled, taskKeepalive},
		{s.cfg.BlackcatHours, s.cfg.BlackcatDisabled, taskBlackcat},
	}
	s.schedMu.Unlock()

	hourStart := now.Truncate(time.Hour)
	minuteIntoHour := now.Sub(hourStart)

	var kinds []taskKind
	for _, t := range tasks {
		if t.off {
			continue
		}
		// 当前小时必须是该任务的配置时点之一，且尚未走出抖动窗口。
		configured := false
		for _, h := range t.hours {
			if h == now.Hour() {
				configured = true
				break
			}
		}
		if !configured {
			continue
		}
		if minuteIntoHour >= time.Duration(window)*time.Minute {
			continue // 窗口已走完：本小时这一轮到此为止
		}
		kinds = append(kinds, t.kind)
	}
	if len(kinds) == 0 {
		return time.Time{}, nil
	}
	// 下一分钟再醒一次（不早于 now+1s，避免同一分钟内空转）。
	at := hourStart.Add(minuteIntoHour.Truncate(time.Minute) + time.Minute)
	if !at.After(now) {
		at = now.Add(time.Minute)
	}
	return at, kinds
}

// wakeupGraceDelay 迟到唤醒补跑的派发前网络宽限：Windows Modern Standby exit 后
// 网络栈/DNS 1-2s 才恢复（issue #152 实测 dial tcp lookup no such host 与
// Kernel-Power 507 standby exit ≤1s 重合），宽限 5s 覆盖 90%+ 唤醒场景。
// 只对迟到补跑生效（准点触发零延迟），零配置。测试可缩短（与
// travelAccountDelay「测试可置 0」同口径）。
var wakeupGraceDelay = 5 * time.Second

// wakeupLateThreshold 迟到判定阈值：now 晚于槽位计划时刻超过 1s 才算迟到补跑。
// 毫秒级抖动（timer 正常触发的偏移量级）不算，避免准点触发被误宽限。
const wakeupLateThreshold = 1 * time.Second

// awaitWakeupGrace 迟到唤醒补跑派发前的网络宽限：槽位时刻已过点超过阈值
// （机器刚从睡眠唤醒）时先等满 wakeupGraceDelay 让网络栈/DNS 就绪再派发。
// 准点/阈值内抖动零延迟直接放行。ctx 取消立即返回 false（优雅停机不等宽限
// 睡满，本批放弃，下轮 nextWake 照旧从"现在"起算）。返回是否继续派发。
func awaitWakeupGrace(ctx context.Context, planned time.Time) bool {
	if late := time.Since(planned); late <= wakeupLateThreshold {
		return ctx.Err() == nil // 准点触发：零延迟放行
	}
	log.Printf("wakeup grace %s: late catch-up for slot %s", wakeupGraceDelay, planned.Format("15:04"))
	return sleepCtx(ctx, wakeupGraceDelay)
}

// wallclockCheckStep 墙钟校验段长：等待槽位时单次 timer 的最大时长，每段醒来用
// 墙钟重判是否到点。值是「时点精度」与「空闲唤醒频率」的折中——60s 段内时点
// 偏差上限 60s，对签到/保活类任务足够。
const wallclockCheckStep = time.Minute

// slotWake waitSlot 的三态结果。
type slotWake int

const (
	slotFired  slotWake = iota // 墙钟已到达计划时点：补跑本批
	slotRearm                  // 排程已变（Reconfigure）：上层重算下一次唤醒
	slotCancel                 // ctx 取消：上层优雅退出
)

// waitSlot 分段等待到 next 的**墙钟**时刻（next 由 nextFire 用 time.Date 构造、
// 不携带单调读数，time.Until 对它是纯墙钟差）。
//
// 为什么不一把 time.NewTimer(time.Until(next)) 睡到底：timer 的等待基于单调时钟，
// macOS / Windows Modern Standby 睡眠会冻结它——睡眠时长不足整个等待时，fire
// 被顺延「睡眠时长」（墙钟已过点、timer 还要继续等），时点被错过且不会立即补跑；
// 睡眠时长超过整个等待时倒是无害的（唤醒瞬间 timer 到期，awaitWakeupGrace 补跑）。
// 分段睡、每段醒来用墙钟重判，把冻结的影响限制在一段之内：睡眠结束后的第一段
// 末尾必然发现「墙钟已越过时点」并立即补跑，偏差上限 = step + 睡眠落段余量。
//
// ctx 取消 / rearmSchedule（在线改配置重排）在每段的 select 里随时返回，段长
// 不影响两者响应性。返回三态见 slotWake。
func (s *Scheduler) waitSlot(ctx context.Context, next time.Time, step time.Duration) slotWake {
	for {
		wallRemain := time.Until(next)
		if wallRemain <= 0 {
			return slotFired
		}
		d := wallRemain
		if d > step {
			d = step
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return slotCancel
		case <-s.rearmSchedule:
			timer.Stop()
			return slotRearm
		case <-timer.C:
			// 段末回到循环顶用墙钟重判：正常推进时若干段后到点；单调时钟被
			// 睡眠冻结时，墙钟大幅前进，至多一段之后即到点补跑。
		}
	}
}

// Run 主循环，阻塞直到 ctx 取消。
// Reconfigure 触发 rearmSchedule 时提前唤醒重算（新时点/开关立即生效）。
func (s *Scheduler) Run(ctx context.Context) {
	for {
		next, kinds := s.nextWake(time.Now())
		if next.IsZero() {
			// 四类任务全部禁用：不空转，等重排通知（在线改配置重新启用）或退出信号。
			select {
			case <-ctx.Done():
				return
			case <-s.rearmSchedule:
				continue
			}
		}
		switch s.waitSlot(ctx, next, wallclockCheckStep) {
		case slotCancel:
			return
		case slotRearm:
			continue // 排程已变：重算下一次唤醒
		case slotFired:
			// 到点任务在排程时确定（不依赖唤醒时刻的小时数），迟到唤醒也不会漏跑。
			// 迟到唤醒（睡眠跨过槽位时刻，timer 在唤醒瞬间才到期）先等网络宽限：
			// 唤醒瞬间 DNS 未就绪，零宽限派发等于把唯一一次补跑机会打在注定失败
			// 的窗口里（issue #152）；准点触发零延迟不受影响。
			if !awaitWakeupGrace(ctx, next) {
				return // ctx 取消：放弃本批，优雅退出
			}
			// 唤醒时全部并行派发：每类一个 goroutine，慢任务族（如活跃上报
			// 多号 × 间隔 ≈ 数分钟睡眠）不再阻塞同槽其他任务族；返回前等全部
			// 任务收尾（下一轮 nextWake 照旧从"现在"起算，多轮重叠的风险与
			// 串行版相同——nextWake 只挑现在之后的时点）。
			s.runBatch(ctx, kinds)
		}
	}
}

// runBatch 并行派发一批任务（同一唤醒时刻的多类任务），等全部完成返回。
// ctx 取消时由各任务内部的可取消等待快速收尾。
func (s *Scheduler) runBatch(ctx context.Context, kinds []taskKind) {
	if s.BatchPaused() {
		return
	}
	var wg sync.WaitGroup
	for _, k := range kinds {
		wg.Add(1)
		go func(k taskKind) {
			defer wg.Done()
			switch k {
			case taskCheckin:
				s.runCheckinScheduled()
			case taskTravel:
				s.runTravelScheduled()
			case taskActivity:
				s.runActivity(ctx)
			case taskKeepalive:
				s.runKeepaliveScheduled()
			case taskBlackcat:
				s.runBlackcatScheduled()
			case taskGrowth:
				// 成长任务队列：回调在 panel 侧异步启动（返回不等执行完），nil 未挂载则跳过。
				s.schedMu.Lock()
				hook := s.cfg.GrowthHook
				s.schedMu.Unlock()
				if hook != nil {
					hook()
				}
			}
		}(k)
	}
	wg.Wait()
}

// sleepCtx 可取消的等待：ctx 取消立即返回 false（优雅停机不必等限速睡醒），
// 等满返回 true。d<=0 立即放行。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// RunCheckinNow 立即对所有账号执行签到 + 余额刷新 + 解冻（**手动触发口径**）。
// 冷却中的账号也参与（签到就是为了解冻它们）；禁用账号默认跳过——
// 若 schedule.include_disabled_in_tasks 打开则一并执行（禁用只关选号，不停保号）。
// 旅行已从签到剥离为独立排程（travel_hours），不再搭签到便车。
// 末尾追加连登管家（streak.go）：可兑换档位自动兑换 + 抽奖次数自动抽完——
// 连登兑换按天数解锁，挂在每日签到后即「到天数那天自动完成兑换→抽奖闭环」。
//
// 手动触发**不受账号抖动门控**：用户点了按钮就该立刻全跑，而不是等某个
// 账号的分钟点。抖动只作用于定时排程（见 runCheckinScheduled）。
//
// 返回 false 表示上一轮仍在执行、本次触发被单飞跳过（面板据此如实回显）。
func (s *Scheduler) RunCheckinNow() bool {
	return s.runCheckinLocked(false)
}

// runCheckinScheduled 定时排程口径：按账号抖动错开执行（见 jitter.go）。
func (s *Scheduler) runCheckinScheduled() bool {
	if s.BatchPaused() {
		return false
	}
	return s.runCheckinLocked(true)
}

// runCheckinLocked 单飞守卫 + 按 scheduled 决定是否应用抖动。
func (s *Scheduler) runCheckinLocked(scheduled bool) bool {
	if !s.checkinRun.TryLock() {
		log.Printf("checkin: 上一轮仍在执行，跳过本次触发")
		return false
	}
	defer s.checkinRun.Unlock()
	s.runCheckin(scheduled)
	return true
}

// runCheckin 签到任务体（不含单飞锁）。
// scheduled=true 表示由定时排程触发（应用按账号抖动）；false 表示面板手动
// 触发（立即对全部账号执行，不受抖动门控）。
func (s *Scheduler) runCheckin(scheduled bool) {
	s.runCheckinAt(time.Now(), scheduled)
}

func (s *Scheduler) runCheckinAt(now time.Time, scheduled bool) {
	expiringSoon := s.ExpiringSoonWindow()
	includeDisabled := s.includeDisabledInTasks()
	list := s.cfg.Pool.List()
	s.beginTask("checkin", len(list))
	defer s.endTask("checkin")

	// 抖动基准：本轮小时起点（如 09:00）。每个账号按 uid 散列到该小时内的
	// 不同分钟，避免多号在同一时刻从同一个出口 IP 同时签到。
	hourBase := now.Truncate(time.Hour)
	slotKey := hourBase.Format("20060102T15") + "|checkin"
	ranAny := false
	first := true
	for idx, st := range list {
		if scheduled && s.slot401.isTripped(slotKey, DefaultBatch401AbortThreshold) {
			break
		}
		s.stepTask("checkin", idx+1)
		if shouldSkipDisabledInTask(st, includeDisabled) {
			continue
		}
		// 抖动判定：已到本账号分钟点 **且** 本轮尚未执行过（台账保证只跑一次）。
		if !s.shouldFire(now, hourBase, st.UID, "checkin", scheduled) {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// D4 门控：realm=global 账号无签到体系，直接跳过（不发起任何上游调用，避免风控）。
		// 经 auth.Realm() 统一判定：逃生门（global.enabled=false）下 global 账号被降级为 cn、
		// 按 CN 处理——这是逃生门的刻意语义（纯 CN 部署锁死一切 global），与引用处一致。
		if a.IsGlobal() {
			continue
		}
		if !first {
			if d := s.paceDelay(0); d > 0 {
				time.Sleep(d)
			}
		}
		first = false
		recordCheckin401 := func() bool {
			if !scheduled {
				return false
			}
			if newly, cnt := s.slot401.record(slotKey, st.UID, now, DefaultBatch401AbortThreshold); newly {
				log.Printf("WARN: [scheduler] checkin 本槽位累计 %d 个账号 401，提前中止本轮剩余账号", cnt)
				return true
			}
			return false
		}
		// 企业版无签到体系：上游对 POST /v2/billing/meter/daily-checkin 直接
		// 400 code 10001「企业账号不支持该操作」。跳过签到，但**不 continue**——
		// 下方余额查询照常跑（企业额度走 get-enterprise-user-usage 口径，且是
		// credit_floor 判定与面板额度展示的唯一数据源）。
		if !a.IsEnterprise() {
			if err := s.cfg.Upstream.DailyCheckin(a); err != nil {
				// "今天已签到"是幂等成功（上游对重复签到返回 code!=0），不再当失败打 error 行。
				if upstream.IsAlreadyCheckin(err) {
					s.cfg.Pool.NoteCheckinResult(st.UID, "already")
					log.Printf("checkin %s: 今天已签到（幂等）", logfmt.Label(st.UID, st.Nickname))
				} else {
					s.cfg.Pool.NoteCheckinResult(st.UID, "error")
					log.Printf("checkin %s: %v", logfmt.Label(st.UID, st.Nickname), err)
					if upstream.IsHTTP401(err) {
						if recordCheckin401() {
							break
						}
						continue
					}
				}
				// 其余业务错误也继续走余额查询
			} else {
				// 首次签到成功此前静默——排查「签到到底跑没跑」时无迹可循（幂等行只在
				// 重复触发时出现），成功也落一行。
				s.cfg.Pool.NoteCheckinResult(st.UID, "ok")
				log.Printf("checkin %s: 签到成功", logfmt.Label(st.UID, st.Nickname))
			}
		}
		// 分桶查余额：配置窗口内的积分单独标记，同时记录最早未来到期批次与
		// 按自然日聚合的全部批次（首页快照与「检查」共用同一口径）。
		remain, total, expiring, earliestAt, earliestRemaining, buckets, err := s.cfg.Upstream.UserResourceSnapshot(a, expiringSoon)
		if err != nil {
			log.Printf("user-resource %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			if upstream.IsHTTP401(err) {
				if recordCheckin401() {
					break
				}
				continue
			}
		} else {
			ranAny = true
			s.cfg.Pool.ReenableIfCredits(st.UID, remain, total)
			s.cfg.Pool.SetCreditsSnapshot(st.UID, pool.CreditsSnapshot{
				Remain:            remain,
				Total:             total,
				Expiring:          expiring,
				EarliestAt:        earliestAt,
				EarliestRemaining: earliestRemaining,
				ExpiryBuckets:     poolExpiryBuckets(buckets),
			})
		}
		// 统一在同一账号迭代内按序接连登/补签/补偿（定时与手动一致），避免手动签到后
		// 再紧挨着以 0ms 间隔重扫全池第二遍。
		if !st.Disabled && !a.IsEnterpriseSession() && a.AccessTokenValue() != "" {
			if gap := s.subStepDelay(); gap > 0 {
				time.Sleep(gap)
			}
			if s.streakBonusAccount(a) && recordCheckin401() {
				break
			}
		}
	}
	// 签到也刷新了全部账号的余额（上面循环里的 UserResourceSnapshot）→ 同样落一个
	// 走势采样点。放在 streak 之后：连登兑换/抽奖可能刚发了积分，采样越晚越接近真实。
	// 抖动空转分钟（本分钟无任何账号刷新过余额）不再重复落点。
	if !scheduled || ranAny {
		s.noteCreditTrend()
	}
}

// RunActivityNow 立即对池内所有可用账号执行一次对话活跃上报。
// 禁用账号默认跳过（schedule.include_disabled_in_tasks 打开时一并上报）；
// 无 AccessToken 的跳过；账号间限速 activityAccountDelay。
// CN 与 global 账号**都上报**（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上
// code=0 OK，点亮连登）；一条上报同时点亮 growth 连登 + 解锁 first_buddy 任务。
// 上报成功后续跑 streak 自检（checkActivityStreak）：回读连登天数，发现
// 「上报 200 但 streak 没涨」的静默丢弃（只读 oracle，不做重试）。
// RunActivityNow 是无 ctx 的外部入口（面板/测试一次性触发）；排程主循环走
// runActivity（ctx 取消时立即放弃剩余账号，不等限速睡满）。
// RunActivityNow 面板手动触发口径：立即对全部账号上报，**不受账号抖动门控**
// （用户点了按钮就该立刻全跑，而不是等某个账号的分钟点）。
// 排程主循环走 runActivity（scheduled=true，应用抖动；ctx 取消时立即放弃剩余账号）。
func (s *Scheduler) RunActivityNow() bool {
	return s.runActivityWith(context.Background(), false)
}

// runActivity 活跃上报遍历（定时排程口径，应用账号抖动），随 ctx 取消立即退出。
// 返回 false 表示上一轮仍在执行、本次触发被单飞跳过。
func (s *Scheduler) runActivity(ctx context.Context) bool {
	if s.BatchPaused() {
		return false
	}
	return s.runActivityWith(ctx, true)
}

// runActivityWith 单飞守卫 + 按 scheduled 决定是否应用账号抖动。
func (s *Scheduler) runActivityWith(ctx context.Context, scheduled bool) bool {
	if !s.activityRun.TryLock() {
		log.Printf("activity: 上一轮仍在执行，跳过本次触发")
		return false
	}
	defer s.activityRun.Unlock()
	s.runActivityBody(ctx, scheduled)
	return true
}

// runActivityBody 活跃上报任务体（不含单飞锁，供 runActivity / StartActivity 共用）。
// scheduled=true 表示定时排程触发（应用账号抖动）；false = 面板手动触发（全跑）。
func (s *Scheduler) runActivityBody(ctx context.Context, scheduled bool) {
	first := true
	includeDisabled := s.includeDisabledInTasks()
	list := s.cfg.Pool.List()
	s.beginTask("activity", len(list))
	defer s.endTask("activity")
	now := time.Now()
	hourBase := now.Truncate(time.Hour)
	slotKey := hourBase.Format("20060102T15") + "|activity"
	for idx, st := range list {
		if scheduled && s.slot401.isTripped(slotKey, DefaultBatch401AbortThreshold) {
			break
		}
		s.stepTask("activity", idx+1)
		if shouldSkipDisabledInTask(st, includeDisabled) {
			continue
		}
		// 抖动判定：与签到同口径，避免全部账号在同一分钟上报；台账保证只跑一次。
		if !s.shouldFire(now, hourBase, st.UID, "activity", scheduled) {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.AccessTokenValue() == "" {
			continue
		}
		// 企业版跳过活跃上报：/v2/report 本身返回 200（不报错），但它唯一的作用是
		// 点亮 growth 连登天数 / 解锁 first_buddy 领养——这两者对企业号都是 403
		// （「growth system is only available for personal users」），即**零收益**。
		// 该类"静默无效"最易被忽略（日志无异常），故显式跳过，不给上游多发一次请求。
		// 企业切换会话（token_source=enterprise_switch）同跳：report 返回 200 却被
		// 上游静默丢弃（连登不涨），同样是零收益（见 auth.IsEnterpriseSession）。
		if a.IsEnterpriseSession() {
			continue
		}
		// global 账号同样上报（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上 code=0 OK，
		// 点亮连登）；realmBase 路由/头由 upstream.billingJSON/BillingHeaders 按 realm 切，
		// 无需改动 upstream。此处曾按「D4 门控：global 无活跃体系」跳过 global，实测该
		// 判断不成立——国际版 /v2/report 可用，跳过即国际版账号永远点不亮连登（上游
		// a190252 同口径修复）。checkin/travel 的 global 门控不受影响，仍跳过。
		if !first {
			if !sleepCtx(ctx, s.paceDelay(activityAccountDelay)) {
				return // 优雅停机：不等限速睡满，剩余账号下轮再报
			}
		}
		first = false
		cid := session.NewTimeOrderedID()
		if err := s.cfg.Upstream.ReportChatActivity(a, cid, session.NewMessageID()); err != nil {
			s.cfg.Pool.NoteBackgroundTask(a.UID, "活跃上报:失败")
			log.Printf("activity %s: %v", logfmt.Label(a.UID, a.Nickname), err)
			if scheduled && upstream.IsHTTP401(err) {
				if newly, cnt := s.slot401.record(slotKey, st.UID, now, DefaultBatch401AbortThreshold); newly {
					log.Printf("WARN: [scheduler] activity 本槽位累计 %d 个账号 401，提前中止本轮剩余账号", cnt)
					break
				}
			}
			continue
		}
		s.cfg.Pool.NoteBackgroundTask(a.UID, "活跃上报:成功")
		s.checkActivityStreak(a) // 上报成功 → 回读 streak 自检
	}
}

// checkActivityStreak 上报成功后回读连登天数（只读 oracle，发现静默失败）。
// 背景：REPORT-active-map.md §2 实测「上报 200 但静默丢弃」（缺 userId 时 progress 不动），
// 上报 200 ≠ streak 计分——需要回读验证闭环。
// 异常检测口径：days==0 → warn（report OK but streak.days=0 (silent drop?)）；
// GET 失败 → warn 但不影响主流程（上报本身已成功，按天幂等，不做重试）。
// 日志每号一行、一眼可 grep：`activity %s: streak days=%d`（成功也打，方便对账）。
// 返回 true 表示「上报 OK 但 streak 可疑」（days==0 或回读失败），供测试断言。
func (s *Scheduler) checkActivityStreak(a *auth.Auth) bool {
	days, err := s.cfg.Upstream.GrowthStreak(a)
	if err != nil {
		log.Printf("activity %s: streak check failed (report OK): %v", logfmt.Label(a.UID, a.Nickname), err)
		return true
	}
	if days == 0 {
		log.Printf("activity %s: report OK but streak.days=0 (silent drop?)", logfmt.Label(a.UID, a.Nickname))
		return true
	}
	log.Printf("activity %s: streak days=%d", logfmt.Label(a.UID, a.Nickname), days)
	return false
}

// RunKeepaliveNow 立即对所有账号刷新 token；session 死亡的自动禁用。
// 禁用账号默认跳过；若 schedule.include_disabled_in_tasks 打开，禁用号也会续期 token
// （这是轮换用法下把闲置号保持可用的关键），但**不再对已禁用的号重复计数 12153**——
// 它已经是终态，再计一次只会打出一行「— 禁用」的误导日志。
// 12153 禁用走 Pool.NoteSessionDead 的**连续计数**语义：一次刷新失败不再立即杀号，
// 连续 sessionDeadThreshold 次（3 次）才禁用（P0-1：13 个 disabled 号全是历史误判）。
// 刷新成功 → ClearSessionDead 清计数（错误判定的账号有复活路径）。
//
// 返回 false 表示上一轮仍在执行、本次触发被单飞跳过。
func (s *Scheduler) RunKeepaliveNow() bool {
	return s.runKeepaliveLocked(false)
}

// runKeepaliveScheduled 定时排程口径：按账号抖动错开（见 jitter.go）。
func (s *Scheduler) runKeepaliveScheduled() bool {
	if s.BatchPaused() {
		return false
	}
	return s.runKeepaliveLocked(true)
}

// runKeepaliveLocked 单飞守卫 + 按 scheduled 决定是否应用账号抖动。
func (s *Scheduler) runKeepaliveLocked(scheduled bool) bool {
	if !s.keepaliveRun.TryLock() {
		log.Printf("keepalive: 上一轮仍在执行，跳过本次触发")
		return false
	}
	defer s.keepaliveRun.Unlock()
	s.runKeepalive(scheduled)
	return true
}

// runKeepalive 保活任务体（不含单飞锁）。
// scheduled=true 表示定时排程触发（应用账号抖动）；false = 面板手动触发。
// 两种路径统一遵守「已知 RT 已死但 AT 仍有效」跳过规则与 keepalive_renew_before 临期阈值，
// 并在实际发起刷新的账号间插入随机间隔，避免同 IP 下集中轮换全部 RT；强制单号刷新留给单号接口。
func (s *Scheduler) runKeepalive(scheduled bool) {
	includeDisabled := s.includeDisabledInTasks()
	list := s.cfg.Pool.List()
	s.beginTask("keepalive", len(list))
	defer s.endTask("keepalive")

	now := time.Now()
	hourBase := now.Truncate(time.Hour)
	first := true
	for idx, st := range list {
		s.stepTask("keepalive", idx+1)
		if shouldSkipDisabledInTask(st, includeDisabled) {
			continue
		}
		// 抖动判定：多号同时刷新 token 会在上游形成明显的行为簇；
		// 台账保证窗口内每个号只刷新一次。
		if !s.shouldFire(now, hourBase, st.UID, "keepalive", scheduled) {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// 已知 RT 已死但 AT 仍有效时，不再重复撞 refresh 端点；等用户扫码重登或 AT 到期。
		if s.cfg.Pool.RefreshTokenDead(st.UID) && upstream.AccessUsableWithoutRefresh(a) {
			s.cfg.Pool.NoteKeepalive(st.UID, "skipped_rt_dead")
			continue
		}
		// 临期阈值：AT 剩余有效期 > keepalive_renew_before 时跳过刷新，减少无谓的 OAuth 轮换与风控曝光。
		if renewBefore := s.keepaliveRenewBefore(); renewBefore > 0 {
			if exp := a.ExpiresAtValue(); exp > 0 && time.Until(time.Unix(exp, 0)) > renewBefore {
				s.cfg.Pool.NoteKeepalive(st.UID, "skipped_fresh")
				continue
			}
		}
		if !first {
			if d := s.paceDelay(0); d > 0 {
				time.Sleep(d)
			}
		}
		first = false
		if err := s.cfg.Upstream.RefreshToken(a); err != nil {
			var ue *upstream.Error
			isDead := errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead
			// refresh token 失效 ≠ 账号不可用：AT 还没过期时 chat 仍正常（同类实测过
			// refresh 恒回 12153、AT 却还有几十天、chat 全 200 的账号）。这种号既不计
			// session dead（连续三次保活就会禁掉一个完全健康的号），也不打 WARN——
			// 面板的错误汇总按 WARN 聚合，打 WARN 会让「保活失败」一直挂在页面上。
			// 只记「RT 已死」这个凭证层事实，交给面板提醒趁 AT 未过期重登。
			if isDead && upstream.AccessUsableWithoutRefresh(a) {
				s.cfg.Pool.MarkRefreshTokenDead(st.UID)
				s.cfg.Pool.NoteKeepalive(st.UID, "skipped_rt_dead")
				log.Printf("INFO: keepalive %s: refresh token 已失效但 access token 仍有效（至 %s），本轮跳过（对话仍可用）",
					logfmt.Label(st.UID, st.Nickname), time.Unix(a.ExpiresAtValue(), 0).Format("2006-01-02"))
				continue
			}
			s.cfg.Pool.NoteKeepalive(st.UID, "error")
			log.Printf("keepalive %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			if isDead && !st.Disabled {
				// 凭证层事实先记下（面板黄标），再按三振计死（AT 已过期，账号确实不可用）。
				s.cfg.Pool.MarkRefreshTokenDead(st.UID)
				if s.cfg.Pool.NoteSessionDead(st.UID) {
					log.Printf("WARN: keepalive %s: 连续 %d 次 12153 session dead — 禁用", logfmt.Label(st.UID, st.Nickname), pool.SessionDeadThreshold())
				}
			}
			continue
		}
		s.cfg.Pool.ClearSessionDead(st.UID)      // 刷新成功清误判计数，失败不该累计
		s.cfg.Pool.ClearRefreshTokenDead(st.UID) // 刷新成功 = RT 又活了（重登后或上游自行恢复）
		s.cfg.Pool.NoteKeepalive(st.UID, "renewed")
		if err := a.SaveAtomic(); err != nil {
			log.Printf("keepalive %s save: %v", logfmt.Label(st.UID, st.Nickname), err)
		}
	}
}

// startAsync 非阻塞触发批量任务（面板按钮用）：已在跑返回 false，不排队、不重复。
// 与 RunXxxNow 共用同一把单飞锁——定时器与按钮谁先到谁跑，另一个被挡。
func (s *Scheduler) startAsync(mu *sync.Mutex, name string, fn func()) bool {
	if !mu.TryLock() {
		log.Printf("%s: 上一轮仍在执行，跳过本次触发", name)
		return false
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		defer mu.Unlock()
		fn()
	}()
	return true
}

// StartCheckin 面板「全部签到」：已在跑返回 false。
func (s *Scheduler) StartCheckin() bool {
	return s.startAsync(&s.checkinRun, "checkin", func() { s.runCheckin(false) })
}

// StartTravel 面板「旅行巡检」：已在跑返回 false。
func (s *Scheduler) StartTravel() bool {
	return s.startAsync(&s.travelRun, "travel", func() { s.runTravel(false) })
}

// StartActivity 面板「活跃上报」：已在跑返回 false。
func (s *Scheduler) StartActivity() bool {
	return s.startAsync(&s.activityRun, "activity", func() { s.runActivityBody(context.Background(), false) })
}

// StartKeepalive 面板「全部保活」：已在跑返回 false。
func (s *Scheduler) StartKeepalive() bool {
	return s.startAsync(&s.keepaliveRun, "keepalive", func() { s.runKeepalive(false) })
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

// RunBalanceRefreshNow 并发查询余额并更新池内 credits。
// 账号范围：默认跳过禁用账号；schedule.include_disabled_in_tasks 打开时一并刷新
// （轮换用法下据此判断下一个该启用谁）。注意 ReenableIfCredits 对 disabled 是
// no-op，所以本开关**不会**导致禁用号被自动解冻——它只让已有账号的积分保持新鲜。
// 解冻语义与签到一致（ReenableIfCredits：余额 > 0 的冷却账号自动解冻），
// 但不做签到、不刷新 token——只让"积分"这个观测量保持新鲜。
// 供两类入口复用：后台周期任务（StartBalanceRefresh）与面板手动全量刷新。
//
// 并发上限走 pool.BatchForEach（pool.batch_concurrency，默认 3）。本轮进行中再次
// 触发（定时器撞面板手动刷新）由 Coalescer 合并：等待方在这轮结束后返回，数据就是
// 刚查回来那份，不重复打上游。
// StartBalanceRefreshNow 异步单飞触发一轮全池余额刷新（面板按钮用）：已在跑直接返回 false。
func (s *Scheduler) StartBalanceRefreshNow() bool {
	if s.isTaskRunning("balance") {
		return false
	}
	if !s.balanceAsync.TryLock() {
		return false
	}
	if s.isTaskRunning("balance") {
		s.balanceAsync.Unlock()
		return false
	}
	s.beginTask("balance", 0)
	go func() {
		defer s.balanceAsync.Unlock()
		s.RunBalanceRefreshNow()
	}()
	return true
}

func (s *Scheduler) RunBalanceRefreshNow() {
	s.runBalanceRefresh(false)
}

func (s *Scheduler) runBalanceRefreshScheduled() (aborted401 bool) {
	return s.runBalanceRefresh(true)
}

func (s *Scheduler) runBalanceRefresh(scheduled bool) (aborted401 bool) {
	s.balanceRun.Do(func() {
		expiringSoon := s.ExpiringSoonWindow()
		includeDisabled := s.includeDisabledInTasks()
		type target struct {
			uid string
			a   *auth.Auth
		}
		var targets []target
		for _, st := range s.cfg.Pool.List() {
			if shouldSkipDisabledInTask(st, includeDisabled) {
				continue
			}
			a := s.cfg.Pool.AuthByUID(st.UID)
			if a == nil {
				continue
			}
			targets = append(targets, target{uid: st.UID, a: a})
		}
		s.beginTask("balance", len(targets))
		defer s.endTask("balance")
		var count401 atomic.Int32
		var aborted atomic.Bool
		s.cfg.Pool.BatchForEachProgress(len(targets), func(i int) {
			if scheduled && aborted.Load() {
				return
			}
			t := targets[i]
			remain, total, expiring, earliestAt, earliestRemaining, buckets, err := s.cfg.Upstream.UserResourceSnapshot(t.a, expiringSoon)
			if err != nil {
				log.Printf("balance %s: %v", logfmt.Label(t.uid, t.a.Nickname), err)
				if scheduled && upstream.IsHTTP401(err) {
					if cnt := count401.Add(1); cnt >= DefaultBatch401AbortThreshold && aborted.CompareAndSwap(false, true) {
						log.Printf("WARN: [scheduler] balance_refresh 本轮累计 %d 个账号 401，提前中止剩余账号并进入保护性退避", cnt)
					}
				}
				return
			}
			s.cfg.Pool.ReenableIfCredits(t.uid, remain, total)
			s.cfg.Pool.SetCreditsSnapshot(t.uid, pool.CreditsSnapshot{
				Remain:            remain,
				Total:             total,
				Expiring:          expiring,
				EarliestAt:        earliestAt,
				EarliestRemaining: earliestRemaining,
				ExpiryBuckets:     poolExpiryBuckets(buckets),
			})
		}, func(done, _ int) {
			s.stepTask("balance", done)
		})
		aborted401 = aborted.Load()
		if !aborted401 {
			s.balanceBackoffStreak.Store(0)
		}
		s.lastBalanceRefresh.Store(time.Now().UnixNano())
		// 余额走势采样：这一轮刚把权威余额写回池，是最有意义的采样时点。
		s.noteCreditTrend()
	})
	return aborted401
}

// nextPeriodicWait 计算高频周期任务（balance_refresh / task_sweep）的下一次等待时长：
// 1) 若连续遇到 401 提前中止（backoffStreak > 0），对间隔做保护性指数退避：
//   - 基础间隔 < 1h 时从 1h 起跳并逐轮翻倍（1h→2h→4h→6h）；
//   - 基础间隔 >= 1h 时从 2× 起跳并逐轮翻倍（如默认 60m 为 2h→4h→6h），上限 max(6h, base)；
//
// 2) 对分钟级间隔施加 ±20% 抖动；
// 3) 若当前或预计唤醒时刻落在 quiet_hours 内，顺延至静默窗口结束并叠加 0~5m 随机偏移。
func (s *Scheduler) nextPeriodicWait(base time.Duration, backoffStreak int32, now time.Time) time.Duration {
	wait := base
	if backoffStreak > 0 && wait > 0 {
		if base < time.Minute {
			shift := int(backoffStreak)
			if shift > 2 {
				shift = 2
			}
			wait = base << shift
		} else {
			capWait := 6 * time.Hour
			if base > capWait {
				capWait = base
			}
			var shift int
			b := base
			if base < time.Hour {
				b = time.Hour
				shift = int(backoffStreak) - 1
			} else {
				shift = int(backoffStreak)
			}
			if shift > 3 {
				shift = 3
			}
			wait = b << shift
			if wait > capWait {
				wait = capWait
			}
		}
	}
	wait = jitterPeriodicInterval(wait)
	qw := s.quietWindowCopy()
	if !qw.Enabled() {
		return wait
	}
	wake := quietWakeDelay
	if base < time.Minute {
		wake = func(rem time.Duration) time.Duration { return rem }
	}
	if qw.Contains(now) {
		return wake(qw.Remaining(now))
	}
	target := now.Add(wait)
	if qw.Contains(target) {
		return wait + wake(qw.Remaining(target))
	}
	return wait
}

// StartBalanceRefresh 后台周期性余额刷新（独立 ticker goroutine，ctx 取消即停）。
// interval<=0 不启动（schedule.balance_refresh_enabled=false 时 main 不调用即可）。
// 独立于 Run 的小时制排程：余额是分钟级观测量，不值得为它扩展 nextFire 的粒度。
// 运行期可用 SetBalanceInterval 热改间隔（下一轮生效）。
func (s *Scheduler) StartBalanceRefresh(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	s.balanceInterval.Store(int64(interval))
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		// 启动即刷一轮：进程重启（含升级到带按日批次的版本）后旧 state 可能没有
		// credits_expiry_buckets；不等第一个 ticker，首页快照就能拿到与「检查」
		// 同口径的完整数据，避免升级后前 5 分钟仍显示旧口径。
		if interval > 0 && !s.BatchPaused() {
			s.RunBalanceRefreshNow()
		}
		var logged time.Duration
		for {
			cur := time.Duration(s.balanceInterval.Load())
			if cur != logged {
				log.Printf("scheduler: 余额后台刷新每 %s（暂停中显示 0s）", cur)
				logged = cur
			}
			if cur <= 0 {
				// 被热改暂停：等重排通知（重新启用时唤醒）或退出。
				select {
				case <-ctx.Done():
					return
				case <-s.rearmBalance:
					s.balanceBackoffStreak.Store(0)
					continue
				}
			}
			wait := s.nextPeriodicWait(cur, s.balanceBackoffStreak.Load(), s.now())
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmBalance:
				timer.Stop() // 间隔/静默窗口/闸门已变：复位退避并立刻按新值重算
				s.balanceBackoffStreak.Store(0)
			case <-timer.C:
				if s.BatchPaused() {
					continue
				}
				if qw := s.quietWindowCopy(); qw.Enabled() && qw.Contains(s.now()) {
					continue
				}
				if s.runBalanceRefreshScheduled() {
					s.balanceBackoffStreak.Add(1)
				} else {
					s.balanceBackoffStreak.Store(0)
				}
			}
		}
	}()
}

// StartTaskSweep 后台周期性任务补领清扫（独立 ticker goroutine，ctx 取消即停）。
// 与 StartBalanceRefresh 同款结构；interval<=0 不启动（面板关闭开关时 main 不
// 调用即可），运行期可用 SetTaskSweepInterval 热改间隔（下一轮生效）。
//
// 与成长队列（GrowthHook，小时制）的区别：队列执行的是**行为链路**（真实对话、
// 事件上报）成本高；清扫只做 accept/claim 两条幂等读改请求，分钟级跑也几乎零
// 负担，却能补上「达标的任务没人领奖」这条长期缺失的链路（issue #174）。
func (s *Scheduler) StartTaskSweep(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	s.sweepInterval.Store(int64(interval))
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		var logged time.Duration
		for {
			cur := time.Duration(s.sweepInterval.Load())
			if cur != logged {
				log.Printf("scheduler: 任务补领清扫每 %s（暂停中显示 0s）", cur)
				logged = cur
			}
			if cur <= 0 {
				// 被热改暂停：等重排通知（重新启用时唤醒）或退出。
				select {
				case <-ctx.Done():
					return
				case <-s.rearmSweep:
					s.sweepBackoffStreak.Store(0)
					continue
				}
			}
			wait := s.nextPeriodicWait(cur, s.sweepBackoffStreak.Load(), s.now())
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmSweep:
				timer.Stop() // 间隔/静默窗口/闸门已变：复位退避并立刻按新值重算
				s.sweepBackoffStreak.Store(0)
			case <-timer.C:
				if s.BatchPaused() {
					continue
				}
				if qw := s.quietWindowCopy(); qw.Enabled() && qw.Contains(s.now()) {
					continue
				}
				s.schedMu.Lock()
				schedHook := s.cfg.TaskSweepScheduledHook
				hook := s.cfg.TaskSweepHook
				s.schedMu.Unlock()
				if schedHook != nil {
					if schedHook() {
						s.sweepBackoffStreak.Add(1)
					} else {
						s.sweepBackoffStreak.Store(0)
					}
				} else if hook != nil {
					hook()
					s.sweepBackoffStreak.Store(0)
				}
			}
		}
	}()
}

// RunTaskSweepNow 立刻跑一轮任务补领清扫（手动触发/测试用）。
func (s *Scheduler) RunTaskSweepNow() {
	s.sweepBackoffStreak.Store(0)
	s.schedMu.Lock()
	hook := s.cfg.TaskSweepHook
	s.schedMu.Unlock()
	if hook != nil {
		hook()
	}
}

// SetTaskSweepHook 挂载/替换任务补领清扫回调（panel 构造晚于 scheduler，事后接线）。
func (s *Scheduler) SetTaskSweepHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.TaskSweepHook = fn
	s.schedMu.Unlock()
}

// SetTaskSweepScheduledHook 挂载/替换定时任务补领清扫回调（返回本轮是否因 401 中止）。
func (s *Scheduler) SetTaskSweepScheduledHook(fn func() bool) {
	s.schedMu.Lock()
	s.cfg.TaskSweepScheduledHook = fn
	s.schedMu.Unlock()
}

// SetCreditTrendHook 挂载/替换积分走势采样回调（main 装配期注入：读池快照后落点）。
// 与 SetTaskSweepHook 同款延迟接线；未挂载时采样点零开销跳过。
func (s *Scheduler) SetCreditTrendHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.CreditTrendHook = fn
	s.schedMu.Unlock()
}

// noteCreditTrend 触发一次积分走势采样（hook 未挂载时零开销）。
func (s *Scheduler) noteCreditTrend() {
	s.schedMu.Lock()
	hook := s.cfg.CreditTrendHook
	s.schedMu.Unlock()
	if hook != nil {
		hook()
	}
}

// SetTaskSweepInterval 热改任务补领清扫间隔；<=0 表示暂停循环（面板关闭该开关时）。
func (s *Scheduler) SetTaskSweepInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.sweepInterval.Store(int64(d))
	poke(s.rearmSweep)
}

// SetBalanceInterval 热改余额刷新间隔；<=0 表示暂停循环（面板关闭该开关时）。
func (s *Scheduler) SetBalanceInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.balanceInterval.Store(int64(d))
	poke(s.rearmBalance)
}

// BalanceInterval 当前余额后台刷新间隔（0=暂停）。面板 overview 据此告诉用户
// 「到期提醒」卡片的数据节奏，而不是让 5 秒界面轮询冒充数据新鲜度。
func (s *Scheduler) BalanceInterval() time.Duration {
	return time.Duration(s.balanceInterval.Load())
}

// BalanceRefreshedAt 最近一次后台余额刷新的完成时刻（零值 = 尚未跑过）。
func (s *Scheduler) BalanceRefreshedAt() time.Time {
	if v := s.lastBalanceRefresh.Load(); v != 0 {
		return time.Unix(0, v)
	}
	return time.Time{}
}
