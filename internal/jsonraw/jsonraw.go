// Package jsonraw 提供基于 Go 标准库的零拷贝顶层 JSON 对象/数组切分与单次分配重装，
// 用于在聊天转发热路径上避免对 20–64 MiB 多模态请求体（内联 base64 图片、巨型工具输出）
// 反复执行 map[string]any 全量反序列化与 bytes.Buffer 翻倍扩容。
//
// 安全约束：
//   - SplitObject / SplitArray 先通过 encoding/json.Valid 严格按 RFC 8259 校验输入；
//   - 切分返回的 json.RawMessage 直接引用原 []byte 子切片（零拷贝），调用方不得就地修改
//     原始切片字节；MarshalObject / MarshalArray 始终产出独立的新 []byte，不反过来钉住原输入。
package jsonraw

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
	"unicode/utf8"
)

var (
	errInvalidJSON = errors.New("jsonraw: invalid JSON")
	errNotObject   = errors.New("jsonraw: JSON value is not an object")
	errNotArray    = errors.New("jsonraw: JSON value is not an array")
)

// SplitObject 校验并按零拷贝方式切分顶层 JSON 对象。
// 重复键遵循 encoding/json 语义（后者覆盖前者）。
func SplitObject(src []byte) (map[string]json.RawMessage, error) {
	if !json.Valid(src) {
		return nil, errInvalidJSON
	}
	return SplitObjectTrusted(src)
}

// SplitObjectTrusted 对已经过 json.Valid 校验的 JSON 对象字节做零拷贝顶层切分。
func SplitObjectTrusted(src []byte) (map[string]json.RawMessage, error) {
	pos := skipWS(src, 0)
	if pos >= len(src) || src[pos] != '{' {
		return nil, errNotObject
	}
	pos = skipWS(src, pos+1)
	out := make(map[string]json.RawMessage, 16)
	if pos < len(src) && src[pos] == '}' {
		if skipWS(src, pos+1) != len(src) {
			return nil, errInvalidJSON
		}
		return out, nil
	}
	for pos < len(src) {
		if src[pos] != '"' {
			return nil, errInvalidJSON
		}
		keyEnd, err := skipString(src, pos)
		if err != nil {
			return nil, err
		}
		key, err := decodeKey(src[pos:keyEnd])
		if err != nil {
			return nil, err
		}
		pos = skipWS(src, keyEnd)
		if pos >= len(src) || src[pos] != ':' {
			return nil, errInvalidJSON
		}
		valStart := skipWS(src, pos+1)
		valEnd, err := skipValue(src, valStart)
		if err != nil {
			return nil, err
		}
		out[key] = json.RawMessage(src[valStart:valEnd])
		pos = skipWS(src, valEnd)
		if pos >= len(src) {
			return nil, errInvalidJSON
		}
		if src[pos] == ',' {
			pos = skipWS(src, pos+1)
			continue
		}
		if src[pos] == '}' {
			if skipWS(src, pos+1) != len(src) {
				return nil, errInvalidJSON
			}
			return out, nil
		}
		return nil, errInvalidJSON
	}
	return nil, errInvalidJSON
}

// SplitArray 校验并按零拷贝方式切分顶层 JSON 数组。
func SplitArray(src []byte) ([]json.RawMessage, error) {
	if !json.Valid(src) {
		return nil, errInvalidJSON
	}
	return SplitArrayTrusted(src)
}

// SplitArrayTrusted 对已经过 json.Valid 校验的 JSON 数组字节做零拷贝顶层切分。
func SplitArrayTrusted(src []byte) ([]json.RawMessage, error) {
	pos := skipWS(src, 0)
	if pos >= len(src) || src[pos] != '[' {
		return nil, errNotArray
	}
	pos = skipWS(src, pos+1)
	if pos < len(src) && src[pos] == ']' {
		if skipWS(src, pos+1) != len(src) {
			return nil, errInvalidJSON
		}
		return []json.RawMessage{}, nil
	}
	out := make([]json.RawMessage, 0, 16)
	for pos < len(src) {
		valStart := skipWS(src, pos)
		valEnd, err := skipValue(src, valStart)
		if err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(src[valStart:valEnd]))
		pos = skipWS(src, valEnd)
		if pos >= len(src) {
			return nil, errInvalidJSON
		}
		if src[pos] == ',' {
			pos = skipWS(src, pos+1)
			continue
		}
		if src[pos] == ']' {
			if skipWS(src, pos+1) != len(src) {
				return nil, errInvalidJSON
			}
			return out, nil
		}
		return nil, errInvalidJSON
	}
	return nil, errInvalidJSON
}

