package creditprice

// fit.go 逐请求充分统计量 → 三档积分单价的最小二乘拟合。
//
// 模型：一次请求的 usage.credit 记为 y，缓存未命中的 prompt、缓存命中的 prompt、
// completion token（都换算成「百万」）记为 x0/x1/x2，则
//
//	y ≈ input*x0 + cache*x1 + output*x2
//
// 系数单位天然是「积分 / 百万 token」。三档能不能分开，取决于样本的 token 结构
// 是否有变化：缓存永远全命中或永远全不命中时，input 与 cache 是共线的，这时
// 退化为「prompt + 输出」两档；再不行就只给有效价，绝不编造。
//
// 解法用非负最小二乘（NNLS）：3 个变量最多 7 个 active set，直接枚举求解，
// 不引入外部依赖。所有对外系数都做有限性/非负检查。

import (
	"math"
	"sort"
	"strings"
	"time"
)

// xxIdx 3×3 对称矩阵的上三角下标。
var xxIdx = [3][3]int{{0, 1, 2}, {1, 3, 4}, {2, 4, 5}}

// normal 一组请求的充分统计量。
//
// n/req/cu 分别是有 credit+token 的样本数、全部尝试数、缓存字段缺失的样本数；
// x 是百万 token 的和，y 是积分和。
type normal struct {
	n   int64
	req int64
	cu  int64
	ch  float64 // 缓存已知样本的 Σhit（百万 token）
	cm  float64 // 缓存已知样本的 Σmiss（百万 token）
	sx  [3]float64
	sxy [3]float64
	sy  float64
	sxx [6]float64
	syy float64
}

func (n *normal) add(x [3]float64, y float64) {
	n.n++
	for i := 0; i < 3; i++ {
		n.sx[i] += x[i]
		n.sxy[i] += x[i] * y
		for j := i; j < 3; j++ {
			n.sxx[xxIdx[i][j]] += x[i] * x[j]
		}
	}
	n.sy += y
	n.syy += y * y
}

func (n *normal) merge(o *normal) {
	n.n += o.n
	n.req += o.req
	n.cu += o.cu
	n.ch += o.ch
	n.cm += o.cm
	for i := 0; i < 3; i++ {
		n.sx[i] += o.sx[i]
		n.sxy[i] += o.sxy[i]
	}
	for i := 0; i < 6; i++ {
		n.sxx[i] += o.sxx[i]
	}
	n.sy += o.sy
	n.syy += o.syy
}

func (n normal) totalX() float64 { return n.sx[0] + n.sx[1] + n.sx[2] }

// effective 有效价：实际扣除积分 / 实际 token（积分/百万 token）。
// 这个值不依赖拟合，只要有样本就一定有。
func (n normal) effective() (float64, bool) {
	total := n.totalX()
	if total <= 0 || !finite(n.sy) || n.sy < 0 {
		return 0, false
	}
	return n.sy / total, true
}

// fitResult 一次拟合的结果。
//
// Has 表示该档位能不能给出可信数字；Coef 在 Has=false 时无意义。
// Mode 取值：3p / 2p / 2p-input / 2p-cache / 1p / free / none。
type fitResult struct {
	Coef       [3]float64
	Has        [3]bool
	Mode       string
	Confidence string
	R2         float64
	N          int64
	RelSE      [3]float64
	Effective  float64
	Valid      bool
}

// presentCols 返回 token 结构里有实际变化的列。
//
// 只看方差，不看均值：某档永远为 0（例如没有缓存命中）时它无法被识别，
// 不应硬塞一个系数。
func (n normal) presentCols() []int {
	if n.n <= 0 {
		return nil
	}
	out := make([]int, 0, 3)
	for i := 0; i < 3; i++ {
		diag := n.sxx[xxIdx[i][i]]
		v := diag - n.sx[i]*n.sx[i]/float64(n.n)
		scale := math.Max(1, math.Abs(diag))
		if v > 1e-12*scale {
			out = append(out, i)
		}
	}
	return out
}

