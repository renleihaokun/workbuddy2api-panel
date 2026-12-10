// quiet.go 夜间静默窗口与周期任务抖动/退避计算。
//
// 背景：余额后台刷新（balance_refresh）与任务补领清扫（task_sweep）是全天
// 周期性轮询。在整夜无对话流量的时段仍按固定分钟准点全池扇出，会在单出口 IP
// 下形成极强的「节拍器」风控特征。quiet_hours 让高频后台轮询在夜间休眠、醒来后
// 带随机偏移恢复；同时为周期间隔加入 ±20% 抖动与 401 保护性指数退避。
package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/batch"
)

// DefaultQuietHours 默认夜间静默窗口（本地时间 00:00–08:00）。
const DefaultQuietHours = "00:00-08:00"

// QuietWindow 已解析的静默时间窗口（左闭右开 [startMin, endMin)，按自然日分钟 0..1439）。
// 零值代表关闭静默窗口。
type QuietWindow struct {
	enabled  bool
	startMin int
	endMin   int
	raw      string
}

// ParseQuietHours 解析静默窗口配置：
//   - 空串或 "off"（忽略大小写与前后空白）→ 关闭；
//   - "HH:MM-HH:MM"（00:00..23:59，支持跨午夜如 "23:30-07:30"，起止相等报错）。
func ParseQuietHours(spec string) (QuietWindow, error) {
	s := strings.TrimSpace(spec)
	if s == "" || strings.EqualFold(s, "off") {
		return QuietWindow{}, nil
	}
	parts := strings.Split(s, "-")
	if len(parts) != 2 {
		return QuietWindow{}, fmt.Errorf("schedule.quiet_hours: 格式应为 HH:MM-HH:MM 或 off，收到 %q", spec)
	}
	startMin, ok1 := parseHHMM(strings.TrimSpace(parts[0]))
	endMin, ok2 := parseHHMM(strings.TrimSpace(parts[1]))
	if !ok1 || !ok2 {
		return QuietWindow{}, fmt.Errorf("schedule.quiet_hours: 非法时间 %q（范围 00:00-23:59）", spec)
	}
	if startMin == endMin {
		return QuietWindow{}, fmt.Errorf("schedule.quiet_hours: 起止时刻不能相同（%q）", spec)
	}
	norm := fmt.Sprintf("%02d:%02d-%02d:%02d", startMin/60, startMin%60, endMin/60, endMin%60)
	return QuietWindow{
		enabled:  true,
		startMin: startMin,
		endMin:   endMin,
		raw:      norm,
	}, nil
}

func parseHHMM(s string) (int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(parts[0])
	mm, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// Enabled 报告静默窗口是否开启。
func (w QuietWindow) Enabled() bool { return w.enabled }

// String 返回规范化表示（未启用返回 ""）。
func (w QuietWindow) String() string {
	if !w.enabled {
		return ""
	}
	return w.raw
}

// Contains 报告 now 所在本地时刻是否落在静默窗口内（左闭右开 [start, end)）。
func (w QuietWindow) Contains(now time.Time) bool {
	if !w.enabled {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if w.startMin < w.endMin {
		return m >= w.startMin && m < w.endMin
	}
	return m >= w.startMin || m < w.endMin
}

// Remaining 若 now 处于静默窗口内，返回距离窗口结束的剩余时长；否则返回 0。
func (w QuietWindow) Remaining(now time.Time) time.Duration {
	if !w.Contains(now) {
		return 0
	}
	loc := now.Location()
	endToday := time.Date(now.Year(), now.Month(), now.Day(), w.endMin/60, w.endMin%60, 0, 0, loc)
	if w.startMin < w.endMin {
		return endToday.Sub(now)
	}
	m := now.Hour()*60 + now.Minute()
	if m >= w.startMin {
		return endToday.AddDate(0, 0, 1).Sub(now)
	}
	return endToday.Sub(now)
}

// jitterPeriodicInterval 为分钟级以上的周期任务间隔叠加 ±20% 随机抖动，
// 避免多轮轮询形成固定整点/整刻节拍器；<1m 的测试短间隔保持原值不变。
func jitterPeriodicInterval(base time.Duration) time.Duration {
	if base <= 0 || base < time.Minute {
		return base
	}
	delta := base / 5
	return batch.RandomDelay(base-delta, base+delta)
}

// quietWakeDelay 在静默窗口结束时刻追加 0–5 分钟随机偏移，避免固定在窗口边界整点唤醒。
func quietWakeDelay(rem time.Duration) time.Duration {
	if rem <= 0 {
		return 0
	}
	return rem + batch.RandomDelay(0, 5*time.Minute)
}
