// search_http.go 直连搜索协议：/v1/search（上游原文）与
// /v1/tools/search（DeepSeek Search API 兼容形状）。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

type directSearchRequest struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results,omitempty"`
	Realm      string `json:"realm,omitempty"`
	Model      string `json:"model,omitempty"`
}

type deepSeekSearchRequest struct {
	Query       string  `json:"query"`
	Count       *int    `json:"count,omitempty"`
	OriQuestion *string `json:"ori_question,omitempty"`
	// Localization / OriQuestion 是 DeepSeek wire 兼容字段；WorkBuddy 原生搜索
	// 目前只接收 query/type/max_results。非空值必须明确拒绝，不能接受后静默忽略。
	Localization string `json:"localization,omitempty"`
	NeedContent  bool   `json:"need_content,omitempty"`
	Realm        string `json:"realm,omitempty"`
	Model        string `json:"model,omitempty"`
}

type deepSeekSearchResponse struct {
	Results []deepSeekSearchResult `json:"results"`
}

type deepSeekSearchResult struct {
	RerankScore float64 `json:"rerank_score"`
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Snippet     string  `json:"snippet"`
	Summary     string  `json:"summary"`
	Content     string  `json:"content"`
	SiteName    *string `json:"site_name"`
	SiteIcon    *string `json:"site_icon"`
	Date        *string `json:"date"`
	Authority   int     `json:"authority"`
}

// 卡片链接落点可在测试中替换；真实入口只对 DeepSeek 形状做改写。
var deepSeekCardSearchBase = "https://cn.bing.com/search?q="

func readSearchBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, searchBodyLimit))
}

func normalizeSearchQuery(raw string, maxRunes int) (string, error) {
	return normalizeSearchQueryMin(raw, upstream.SearchMinQueryLen, maxRunes)
}

func normalizeSearchQueryMin(raw string, minRunes, maxRunes int) (string, error) {
	q := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(q)
	if n < minRunes {
		return "", fmt.Errorf("query must be at least %d characters", minRunes)
	}
	if maxRunes > 0 && n > maxRunes {
		return "", fmt.Errorf("query must be at most %d characters", maxRunes)
	}
	return q, nil
}

func writeSearchOpenAIError(w http.ResponseWriter, r *http.Request, fail *searchFailure) {
	if fail == nil {
		return
	}
	writeClientError(w, r, protocolOpenAI, fail.status, fail.code, fail.param, fail.msg, fail.hint, fail.retryAfter)
}

// searchDirect 处理 POST /v1/search，成功时保持上游原文结构。
func (h *Handler) searchDirect(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	usageMeta := searchResultMeta{Realm: "cn"}
	ok := false
	defer func() { h.recordSearchUsage(r, started, usageMeta, ok) }()

	raw, err := readSearchBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOpenAIError(w, r, http.StatusRequestEntityTooLarge, "request_too_large",
				fmt.Sprintf("request body exceeds the %d KiB limit", searchBodyLimit>>10))
			return
		}
		writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "body", "failed to read request body")
		return
	}
	var req directSearchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "body", "request body must be a JSON object")
		return
	}
	if req.MaxResults < 0 {
		writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "max_results", "max_results must be positive or omitted")
		return
	}
	realm, explicit, rerr := resolveSearchRealm(req.Realm, req.Model)
	if rerr != nil {
		writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "realm", rerr.Error())
		return
	}
	usageMeta.Realm = realm
	query, qerr := normalizeSearchQuery(req.Query, upstream.SearchMaxQueryRunes)
	if qerr != nil {
		writeOpenAIErrorParam(w, r, http.StatusBadRequest, "invalid_request", "query", qerr.Error())
		return
	}

	out, meta, fail := h.runSearch(r.Context(), searchOptions{
		Query:         query,
		MaxResults:    upstream.ClampSearchMaxResults(req.MaxResults),
		MinQueryLen:   upstream.SearchMinQueryLen,
		Realm:         realm,
		AllowFallback: !explicit,
	}, searchMetaFromRequest(r))
	if meta != nil {
		usageMeta = *meta
	}
	if fail != nil {
		usageMeta.Realm, usageMeta.UID = fail.realm, fail.uid
		writeSearchOpenAIError(w, r, fail)
		return
	}
	ok = true
	writeJSON(w, http.StatusOK, out)
}

