// Package tokrate 统一「吐字速率」口径。
//
// 控制台流水行、请求归档的看板聚合与脚本必须用同一套算法，否则同一个请求
// 在不同地方会算出不同 tok/s。分母用「生成耗时」= 端到端耗时 - 首 token 等待
// （TTFB）；TTFB 缺失或扣除后不足 MinGenWindow 时退回端到端耗时。
package tokrate

import "time"

// MinGenWindow 可信生成窗口的下限：扣除 TTFB 后剩余窗口不足该值即视为
// 「生成时长不可测」，退回端到端耗时（见 TokensPerSecond 注释）。
const MinGenWindow = 200 * time.Millisecond

// GenerationWindow 返回计算速率时使用的生成时长。
//
// ttfb<=0 表示没有观测（非流式回复天然没有首个 data 帧），此时不扣；
// ttfb 不小于总耗时时（时钟粒度、或 TTFB 落在计时终点之后）也退回端到端，
// 避免零/负分母。
func GenerationWindow(total, ttfb time.Duration) time.Duration {
	if ttfb > 0 {
		if g := total - ttfb; g >= MinGenWindow {
			return g
		}
	}
	return total
}

// TokensPerSecond 计算吐字速率（token/s），返回 (速率, 是否有意义)。
//
// completionTokens<0 是「观测缺失」哨兵；total<=0 或生成窗口<=0 时返回 false。
// 口径与旧版 server.tokensPerSecond 完全一致（issue #34 / #127）。
func TokensPerSecond(completionTokens int64, total, ttfb time.Duration) (float64, bool) {
	if completionTokens < 0 || total <= 0 {
		return 0, false
	}
	gen := GenerationWindow(total, ttfb)
	if gen <= 0 {
		return 0, false
	}
	return float64(completionTokens) / gen.Seconds(), true
}