// CloneObject 对顶层键映射做浅拷贝（值切片零拷贝），用于在不污染原映射的前提下
// 增删改少量顶层字段。
func CloneObject(obj map[string]json.RawMessage) map[string]json.RawMessage {
	if obj == nil {
		return nil
	}
	cp := make(map[string]json.RawMessage, len(obj)+4)
	for k, v := range obj {
		cp[k] = v
	}
	return cp
}

// MarshalObject 将键按字典序重装为紧凑 JSON 对象（单次精确预分配，不转义 < > &）。
// 要求所有 value 均为合法 JSON 片段（如来自 SplitObject 或 json.Marshal）。
func MarshalObject(obj map[string]json.RawMessage) ([]byte, error) {
	return MarshalObjectWithArray(obj, "", nil)
}

// MarshalObjectWithArray 与 MarshalObject 相同，但当 arrayKey 非空时将 arrayKey 对应的
// 值直接按 elems 展开写出为 JSON 数组（单次精确预分配，避免先单独构造巨型数组 []byte）。
// 若 arrayKey 原本不在 obj 中，也会将其按字典序并入输出；elems 为 nil 时写为空数组 []。
func MarshalObjectWithArray(obj map[string]json.RawMessage, arrayKey string, elems []json.RawMessage) ([]byte, error) {
	extra := 0
	if arrayKey != "" {
		if _, ok := obj[arrayKey]; !ok {
			extra = 1
		}
	}
	if len(obj)+extra == 0 {
		return []byte("{}"), nil
	}
	keys := make([]string, 0, len(obj)+extra)
	for k := range obj {
		keys = append(keys, k)
	}
	if extra == 1 {
		keys = append(keys, arrayKey)
	}
	sort.Strings(keys)

	encodedKeys := make([][]byte, len(keys))
	vals := make([][]byte, len(keys))
	var arrVals [][]byte
	if arrayKey != "" {
		arrVals = make([][]byte, len(elems))
	}

	total := 2 // '{' + '}'
	for i, k := range keys {
		ek, err := encodeKey(k)
		if err != nil {
			return nil, err
		}
		encodedKeys[i] = ek
		total += len(ek) + 1 // key + ':'
		if i > 0 {
			total++ // ','
		}
		if arrayKey != "" && k == arrayKey {
			total += 2 // '[' + ']'
			for j, e := range elems {
				v := trimWS(e)
				if len(v) == 0 {
					v = []byte("null")
				}
				arrVals[j] = v
				total += len(v)
				if j > 0 {
					total++ // ','
				}
			}
			continue
		}
		v := trimWS(obj[k])
		if len(v) == 0 {
			v = []byte("null")
		}
		vals[i] = v
		total += len(v)
	}

	out := make([]byte, 0, total)
	out = append(out, '{')
	for i, k := range keys {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, encodedKeys[i]...)
		out = append(out, ':')
		if arrayKey != "" && k == arrayKey {
			out = append(out, '[')
			for j, v := range arrVals {
				if j > 0 {
					out = append(out, ',')
				}
				out = append(out, v...)
			}
			out = append(out, ']')
			continue
		}
		out = append(out, vals[i]...)
	}
	out = append(out, '}')
	return out, nil
}

// MarshalArray 将合法 JSON 片段切片重装为 JSON 数组（单次精确预分配）。
func MarshalArray(elems []json.RawMessage) []byte {
	if len(elems) == 0 {
		return []byte("[]")
	}
	vals := make([][]byte, len(elems))
	total := 2 // '[' + ']'
	for i, e := range elems {
		v := trimWS(e)
		if len(v) == 0 {
			v = []byte("null")
		}
		vals[i] = v
		total += len(v)
		if i > 0 {
			total++ // ','
		}
	}
	out := make([]byte, 0, total)
	out = append(out, '[')
	for i, v := range vals {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, v...)
	}
	out = append(out, ']')
	return out
}

// MarshalNoHTMLEscape 将任意 Go 值序列化为紧凑 JSON 且不把 < > & 转义为 \u003c 等。
func MarshalNoHTMLEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// FirstByte 返回跳过前导空白后的第一个字节；全空白/空切片返回 0。
func FirstByte(raw json.RawMessage) byte {
	pos := skipWS(raw, 0)
	if pos >= len(raw) {
		return 0
	}
	return raw[pos]
}