// fitNormal 对一组统计量做拟合，按 3p → 2p → 1p 退化。
func fitNormal(n normal) fitResult {
	if n.n <= 0 || n.totalX() <= 0 {
		return fitResult{Mode: "none"}
	}
	eff, _ := n.effective()
	if n.sy <= 0 {
		return fitResult{
			Has:        [3]bool{true, true, true},
			Mode:       "free",
			Confidence: freeConfidence(n.n),
			R2:         1,
			N:          n.n,
			Effective:  0,
			Valid:      true,
		}
	}
	if f, ok := fit3(n); ok {
		f.Effective = eff
		return f
	}
	if f, ok := fit2(n); ok {
		f.Effective = eff
		return f
	}
	return fit1(n)
}

// fit3 三档拟合。要求三列都有变化，且残差/标准误/条件数都过关。
func fit3(n normal) (fitResult, bool) {
	present := n.presentCols()
	if n.n < 12 || len(present) < 3 {
		return fitResult{}, false
	}
	k := len(present)
	a := make([][]float64, k)
	b := make([]float64, k)
	for i, vi := range present {
		a[i] = make([]float64, k)
		b[i] = n.sxy[vi]
		for j, vj := range present {
			a[i][j] = n.sxx[xxIdx[vi][vj]]
		}
	}
	coef, rss, se, cond, ok := nnls(a, b, n.syy, n.n)
	if !ok || cond > 1e6 {
		return fitResult{}, false
	}
	var out [3]float64
	var rel [3]float64
	for i, vi := range present {
		out[vi] = clampNonNeg(coef[i])
		rel[vi] = relSE(out[vi], se[i])
	}
	r2 := r2From(n, out, rss)
	if r2 < 0.5 {
		return fitResult{}, false
	}
	// 缓存/输入分离最怕共线：标准误太大时宁可退两档。
	if rel[0] > 0.6 || rel[1] > 1.5 || rel[2] > 0.6 {
		return fitResult{}, false
	}
	return fitResult{
		Coef:       out,
		Has:        [3]bool{true, true, true},
		Mode:       "3p",
		Confidence: confidenceFor("3p", n.n, r2, rel),
		R2:         round(r2, 3),
		N:          n.n,
		RelSE:      rel,
		Valid:      true,
	}, true
}

// fit2 prompt（命中+未命中）与输出两档。
//
// 缓存占比极端时可以把 prompt 价归到主导档；占比在中间时无法区分，
// 输入/缓存两档留空，只给输出和有效价。
func fit2(n normal) (fitResult, bool) {
	prompt := n.sx[0] + n.sx[1]
	if prompt <= 0 && n.sx[2] <= 0 {
		return fitResult{}, false
	}
	pXX := n.sxx[0] + 2*n.sxx[1] + n.sxx[3]
	pXY := n.sxy[0] + n.sxy[1]
	pO := n.sxx[2] + n.sxx[4]
	oO := n.sxx[5]
	a := [][]float64{{pXX, pO}, {pO, oO}}
	b := []float64{pXY, n.sxy[2]}
	coef, rss, se, cond, ok := nnls(a, b, n.syy, n.n)
	if !ok || cond > 1e6 {
		return fitResult{}, false
	}
	pCoef := clampNonNeg(coef[0])
	oCoef := clampNonNeg(coef[1])
	var rel [3]float64
	rel[2] = relSE(oCoef, se[1])
	if pCoef > 0 {
		rel[0] = relSE(pCoef, se[0])
	}
	r2 := r2From2(n, prompt, oCoef, pCoef, rss)
	if r2 < 0.3 {
		return fitResult{}, false
	}
	if oCoef > 0 && rel[2] > 0.8 {
		return fitResult{}, false
	}
	if pCoef > 0 && rel[0] > 0.8 {
		return fitResult{}, false
	}

	var out [3]float64
	var has [3]bool
	hitShare := 0.0
	if prompt > 0 {
		hitShare = n.sx[1] / prompt
	}
	mode := "2p"
	switch {
	case prompt > 0 && hitShare >= 0.98:
		out[1] = pCoef
		has[1] = true
		mode = "2p-cache"
	case prompt > 0 && hitShare <= 0.02:
		out[0] = pCoef
		has[0] = true
		mode = "2p-input"
	}
	if oCoef > 0 || n.sx[2] > 0 {
		out[2] = oCoef
		has[2] = true
	}
	return fitResult{
		Coef:       out,
		Has:        has,
		Mode:       mode,
		Confidence: confidenceFor(mode, n.n, r2, rel),
		R2:         round(r2, 3),
		N:          n.n,
		RelSE:      rel,
		Valid:      true,
	}, true
}

