// errors.go 统一网关返回给客户端的错误契约。
//
// 上游分类（upstream.ErrKind）决定账号处置；这里只负责把最终结果渲染成
// OpenAI / Anthropic / DeepSeek 三种协议的错误体。所有主 Handler 错误都走
// 这一层，避免同一状态码在不同端点出现不同的 type/code 组合。
package server

import (
	"net/http"
	"strconv"
	"time"
)

// requestIDKey 保存 ServeHTTP 为每个请求生成的关联 ID。
// 它独立于请求日志 trace：鉴权失败、/v1/models 等未进入 trace 的请求也要有
// X-Request-Id；Anthropic 错误体还需要把它写进顶层 request_id。
type requestIDKey struct{}

func requestIDFrom(r *http.Request) string {
	if r == nil {
		return ""
	}
	id, _ := r.Context().Value(requestIDKey{}).(string)
	return id
}

type apiProtocol int

const (
	protocolOpenAI apiProtocol = iota
	protocolAnthropic
	protocolDeepSeek
)

// writeClientError 是三种协议错误体的唯一出口。
//
// code 是网关稳定错误码；param 是可选请求参数名；hint 是给客户端的排障提示；
// retryAfter 只写标准 Retry-After 响应头，不把未知等待时间编进 body。
func writeClientError(w http.ResponseWriter, r *http.Request, protocol apiProtocol, status int, code, param, msg, hint string, retryAfter time.Duration) {
	if retryAfter > 0 {
		sec := int((retryAfter + time.Second - 1) / time.Second)
		if sec < 1 {
			sec = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(sec))
	}
	switch protocol {
	case protocolAnthropic:
		errObj := map[string]any{
			"type":    anthropicErrorType(status),
			"message": msg,
		}
		details := map[string]any{}
		if code != "" {
			details["error_code"] = code
		}
		if param != "" {
			details["param"] = param
		}
		if hint != "" {
			// 保持既有行为：Anthropic 客户端主要读 message；同时把机器可读
			// error_code/param 放到 details，避免把网关 code 塞进 type 词表。
			errObj["message"] = msg + " (" + hint + ")"
			details["gateway_hint"] = hint
		}
		if len(details) > 0 {
			errObj["details"] = details
		}
		body := map[string]any{
			"type":  "error",
			"error": errObj,
		}
		if id := requestIDFrom(r); id != "" {
			body["request_id"] = id
		}
		writeJSON(w, status, body)
	case protocolDeepSeek:
		errObj := map[string]any{
			"message":      msg,
			"type":         openAIErrorType(status),
			"param":        nil,
			"code":         openAIErrorType(status),
			"gateway_code": code,
		}
		if param != "" {
			errObj["param"] = param
		}
		if hint != "" {
			errObj["gateway_hint"] = hint
		}
		writeJSON(w, status, map[string]any{"error": errObj})
	default:
		errObj := map[string]any{
			"message": msg,
			"type":    openAIErrorType(status),
			"param":   nil,
			"code":    code,
		}
		if param != "" {
			errObj["param"] = param
		}
		if hint != "" {
			errObj["gateway_hint"] = hint
		}
		writeJSON(w, status, map[string]any{"error": errObj})
	}
}

func openAIErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusConflict:
		return "conflict_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		if status >= 500 {
			return "server_error"
		}
		return "api_error"
	}
}

func anthropicErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusConflict:
		return "conflict_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	case 529:
		return "overloaded_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "api_error"
	}
}

func writeOpenAIError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeClientError(w, r, protocolOpenAI, status, code, "", msg, "", 0)
}

func writeOpenAIErrorParam(w http.ResponseWriter, r *http.Request, status int, code, param, msg string) {
	writeClientError(w, r, protocolOpenAI, status, code, param, msg, "", 0)
}

func writeOpenAIErrorHint(w http.ResponseWriter, r *http.Request, status int, code, msg, hint string) {
	writeClientError(w, r, protocolOpenAI, status, code, "", msg, hint, 0)
}

func writeOpenAIErrorHintRetry(w http.ResponseWriter, r *http.Request, status int, code, msg, hint string, retryAfter time.Duration) {
	writeClientError(w, r, protocolOpenAI, status, code, "", msg, hint, retryAfter)
}

func writeDeepSeekError(w http.ResponseWriter, r *http.Request, status int, code, param, msg, hint string, retryAfter time.Duration) {
	writeClientError(w, r, protocolDeepSeek, status, code, param, msg, hint, retryAfter)
}

func writeAnthropicError(w http.ResponseWriter, r *http.Request, status int, code, param, msg, hint string) {
	writeClientError(w, r, protocolAnthropic, status, code, param, msg, hint, 0)
}
