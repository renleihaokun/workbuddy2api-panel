package modelid

import (
	"regexp"
	"strings"
)

// checkpointSuffix 去掉结尾的 checkpoint / 日期后缀，如 -261017、-1017。
var checkpointSuffix = regexp.MustCompile(`-\d{4,}$`)

// Normalize 把模型 ID 归一化成可比较的形态：
//  1. TrimSpace + 小写；
//  2. 去掉 realm 前缀 cn: / cn/ / global: / global/；
//  3. '.' 和 '_' 统一成 '-'；
//  4. 连续 '-' 折叠成一个；
//  5. 去掉结尾的 -\d{4,}；
//  6. 去掉首尾 '-'。
//
// 只用于「请求模型 vs 实际模型」的展示层判定，不改变 Split/Key 的路由语义。
func Normalize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, prefix := range []string{"cn:", "cn/", "global:", "global/"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, ".", "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = checkpointSuffix.ReplaceAllString(s, "")
	return strings.Trim(s, "-")
}

// Same 判断两个模型 ID 在归一化后是否相同。
func Same(a, b string) bool {
	return Normalize(a) == Normalize(b)
}
