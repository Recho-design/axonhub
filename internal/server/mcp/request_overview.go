// 职责: 从完整正文生成结构化摘要，按序列化字节数限制请求概览。
// 关联文件:
//
//	internal/server/mcp/tools_requests.go
//	internal/server/mcp/request_payload.go
//	internal/server/mcp/response_summary.go
//
// 注意事项: 只有非法 JSON 或超限正文才返回文本预览，不能把分页片段当作完整 JSON。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

func (h *Handler) overviewPart(ctx context.Context, in requestID, target string) object {
	p, err := h.loadPayload(ctx, in, target)
	if err != nil {
		reason := "payload could not be loaded"
		if safe, ok := err.(problem); ok {
			reason = safe.Error()
		}
		return object{"available": false, "reason": reason}
	}
	if p.reason != "" {
		part := object{"available": false, "reason": p.reason}
		if target == "response_chunks" {
			part["chunk_count"] = 0
		}
		return part
	}
	if p.oversized {
		if target == "response_chunks" {
			return object{"available": false, "reason": payloadTooLarge.Error()}
		}
		return textFallback(p.data, payloadTooLarge.Error())
	}
	if target == "response_chunks" {
		return object{"available": true, "chunk_count": len(p.chunks), "summary": summarizeChunks(ctx, p.chunks)}
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(p.data))
	decoder.UseNumber()
	if !json.Valid(p.data) || decoder.Decode(&value) != nil {
		return textFallback(p.data, "payload is not valid JSON")
	}
	root, ok := value.(object)
	if !ok {
		return object{"available": true, "summary": object{"type": "non-object JSON", "bytes": len(p.data)}}
	}
	var summary object
	if target == "request_body" {
		summary = requestSummary(root, p.data)
	} else {
		summary = responseSummary(root)
	}
	return object{"available": true, "summary": summary}
}

var sensitivePrefix = regexp.MustCompile(`(?i)(authorization|api[-_.]?key|access[-_.]?token|refresh[-_.]?token|cookie|password|secret|base64|b64_json|["']data["'])\s*["']?\s*[:=]`)

func textFallback(data []byte, reason string) object {
	text := string(data[:min(len(data), 2048)])
	// 不完整的 JSON 无法安全判断敏感字段的结束位置。
	if loc := sensitivePrefix.FindStringIndex(text); loc != nil {
		text = text[:loc[0]] + "[redacted]"
	}
	return object{"available": true, "reason": reason + "; showing a bounded text preview", "preview": preview(text, 600), "truncated": true}
}

func runePrefix(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func preview(text string, limit int) string {
	// 留出识别跨截断点的长编码串所需的余量。
	part := runePrefix(text, limit+256)
	safe := redact(collapseBase64(part))
	short := runePrefix(safe, limit)
	if len(short) < len(safe) || len(part) < len(text) {
		return short + "…"
	}
	return short
}

func summaryField(v any) any {
	if s, ok := v.(string); ok {
		return preview(s, 300)
	}
	raw := collapseBase64(encode(redactJSON(v)))
	if len(raw) > 1024 || !json.Valid([]byte(raw)) {
		return object{"preview": preview(raw, 240), "truncated": true}
	}
	return json.RawMessage(raw)
}

func requestSummary(root object, raw []byte) object {
	out := object{}
	for _, key := range []string{"model", "stream", "max_tokens", "max_completion_tokens", "max_output_tokens", "temperature", "top_p", "top_k", "stop", "stop_sequences", "tool_choice", "parallel_tool_calls", "reasoning_effort", "reasoning", "thinking", "response_format", "generationConfig", "seed", "n", "frequency_penalty", "presence_penalty"} {
		if v, ok := root[key]; ok {
			out[key] = summaryField(v)
		}
	}
	for _, key := range []string{"system", "instructions", "systemInstruction", "system_instruction", "input"} {
		v, ok := root[key]
		if !ok {
			continue
		}
		if _, list := v.([]any); key == "input" && list {
			continue
		}
		text, ok := v.(string)
		if !ok {
			text = instructionText(v)
		}
		out[key] = object{"preview": preview(text, 500), "characters": utf8.RuneCountInString(text)}
	}
	if root["tools"] != nil || root["functions"] != nil {
		var definitions struct {
			Tools     json.RawMessage `json:"tools"`
			Functions json.RawMessage `json:"functions"`
		}
		_ = json.Unmarshal(raw, &definitions)
		for key, data := range map[string]json.RawMessage{"tools": definitions.Tools, "functions": definitions.Functions} {
			if tools, ok := root[key].([]any); ok {
				names := toolNames(tools)
				out[key] = object{"count": len(tools), "bytes": len(data), "names": names, "names_truncated": len(tools) > len(names)}
			}
		}
	}
	for _, key := range []string{"messages", "input", "contents"} {
		if items, ok := root[key].([]any); ok {
			out[key] = messageDirectory(items)
		}
	}
	return out
}

func instructionText(v any) string {
	if m, ok := v.(object); ok {
		v = m["parts"]
	}
	items, _ := v.([]any)
	var b strings.Builder
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			block, _ := item.(object)
			text, _ = block["text"].(string)
		}
		b.WriteString(text)
	}
	return b.String()
}

const overviewBudget = 16 << 10

func fitOverview(result object) object {
	executions := result["executions"].([]object)
	result["executions"] = executions[:min(len(executions), 20)]
	if len(executions) > 20 {
		result["executions_truncated"] = true
	}
	if len(encode(result)) <= overviewBudget {
		return result
	}
	result["truncated_for_output_budget"] = true
	// 先缩短目录和执行记录，再缩短文本。保留各部分总数、末尾消息和终态信息。
	for _, level := range []struct{ rows, chars int }{{20, 1500}, {8, 900}, {4, 500}, {2, 240}, {1, 80}, {1, 24}} {
		shrinkOverview(result, level.rows, level.chars)
		if len(encode(result)) <= overviewBudget {
			return result
		}
	}
	return object{"id": result["id"], "status": result["status"], "truncated_for_output_budget": true, "hint": result["hint"]}
}

func shrinkOverview(m object, rows, chars int) {
	for key, value := range m {
		switch v := value.(type) {
		case object:
			shrinkOverview(v, rows, chars)
		case []object:
			if key != "previews" && len(v) > rows {
				v = v[:rows]
				m[key], m[key+"_truncated"] = v, true
			}
			for _, item := range v {
				shrinkOverview(item, rows, chars)
			}
		case []string:
			if limit := max(2*rows, 4); len(v) > limit {
				v = v[:limit]
				m[key], m[key+"_truncated"] = v, true
			}
			for i, text := range v {
				v[i] = runePrefix(text, chars)
			}
		case []int:
			if len(v) > rows*4 {
				m[key], m[key+"_truncated"] = v[:rows*4], true
			}
		case string:
			if prefix := runePrefix(v, chars); len(prefix) < len(v) {
				m[key] = prefix + "…"
			}
		case json.RawMessage:
			if len(v) > max(128, chars*2) {
				m[key] = fmt.Sprintf("[omitted %d bytes]", len(v))
			}
		}
	}
}