// IsNull 报告片段是否为空白（RFC 8259 ASCII 空白）或 JSON null。
func IsNull(raw json.RawMessage) bool {
	b := trimWS(raw)
	return len(b) == 0 || bytes.Equal(b, []byte("null"))
}

// UnmarshalString 快速解码 JSON 字符串（无转义且合法 UTF-8 时零反射直接拷贝）。
// 非字符串 JSON 值（null/数字/对象/数组/非法字符串）返回 ("", false)。
func UnmarshalString(raw json.RawMessage) (string, bool) {
	b := trimWS(raw)
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return "", false
	}
	inner := b[1 : len(b)-1]
	hasHigh := false
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '\\' || c == '"' || c < 0x20 {
			var s string
			if err := json.Unmarshal(b, &s); err != nil {
				return "", false
			}
			return s, true
		}
		if c >= 0x80 {
			hasHigh = true
		}
	}
	if hasHigh && !utf8.Valid(inner) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return "", false
		}
		return s, true
	}
	return string(inner), true
}

// UnmarshalBool 解码 JSON 布尔字面量（true / false）。
func UnmarshalBool(raw json.RawMessage) (bool, bool) {
	b := trimWS(raw)
	if bytes.Equal(b, []byte("true")) {
		return true, true
	}
	if bytes.Equal(b, []byte("false")) {
		return false, true
	}
	return false, false
}

// MarshalString 将字符串编码为不转义 HTML 字符的 JSON 字符串字节。
func MarshalString(s string) ([]byte, error) {
	return encodeKey(s)
}

func isJSONWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// trimWS 仅剥离 RFC 8259 允许的 4 种 ASCII 空白（与 skipWS/FirstByte 口径严格一致）。
func trimWS(src []byte) []byte {
	start := 0
	for start < len(src) && isJSONWS(src[start]) {
		start++
	}
	end := len(src)
	for end > start && isJSONWS(src[end-1]) {
		end--
	}
	return src[start:end]
}

func skipWS(src []byte, pos int) int {
	for pos < len(src) && isJSONWS(src[pos]) {
		pos++
	}
	return pos
}

// skipString 从开引号 pos 出发定位闭合引号后的位置。
// 利用 bytes.IndexByte 加速跳过大段 base64 文本，并用前置连续反斜杠奇偶性判断引号是否被转义。
func skipString(src []byte, pos int) (int, error) {
	if pos >= len(src) || src[pos] != '"' {
		return 0, errInvalidJSON
	}
	start := pos + 1
	i := start
	for i < len(src) {
		q := bytes.IndexByte(src[i:], '"')
		if q < 0 {
			return 0, errInvalidJSON
		}
		p := i + q
		bs := 0
		for j := p - 1; j >= start && src[j] == '\\'; j-- {
			bs++
		}
		if bs%2 == 0 {
			return p + 1, nil
		}
		i = p + 1
	}
	return 0, errInvalidJSON
}

func skipValue(src []byte, pos int) (int, error) {
	if pos >= len(src) {
		return 0, errInvalidJSON
	}
	switch src[pos] {
	case '"':
		return skipString(src, pos)
	case '{', '[':
		depth := 1
		pos++
		for pos < len(src) {
			switch src[pos] {
			case '"':
				var err error
				pos, err = skipString(src, pos)
				if err != nil {
					return 0, err
				}
			case '{', '[':
				depth++
				pos++
			case '}', ']':
				depth--
				pos++
				if depth == 0 {
					return pos, nil
				}
			default:
				pos++
			}
		}
		return 0, errInvalidJSON
	default:
		// number / true / false / null
		end := pos
		for end < len(src) {
			switch src[end] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				if end == pos {
					return 0, errInvalidJSON
				}
				return end, nil
			default:
				end++
			}
		}
		if end == pos {
			return 0, errInvalidJSON
		}
		return end, nil
	}
}

func decodeKey(raw []byte) (string, error) {
	inner := raw[1 : len(raw)-1]
	hasHigh := false
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '\\' || c < 0x20 {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return "", err
			}
			return s, nil
		}
		if c >= 0x80 {
			hasHigh = true
		}
	}
	if hasHigh && !utf8.Valid(inner) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		return s, nil
	}
	return string(inner), nil
}

func encodeKey(k string) ([]byte, error) {
	simple := true
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c < 0x20 || c == '"' || c == '\\' || c >= 0x7f {
			simple = false
			break
		}
	}
	if simple {
		out := make([]byte, len(k)+2)
		out[0] = '"'
		copy(out[1:], k)
		out[len(out)-1] = '"'
		return out, nil
	}
	return MarshalNoHTMLEscape(k)
}
