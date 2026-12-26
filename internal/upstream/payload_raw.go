// payload_raw.go 基于 internal/jsonraw 的零拷贝出站请求体管线。
//
// 目标：在保持 PrepareBodyOptStats / InjectPromptCacheKey / ensureConsoleSystem
// 逐条协议语义完全等价的前提下，避免对 20–64 MiB 多模态请求体（内联 base64 图片、
// 大型工具表）反复执行 map[string]any 全量反序列化与 bytes.Buffer 翻倍扩容：
//   - 顶层对象与 messages 数组按零拷贝切片切分；
//   - user / tool 等未改动消息全程保持原 []byte 子切片，从不解码内联图片；
//   - tools 子树在不含 `\\_` 与 `\u` 时跳过 schema 递归反序列化；
//   - PrepareBodyOptStats + 身份清洗 + prompt_cache_key 注入 + ensureConsoleSystem
//     在单次精确预分配的 jsonraw.MarshalObjectWithArray 中一次性组装完成。
package upstream

import (
	"bytes"
	"encoding/json"
	"log"
	"strconv"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/jsonraw"
)

// rawMsg 表示 messages 数组中单条消息的惰性切分节点。
// dirty=false 时输出直接复用原 raw 子切片（零拷贝）。
type rawMsg struct {
	raw     json.RawMessage
	fields  map[string]json.RawMessage
	isObj   bool
	role    string
	hasRole bool
	dirty   bool
}

func parseRawMessages(msgs []json.RawMessage) []rawMsg {
	nodes := make([]rawMsg, len(msgs))
	for i, raw := range msgs {
		if jsonraw.FirstByte(raw) == '{' {
			if fields, err := jsonraw.SplitObjectTrusted(raw); err == nil {
				role, hasRole := jsonraw.UnmarshalString(fields["role"])
				nodes[i] = rawMsg{
					raw:     raw,
					fields:  fields,
					isObj:   true,
					role:    role,
					hasRole: hasRole,
				}
				continue
			}
		}
		nodes[i] = rawMsg{raw: raw}
	}
	return nodes
}

