package main

import (
	"slices"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 老配置（无 cn 段）必须保留内置 CN base，零回归。
func TestCNChatBaseDefaultKeepsBuiltin(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	up := upstream.New()
	want := up.ChatBaseCN
	applyCNChatBase(up, cfg)
	if up.ChatBaseCN != want {
		t.Fatalf("ChatBaseCN=%q want builtin %q", up.ChatBaseCN, want)
	}
}

func TestCNChatBaseOverride(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"cn":{"chat_base":"https://www.workbuddy.cn"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	up := upstream.New()
	applyCNChatBase(up, cfg)
	if up.ChatBaseCN != "https://www.workbuddy.cn" {
		t.Fatalf("ChatBaseCN=%q want override", up.ChatBaseCN)
	}
	// global base 不受 cn 覆盖影响。
	if up.ChatBaseGlobal != "" {
		t.Fatalf("ChatBaseGlobal=%q want untouched", up.ChatBaseGlobal)
	}
}

// cn.chat_base 只在装配期生效，面板保存后须提示重启。
func TestCNChatBaseRequiresRestart(t *testing.T) {
	cfg := Default()
	if !slices.Contains(restartRequiredFields(cfg), "cn.chat_base") {
		t.Fatal("cn.chat_base missing from restart-required fields")
	}
}

// 装配期读取的字段必须全部出现在 restart_required：少一个，面板就会在改完
// 配置后谎称“立即生效”。新增装配期字段时同步补这里。
func TestRestartRequiredAssemblyFields(t *testing.T) {
	got := restartRequiredFields(Default())
	for _, key := range []string{
		"prompt.mode", "prompt.file",
		"session_sticky.enabled", "session_sticky.ttl", "session_sticky.gc_interval",
		"dns_servers",
		"global.enabled", "global.chat_base", "global.billing_base",
		"upstream.device_token", "upstream.device_token_file", "upstream.passthrough_ip",
		"server.read_timeout",
	} {
		if !slices.Contains(got, key) {
			t.Errorf("%s missing from restart-required fields", key)
		}
	}
	// 反向断言：这些字段在 saveConfig 里就地热写/有 Set 方法，不能误报"需重启"。
	for _, key := range []string{
		"upstream.user_agent", "upstream.client_version", "upstream.cli_version",
		"upstream.client_name", "upstream.identity_mode", "upstream.legacy_catalog_probe",
	} {
		if slices.Contains(got, key) {
			t.Errorf("%s is hot-applied, must not be restart-required", key)
		}
	}
}
