package scheduler

import (
	"testing"
	"time"
)

func TestParseQuietHours(t *testing.T) {
	// 空串与 off → 关闭
	for _, spec := range []string{"", "   ", "off", "OFF", " Off "} {
		w, err := ParseQuietHours(spec)
		if err != nil {
			t.Fatalf("ParseQuietHours(%q) err=%v", spec, err)
		}
		if w.Enabled() || w.String() != "" {
			t.Fatalf("ParseQuietHours(%q) = enabled:%v str:%q, want disabled", spec, w.Enabled(), w.String())
		}
	}

	// 同日窗口 00:00-08:00
	w, err := ParseQuietHours("00:00-08:00")
	if err != nil {
		t.Fatalf("ParseQuietHours(00:00-08:00): %v", err)
	}
	if !w.Enabled() || w.String() != "00:00-08:00" {
		t.Fatalf("unexpected quiet window: enabled=%v str=%q", w.Enabled(), w.String())
	}
	loc := time.FixedZone("CST", 8*3600)
	if !w.Contains(time.Date(2026, 12, 10, 0, 0, 0, 0, loc)) {
		t.Error("00:00 should be inside 00:00-08:00")
	}
	if !w.Contains(time.Date(2026, 12, 10, 7, 59, 59, 0, loc)) {
		t.Error("07:59:59 should be inside 00:00-08:00")
	}
	if w.Contains(time.Date(2026, 12, 10, 8, 0, 0, 0, loc)) {
		t.Error("08:00:00 should be outside [00:00, 08:00)")
	}
	if rem := w.Remaining(time.Date(2026, 12, 10, 7, 30, 0, 0, loc)); rem != 30*time.Minute {
		t.Errorf("Remaining(07:30)=%v want 30m", rem)
	}

	// 跨午夜窗口 23:30-07:30
	wCross, err := ParseQuietHours("23:30-07:30")
	if err != nil {
		t.Fatalf("ParseQuietHours(23:30-07:30): %v", err)
	}
	if !wCross.Contains(time.Date(2026, 12, 10, 23, 45, 0, 0, loc)) {
		t.Error("23:45 should be inside 23:30-07:30")
	}
	if !wCross.Contains(time.Date(2026, 12, 10, 3, 15, 0, 0, loc)) {
		t.Error("03:15 should be inside 23:30-07:30")
	}
	if wCross.Contains(time.Date(2026, 12, 10, 12, 0, 0, 0, loc)) {
		t.Error("12:00 should be outside 23:30-07:30")
	}
	if rem := wCross.Remaining(time.Date(2026, 12, 10, 23, 45, 0, 0, loc)); rem != 7*time.Hour+45*time.Minute {
		t.Errorf("cross-midnight Remaining(23:45)=%v want 7h45m", rem)
	}

	// 非法格式 fail fast
	for _, bad := range []string{"00:00", "25:00-08:00", "08:00-08:00", "00:60-08:00", "8:00-09:00", "abc"} {
		if _, err := ParseQuietHours(bad); err == nil {
			t.Errorf("ParseQuietHours(%q) should fail", bad)
		}
	}
}

func TestNextPeriodicWaitQuietAndBackoff(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	s := New(Config{QuietHours: "00:00-08:00"})

	// 1) 在静默窗口内：推迟到 08:00..08:05
	inQuiet := time.Date(2026, 12, 10, 2, 0, 0, 0, loc)
	wait := s.nextPeriodicWait(60*time.Minute, 0, inQuiet)
	if wait < 6*time.Hour || wait > 6*time.Hour+5*time.Minute {
		t.Errorf("wait inside quiet=%v want [6h, 6h5m]", wait)
	}

	// 1b) 静默窗口结束前最后 30 秒：仍附加 0~5m 随机唤醒偏移，避免卡在 08:00:00
	nearEnd := time.Date(2026, 12, 10, 7, 59, 30, 0, loc)
	waitNearEnd := s.nextPeriodicWait(60*time.Minute, 0, nearEnd)
	if waitNearEnd < 30*time.Second || waitNearEnd > 5*time.Minute+30*time.Second {
		t.Errorf("wait near quiet end=%v want [30s, 5m30s]", waitNearEnd)
	}

	// 1c) 唤醒目标落入静默窗口（23:30 + ~60m 落进 00:00-08:00）：顺延到次日 08:00..08:05
	beforeQuiet := time.Date(2026, 12, 10, 23, 30, 0, 0, loc)
	waitCross := s.nextPeriodicWait(60*time.Minute, 0, beforeQuiet)
	if waitCross < 8*time.Hour+30*time.Minute || waitCross > 8*time.Hour+35*time.Minute {
		t.Errorf("wait crossing into quiet=%v want [8h30m, 8h35m]", waitCross)
	}

	// 2) 白天正常间隔：60m ±20% → [48m, 72m]
	daytime := time.Date(2026, 12, 10, 12, 0, 0, 0, loc)
	waitDay := s.nextPeriodicWait(60*time.Minute, 0, daytime)
	if waitDay < 48*time.Minute || waitDay > 72*time.Minute {
		t.Errorf("daytime wait=%v want [48m, 72m]", waitDay)
	}

	// 3) 默认 60m 的 401 退避序列：streak 1/2/3/4 → 2h/4h/6h/6h (±20%)
	cases60 := []struct {
		streak int32
		min    time.Duration
		max    time.Duration
	}{
		{1, 96 * time.Minute, 144 * time.Minute},  // 2h ±20%
		{2, 192 * time.Minute, 288 * time.Minute}, // 4h ±20%
		{3, 288 * time.Minute, 432 * time.Minute}, // 6h cap ±20%
		{4, 288 * time.Minute, 432 * time.Minute}, // 6h cap ±20%
	}
	for _, tc := range cases60 {
		w := s.nextPeriodicWait(60*time.Minute, tc.streak, daytime)
		if w < tc.min || w > tc.max {
			t.Errorf("60m backoff streak=%d wait=%v want [%v, %v]", tc.streak, w, tc.min, tc.max)
		}
	}

	// 4) 小间隔 15m 的 401 退避：streak=1 从 1h 起跳，streak=4 封顶 6h (±20%)
	if w1 := s.nextPeriodicWait(15*time.Minute, 1, daytime); w1 < 48*time.Minute || w1 > 72*time.Minute {
		t.Errorf("15m backoff streak=1 wait=%v want [48m, 72m]", w1)
	}
	if w4 := s.nextPeriodicWait(15*time.Minute, 4, daytime); w4 < 288*time.Minute || w4 > 432*time.Minute {
		t.Errorf("15m backoff streak=4 wait=%v want [288m, 432m]", w4)
	}

	// 5) 大间隔 8h 不被 6h 上限反向缩窄
	if wBig := s.nextPeriodicWait(8*time.Hour, 1, daytime); wBig < 384*time.Minute || wBig > 576*time.Minute {
		t.Errorf("8h backoff streak=1 wait=%v want [384m, 576m]", wBig)
	}
}
