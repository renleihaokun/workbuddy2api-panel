package creditprice

import (
	"math"
	"testing"
	"time"
)

func lcg(seed *uint64) float64 {
	*seed = *seed*6364136223846793005 + 1442695040888963407
	return float64(*seed>>11) / float64(uint64(1)<<53)
}

func addTriple(n *normal, count int, want3 bool) {
	seed := uint64(42)
	for i := 0; i < count; i++ {
		miss := 0.1 + 1.0*lcg(&seed)
		hit := 0.0
		if want3 {
			hit = 2.0 * lcg(&seed)
		}
		out := 0.01 + 0.2*lcg(&seed)
		y := 100*miss + 10*hit + 400*out
		y = math.Round(y*100) / 100
		n.add([3]float64{miss, hit, out}, y)
	}
}

func TestFitRecoversThreeComponentPrice(t *testing.T) {
	var n normal
	addTriple(&n, 500, true)
	f := fitNormal(n)
	if !f.Valid || f.Mode != "3p" {
		t.Fatalf("fit=%+v, want 3p", f)
	}
	if !f.Has[0] || !f.Has[1] || !f.Has[2] {
		t.Fatalf("has=%v, want all", f.Has)
	}
	want := [3]float64{100, 10, 400}
	for i := range want {
		if math.Abs(f.Coef[i]-want[i])/want[i] > 0.05 {
			t.Fatalf("coef[%d]=%.4f, want %.1f (fit=%+v)", i, f.Coef[i], want[i], f)
		}
	}
	if f.R2 < 0.99 {
		t.Fatalf("r2=%.4f, want >=0.99", f.R2)
	}
	if f.Confidence != "high" {
		t.Fatalf("confidence=%s, want high", f.Confidence)
	}
}

func TestFitNoCacheFallsBack(t *testing.T) {
	var n normal
	addTriple(&n, 200, false)
	f := fitNormal(n)
	if !f.Valid || f.Mode != "2p-input" {
		t.Fatalf("fit=%+v, want 2p-input", f)
	}
	if !f.Has[0] || f.Has[1] || !f.Has[2] {
		t.Fatalf("has=%v, want input+output only", f.Has)
	}
	if math.Abs(f.Coef[0]-100)/100 > 0.05 || math.Abs(f.Coef[2]-400)/400 > 0.05 {
		t.Fatalf("coef=%v, want ~[100, -, 400]", f.Coef)
	}
}

func TestFitFreeModel(t *testing.T) {
	var n normal
	seed := uint64(7)
	for i := 0; i < 40; i++ {
		n.add([3]float64{0.1 + lcg(&seed), 0.2 * lcg(&seed), 0.01 + 0.1*lcg(&seed)}, 0)
	}
	f := fitNormal(n)
	if !f.Valid || f.Mode != "free" {
		t.Fatalf("fit=%+v, want free", f)
	}
	if f.Effective != 0 {
		t.Fatalf("effective=%.4f, want 0", f.Effective)
	}
}

func TestFitSparseModel(t *testing.T) {
	var n normal
	n.add([3]float64{0.1, 0.2, 0.01}, 1.2)
	n.add([3]float64{0.2, 0.1, 0.02}, 2.1)
	n.add([3]float64{0.3, 0.0, 0.03}, 2.9)
	f := fitNormal(n)
	if !f.Valid {
		t.Fatalf("fit invalid: %+v", f)
	}
	if f.Mode == "3p" {
		t.Fatalf("3 条样本不该声称三档: %+v", f)
	}
	for _, v := range f.Coef {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("coef has NaN/Inf: %+v", f)
		}
	}
	if f.Effective <= 0 || math.IsNaN(f.Effective) {
		t.Fatalf("effective=%v", f.Effective)
	}
}

func TestPickBaseUsesPeakCluster(t *testing.T) {
	var all normal
	all.n = 800
	all.sy = 1000
	all.sx = [3]float64{1, 1, 0.1}
	low := fitResult{Coef: [3]float64{50, 5, 200}, Has: [3]bool{true, true, true}, Mode: "3p", Confidence: "high", Valid: true, Effective: 1}
	high := fitResult{Coef: [3]float64{100, 10, 400}, Has: [3]bool{true, true, true}, Mode: "3p", Confidence: "high", Valid: true, Effective: 3}
	fits := []fitResult{low, low, low, low, high, high, high, high}
	f := pickBase(fits, all)
	if f.Coef[0] < 99 || f.Coef[2] < 399 {
		t.Fatalf("pickBase=%+v, want peak values", f)
	}
}

