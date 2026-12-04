package creditprice

// profile.go 星期 × 小时的时段价表（7×24）。
//
// 为什么不是「一天 24 小时」：实测 DeepSeek 这类模型的谷价覆盖整个周末，只按
// 小时聚合会把周六 09 点的谷价和工作日 09 点的峰价平均成「介于两者之间」，
// 于是周六上午也会显示成峰时。按 (星期, 小时) 聚合才能同时表达「工作日上午贵」
// 和「周末全天便宜」。
//
// 每个格子把窗口内同一 (星期, 小时) 的小时桶合并后拟合一次；格子里的
// 样本/三档价/有效价都来自真实观测。没有样本的格子不返回，前端画成「无样本」。

import "strings"

// buildProfile 生成 7×24 时段表；只返回有样本的格子（最多 168 个）。
//
// 只在识别到峰谷、或模型整体免费时才调用：没有价差的模型画热力图只是噪声。
func buildProfile(buckets []bucket, a *levelAnalysis) []ProfileCell {
	var cells [7][24]normal
	var seen [7][24]bool
	for i := range buckets {
		b := &buckets[i]
		if !strings.HasPrefix(b.Scope, "h:") || b.N == 0 {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok {
			continue
		}
		d, h := dowOf(ts), ts.Hour()
		n := b.normal()
		cells[d][h].merge(&n)
		seen[d][h] = true
	}
	out := make([]ProfileCell, 0, 168)
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			if !seen[d][h] || cells[d][h].n == 0 {
				continue
			}
			n := cells[d][h]
			f := fitNormal(n)
			cell := ProfileCell{DOW: d, Hour: h, Samples: n.n}
			cell.Tier = a.tierOfFit(f)
			// 与小时曲线同一口径：样本 < minComponentSamples 时不给三档系数，只留有效价。
			// 默认 72h 窗口里每个格最多 1 个小时桶，低流量模型的夜间格很容易只有几条样本，
			// 摊出来的单价会离谱到没法看——宁可显示 —。
			if n.n >= minComponentSamples {
				if f.Has[0] {
					cell.Input = ptr(round(f.Coef[0], 4))
				}
				if f.Has[1] {
					cell.Cache = ptr(round(f.Coef[1], 4))
				}
				if f.Has[2] {
					cell.Output = ptr(round(f.Coef[2], 4))
				}
			}
			if eff, ok := n.effective(); ok {
				cell.Effective = ptr(round(eff, 4))
			}
			out = append(out, cell)
		}
	}
	return out
}

// nowOf 取「当前星期/小时」的价格档。
//
// 优先精确命中；没有样本时按绝对时间上最近的格退让（先往后找，再往前找，
// 跨 23:00 → 次日 00:00 也成立），并在 Fallback / RefDOW / RefHour 里如实
// 标注参考的是哪一格，界面据此写「按最近 周四 18:00 估算」而不是把邻近格
// 说成当前格。
func nowOf(profile []ProfileCell, dow, hour int) *NowPrice {
	if len(profile) == 0 {
		return nil
	}
	idx := make(map[int]*ProfileCell, len(profile))
	for i := range profile {
		idx[profile[i].DOW*24+profile[i].Hour] = &profile[i]
	}
	np := &NowPrice{DOW: dow, Hour: hour}
	if c := idx[dow*24+hour]; c != nil {
		fillNow(np, c)
		return np
	}
	nowAbs := dow*24 + hour
	for dist := 1; dist < 168; dist++ {
		for _, sign := range []int{1, -1} {
			abs := ((nowAbs+sign*dist)%168 + 168) % 168
			c := idx[abs]
			if c == nil {
				continue
			}
			d2, h2 := abs/24, abs%24
			np.RefDOW = d2
			np.RefHour = h2
			if d2 == dow {
				np.Fallback = "hour"
			} else {
				np.Fallback = "dow"
			}
			fillNow(np, c)
			return np
		}
	}
	return nil
}

func fillNow(np *NowPrice, c *ProfileCell) {
	np.Tier = c.Tier
	np.Input = c.Input
	np.Cache = c.Cache
	np.Output = c.Output
	np.Effective = c.Effective
	np.Samples = c.Samples
	np.LowSample = c.Samples < minComponentSamples
}
