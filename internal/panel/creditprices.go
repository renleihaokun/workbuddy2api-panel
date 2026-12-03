// creditprices.go 实测积分单价接口（用量页「实际积分价格」卡片）。
//
// 数据源是 internal/creditprice 账本（server 在 recordAttempt 里逐请求写入），
// 本文件只做窗口查询、上一窗口对比和当前倍率回填；不打上游、不改路由。
package panel

import (
	"net/http"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
)

// creditPrices 返回每个模型的实际积分单价、曲线与调价记录。
//
// 参数与 /panel/api/usage 完全一致（from/to 或 hours），窗口语义也复用
// parseUsageWindow，保证两个卡片的「近 3 天」是同一段时间。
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

	cur := p.cfg.CreditPrice.Snapshot(from, to, creditprice.Options{IncludeSeries: true})

	// 上一个等长窗口：只算表内价格，不出曲线，成本很低。
	var prevFrom, prevTo time.Time
	if !from.IsZero() && to.After(from) {
		span := to.Sub(from)
		prevFrom = from.Add(-span)
		// Snapshot 的窗口是闭区间；上一窗到 from 前 1ns 结束，避免 from 那个
		// 整点/整日桶同时计入当期和上期，把「较上期」系统性地往 0 拉。
		prevTo = from.Add(-time.Nanosecond)
		prev := p.cfg.CreditPrice.Snapshot(prevFrom, prevTo, creditprice.Options{IncludeSeries: false})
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
