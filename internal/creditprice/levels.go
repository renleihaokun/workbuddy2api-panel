package creditprice

// levels.go 时段价（峰/谷）识别。
//
// 背景：上游的「积分倍率」只是一个标签，真实扣费还会按小时段打折。DeepSeek 这类
// 模型工作日 09–12、14–18 是峰价，其余时段和整个周末是谷价，两者能差到 2 倍。
// 旧实现只把「最高 25% 小时的中位数」当基础价，谷价从未出现在界面上。
//
// 做法：把识别窗口内的小时拟合按输出价（缺失退输入价）在对数尺度上做 1 维
// 2-means，得到低/高两簇；四道门槛全过才认定为时段价差：
//
//  1. 两簇中位价之比 >= 1.15（15% 以上价差，噪声不算）；
//  2. 两簇之间有真断层：min(高簇) / max(低簇) >= 1.08（单向漂移会被切成两段，
//     但两段之间没有断层）；
//  3. 每簇至少 2 个拟合、且占全部拟合的 10% 以上；
//  4. 窗口跨度 >= 36h 时，两档必须在时间上交错出现（以窗口中点为界，两侧都
//     各有两档）——否则是一次性调价，不是峰谷。
//
// 峰价/谷价本身仍用 medianFit 逐档取中位数（沿用「某档只在部分小时出现」时
// 少数派模式仍可提供它独有缓存档的规则）；某档样本 < minLevelSamples 时清空
// 三档系数、只留有效价，避免小样本摊出假单价。
//
// 本文件纯观测：识别结果只用于面板展示，不参与 ModelRate、选号、credit-floor。

import (
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// levelWindow 峰谷识别与峰谷占比的最大回看窗口。更早的数据只参与列表的
	// 有效价与走势，不参与「几点贵」的判断：窗口太长时账号档位差异、一次性
	// 促销这类慢漂移会被误当成时段价。
	levelWindow = 14 * 24 * time.Hour
	// minLevelFits 参与识别的最少小时拟合数。
	minLevelFits = 4
	// minLevelRatio 峰/谷中位价最低倍数（1.15 = 15% 价差）。
	minLevelRatio = 1.15
	// minLevelGap 两簇之间的最小断层：min(峰) / max(谷)。
	minLevelGap = 1.08
	// minLevelGroupShare 每簇至少占全部拟合的比例。
	minLevelGroupShare = 0.10
	// minLevelSamples 单档最少样本数；低于它清空三档系数，只留有效价。
	minLevelSamples = 10
	// levelInterleaveMinSpan 低于该跨度时跳过「时间交错」检查：只看今天上午
	// 几个小时时，峰/谷本来就可能只出现一档。
	levelInterleaveMinSpan = 36 * time.Hour
)

// hourFit 一个小时桶的拟合结果，附归簇所需的元数据。
type hourFit struct {
	at    time.Time
	hour  int
	f     fitResult
	n     normal
	score float64
	group int // 0 = 谷（低簇）, 1 = 峰（高簇）
}

// levelAnalysis 一次峰谷识别的完整结果。
type levelAnalysis struct {
	metric     string
	midLog     float64
	peakFit    fitResult
	offFit     fitResult
	peakN      normal
	offN       normal
	lowMedian  float64
	highMedian float64
	fits       int
	from, to   time.Time
}

