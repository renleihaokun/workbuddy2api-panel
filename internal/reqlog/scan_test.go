package reqlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanArchiveFiltersAndSkipsBadLines(t *testing.T) {
	dir := t.TempDir()
	d1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	d2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	writeArchive(t, dir, "requests-2026-12-01.jsonl", []Event{
		{Time: d1, RequestID: "d1", Model: "m1", HasCredit: true},
	})
	writeArchive(t, dir, "requests-2026-12-02.jsonl", []Event{
		{Time: d2, RequestID: "d2", Model: "m2", HasCredit: true},
	})
	// 半截/坏行必须跳过，而不是让整次回填失败。
	bad := filepath.Join(dir, "requests-2026-12-03.jsonl")
	if err := os.WriteFile(bad, []byte("{not-json\n{\"request_id\":\"d3\",\"time\":\"2026-12-03T10:00:00+08:00\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := New(Config{Dir: dir, Enabled: true, RetentionDays: 7})
	defer r.Close()

	var got []Event
	n, err := r.ScanArchive(d2.Add(-time.Hour), d2.Add(time.Hour), 0, func(e Event) {
		got = append(got, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(got) != 1 || got[0].RequestID != "d2" {
		t.Fatalf("scan n=%d events=%+v, want only d2", n, got)
	}

	got = nil
	n, err = r.ScanArchive(d1.Add(-time.Hour), d2.Add(time.Hour), 1, func(e Event) {
		got = append(got, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(got) != 1 || got[0].RequestID != "d2" {
		t.Fatalf("limit scan n=%d events=%+v, want newest d2 only", n, got)
	}
}

func TestScanArchiveDisabled(t *testing.T) {
	r := New(Config{Dir: t.TempDir(), Enabled: false})
	defer r.Close()
	n, err := r.ScanArchive(time.Time{}, time.Time{}, 0, func(Event) {})
	if err != nil || n != 0 {
		t.Fatalf("disabled scan n=%d err=%v, want 0/nil", n, err)
	}
}

// TestScanArchiveNewestFirstWithinSameDay 同一天轮转出的 base/.1 文件和文件内
// 多事件都必须按“最新优先”截断；旧实现会先返回 base 里的最旧事件。
func TestScanArchiveNewestFirstWithinSameDay(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local)
	writeArchive(t, dir, "requests-2026-12-05.jsonl", []Event{
		{Time: day, RequestID: "base-old"},
		{Time: day.Add(time.Minute), RequestID: "base-new"},
	})
	writeArchive(t, dir, "requests-2026-12-05.1.jsonl", []Event{
		{Time: day.Add(2 * time.Minute), RequestID: "rot-old"},
		{Time: day.Add(3 * time.Minute), RequestID: "rot-new"},
	})

	r := New(Config{Dir: dir, Enabled: true, RetentionDays: 7})
	defer r.Close()
	var got []Event
	n, err := r.ScanArchive(day.Add(-time.Hour), day.Add(time.Hour), 1, func(e Event) {
		got = append(got, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(got) != 1 || got[0].RequestID != "rot-new" {
		t.Fatalf("scan n=%d events=%+v, want newest rot-new", n, got)
	}
}
