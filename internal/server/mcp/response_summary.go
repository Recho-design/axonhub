// 职责: 汇总完整响应及实时、已存储的流式增量，分别统计正文、思考、工具和终态。
// 关联文件:
//
//	internal/server/mcp/request_overview.go
//	internal/server/mcp/tools_requests.go
//	internal/server/biz/request.go
//	internal/server/biz/stream_preview.go
//
// 注意事项: Responses 的 done、completed 事件可能重复已收到的增量，不能重复统计全文。
package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/objects"
)

type textSample struct {
	chars  int
	prefix strings.Builder
}

func (t *textSample) add(value any) {
	s, ok := value.(string)
	if !ok || s == "" {
		return
	}
	if remaining := 1800 - t.chars; remaining > 0 {
		t.prefix.WriteString(runePrefix(s, remaining))
	}
	t.chars += utf8.RuneCountInString(s)
}

type responseCollector struct {
	text, thinking textSample
	names          []string
	calls          int
	previews       []object
	fields         object
	stream         bool
}

func responseSummary(root object) object {
	s := responseCollector{fields: object{}}
	s.consume(root, "")
	out := s.result()
	if model, ok := root["model"].(string); ok {
		out["model"] = preview(model, 120)
	}
	out["content_preview"] = out["text_preview"]
	delete(out, "text_preview")
	if len(s.previews) > 0 {
		out["tool_call_previews"] = s.previews
	}
	return out
}

func summarizeChunks(ctx context.Context, chunks []objects.JSONRawMessage) object {
	s := responseCollector{fields: object{}, stream: true}
	indexes := []int{}
	errors := 0
	for i, raw := range chunks {
		if ctx.Err() != nil {
			break
		}
		var event object
		err := json.Unmarshal(raw, &event)
		kind, _ := event["event"].(string)
		if kind == "" {
			kind, _ = event["type"].(string)
		}
		body := event
		switch data := event["data"].(type) {
		case object:
			body = data
		case string:
			var decoded object
			if json.Unmarshal([]byte(data), &decoded) == nil {
				body = decoded
			}
		}
		if err != nil || event["event"] == "error" || event["type"] == "error" || body["type"] == "error" || body["event"] == "error" || body["error"] != nil {
			errors++
			if len(indexes) < 256 {
				indexes = append(indexes, i)
			}
		}
		s.consume(body, kind)
	}
	out := s.result()
	out["chunk_count"], out["error_chunk_indexes"], out["error_chunk_count"] = len(chunks), indexes, errors
	if errors > len(indexes) {
		out["error_chunk_indexes_truncated"] = true
	}
	return out
}

func (s *responseCollector) result() object {
	out := s.fields
	out["text_preview"], out["text_characters"] = preview(s.text.prefix.String(), 1500), s.text.chars
	out["thinking_preview"], out["thinking_characters"] = preview(s.thinking.prefix.String(), 800), s.thinking.chars
	if s.names == nil {
		s.names = []string{}
	}
	out["tool_names"], out["tool_call_count"] = s.names, s.calls
	if s.calls > len(s.names) {
		out["tool_names_truncated"] = true
	}
	return out
}

func asObject(value any) object { v, _ := value.(object); return v }
func asList(value any) []any    { v, _ := value.([]any); return v }

func (s *responseCollector) metadata(m object) {
	for _, key := range []string{"finish_reason", "finishReason", "stop_reason", "usage", "usageMetadata", "error"} {
		v := m[key]
		if v == nil {
			continue
		}
		switch key {
		case "finishReason":
			key = "finish_reason"
		case "usageMetadata":
			key = "usage"
		case "stop_reason":
			s.fields["finish_reason"] = summaryField(v)
		}
		s.fields[key] = summaryField(v)
	}
}

func (s *responseCollector) consume(body object, kind string) {
	if name, ok := body["type"].(string); ok && name != "" {
		kind = name
	}
	s.metadata(body)
	s.metadata(asObject(body["response"]))
	s.metadata(asObject(body["message"]))
	if s.stream && strings.HasPrefix(kind, "response.") {
		if strings.HasSuffix(kind, ".done") || kind == "response.completed" {
			return
		}
		if kind == "response.output_item.added" {
			s.block(asObject(body["item"]))
		}
	}
	s.block(body)
	if block := asObject(body["content_block"]); block != nil {
		if name, _ := block["name"].(string); name != "" {
			s.tool(block)
		} else {
			s.block(block)
		}
	}
	s.delta(body["delta"], kind)
	for _, item := range asList(body["choices"]) {
		choice := asObject(item)
		s.metadata(choice)
		s.block(choice)
		s.block(asObject(choice["message"]))
		s.delta(choice["delta"], kind)
	}
	for _, item := range asList(body["candidates"]) {
		candidate := asObject(item)
		s.metadata(candidate)
		s.block(candidate)
	}
	if !s.stream {
		for _, item := range asList(body["output"]) {
			s.block(asObject(item))
		}
		if s.text.chars == 0 {
			s.text.add(body["output_text"])
		}
	}
}

func (s *responseCollector) delta(v any, kind string) {
	if delta, ok := v.(object); ok {
		s.metadata(delta)
		s.block(delta)
		return
	}
	switch {
	case strings.Contains(kind, "reasoning"), strings.Contains(kind, "thinking"):
		s.thinking.add(v)
	case strings.Contains(kind, "arguments"), strings.Contains(kind, "audio"), strings.Contains(kind, "tool_call"):
		return
	default:
		s.text.add(v)
	}
}

func (s *responseCollector) block(m object) {
	if m == nil {
		return
	}
	kind, _ := m["type"].(string)
	if kind == "tool_use" || kind == "function_call" || kind == "server_tool_use" {
		s.tool(m)
		return
	}
	if kind == "reasoning" || kind == "thinking" || kind == "summary_text" || kind == "reasoning_text" || m["thought"] == true {
		s.thinking.add(m["text"])
	} else {
		s.text.add(m["text"])
	}
	for _, key := range []string{"thinking", "reasoning_content", "reasoning"} {
		s.thinking.add(m[key])
	}
	for _, item := range asList(m["summary"]) {
		s.thinking.add(asObject(item)["text"])
	}
	for _, item := range asList(m["tool_calls"]) {
		s.tool(asObject(item))
	}
	for _, key := range []string{"functionCall", "function_call"} {
		if call := asObject(m[key]); call != nil {
			s.tool(call)
		}
	}
	s.text.add(m["content"])
	for _, list := range [][]any{asList(m["content"]), asList(m["parts"]), asList(asObject(m["content"])["parts"])} {
		for _, part := range list {
			s.block(asObject(part))
		}
	}
}

func (s *responseCollector) tool(call object) {
	if f := asObject(call["function"]); f != nil {
		call = f
	}
	name, _ := call["name"].(string)
	if name == "" {
		return
	}
	s.calls++
	if len(s.names) >= 50 {
		return
	}
	name = preview(name, 96)
	s.names = append(s.names, name)
	if s.stream || len(s.previews) >= 6 {
		return
	}
	item := object{"name": name}
	for _, key := range []string{"arguments", "input", "args"} {
		args, ok := call[key]
		if !ok {
			continue
		}
		if text, ok := args.(string); ok {
			var parsed any
			if json.Unmarshal([]byte(text), &parsed) == nil {
				args = parsed
			}
		}
		item["arguments_preview"] = preview(encode(redactJSON(args)), 240)
		break
	}
	s.previews = append(s.previews, item)
}
