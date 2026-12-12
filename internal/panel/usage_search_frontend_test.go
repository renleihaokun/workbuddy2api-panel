package panel

import (
	"os"
	"strings"
	"testing"
)

// 搜索用量必须是一个独立区块；搜索内部模型键不能出现在模型明细里。
func TestUsageSearchFrontendWiring(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="usSearchBox"`, `id="usSearchStats"`, `id="usSearchNote"`} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html missing %s", want)
		}
	}

	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	for _, want := range []string{
		"function renderSearchUsage",
		"d.search",
		"s.requests",
		"s.errors",
		"s.success_rate",
		"s.avg_latency_ms",
		"renderSearchUsage(usageData)",
		"搜索不计模型 token",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("app.js missing %s", want)
		}
	}
}