func TestPickBaseComparesAcrossModesByEffective(t *testing.T) {
	all := normal{n: 800, sy: 100, sx: [3]float64{1, 0, 0.1}}
	// 2p 小时只有输出价，数值天然偏高；旧实现按 Coef[2] 排序会把它误当峰时。
	low2p := fitResult{Coef: [3]float64{0, 0, 400}, Has: [3]bool{false, false, true},
		Mode: "2p", Confidence: "mid", Valid: true, Effective: 0.5}
	high3p := fitResult{Coef: [3]float64{100, 10, 100}, Has: [3]bool{true, true, true},
		Mode: "3p", Confidence: "high", Valid: true, Effective: 3}
	fits := []fitResult{low2p, low2p, low2p, low2p, low2p, low2p, high3p, high3p}
	f := pickBase(fits, all)
	if f.Coef[0] < 99 || f.Coef[2] > 150 {
		t.Fatalf("pickBase=%+v, want high-effective 3p cluster", f)
	}
}

func TestMedianFitKeepsMinorityComponent(t *testing.T) {
	base := fitResult{Coef: [3]float64{100, 0, 400}, Has: [3]bool{true, false, true},
		Mode: "2p-input", Confidence: "mid", Valid: true, Effective: 1}
	full := fitResult{Coef: [3]float64{100, 10, 400}, Has: [3]bool{true, true, true},
		Mode: "3p", Confidence: "high", Valid: true, Effective: 1}
	fits := []fitResult{base, base, base, base, base, base, full, full}
	f := medianFit(fits, normal{})
	if !f.Has[0] || !f.Has[1] || !f.Has[2] {
		t.Fatalf("medianFit=%+v, want cache component from minority 3p fits", f)
	}
	if math.Abs(f.Coef[1]-10) > 0.01 {
		t.Fatalf("cache coef=%.3f, want 10", f.Coef[1])
	}
}

func TestMedianFitDropsSparseComponent(t *testing.T) {
	base := fitResult{Coef: [3]float64{100, 0, 400}, Has: [3]bool{true, false, true},
		Mode: "2p-input", Confidence: "mid", Valid: true, Effective: 1}
	full := fitResult{Coef: [3]float64{100, 10, 400}, Has: [3]bool{true, true, true},
		Mode: "3p", Confidence: "high", Valid: true, Effective: 1}
	fits := make([]fitResult, 72)
	for i := range fits {
		fits[i] = base
	}
	fits[70], fits[71] = full, full // 2/72 < 10%，不应显示缓存档
	f := medianFit(fits, normal{})
	if f.Has[1] {
		t.Fatalf("medianFit=%+v, 2/72 的缓存档应按 10%% 门槛丢弃", f)
	}
	if !f.Has[0] || !f.Has[2] {
		t.Fatalf("medianFit=%+v, 输入/输出档不应被丢", f)
	}
}

func TestDetectChange(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)
	vals := []float64{100, 100, 100, 100, 200, 200, 200}
	pts := make([]Point, 0, len(vals))
	for i, v := range vals {
		vv := v
		pts = append(pts, Point{
			T:          base.AddDate(0, 0, i).Format(dayLayout),
			Scope:      "day",
			Output:     &vv,
			Samples:    100,
			Mode:       "3p",
			Confidence: "high",
		})
	}
	ch := detectChange(pts, 0.05)
	if ch == nil {
		t.Fatal("change not detected")
	}
	if ch.Pct < 99 || ch.Pct > 101 {
		t.Fatalf("pct=%.1f, want ~100", ch.Pct)
	}
	if got := ch.At.Format(dayLayout); got != "2026-11-05" {
		t.Fatalf("at=%s, want 2026-11-05", got)
	}
}

func TestChangePct(t *testing.T) {
	if got := changePct(ptr(110), ptr(100)); got == nil || *got != 10 {
		t.Fatalf("110 vs 100 = %v, want 10", got)
	}
	if got := changePct(ptr(0), ptr(100)); got == nil || *got != -100 {
		t.Fatalf("0 vs 100 = %v, want -100", got)
	}
	if got := changePct(nil, ptr(100)); got != nil {
		t.Fatalf("nil cur = %v, want nil", got)
	}
}