// fit1 只给有效价（系数不拆档）。
func fit1(n normal) fitResult {
	eff, ok := n.effective()
	if !ok {
		return fitResult{Mode: "none"}
	}
	return fitResult{
		Mode:       "1p",
		Confidence: "low",
		N:          n.n,
		Effective:  eff,
		Valid:      true,
	}
}

// nnls 非负最小二乘：枚举 active set，返回残差、标准误、条件数。
//
// a/b 是正规方程（a 对称半正定），syy 是 Σy²，n 是样本数。
func nnls(a [][]float64, b []float64, syy float64, n int64) (coef []float64, rss float64, se []float64, cond float64, ok bool) {
	k := len(b)
	if k == 0 || k > 3 || len(a) != k {
		return nil, 0, nil, 0, false
	}
	bestRSS := math.Inf(1)
	var bestCoef []float64
	var bestSE []float64
	var bestCond float64
	for mask := 1; mask < (1 << k); mask++ {
		var free []int
		for i := 0; i < k; i++ {
			if mask&(1<<i) != 0 {
				free = append(free, i)
			}
		}
		c, r, s, cd, okOne := solveSubset(a, b, syy, n, free)
		if !okOne {
			continue
		}
		if r < bestRSS-1e-12 {
			bestRSS = r
			bestCoef = c
			bestSE = s
			bestCond = cd
		}
	}
	if bestCoef == nil {
		return nil, 0, nil, 0, false
	}
	if bestRSS < 0 && bestRSS > -1e-7*math.Max(1, syy) {
		bestRSS = 0
	}
	if bestRSS < 0 {
		return nil, 0, nil, 0, false
	}
	return bestCoef, bestRSS, bestSE, bestCond, true
}

// solveSubset 解一个 active set 子集，返回完整 k 维系数（未选变量为 0）。
func solveSubset(a [][]float64, b []float64, syy float64, n int64, free []int) ([]float64, float64, []float64, float64, bool) {
	k := len(b)
	m := len(free)
	if m == 0 {
		return nil, 0, nil, 0, false
	}
	aa := make([][]float64, m)
	bb := make([]float64, m)
	scale := make([]float64, m)
	// 先把所有 scale 算完，再填矩阵：边算边填会让 j>i 的项用到还是 0 的 scale。
	for i, vi := range free {
		if a[vi][vi] <= 0 || !finite(a[vi][vi]) {
			return nil, 0, nil, 0, false
		}
		scale[i] = math.Sqrt(a[vi][vi])
	}
	for i, vi := range free {
		aa[i] = make([]float64, m)
		for j, vj := range free {
			aa[i][j] = a[vi][vj] / (scale[i] * scale[j])
		}
		bb[i] = b[vi] / scale[i]
	}
	z, ok := solveLinear(aa, bb)
	if !ok {
		return nil, 0, nil, 0, false
	}
	full := make([]float64, k)
	for i, vi := range free {
		v := z[i] / scale[i]
		if v < -1e-9 || !finite(v) {
			return nil, 0, nil, 0, false
		}
		if v < 0 {
			v = 0
		}
		full[vi] = v
	}
	rss := syy
	for i := 0; i < k; i++ {
		rss -= 2 * full[i] * b[i]
		for j := 0; j < k; j++ {
			rss += full[i] * full[j] * a[i][j]
		}
	}
	if rss < -1e-7*math.Max(1, syy) {
		return nil, 0, nil, 0, false
	}
	if rss < 0 {
		rss = 0
	}
	cd := condition(aa)
	if math.IsInf(cd, 0) || math.IsNaN(cd) {
		return nil, 0, nil, 0, false
	}
	se := make([]float64, k)
	if n > int64(m) && rss > 0 {
		sigma2 := rss / float64(n-int64(m))
		inv, okInv := invert(aa)
		if !okInv {
			return nil, 0, nil, 0, false
		}
		for i, vi := range free {
			v := sigma2 * inv[i][i]
			if v < 0 {
				v = 0
			}
			se[vi] = math.Sqrt(v) / scale[i]
		}
	}
	return full, rss, se, cd, true
}