func finalizeRawMessages(nodes []rawMsg) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, len(nodes))
	for i := range nodes {
		if !nodes[i].dirty || !nodes[i].isObj {
			out[i] = nodes[i].raw
			continue
		}
		b, err := jsonraw.MarshalObject(nodes[i].fields)
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// prepareBodyRawOpts 控制单 pass 组装的额外出站动作（身份清洗、缓存键注入、global 兜底 system）。
type prepareBodyRawOpts struct {
	sanitize       bool
	efforts        map[string][]string
	defaultEfforts map[string]string
	injectCacheKey bool
	uid            string
	conversationID string
	ensureConsole  bool
}

// prepareBodyFromObject 在已按 jsonraw 切分的顶层对象（及可选的 messages 切片）上执行
// 完整出站改写并在末尾单次精确预分配序列化。不修改调用方传入的 rawObj / rawMsgs。
func prepareBodyFromObject(
	rawObj map[string]json.RawMessage,
	rawMsgs []json.RawMessage,
	hasRawMsgs bool,
	opts prepareBodyRawOpts,
) ([]byte, RewriteStats, error) {
	var stats RewriteStats
	obj := jsonraw.CloneObject(rawObj)
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}

	obj["stream"] = json.RawMessage("true")
	translateMaxCompletionTokensRaw(obj)
	clampGPTMinMaxTokensRaw(obj)
	if _, has := obj["stream_options"]; !has {
		obj["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	}
	normalizeToolChoiceRaw(obj)
	normalizeToolPatternsRaw(obj)

	var nodes []rawMsg
	if !hasRawMsgs {
		if mr, ok := obj["messages"]; ok && jsonraw.FirstByte(mr) == '[' {
			if parsed, err := jsonraw.SplitArrayTrusted(mr); err == nil {
				rawMsgs = parsed
				hasRawMsgs = true
			}
		}
	}
	if hasRawMsgs {
		nodes = parseRawMessages(rawMsgs)
		stats.RoleNormalized = normalizeRolesRaw(nodes)
		normalizeImageURLRaw(nodes)
		nodes = dropReasoningContentPartsRaw(nodes)
		nodes, _ = mergeAdjacentToolCallsRaw(nodes)
		nodes, _ = repackToolResultBlocksRaw(nodes)
		nodes, _ = cleanupOrphanToolCallsRaw(nodes)
	}

	modelName, _ := jsonraw.UnmarshalString(obj["model"])
	injectThinkingRaw(obj, lookupDefaultEffort(opts.defaultEfforts, modelName))
	normalizeReasoningEffortRaw(obj, opts.efforts)

	if hasRawMsgs {
		backfillReasoningContentRaw(obj, nodes)
		if opts.sanitize {
			stats.Sanitized = sanitizeMessagesCountRaw(nodes)
		}
	}

	if opts.injectCacheKey {
		if err := injectPromptCacheKeyObject(obj, opts.uid, opts.conversationID); err != nil {
			return nil, stats, err
		}
	}

	if !hasRawMsgs {
		out, err := jsonraw.MarshalObject(obj)
		return out, stats, err
	}

	finalMsgs, err := finalizeRawMessages(nodes)
	if err != nil {
		return nil, stats, err
	}
	if opts.ensureConsole && len(finalMsgs) > 0 {
		firstIsSystem := nodes[0].isObj && strings.EqualFold(strings.TrimSpace(nodes[0].role), "system")
		if !firstIsSystem {
			prepended := make([]json.RawMessage, 0, len(finalMsgs)+1)
			prepended = append(prepended, json.RawMessage(`{"content":"You are a helpful assistant.","role":"system"}`))
			prepended = append(prepended, finalMsgs...)
			finalMsgs = prepended
		}
	}
	out, err := jsonraw.MarshalObjectWithArray(obj, "messages", finalMsgs)
	return out, stats, err
}

func translateMaxCompletionTokensRaw(obj map[string]json.RawMessage) {
	alias, has := obj["max_completion_tokens"]
	delete(obj, "max_completion_tokens")
	if !has {
		return
	}
	if _, explicit := obj["max_tokens"]; explicit {
		return
	}
	fb := jsonraw.FirstByte(alias)
	if fb < '0' || fb > '9' {
		return
	}
	var v float64
	if err := json.Unmarshal(alias, &v); err == nil && v > 0 && v == float64(int64(v)) {
		obj["max_tokens"] = json.RawMessage(strconv.FormatInt(int64(v), 10))
	}
}

func clampGPTMinMaxTokensRaw(obj map[string]json.RawMessage) {
	model, _ := jsonraw.UnmarshalString(obj["model"])
	if !strings.Contains(strings.ToLower(model), "gpt-") {
		return
	}
	mt, ok := obj["max_tokens"]
	if !ok {
		return
	}
	fb := jsonraw.FirstByte(mt)
	if fb != '-' && (fb < '0' || fb > '9') {
		return
	}
	var n float64
	if err := json.Unmarshal(mt, &n); err != nil {
		return
	}
	v := int64(n)
	if v < gptMinMaxTokens {
		obj["max_tokens"] = json.RawMessage(strconv.Itoa(gptMinMaxTokens))
		log.Printf("max_tokens clamped model=%s %d -> %d", model, v, gptMinMaxTokens)
	}
}

func normalizeToolChoiceRaw(obj map[string]json.RawMessage) {
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	var val any
	if err := json.Unmarshal(tc, &val); err != nil {
		delete(obj, "tool_choice")
		return
	}
	switch v := val.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		switch typ {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			if enc, err := jsonraw.MarshalString(typ); err == nil {
				obj["tool_choice"] = enc
			}
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = v["name"].(string)
			}
			if name = strings.TrimSpace(name); name == "" {
				name = "auto"
			}
			if enc, err := jsonraw.MarshalString(name); err == nil {
				obj["tool_choice"] = enc
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

func normalizeToolPatternsRaw(obj map[string]json.RawMessage) {
	rawTools, ok := obj["tools"]
	if !ok || jsonraw.FirstByte(rawTools) != '[' {
		return
	}
	// JSON 字符串解码后含 `\_` 必在原始字节中含 `\\_` 或 `\u`；99.9% 的请求直接跳过。
	if !bytes.Contains(rawTools, []byte(`\\_`)) && !bytes.Contains(rawTools, []byte(`\u`)) {
		return
	}
	var tools []any
	if err := json.Unmarshal(rawTools, &tools); err != nil {
		return
	}
	changed := false
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if fn, ok := tool["function"].(map[string]any); ok {
			if unescapePatternLiteralEscapesChanged(fn["parameters"]) {
				changed = true
			}
		}
		if unescapePatternLiteralEscapesChanged(tool["parameters"]) {
			changed = true
		}
	}
	if !changed {
		return
	}
	if encoded, err := jsonraw.MarshalNoHTMLEscape(tools); err == nil {
		obj["tools"] = encoded
	}
}

func unescapePatternLiteralEscapesChanged(node any) bool {
	changed := false
	switch n := node.(type) {
	case map[string]any:
		if p, ok := n["pattern"].(string); ok && strings.Contains(p, `\_`) {
			n["pattern"] = strings.ReplaceAll(p, `\_`, `_`)
			changed = true
		}
		if props, ok := n["patternProperties"].(map[string]any); ok {
			rebuilt := false
			fixed := make(map[string]any, len(props))
			for k, v := range props {
				if strings.Contains(k, `\_`) {
					k = strings.ReplaceAll(k, `\_`, `_`)
					rebuilt = true
				}
				fixed[k] = v
			}
			if rebuilt {
				n["patternProperties"] = fixed
				changed = true
			}
		}
		for _, v := range n {
			if unescapePatternLiteralEscapesChanged(v) {
				changed = true
			}
		}
	case []any:
		for _, v := range n {
			if unescapePatternLiteralEscapesChanged(v) {
				changed = true
			}
		}
	}
	return changed
}

func normalizeRolesRaw(nodes []rawMsg) int {
	n := 0
	for i := range nodes {
		if !nodes[i].isObj || !nodes[i].hasRole {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(nodes[i].role), "developer") {
			nodes[i].role = "system"
			nodes[i].fields["role"] = json.RawMessage(`"system"`)
			nodes[i].dirty = true
			n++
			log.Printf("role normalized developer->system idx=%d", i)
		}
	}
	return n
}

func normalizeImageURLRaw(nodes []rawMsg) {
	for i := range nodes {
		if !nodes[i].isObj {
			continue
		}
		contentRaw := nodes[i].fields["content"]
		if jsonraw.FirstByte(contentRaw) != '[' {
			continue
		}
		if !bytes.Contains(contentRaw, []byte("image_url")) && !bytes.Contains(contentRaw, []byte(`\u`)) {
			continue
		}
		parts, err := jsonraw.SplitArrayTrusted(contentRaw)
		if err != nil {
			continue
		}
		changed := false
		for j, p := range parts {
			if jsonraw.FirstByte(p) != '{' {
				continue
			}
			pf, err := jsonraw.SplitObjectTrusted(p)
			if err != nil {
				continue
			}
			if typ, ok := jsonraw.UnmarshalString(pf["type"]); !ok || typ != "image_url" {
				continue
			}
			iu := pf["image_url"]
			// 已是对象形态 {"url":...}：跳过，零拷贝不解码 600 KiB+ base64 图片。
			if jsonraw.FirstByte(iu) != '"' {
				continue
			}
			s, ok := jsonraw.UnmarshalString(iu)
			if !ok || s == "" {
				continue
			}
			rawURL, err := jsonraw.MarshalString(s)
			if err != nil {
				continue
			}
			wrapped, err := jsonraw.MarshalObject(map[string]json.RawMessage{"url": rawURL})
			if err != nil {
				continue
			}
			pf["image_url"] = wrapped
			rebuilt, err := jsonraw.MarshalObject(pf)
			if err != nil {
				continue
			}
			parts[j] = rebuilt
			changed = true
		}
		if changed {
			nodes[i].fields["content"] = jsonraw.MarshalArray(parts)
			nodes[i].dirty = true
		}
	}
}

func dropReasoningContentPartsRaw(nodes []rawMsg) []rawMsg {
	var out []rawMsg
	for i := range nodes {
		m := nodes[i]
		if !m.isObj {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		contentRaw := m.fields["content"]
		if jsonraw.FirstByte(contentRaw) != '[' {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		parts, err := jsonraw.SplitArrayTrusted(contentRaw)
		if err != nil {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		if len(parts) == 0 {
			if _, hasToolCalls := m.fields["tool_calls"]; !hasToolCalls {
				if out == nil {
					out = make([]rawMsg, 0, len(nodes))
					out = append(out, nodes[:i]...)
				}
				continue
			}
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		var kept []json.RawMessage
		for j, p := range parts {
			drop := false
			if jsonraw.FirstByte(p) == '{' {
				if pf, err := jsonraw.SplitObjectTrusted(p); err == nil {
					if ptype, ok := jsonraw.UnmarshalString(pf["type"]); ok {
						pt := strings.TrimSpace(ptype)
						if pt == "reasoning_text" || pt == "reasoning" {
							drop = true
						}
					}
				}
			}
			if drop {
				if kept == nil {
					kept = make([]json.RawMessage, 0, len(parts)-1)
					kept = append(kept, parts[:j]...)
				}
				continue
			}
			if kept != nil {
				kept = append(kept, p)
			}
		}
		if kept == nil {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		if len(kept) == 0 {
			if _, hasToolCalls := m.fields["tool_calls"]; !hasToolCalls {
				if out == nil {
					out = make([]rawMsg, 0, len(nodes))
					out = append(out, nodes[:i]...)
				}
				continue
			}
		}
		m.fields["content"] = jsonraw.MarshalArray(kept)
		m.dirty = true
		if out == nil {
			nodes[i] = m
		} else {
			out = append(out, m)
		}
	}
	if out != nil {
		return out
	}
	return nodes
}

func rawEmptyContent(raw json.RawMessage) bool {
	if len(raw) == 0 || jsonraw.IsNull(raw) {
		return true
	}
	switch jsonraw.FirstByte(raw) {
	case '"':
		s, ok := jsonraw.UnmarshalString(raw)
		return ok && s == ""
	case '[':
		elems, err := jsonraw.SplitArrayTrusted(raw)
		return err == nil && len(elems) == 0
	}
	return false
}

func rawNonEmptyArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	if jsonraw.FirstByte(raw) != '[' {
		return nil, false
	}
	elems, err := jsonraw.SplitArrayTrusted(raw)
	if err != nil || len(elems) == 0 {
		return nil, false
	}
	return elems, true
}

func mergeReasoningContentRaw(dst, src *rawMsg) {
	rc, ok := jsonraw.UnmarshalString(src.fields["reasoning_content"])
	if !ok || rc == "" {
		return
	}
	if prevRC, ok2 := jsonraw.UnmarshalString(dst.fields["reasoning_content"]); ok2 && prevRC != "" {
		if enc, err := jsonraw.MarshalString(prevRC + "\n" + rc); err == nil {
			dst.fields["reasoning_content"] = enc
		}
		return
	}
	dst.fields["reasoning_content"] = src.fields["reasoning_content"]
}

func mergeAdjacentToolCallsRaw(nodes []rawMsg) ([]rawMsg, bool) {
	if len(nodes) < 2 {
		return nodes, false
	}
	out := make([]rawMsg, 0, len(nodes))
	changed := false
	for i := range nodes {
		m := nodes[i]
		if m.isObj && m.role == "assistant" && len(out) > 0 {
			prev := &out[len(out)-1]
			if prev.isObj && prev.role == "assistant" {
				// 形态一：背靠背两条带 tool_calls 的 assistant，且后一条 content 为空。
				if tcs, ok := rawNonEmptyArray(m.fields["tool_calls"]); ok && rawEmptyContent(m.fields["content"]) {
					if prevCalls, ok := rawNonEmptyArray(prev.fields["tool_calls"]); ok {
						merged := make([]json.RawMessage, 0, len(prevCalls)+len(tcs))
						merged = append(merged, prevCalls...)
						merged = append(merged, tcs...)
						prev.fields["tool_calls"] = jsonraw.MarshalArray(merged)
						mergeReasoningContentRaw(prev, &m)
						prev.dirty = true
						changed = true
						continue
					}
				}
				// 形态二：后一条纯字符串正文 assistant，前一条带 tool_calls 且无正文。
				if _, hasCalls := m.fields["tool_calls"]; !hasCalls {
					if txt, ok := jsonraw.UnmarshalString(m.fields["content"]); ok && txt != "" {
						if _, ok := rawNonEmptyArray(prev.fields["tool_calls"]); ok && rawEmptyContent(prev.fields["content"]) {
							prev.fields["content"] = m.fields["content"]
							mergeReasoningContentRaw(prev, &m)
							prev.dirty = true
							changed = true
							continue
						}
					}
				}
			}
		}
		out = append(out, m)
	}
	if !changed {
		return nodes, false
	}
	return out, true
}

func repackToolResultBlocksRaw(nodes []rawMsg) ([]rawMsg, bool) {
	if len(nodes) < 3 {
		return nodes, false
	}
	out := make([]rawMsg, 0, len(nodes))
	changed := false
	i := 0
	for i < len(nodes) {
		m := nodes[i]
		if !m.isObj || m.role != "assistant" {
			out = append(out, m)
			i++
			continue
		}
		tcs, hasCalls := rawNonEmptyArray(m.fields["tool_calls"])
		if !hasCalls {
			out = append(out, m)
			i++
			continue
		}
		want := map[string]bool{}
		for _, tcRaw := range tcs {
			if jsonraw.FirstByte(tcRaw) != '{' {
				continue
			}
			if tc, err := jsonraw.SplitObjectTrusted(tcRaw); err == nil {
				if id, ok := jsonraw.UnmarshalString(tc["id"]); ok && id != "" {
					want[id] = true
				}
			}
		}
		out = append(out, m)
		i++
		var results []rawMsg
		var between []rawMsg
		sawNonTool := false
		for i < len(nodes) {
			mm := nodes[i]
			if !mm.isObj {
				break
			}
			if mm.role == "tool" {
				id, _ := jsonraw.UnmarshalString(mm.fields["tool_call_id"])
				if !want[id] {
					break
				}
				results = append(results, mm)
				if sawNonTool {
					changed = true
				}
				i++
				continue
			}
			if len(results) == 0 {
				break
			}
			if mm.role == "assistant" {
				if _, ok := rawNonEmptyArray(mm.fields["tool_calls"]); ok {
					break
				}
			}
			between = append(between, mm)
			sawNonTool = true
			i++
		}
		out = append(out, results...)
		out = append(out, between...)
	}
	if !changed {
		return nodes, false
	}
	return out, true
}

func toolCallNameEmptyRaw(tc map[string]json.RawMessage) bool {
	fnRaw, ok := tc["function"]
	if !ok || jsonraw.FirstByte(fnRaw) != '{' {
		return false
	}
	fn, err := jsonraw.SplitObjectTrusted(fnRaw)
	if err != nil {
		return false
	}
	name, ok := jsonraw.UnmarshalString(fn["name"])
	if !ok {
		return false
	}
	return strings.TrimSpace(name) == ""
}

func cleanupOrphanToolCallsRaw(nodes []rawMsg) ([]rawMsg, bool) {
	if len(nodes) == 0 {
		return nodes, false
	}
	callIDs := map[string]bool{}
	resultIDs := map[string]bool{}
	nameBadIDs := map[string]bool{}
	hasTraffic := false
	for i := range nodes {
		m := &nodes[i]
		if !m.isObj {
			continue
		}
		switch m.role {
		case "tool":
			if id, ok := jsonraw.UnmarshalString(m.fields["tool_call_id"]); ok && id != "" {
				resultIDs[id] = true
				hasTraffic = true
			}
		case "assistant":
			if tcs, ok := rawNonEmptyArray(m.fields["tool_calls"]); ok {
				for _, tcRaw := range tcs {
					if jsonraw.FirstByte(tcRaw) != '{' {
						continue
					}
					tc, err := jsonraw.SplitObjectTrusted(tcRaw)
					if err != nil {
						continue
					}
					if id, ok := jsonraw.UnmarshalString(tc["id"]); ok && id != "" {
						callIDs[id] = true
						if toolCallNameEmptyRaw(tc) {
							nameBadIDs[id] = true
						}
						hasTraffic = true
					}
				}
			}
		}
	}
	if !hasTraffic {
		return nodes, false
	}
	keepCalls := map[string]bool{}
	for id := range callIDs {
		if nameBadIDs[id] {
			continue
		}
		if resultIDs[id] {
			keepCalls[id] = true
		}
	}
	changed := false
	for i := range nodes {
		m := &nodes[i]
		if !m.isObj || m.role != "assistant" {
			continue
		}
		tcs, ok := rawNonEmptyArray(m.fields["tool_calls"])
		if !ok {
			continue
		}
		keptCalls := make([]json.RawMessage, 0, len(tcs))
		for _, tcRaw := range tcs {
			if jsonraw.FirstByte(tcRaw) != '{' {
				continue
			}
			tc, err := jsonraw.SplitObjectTrusted(tcRaw)
			if err != nil {
				continue
			}
			if id, _ := jsonraw.UnmarshalString(tc["id"]); keepCalls[id] {
				keptCalls = append(keptCalls, tcRaw)
			}
		}
		if len(keptCalls) == len(tcs) {
			continue
		}
		changed = true
		m.dirty = true
		if len(keptCalls) == 0 {
			delete(m.fields, "tool_calls")
			continue
		}
		m.fields["tool_calls"] = jsonraw.MarshalArray(keptCalls)
	}
	kept := make([]rawMsg, 0, len(nodes))
	for i := range nodes {
		m := nodes[i]
		if m.isObj && m.role == "tool" {
			id, _ := jsonraw.UnmarshalString(m.fields["tool_call_id"])
			if !keepCalls[id] {
				changed = true
				continue
			}
		}
		kept = append(kept, m)
	}
	if !changed {
		return nodes, false
	}
	return kept, true
}

func injectThinkingRaw(obj map[string]json.RawMessage, defaultEffort string) {
	model, _ := jsonraw.UnmarshalString(obj["model"])
	if !isDeepSeekModel(model) {
		return
	}
	thRaw, hasTh := obj["thinking"]
	if hasTh && jsonraw.FirstByte(thRaw) == '{' {
		if th, err := jsonraw.SplitObjectTrusted(thRaw); err == nil {
			typ, _ := jsonraw.UnmarshalString(th["type"])
			typ = strings.TrimSpace(typ)
			if typ != "" {
				if strings.EqualFold(typ, "disabled") {
					delete(obj, "reasoning_effort")
					delete(obj, "reasoningEffort")
					return
				}
				ensureDeepSeekEffortRaw(obj, defaultEffort)
				return
			}
			th["type"] = json.RawMessage(`"enabled"`)
			if enc, err := jsonraw.MarshalObject(th); err == nil {
				obj["thinking"] = enc
			}
			ensureDeepSeekEffortRaw(obj, defaultEffort)
			return
		}
	}
	obj["thinking"] = json.RawMessage(`{"type":"enabled"}`)
	ensureDeepSeekEffortRaw(obj, defaultEffort)
}

func ensureDeepSeekEffortRaw(obj map[string]json.RawMessage, defaultEffort string) {
	if _, hasSnake := obj["reasoning_effort"]; hasSnake {
		return
	}
	if _, hasCamel := obj["reasoningEffort"]; hasCamel {
		return
	}
	if defaultEffort == "" {
		defaultEffort = defaultDeepSeekEffort
	}
	if enc, err := jsonraw.MarshalString(defaultEffort); err == nil {
		obj["reasoning_effort"] = enc
	}
}

func normalizeReasoningEffortRaw(obj map[string]json.RawMessage, efforts map[string][]string) {
	if len(efforts) == 0 {
		return
	}
	model, _ := jsonraw.UnmarshalString(obj["model"])
	if model == "" {
		return
	}
	supported, ok := efforts[model]
	if !ok || len(supported) == 0 {
		return
	}
	key := ""
	if _, present := obj["reasoning_effort"]; present {
		key = "reasoning_effort"
	} else if _, present := obj["reasoningEffort"]; present {
		key = "reasoningEffort"
	} else {
		return
	}
	reqStr, ok := jsonraw.UnmarshalString(obj[key])
	if !ok {
		return
	}
	reqStr = strings.TrimSpace(strings.ToLower(reqStr))
	reqIdx, known := effortRank[reqStr]
	if !known {
		return
	}
	best, bestIdx := "", -1
	for _, s := range supported {
		idx, k := effortRank[strings.TrimSpace(strings.ToLower(s))]
		if k && idx <= reqIdx && idx > bestIdx {
			best, bestIdx = s, idx
		}
	}
	if best != "" {
		if !strings.EqualFold(best, reqStr) {
			if enc, err := jsonraw.MarshalString(best); err == nil {
				obj[key] = enc
			}
			log.Printf("reasoning_effort downgraded model=%s %s -> %s", model, reqStr, best)
		}
		return
	}
	lowest, lowestIdx := "", 1<<30
	for _, s := range supported {
		idx, k := effortRank[strings.TrimSpace(strings.ToLower(s))]
		if k && idx < lowestIdx {
			lowest, lowestIdx = s, idx
		}
	}
	if lowest != "" {
		if enc, err := jsonraw.MarshalString(lowest); err == nil {
			obj[key] = enc
		}
		log.Printf("reasoning_effort floored model=%s %s -> %s", model, reqStr, lowest)
	}
}

func backfillReasoningContentRaw(obj map[string]json.RawMessage, nodes []rawMsg) {
	model, _ := jsonraw.UnmarshalString(obj["model"])
	if !isDeepSeekModel(model) || len(nodes) == 0 {
		return
	}
	thinkingEnabled := false
	if thRaw, ok := obj["thinking"]; ok && jsonraw.FirstByte(thRaw) == '{' {
		if th, err := jsonraw.SplitObjectTrusted(thRaw); err == nil {
			if typ, _ := jsonraw.UnmarshalString(th["type"]); strings.EqualFold(strings.TrimSpace(typ), "enabled") {
				thinkingEnabled = true
			}
		}
	}
	hasTrace := false
	if !thinkingEnabled {
		for i := range nodes {
			m := &nodes[i]
			if !m.isObj {
				continue
			}
			if r, ok := jsonraw.UnmarshalString(m.fields["reasoning"]); ok && r != "" {
				hasTrace = true
				break
			}
			if _, ok := m.fields["reasoning_content"]; ok {
				hasTrace = true
				break
			}
		}
	}
	if !thinkingEnabled && !hasTrace {
		return
	}
	for i := range nodes {
		m := &nodes[i]
		if !m.isObj || m.role != "assistant" {
			continue
		}
		rc, hasRC := jsonraw.UnmarshalString(m.fields["reasoning_content"])
		r, hasR := jsonraw.UnmarshalString(m.fields["reasoning"])
		if !hasRC {
			if hasR {
				rc = r
				m.fields["reasoning_content"] = m.fields["reasoning"]
			} else {
				rc = ""
				m.fields["reasoning_content"] = json.RawMessage(`""`)
			}
			m.dirty = true
		}
		if hasR && r != "" {
			continue
		}
		if rc != "" {
			m.fields["reasoning"] = m.fields["reasoning_content"]
		} else {
			m.fields["reasoning"] = json.RawMessage(`" "`)
		}
		m.dirty = true
	}
}

func sanitizeMessagesCountRaw(nodes []rawMsg) int {
	n := 0
	for i := range nodes {
		m := &nodes[i]
		if !m.isObj {
			continue
		}
		switch m.role {
		case "system", "developer", "assistant":
		default:
			continue // user / tool / 未知角色：上游不读，零拷贝原样出站
		}
		changed := false
		doBrand := m.role == "system" || m.role == "developer"
		if cRaw, ok := m.fields["content"]; ok {
			if nc, ch := sanitizeContentRaw(cRaw, doBrand); ch {
				m.fields["content"] = nc
				changed = true
			}
		}
		if rc, ok := jsonraw.UnmarshalString(m.fields["reasoning_content"]); ok {
			if s := sanitizeText(rc); s != rc {
				if enc, err := jsonraw.MarshalString(s); err == nil {
					m.fields["reasoning_content"] = enc
					changed = true
				}
			}
		}
		if r, ok := jsonraw.UnmarshalString(m.fields["reasoning"]); ok {
			if s := sanitizeText(r); s != r {
				if enc, err := jsonraw.MarshalString(s); err == nil {
					m.fields["reasoning"] = enc
					changed = true
				}
			}
		}
		if tcRaw, ok := m.fields["tool_calls"]; ok && jsonraw.FirstByte(tcRaw) == '[' {
			var tc []any
			if json.Unmarshal(tcRaw, &tc) == nil && sanitizeToolCalls(tc) {
				if enc, err := jsonraw.MarshalNoHTMLEscape(tc); err == nil {
					m.fields["tool_calls"] = enc
					changed = true
				}
			}
		}
		if changed {
			m.dirty = true
			n++
		}
	}
	return n
}

func sanitizeContentRaw(raw json.RawMessage, replaceBrand bool) (json.RawMessage, bool) {
	switch jsonraw.FirstByte(raw) {
	case '"':
		s, ok := jsonraw.UnmarshalString(raw)
		if !ok {
			return raw, false
		}
		out := sanitizeText(s)
		brandChanged := false
		if replaceBrand {
			out, brandChanged = replaceBrandSafe(out)
		}
		if out == s && !brandChanged {
			return raw, false
		}
		enc, err := jsonraw.MarshalString(out)
		if err != nil {
			return raw, false
		}
		return enc, true
	case '[':
		parts, err := jsonraw.SplitArrayTrusted(raw)
		if err != nil {
			return raw, false
		}
		changed := false
		for i, p := range parts {
			if jsonraw.FirstByte(p) != '{' {
				continue
			}
			pf, err := jsonraw.SplitObjectTrusted(p)
			if err != nil {
				continue
			}
			text, ok := jsonraw.UnmarshalString(pf["text"])
			if !ok {
				continue
			}
			out := sanitizeText(text)
			brandChanged := false
			if replaceBrand {
				out, brandChanged = replaceBrandSafe(out)
			}
			if out == text && !brandChanged {
				continue
			}
			enc, err := jsonraw.MarshalString(out)
			if err != nil {
				continue
			}
			pf["text"] = enc
			rebuilt, err := jsonraw.MarshalObject(pf)
			if err != nil {
				continue
			}
			parts[i] = rebuilt
			changed = true
		}
		if !changed {
			return raw, false
		}
		return jsonraw.MarshalArray(parts), true
	}
	return raw, false
}
