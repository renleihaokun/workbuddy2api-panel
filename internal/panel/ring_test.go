package panel

import (
	"strings"
	"testing"
	"time"
)

func TestClassifyLine(t *testing.T) {
	cases := map[string]string{
		"| #001 | glm-5.2 | stream | 200 | uid=c8a3e793 | TTFB=120ms |": ChChat,
		"school c8a3e793: ★ 分享任务完成":                                     ChTask,
		"streak-bonus 5c162cc9: 🎊 新手礼包 +100c":                           ChTask,
		"blackcat c8a3e793: 完成 3 次夜间对话":                                 ChTask,
		"checkin 5c162cc9: 已签到":                                         ChTask,
		"panel: 任务动作 uid=x code=chat_5":                                 ChTask,
		"panel: 队列启动：6 项（并发 2）":                                         ChTask,
		"panel: revive uid=x":                                           ChSys,
		"workbuddy2api listening on :7863":                              ChSys,
		"scheduler: 余额后台刷新每 5m0s":                                       ChSys,
	}
	for line, want := range cases {
		if got := classifyLine(line); got != want {
			t.Errorf("classifyLine(%q)=%q want %q", line, got, want)
		}
	}
}

func TestRingWriteStripsTimestamp(t *testing.T) {
	r := NewRing(4)
	if _, err := r.Write([]byte("2026/09/14 00:12:34 school x: done\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Write([]byte("| #002 | glm | stream | 200 | ok |")); err != nil {
		t.Fatal(err)
	}
	es := r.Snapshot()
	if len(es) != 2 {
		t.Fatalf("entries=%d want 2", len(es))
	}
	if strings.HasPrefix(es[0].Text, "2026/") {
		t.Errorf("timestamp not stripped: %q", es[0].Text)
	}
	if es[0].Ch != ChTask || es[1].Ch != ChChat {
		t.Errorf("channels: %q %q", es[0].Ch, es[1].Ch)
	}
	if time.Since(es[0].TS) > 5*time.Second {
		t.Errorf("stale ts: %v", es[0].TS)
	}
}

func TestRingPerChannelIsolationAndOrder(t *testing.T) {
	r := NewRing(3)
	_, _ = r.Write([]byte("school u1: task-1\n"))
	_, _ = r.Write([]byte("scheduler: sys-1\n"))
	for i := 0; i < 10; i++ {
		_, _ = r.Write([]byte("| #001 | glm | stream | 200 | chat-" + string(rune('0'+i)) + " |\n"))
	}
	_, _ = r.Write([]byte("school u2: task-2\n"))

	counts := r.Counts()
	if counts[ChChat] != 3 || counts[ChTask] != 2 || counts[ChSys] != 1 {
		t.Fatalf("counts = %+v, want chat=3 task=2 sys=1", counts)
	}
	tasks := r.SnapshotChannel(ChTask)
	if len(tasks) != 2 || !strings.Contains(tasks[0].Text, "task-1") || !strings.Contains(tasks[1].Text, "task-2") {
		t.Fatalf("task channel corrupted: %+v", tasks)
	}
	all := r.Snapshot()
	if len(all) != 6 {
		t.Fatalf("all snapshot len=%d want 6", len(all))
	}
	// Chronological order preserved: task-1, sys-1, last 3 chats, task-2
	if !strings.Contains(all[0].Text, "task-1") || !strings.Contains(all[1].Text, "sys-1") || !strings.Contains(all[5].Text, "task-2") {
		t.Fatalf("chronological merge broken: %+v", all)
	}
}
