// creditprices.go 实测积分单价接口（「模型与价格」页）。
//
// 数据源是 internal/creditprice 账本（server 在 recordAttempt 里逐请求写入），
// 本文件只做窗口查询、上一窗口对比和当前倍率回填；不打上游、不改路由。
package panel

import (
	"net/http"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
)

// creditPrices 返回每个模型的实际积分单价、峰谷时段、曲线与调价记录。
//
// 参数与 /panel/api/usage 完全一致（from/to 或 hours），窗口语义也复用
// parseUsageWindow，保证两个卡片的「近 3 天」是同一段时间。
//
// 可选参数（模型价格页用）：
//   - model=cn:deepseek-v4.1-flash：只返回该模型（/ 写法同样解析）；
//   - series=none|auto|hour|day：曲线粒度。none 不出曲线，列表请求用它把
//     响应压小（调价与峰谷照算）；hour/day 强制粒度（前端在窗口 >30 天时
//     改请求 day，避免单模型 800 点上限截断）。
//   - profile=1：返回该模型的 7×24 时段表；必须同时带 model，不带时忽略。
func (p *Panel) creditPrices(w http.ResponseWriter, r *http.Request) {
	if p.cfg.CreditPrice == nil {
		writeErr(w, http.StatusNotImplemented, "credit price ledger not available")
		return
	}
	win := parseUsageWindow(r)
	from, to := win.Bounds()
	now := time.Now()
	if to.IsZero() {
		to = now
	}

	q := r.URL.Query()
	series := strings.TrimSpace(q.Get("series"))
	opts := creditprice.Options{IncludeSeries: series != "none"}
	switch series {
	case "hour", "day":
		opts.SeriesMode = series
	}
	if raw := strings.TrimSpace(q.Get("model")); raw != "" {
		realm, bare, explicit := modelid.Split(raw)
		if !explicit || realm == "" {
			realm = modelid.RealmCN
		}
		if bare == "" {
			// model=cn: 这种「指名了域却没给模型」的请求不该退化成「不过滤」，
			// 否则调用方以为只要一个模型，实际拿到整本账。
			writeErr(w, http.StatusBadRequest, "model 参数缺少模型名")
			return
		}
		opts.ModelRealm = realm
		opts.Model = bare
		// 单条曲线：放开模型数上限与点数上限，长窗口也能画完整。
		opts.SeriesMaxModels = 1
		opts.MaxSeriesPoints = 800
	}
	// 时段表只对单模型有意义：不带 model 时忽略 profile，否则一次响应要塞进
	// 每个模型 168 格（50 个模型约 1MB）。
	opts.IncludeProfile = q.Get("profile") == "1" && opts.Model != ""

	cur := p.cfg.CreditPrice.Snapshot(from, to, opts)

	// 上一个等长窗口：只算表内价格，不出曲线，也不做峰谷识别，成本很低。
	var prevFrom, prevTo time.Time
	if !from.IsZero() && to.After(from) {
		span := to.Sub(from)
		prevFrom = from.Add(-span)
		// Snapshot 的窗口是闭区间；上一窗到 from 前 1ns 结束，避免 from 那个
		// 整点/整日桶同时计入当期和上期，把「较上期」系统性地往 0 拉。
		prevTo = from.Add(-time.Nanosecond)
		prev := p.cfg.CreditPrice.Snapshot(prevFrom, prevTo, creditprice.Options{SkipAnalysis: true})
		cur.AttachPrevious(&prev)
		cur.PrevFrom = &prevFrom
		cur.PrevTo = &prevTo
	}

	// 当前倍率只作对照列；价格本身以实测为准，不参与任何计算。
	if p.cfg.Upstream != nil {
		for i := range cur.Models {
			m := &cur.Models[i]
			m.Rate = strings.TrimSpace(p.cfg.Upstream.ModelRate(m.Realm, m.Model))
		}
	}
	writeJSON(w, http.StatusOK, cur)
}
