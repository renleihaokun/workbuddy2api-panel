package panel

import (
	"testing"
)

// TestLoginEndpoints realm→站点端点映射：global 指向 workbuddy.ai (platform=workbuddy-ai)，
// cn/空/非法值 → copilot.tencent.com (platform=workbuddy，X-Domain/Origin=www.workbuddy.cn)。
func TestLoginEndpoints(t *testing.T) {
	cases := []struct {
		realm      string
		wantState  string
		wantOrigin string
		wantBase   string
	}{
		{"global", "https://www.workbuddy.ai/v2/plugin/auth/state?platform=workbuddy-ai", "https://www.workbuddy.ai", "https://www.workbuddy.ai"},
		{"cn", "https://copilot.tencent.com/v2/plugin/auth/state?platform=workbuddy", "https://www.workbuddy.cn", "https://copilot.tencent.com"},
		{"", "https://copilot.tencent.com/v2/plugin/auth/state?platform=workbuddy", "https://www.workbuddy.cn", "https://copilot.tencent.com"},
		{"weird", "https://copilot.tencent.com/v2/plugin/auth/state?platform=workbuddy", "https://www.workbuddy.cn", "https://copilot.tencent.com"},
	}
	for _, c := range cases {
		t.Run(c.realm, func(t *testing.T) {
			st, tok, acct, origin := loginEndpoints(c.realm)
			if st != c.wantState {
				t.Errorf("realm=%q state=%q want %q", c.realm, st, c.wantState)
			}
			if origin != c.wantOrigin {
				t.Errorf("realm=%q origin=%q want %q", c.realm, origin, c.wantOrigin)
			}
			if len(tok) < len(c.wantBase) || tok[:len(c.wantBase)] != c.wantBase ||
				len(acct) < len(c.wantBase) || acct[:len(c.wantBase)] != c.wantBase {
				t.Errorf("realm=%q token/account endpoints mismatch: %q %q (want prefix %q)", c.realm, tok, acct, c.wantBase)
			}
		})
	}
}
