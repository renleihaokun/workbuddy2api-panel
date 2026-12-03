package modelid

import "testing"

func TestNormalizeAndSame(t *testing.T) {
	cases := []struct {
		name      string
		a, b      string
		wantSame  bool
		wantNormA string
	}{
		{"realm slash", "cn/deepseek-v4.1-flash", "deepseek-v4.1-flash", true, "deepseek-v4-1-flash"},
		{"realm colon", "cn:deepseek-v4.1-flash", "deepseek-v4.1-flash", true, "deepseek-v4-1-flash"},
		{"global colon", "global:glm-5.3", "glm-5.3", true, "glm-5-3"},
		{"checkpoint suffix", "cn:deepseek-v4.1-flash", "deepseek-v4-1-flash-261017", true, "deepseek-v4-1-flash"},
		{"underscore", "cn/kimi_k2.5", "kimi-k2-5", true, "kimi-k2-5"},
		{"economy differs", "cn/deepseek-v4.1-flash", "deepseek-v4.1-flash-economy", false, "deepseek-v4-1-flash"},
		{"economy checkpoint differs", "cn/deepseek-v4.1-flash", "deepseek-v4.1-flash-economy-261017", false, "deepseek-v4-1-flash"},
		{"different models", "cn/glm-5.3", "deepseek-v4.1-flash", false, "glm-5-3"},
		{"empty both", "", "", true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Normalize(c.a); got != c.wantNormA {
				t.Errorf("Normalize(%q)=%q want %q", c.a, got, c.wantNormA)
			}
			if got := Same(c.a, c.b); got != c.wantSame {
				t.Errorf("Same(%q,%q)=%v want %v", c.a, c.b, got, c.wantSame)
			}
		})
	}
}

func TestNormalizeTrimsDashes(t *testing.T) {
	if got := Normalize("cn/deepseek--v4.1--flash--"); got != "deepseek-v4-1-flash" {
		t.Fatalf("Normalize=%q", got)
	}
}