// dowOf 把 time 转成「周一 = 0 … 周日 = 6」。
func dowOf(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

// levelScoreBy 取分档依据：整次分析只用同一个指标（优先输出价，其次输入价）。
//
// 不能用有效价：它受缓存命中率影响，同一档位下不同小时的有效价能差一倍，
// 会把「缓存命中率波动」误判成峰谷。输出价在档位内部才是稳定的。
// 也不能在同一坐标里混用输入价与输出价：那样聚出来的两簇其实是「有没有 completion」。
func levelScoreBy(f fitResult, metric string) float64 {
	switch metric {
	case "output":
		if f.Has[2] && f.Coef[2] > 0 {
			return f.Coef[2]
		}
	case "input":
		if f.Has[0] && f.Coef[0] > 0 {
			return f.Coef[0]
		}
	}
	return 0
}

// detectLevels 在 [from,to] 内识别时段价差；识别不出来返回 nil（不编峰谷）。
func detectLevels(buckets []bucket, from, to time.Time) *levelAnalysis {
	if to.Before(from) {
		return nil
	}
	type cand struct {
		at  time.Time
		n   normal
		f   fitResult
		out float64
		in  float64
	}
	cands := make([]cand, 0, 24*14)
	nOut, nIn := 0, 0
	for i := range buckets {
		b := &buckets[i]
		if !strings.HasPrefix(b.Scope, "h:") || b.N < minHourSamples {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(from) || ts.After(to) {
			continue
		}
		n := b.normal()
		f := fitNormal(n)
		if !f.Valid || f.Mode == "free" {
			continue
		}
		c := cand{at: ts, n: n, f: f}
		if f.Has[2] && f.Coef[2] > 0 {
			c.out = f.Coef[2]
			nOut++
		}
		if f.Has[0] && f.Coef[0] > 0 {
			c.in = f.Coef[0]
			nIn++
		}
		if c.out > 0 || c.in > 0 {
			cands = append(cands, c)
		}
	}
	if len(cands) < minLevelFits {
		return nil
	}

	// 全局定一个指标，再按它筛点：输出价够用就只比输出价，否则整次退到输入价。
	// 结果与 map 遍历顺序无关，两次进程跑出来不会一会儿 output、一会儿 input。
	// 还要看覆盖率：只有 4 个小时有输出价、其余 164 个小时只有 prompt 时，
	// 拿那 4 个小时去聚类会把「这个模型很少带 completion」误报成峰谷。
	candsN := len(cands)
	metric := ""
	if nOut >= minLevelFits && nOut*10 >= candsN {
		metric = "output"
	} else if nIn >= minLevelFits && nIn*10 >= candsN {
		metric = "input"
	}
	if metric == "" {
		return nil
	}
	pts := make([]hourFit, 0, len(cands))
	for i := range cands {
		score := cands[i].out
		if metric == "input" {
			score = cands[i].in
		}
		if score <= 0 {
			continue
		}
		pts = append(pts, hourFit{at: cands[i].at, hour: cands[i].at.Hour(), f: cands[i].f, n: cands[i].n, score: score})
	}
	if len(pts) < minLevelFits {
		return nil
	}

	// 对数尺度 1 维 2-means：初值取 p25 / p75，最多迭代 50 轮。
	logScores := make([]float64, len(pts))
	for i := range pts {
		logScores[i] = math.Log(pts[i].score)
	}
	sort.Float64s(logScores)
	// p25/p75 在「峰时段只占 10%–25% 且低簇价格高度同构」时会落到同一侧，
	// 此时退到 p10/p90，再不行用 min/max，别把可分离的两簇直接判成没有峰谷。
	lo := logScores[len(logScores)/4]
	hi := logScores[len(logScores)*3/4]
	if !(hi > lo) {
		lo, hi = logScores[len(logScores)/10], logScores[len(logScores)*9/10]
	}
	if !(hi > lo) {
		lo, hi = logScores[0], logScores[len(logScores)-1]
	}
	if !(hi > lo) || !finite(lo) || !finite(hi) {
		return nil
	}
	for iter := 0; iter < 50; iter++ {
		var sumLo, sumHi float64
		nLo, nHi := 0, 0
		for i := range pts {
			v := math.Log(pts[i].score)
			if math.Abs(v-lo) <= math.Abs(v-hi) {
				pts[i].group = 0
				sumLo += v
				nLo++
			} else {
				pts[i].group = 1
				sumHi += v
				nHi++
			}
		}
		if nLo == 0 || nHi == 0 {
			return nil
		}
		nextLo, nextHi := sumLo/float64(nLo), sumHi/float64(nHi)
		if math.Abs(nextLo-lo) < 1e-9 && math.Abs(nextHi-hi) < 1e-9 {
			lo, hi = nextLo, nextHi
			break
		}
		lo, hi = nextLo, nextHi
	}
	if !(hi > lo) {
		return nil
	}

	lowScores := make([]float64, 0, len(pts))
	highScores := make([]float64, 0, len(pts))
	for i := range pts {
		if pts[i].group == 0 {
			lowScores = append(lowScores, pts[i].score)
		} else {
			highScores = append(highScores, pts[i].score)
		}
	}
	if len(lowScores) < 2 || len(highScores) < 2 {
		return nil
	}
	sort.Float64s(lowScores)
	sort.Float64s(highScores)
	lowMedian := medianOf(lowScores)
	highMedian := medianOf(highScores)
	if lowMedian <= 0 || highMedian/lowMedian < minLevelRatio {
		return nil
	}
	if highScores[0]/lowScores[len(lowScores)-1] < minLevelGap {
		return nil
	}
	total := float64(len(pts))
	if float64(len(lowScores)) < minLevelGroupShare*total ||
		float64(len(highScores)) < minLevelGroupShare*total {
		return nil
	}

	// 时间交错：两档必须在窗口前后两半都出现，否则视为一次性调价。
	if to.Sub(from) >= levelInterleaveMinSpan {
		mid := from.Add(to.Sub(from) / 2)
		var lowBefore, lowAfter, highBefore, highAfter bool
		for i := range pts {
			before := pts[i].at.Before(mid)
			if pts[i].group == 0 {
				if before {
					lowBefore = true
				} else {
					lowAfter = true
				}
			} else {
				if before {
					highBefore = true
				} else {
					highAfter = true
				}
			}
		}
		if !(lowBefore && lowAfter && highBefore && highAfter) {
			return nil
		}
	}

	// 逐簇聚合：三档系数取簇内小时拟合的中位数，样本/Token/积分用真实桶求和。
	var lowFits, highFits []fitResult
	var lowN, highN normal
	for i := range pts {
		if pts[i].group == 0 {
			lowFits = append(lowFits, pts[i].f)
			lowN.merge(&pts[i].n)
		} else {
			highFits = append(highFits, pts[i].f)
			highN.merge(&pts[i].n)
		}
	}
	peakFit := medianFit(highFits, highN)
	offFit := medianFit(lowFits, lowN)
	if highN.n < minLevelSamples {
		peakFit = levelEffectiveOnly(highN)
	}
	if lowN.n < minLevelSamples {
		offFit = levelEffectiveOnly(lowN)
	}
	if peakFit.Mode == "none" || offFit.Mode == "none" {
		return nil
	}
	return &levelAnalysis{
		metric:     metric,
		midLog:     (math.Log(lowMedian) + math.Log(highMedian)) / 2,
		peakFit:    peakFit,
		offFit:     offFit,
		peakN:      highN,
		offN:       lowN,
		lowMedian:  lowMedian,
		highMedian: highMedian,
		fits:       len(pts),
		from:       from,
		to:         to,
	}
}

// levelEffectiveOnly 把拟合退化成「只给有效价」。
func levelEffectiveOnly(n normal) fitResult {
	eff, ok := n.effective()
	if !ok {
		return fitResult{Mode: "none"}
	}
	return fitResult{Mode: "1p", Confidence: "low", N: n.n, Effective: eff, Valid: true}
}

// medianOf 有序切片的中位数。
func medianOf(sorted []float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// levels 把识别结果转成对外的 Levels / Peak / OffPeak。
func (a *levelAnalysis) levels() (*Levels, *Level, *Level) {
	if a == nil {
		return nil, nil, nil
	}
	totalTok := a.peakN.totalX() + a.offN.totalX()
	shareOf := func(n normal) float64 {
		if totalTok <= 0 {
			return 0
		}
		return n.totalX() / totalTok
	}
	lv := &Levels{
		Detected: true,
		Metric:   a.metric,
		Ratio:    round(a.highMedian/a.lowMedian, 2),
		Peak:     round(a.highMedian, 4),
		Off:      round(a.lowMedian, 4),
		Fits:     a.fits,
		From:     timePtr(a.from),
		To:       timePtr(a.to),
	}
	return lv, levelFromFit(a.peakFit, a.peakN, shareOf(a.peakN)), levelFromFit(a.offFit, a.offN, shareOf(a.offN))
}

// tierOfFit 把一个拟合按两簇中心归到 peak / off；免费单独一档，分不出返回空。
func (a *levelAnalysis) tierOfFit(f fitResult) string {
	if f.Mode == "free" {
		return "free"
	}
	if a == nil {
		return ""
	}
	score := levelScoreBy(f, a.metric)
	if score <= 0 {
		return ""
	}
	if math.Log(score) >= a.midLog {
		return "peak"
	}
	return "off"
}

func levelFromFit(f fitResult, n normal, share float64) *Level {
	if n.n == 0 {
		return nil
	}
	lv := &Level{
		Samples:    n.n,
		Tokens:     int64(math.Round(n.totalX() * 1e6)),
		Credits:    round(n.sy, 2),
		Share:      round(share, 3),
		Mode:       f.Mode,
		Confidence: f.Confidence,
	}
	if f.Has[0] {
		lv.Input = ptr(round(f.Coef[0], 4))
	}
	if f.Has[1] {
		lv.Cache = ptr(round(f.Coef[1], 4))
	}
	if f.Has[2] {
		lv.Output = ptr(round(f.Coef[2], 4))
	}
	if eff, ok := n.effective(); ok {
		lv.Effective = ptr(round(eff, 4))
	}
	return lv
}

// mixPrices 用整个窗口的 token 结构折算「全在峰时 / 全在谷时」的单价。
//
// 这是给「同一份用量，换个时段要花多少」用的：三档系数都齐才算，否则省略
// （缺档时折算会假装自己知道，反而误导）。
func mixPrices(a *levelAnalysis, all normal) *MixPrice {
	if a == nil {
		return nil
	}
	total := all.totalX()
	if total <= 0 {
		return nil
	}
	if !(a.peakFit.Has[0] && a.peakFit.Has[1] && a.peakFit.Has[2]) ||
		!(a.offFit.Has[0] && a.offFit.Has[1] && a.offFit.Has[2]) {
		return nil
	}
	s := [3]float64{all.sx[0] / total, all.sx[1] / total, all.sx[2] / total}
	at := func(f fitResult) float64 {
		return f.Coef[0]*s[0] + f.Coef[1]*s[1] + f.Coef[2]*s[2]
	}
	return &MixPrice{Peak: round(at(a.peakFit), 4), Off: round(at(a.offFit), 4)}
}