// solveLinear 高斯消元（部分主元）解 A x = b。
func solveLinear(a [][]float64, b []float64) ([]float64, bool) {
	n := len(b)
	if n == 0 || len(a) != n {
		return nil, false
	}
	m := make([][]float64, n)
	for i := 0; i < n; i++ {
		m[i] = make([]float64, n+1)
		copy(m[i], a[i])
		m[i][n] = b[i]
	}
	for col := 0; col < n; col++ {
		pivot := col
		for r := col + 1; r < n; r++ {
			if math.Abs(m[r][col]) > math.Abs(m[pivot][col]) {
				pivot = r
			}
		}
		if math.Abs(m[pivot][col]) < 1e-12 {
			return nil, false
		}
		m[col], m[pivot] = m[pivot], m[col]
		d := m[col][col]
		for j := col; j <= n; j++ {
			m[col][j] /= d
		}
		for r := 0; r < n; r++ {
			if r == col {
				continue
			}
			f := m[r][col]
			if f == 0 {
				continue
			}
			for j := col; j <= n; j++ {
				m[r][j] -= f * m[col][j]
			}
		}
	}
	out := make([]float64, n)
	for i := range out {
		out[i] = m[i][n]
		if !finite(out[i]) {
			return nil, false
		}
	}
	return out, true
}

// invert 求逆（k<=3，逐列解方程）。
func invert(a [][]float64) ([][]float64, bool) {
	n := len(a)
	inv := make([][]float64, n)
	for i := range inv {
		inv[i] = make([]float64, n)
	}
	for col := 0; col < n; col++ {
		e := make([]float64, n)
		e[col] = 1
		x, ok := solveLinear(a, e)
		if !ok {
			return nil, false
		}
		for i := 0; i < n; i++ {
			inv[i][col] = x[i]
		}
	}
	return inv, true
}

// condition 用消元主元比粗略估条件数（够用来挡共线）。
func condition(a [][]float64) float64 {
	n := len(a)
	m := make([][]float64, n)
	for i := range m {
		m[i] = append([]float64(nil), a[i]...)
	}
	maxP, minP := 0.0, math.Inf(1)
	for col := 0; col < n; col++ {
		pivot := col
		for r := col + 1; r < n; r++ {
			if math.Abs(m[r][col]) > math.Abs(m[pivot][col]) {
				pivot = r
			}
		}
		p := math.Abs(m[pivot][col])
		if p < 1e-12 {
			return math.Inf(1)
		}
		if p > maxP {
			maxP = p
		}
		if p < minP {
			minP = p
		}
		m[col], m[pivot] = m[pivot], m[col]
		for r := col + 1; r < n; r++ {
			f := m[r][col] / m[col][col]
			for j := col; j < n; j++ {
				m[r][j] -= f * m[col][j]
			}
		}
	}
	if minP == 0 || math.IsInf(minP, 0) {
		return math.Inf(1)
	}
	return maxP / minP
}