// searchDeepSeek 处理 POST /v1/tools/search，输出 DeepSeek Search API 的必填形状。
func (h *Handler) searchDeepSeek(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	usageMeta := searchResultMeta{Realm: "cn"}
	ok := false
	defer func() { h.recordSearchUsage(r, started, usageMeta, ok) }()

	raw, err := readSearchBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeDeepSeekError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "body",
				fmt.Sprintf("request body exceeds the %d KiB limit", searchBodyLimit>>10), "", 0)
			return
		}
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "body", "failed to read request body", "", 0)
		return
	}
	var req deepSeekSearchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "body", "request body must be a JSON object", "", 0)
		return
	}
	if req.NeedContent {
		writeDeepSeekError(w, r, http.StatusBadRequest, "unsupported_parameter", "need_content",
			"need_content=true is not supported; use the search summary/snippet fields", "", 0)
		return
	}
	realm, explicit, rerr := resolveSearchRealm(req.Realm, req.Model)
	if rerr != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "realm", rerr.Error(), "", 0)
		return
	}
	usageMeta.Realm = realm
	query, qerr := normalizeSearchQueryMin(req.Query, 1, upstream.SearchMaxQueryRunes)
	if qerr != nil {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "query", qerr.Error(), "", 0)
		return
	}
	if req.OriQuestion != nil {
		ori := strings.TrimSpace(*req.OriQuestion)
		if ori == "" {
			writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "ori_question",
				"ori_question must not be empty when provided", "", 0)
			return
		}
		if utf8.RuneCountInString(ori) > upstream.SearchMaxQueryRunes {
			writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "ori_question",
				fmt.Sprintf("ori_question must be at most %d characters", upstream.SearchMaxQueryRunes), "", 0)
			return
		}
		writeDeepSeekError(w, r, http.StatusBadRequest, "unsupported_parameter", "ori_question",
			"ori_question is not supported by the upstream search API; use query for the effective search term", "", 0)
		return
	}
	if req.Localization != "" {
		writeDeepSeekError(w, r, http.StatusBadRequest, "unsupported_parameter", "localization",
			"localization is not supported by the upstream search API; use query for the effective search term", "", 0)
		return
	}
	count := 10
	if req.Count != nil {
		count = *req.Count
	}
	if count < 1 || count > 50 {
		writeDeepSeekError(w, r, http.StatusBadRequest, "invalid_request", "count", "count must be between 1 and 50", "", 0)
		return
	}
	out, meta, fail := h.runSearch(r.Context(), searchOptions{
		Query:         query,
		MaxResults:    count,
		MinQueryLen:   1,
		Realm:         realm,
		AllowFallback: !explicit,
	}, searchMetaFromRequest(r))
	if meta != nil {
		usageMeta = *meta
	}
	if fail != nil {
		usageMeta.Realm, usageMeta.UID = fail.realm, fail.uid
		writeDeepSeekError(w, r, fail.status, fail.code, fail.param, fail.msg, fail.hint, fail.retryAfter)
		return
	}
	ok = true
	writeJSON(w, http.StatusOK, buildDeepSeekSearchResponse(query, out))
}

func buildDeepSeekSearchResponse(query string, out *upstream.SearchOutcome) deepSeekSearchResponse {
	rows := make([]deepSeekSearchResult, 0, len(out.Results))
	for i, r := range out.Results {
		title := strings.TrimSpace(r.Title)
		rawURL := strings.TrimSpace(r.URL)
		resultURL := rawURL
		if resultURL == "" {
			term := strings.TrimSpace(query)
			if term == "" {
				term = title
			}
			if term == "" {
				continue
			}
			resultURL = deepSeekCardSearchBase + url.QueryEscape(term) + "#card-" + strconv.Itoa(i+1)
		}
		if title == "" {
			title = resultURL
		}
		siteName := optionalString(r.Site)
		siteIcon := optionalString(r.Favicon)
		rows = append(rows, deepSeekSearchResult{
			RerankScore: 0,
			Title:       title,
			URL:         resultURL,
			Snippet:     r.Snippet,
			Summary:     r.Snippet,
			Content:     "",
			SiteName:    siteName,
			SiteIcon:    siteIcon,
			Date:        nil,
			Authority:   -1,
		})
	}
	return deepSeekSearchResponse{Results: rows}
}

func optionalString(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}