func r2From(n normal, coef [3]float64, rss float64) float64 {
	if n.n <= 0 {
		return 0
	}
	tss := n.syy - n.sy*n.sy/float64(n.n)
	if tss <= 1e-12 {
		if rss <= 1e-12 {
			return 1
		}
		return 0
	}
	r := 1 - rss/tss
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

// r2From2 两档模型的 R²（用合并后的 prompt 总和算 tss 不方便，直接用总 syy 近似，
// 与三档口径一致）。
func r2From2(n normal, prompt, outputCoef, promptCoef, rss float64) float64 {
	return r2From(n, [3]float64{promptCoef, 0, outputCoef}, rss)
}

func relSE(coef, se float64) float64 {
	if coef > 1e-9 {
		return se / coef
	}
	if se > 1e-9 {
		return math.Inf(1)
	}
	return 0
}

func confidenceFor(mode string, n int64, r2 float64, rel [3]float64) string {
	switch mode {
	case "free":
		return freeConfidence(n)
	case "3p":
		if n >= 100 && r2 >= 0.9 && rel[0] <= 0.25 && rel[2] <= 0.25 {
			return "high"
		}
		if n >= 20 && r2 >= 0.6 {
			return "mid"
		}
		return "low"
	case "2p", "2p-input", "2p-cache":
		if n >= 50 && r2 >= 0.8 {
			return "mid"
		}
		return "low"
	default:
		return "low"
	}
}

func freeConfidence(n int64) string {
	switch {
	case n >= 20:
		return "high"
	case n >= 5:
		return "mid"
	default:
		return "low"
	}
}

// lowerConfidence 把置信度降一级。
func lowerConfidence(s string) string {
	switch s {
	case "high":
		return "mid"
	case "mid":
		return "low"
	default:
		return "low"
	}
}

// pickBase 从窗口内的小时拟合里选「高峰簇」，作为基础价。
//
// 没有明显价差时取中位数；有价差时取最高 25% 的中位数。DeepSeek 的峰谷
// 折扣会让小时价差接近 2×，这样能把基础价从中间价拉回高峰价。
func pickBase(fits []fitResult, all normal) fitResult {
	valid := make([]fitResult, 0, len(fits))
	for _, f := range fits {
		if f.Valid && (f.Has[0] || f.Has[2]) && f.Mode != "1p" {
			valid = append(valid, f)
		}
	}
	// 同一窗口里可能既有免费小时又有付费小时。窗口有效价 >0 时，免费小时
	// 不能参与高峰簇：否则一堆 0 会把中位数拉到 0，面板显示“三档全 0、
	// 有效价却是正数”。全窗口都免费（有效价=0）时才保留 free。
	if eff, ok := all.effective(); ok && eff > 0 {
		paid := valid[:0]
		for _, f := range valid {
			if f.Mode != "free" {
				paid = append(paid, f)
			}
		}
		valid = paid
	}
	if len(valid) == 0 {
		return fitNormal(all)
	}
	// 同一窗口里 3p / 2p-input / 2p-cache 可能混着出现（缓存字段时有时无）。
	// 先按主导模式分组，避免逐档中位数把不同模式的系数混在一起：比如 2p
	// 只有输出价，和 3p 的输入/输出一起取中位数会得到不存在的组合。
	if mode := dominantMode(valid); mode != "" {
		same := valid[:0]
		for _, f := range valid {
			if f.Mode == mode {
				same = append(same, f)
			}
		}
		if len(same) >= 2 {
			valid = same
		}
	}
	// 只有一个小时点谈不上「峰谷」；用窗口聚合拟合更稳，也避免把单小时噪声
	// 当成基础价。
	if len(valid) == 1 {
		return fitNormal(all)
	}
	sort.SliceStable(valid, func(i, j int) bool { return fitScore(valid[i]) < fitScore(valid[j]) })
	// 去掉首尾各 5% 的极端小时，避免一次异常 credit 把「高峰簇」拉歪。
	if trim := len(valid) / 20; trim > 0 && len(valid)-2*trim >= 4 {
		valid = valid[trim : len(valid)-trim]
	}
	medianScore := fitScore(valid[len(valid)/2])
	if medianScore <= 0 || fitScore(valid[len(valid)-1]) <= medianScore*1.15 {
		return medianFit(valid, all)
	}
	k := len(valid) / 4
	if k < 1 {
		k = 1
	}
	return medianFit(valid[len(valid)-k:], all)
}

// fitScore 用有效价给同模式的小时排序。不能用 Coef[0]/Coef[2]：2p 小时
// 只有输出价，数值天然是输入价的数倍，会把“模式不同”误判成“峰时价高”。
func fitScore(f fitResult) float64 { return f.Effective }

// dominantMode 按小时样本数选主导档位模式；平票时优先信息更多的 3p，其次
// 2p-input / 2p-cache / 2p。只用于峰谷簇分组，不改变最终退化逻辑。
func dominantMode(fits []fitResult) string {
	counts := make(map[string]int, 4)
	for _, f := range fits {
		w := int(f.N)
		if w <= 0 {
			w = 1
		}
		counts[f.Mode] += w
	}
	best, bestN := "", 0
	for _, mode := range []string{"3p", "2p-input", "2p-cache", "2p"} {
		if n := counts[mode]; n > bestN {
			best, bestN = mode, n
		}
	}
	return best
}

// medianFit 对一组拟合逐档取中位数；某档在不足一半的拟合里出现时视为不可识别。
func medianFit(fits []fitResult, all normal) fitResult {
	if len(fits) == 0 {
		return fitNormal(all)
	}
	var out fitResult
	out.N = all.n
	out.Valid = true
	need := (len(fits) + 1) / 2
	for i := 0; i < 3; i++ {
		vals := make([]float64, 0, len(fits))
		for _, f := range fits {
			if f.Has[i] {
				vals = append(vals, f.Coef[i])
			}
		}
		if len(vals) >= need && len(vals) > 0 {
			sort.Float64s(vals)
			out.Coef[i] = vals[len(vals)/2]
			out.Has[i] = true
		}
	}
	if !out.Has[0] && !out.Has[1] && !out.Has[2] {
		return fitNormal(all)
	}
	allFree := true
	for _, f := range fits {
		if f.Mode != "free" {
			allFree = false
			break
		}
	}
	mode := "2p"
	if allFree {
		mode = "free"
	} else if out.Has[0] && out.Has[1] && out.Has[2] {
		mode = "3p"
	}
	out.Mode = mode
	out.Confidence = medianConfidence(fits)
	out.R2 = medianR2(fits)
	if eff, ok := all.effective(); ok {
		out.Effective = eff
	}
	if len(fits) < 2 {
		out.Confidence = lowerConfidence(out.Confidence)
	}
	return out
}

func medianConfidence(fits []fitResult) string {
	rank := map[string]int{"low": 0, "mid": 1, "high": 2}
	vals := make([]int, 0, len(fits))
	for _, f := range fits {
		vals = append(vals, rank[f.Confidence])
	}
	sort.Ints(vals)
	switch vals[len(vals)/2] {
	case 2:
		return "high"
	case 1:
		return "mid"
	default:
		return "low"
	}
}

func medianR2(fits []fitResult) float64 {
	vals := make([]float64, 0, len(fits))
	for _, f := range fits {
		vals = append(vals, f.R2)
	}
	sort.Float64s(vals)
	return round(vals[len(vals)/2], 3)
}

func clampNonNeg(v float64) float64 {
	if !finite(v) || v < 0 {
		return 0
	}
	return v
}

func round(v float64, digits int) float64 {
	if !finite(v) {
		return 0
	}
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

// detectChange 在日基础价上做保守变点检测。
//
// 只使用有输出价、样本 >=10 的日点；3 点中位数平滑后，偏离基线 >=5% 且
// 连续 2 个点才记一次，随后把基线更新到新台阶。返回最近一次。
func detectChange(points []Point, threshold float64) *LastChange {
	type pt struct {
		at time.Time
		v  float64
	}
	series := make([]pt, 0, len(points))
	for _, p := range points {
		if p.Scope != "day" || p.Output == nil || p.Samples < 10 {
			continue
		}
		if p.Mode != "3p" && !strings.HasPrefix(p.Mode, "2p") {
			continue
		}
		t, err := time.ParseInLocation(dayLayout, p.T, time.Local)
		if err != nil {
			continue
		}
		series = append(series, pt{at: t, v: *p.Output})
	}
	if len(series) < 3 {
		return nil
	}
	smooth := make([]float64, len(series))
	for i := range series {
		vals := []float64{series[i].v}
		if i > 0 {
			vals = append(vals, series[i-1].v)
		}
		if i+1 < len(series) {
			vals = append(vals, series[i+1].v)
		}
		sort.Float64s(vals)
		smooth[i] = vals[len(vals)/2]
	}
	baseline := smooth[0]
	devStart := -1
	var last *LastChange
	for i := 1; i < len(smooth); i++ {
		base := math.Abs(baseline)
		if base < 1e-9 {
			base = 1e-9
		}
		if math.Abs(smooth[i]-baseline)/base >= threshold {
			if devStart < 0 {
				devStart = i
			}
			if i-devStart+1 >= 2 {
				from := baseline
				to := smooth[i]
				pct := 0.0
				if math.Abs(from) > 1e-9 {
					pct = (to - from) / math.Abs(from) * 100
				} else if to != 0 {
					pct = 100
				}
				f := from
				t := to
				last = &LastChange{
					At:     series[devStart].at,
					Pct:    round(pct, 1),
					Metric: "output",
					From:   &f,
					To:     &t,
				}
				nb := []float64{smooth[i]}
				if i+1 < len(smooth) {
					nb = append(nb, smooth[i+1])
				}
				if i+2 < len(smooth) {
					nb = append(nb, smooth[i+2])
				}
				sort.Float64s(nb)
				baseline = nb[len(nb)/2]
				devStart = -1
			}
		} else {
			devStart = -1
		}
	}
	return last
}
