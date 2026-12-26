// 职责: 提供请求日志元数据检索和受限、分页的 payload 检查。
// 关联文件:
//
//	internal/server/mcp/server.go
//	internal/server/mcp/request_payload.go
//	internal/server/mcp/request_overview.go
//	internal/ent/request.go
//
// 注意事项: 列表选择列明确排除请求体、响应体和 chunk，payload 先检查存储边界再加载。
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/ent/usagelog"
)

type requestsFilter struct {
	Pagination
	ProjectID     *int       `json:"project_id,omitempty" jsonschema:"Optional project ID"`
	ChannelID     *int       `json:"channel_id,omitempty" jsonschema:"Optional channel ID"`
	ModelID       string     `json:"model_id,omitempty" jsonschema:"Optional model ID"`
	Status        string     `json:"status,omitempty" jsonschema:"Optional request status"`
	APIKeyID      *int       `json:"api_key_id,omitempty" jsonschema:"Optional API key ID"`
	TraceID       *int       `json:"trace_id,omitempty" jsonschema:"Optional trace ID"`
	CreatedAfter  *time.Time `json:"created_after,omitempty" jsonschema:"Inclusive start timestamp"`
	CreatedBefore *time.Time `json:"created_before,omitempty" jsonschema:"Exclusive end timestamp"`
}
type requestID struct {
	ID          int  `json:"request_id" jsonschema:"Request numeric ID"`
	ExecutionID *int `json:"execution_id,omitempty" jsonschema:"Optional execution numeric ID"`
}
type inspectInput struct {
	ID           int    `json:"request_id" jsonschema:"Request numeric ID"`
	ExecutionID  *int   `json:"execution_id,omitempty" jsonschema:"Optional execution numeric ID"`
	Target       string `json:"target" jsonschema:"request_body, response_body, response_chunks, request_headers, or response_headers"`
	MessageIndex *int   `json:"message_index,omitempty" jsonschema:"Optional message, input, or content item index"`
	ToolName     string `json:"tool_name,omitempty" jsonschema:"Optional exact tool name"`
	JSONPath     string `json:"json_path,omitempty" jsonschema:"Optional dot-delimited JSON path"`
	ChunkOffset  int    `json:"chunk_offset,omitempty" jsonschema:"Response chunk start index"`
	ChunkLimit   int    `json:"chunk_limit,omitempty" jsonschema:"Response chunk count, maximum 50"`
	CharOffset   int    `json:"char_offset,omitempty" jsonschema:"Character slice start"`
	MaxChars     int    `json:"max_chars,omitempty" jsonschema:"Character slice size, default 8000, maximum 24000"`
}

const maxInspectableBody = 20 << 20

func (h *Handler) requestTools(s *mcp.Server) {
	add(s, "list_requests", "List request metadata without loading request or response bodies.", h.listRequests)
	add(s, "get_request_overview", "Summarize request metadata, bodies and all available stream events within 16 KiB.", h.getRequestOverview)
	add(s, "inspect_request_payload", "Inspect one payload field with strict size limits and character pagination.", h.inspect)
}

func (h *Handler) listRequests(ctx context.Context, in requestsFilter) (object, error) {
	q := h.DB.Request.Query()
	if in.ProjectID != nil {
		q = q.Where(request.ProjectIDEQ(*in.ProjectID))
	}
	if in.ChannelID != nil {
		q = q.Where(request.ChannelIDEQ(*in.ChannelID))
	}
	if in.ModelID != "" {
		q = q.Where(request.ModelIDEQ(in.ModelID))
	}
	if in.Status != "" {
		q = q.Where(request.StatusEQ(request.Status(in.Status)))
	}
	if in.APIKeyID != nil {
		q = q.Where(request.APIKeyIDEQ(*in.APIKeyID))
	}
	if in.TraceID != nil {
		q = q.Where(request.TraceIDEQ(*in.TraceID))
	}
	if in.CreatedAfter != nil {
		q = q.Where(request.CreatedAtGTE(*in.CreatedAfter))
	}
	if in.CreatedBefore != nil {
		q = q.Where(request.CreatedAtLT(*in.CreatedBefore))
	}
	offset, limit := in.bounds()
	rows, err := q.Select(request.FieldID, request.FieldProjectID, request.FieldChannelID, request.FieldModelID, request.FieldStatus, request.FieldStream, request.FieldFormat, request.FieldMetricsLatencyMs, request.FieldMetricsFirstTokenLatencyMs, request.FieldCreatedAt, request.FieldAPIKeyID, request.FieldTraceID).Order(ent.Desc(request.FieldCreatedAt)).Offset(offset).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]object, 0, len(rows))
	for _, r := range rows {
		items = append(items, object{"id": r.ID, "project_id": r.ProjectID, "channel_id": r.ChannelID, "model_id": r.ModelID, "status": r.Status, "stream": r.Stream, "format": r.Format, "metrics": object{"latency_ms": r.MetricsLatencyMs, "ttft_ms": r.MetricsFirstTokenLatencyMs}, "created_at": r.CreatedAt, "api_key_id": r.APIKeyID, "trace_id": r.TraceID})
	}
	return page(items, limit), nil
}

func (h *Handler) getRequestOverview(ctx context.Context, in requestID) (object, error) {
	r, err := h.DB.Request.Query().Where(request.IDEQ(in.ID)).Select(request.FieldID, request.FieldAPIKeyID, request.FieldTraceID, request.FieldProjectID, request.FieldDataStorageID, request.FieldChannelID, request.FieldExternalID, request.FieldModelID, request.FieldStatus, request.FieldStream, request.FieldFormat, request.FieldMetricsLatencyMs, request.FieldMetricsFirstTokenLatencyMs, request.FieldCreatedAt, request.FieldRequestBodyChunked).WithExecutions(func(q *ent.RequestExecutionQuery) {
		if in.ExecutionID != nil {
			q.Where(requestexecution.IDEQ(*in.ExecutionID))
		}
		q.Select(requestexecution.FieldID, requestexecution.FieldChannelID, requestexecution.FieldModelID, requestexecution.FieldUpstreamModelID,
			requestexecution.FieldStatus, requestexecution.FieldResponseStatusCode, requestexecution.FieldErrorMessage, requestexecution.FieldMetricsLatencyMs,
			requestexecution.FieldRequestURL, requestexecution.FieldPassThroughApplied).Order(ent.Asc(requestexecution.FieldID)).Limit(21)
	}).Only(ctx)
	if err != nil {
		return nil, err
	}
	if in.ExecutionID != nil && len(r.Edges.Executions) == 0 {
		return nil, problem("execution not found for this request")
	}
	executions := make([]object, 0, len(r.Edges.Executions))
	for _, e := range r.Edges.Executions {
		executions = append(executions, object{"id": e.ID, "channel_id": e.ChannelID, "model_id": e.ModelID, "upstream_model_id": e.UpstreamModelID, "status": e.Status, "response_status_code": e.ResponseStatusCode, "error_message": preview(e.ErrorMessage, 400), "latency_ms": e.MetricsLatencyMs, "request_url": preview(safeURL(e.RequestURL), 300), "pass_through_applied": e.PassThroughApplied})
	}
	usageRows, err := h.DB.UsageLog.Query().Where(usagelog.RequestIDEQ(r.ID)).Select(usagelog.FieldPromptTokens, usagelog.FieldCompletionTokens, usagelog.FieldTotalTokens, usagelog.FieldTotalCost).All(ctx)
	if err != nil {
		return nil, err
	}
	var prompt, completion, total int64
	var cost float64
	for _, usage := range usageRows {
		prompt += usage.PromptTokens
		completion += usage.CompletionTokens
		total += usage.TotalTokens
		if usage.TotalCost != nil {
			cost += *usage.TotalCost
		}
	}
	return h.overview(ctx, r, executions, in, object{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": total, "total_cost": cost})
}

func (h *Handler) overview(ctx context.Context, r *ent.Request, executions []object, in requestID, usage object) (object, error) {
	select {
	case h.reads <- struct{}{}:
		defer func() { <-h.reads }()
	default:
		return nil, problem("another payload inspection is in progress; retry shortly")
	}
	requestBody := h.overviewPart(ctx, in, "request_body")
	responseBody := h.overviewPart(ctx, in, "response_body")
	chunks := h.overviewPart(ctx, in, "response_chunks")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := object{"id": r.ID, "api_key_id": r.APIKeyID, "trace_id": r.TraceID, "external_id": r.ExternalID, "created_at": r.CreatedAt, "project_id": r.ProjectID, "channel_id": r.ChannelID, "model_id": r.ModelID, "status": r.Status, "stream": r.Stream, "format": r.Format,
		"metrics": object{"latency_ms": r.MetricsLatencyMs, "ttft_ms": r.MetricsFirstTokenLatencyMs}, "usage_summary": usage, "request_body": requestBody, "response_body": responseBody,
		"response_chunks": chunks, "executions": executions, "hint": "Use inspect_request_payload with request_id, target, and char_offset for bounded detail."}
	return fitOverview(result), nil
}

func messageDirectory(items []any) object {
	directory := make([]object, 0, min(len(items), 50))
	for i, item := range items[:min(len(items), 50)] {
		m, _ := item.(map[string]any)
		if text, ok := item.(string); ok {
			m = object{"text": text}
		}
		types := []string{}
		contentLength := 0
		for _, key := range []string{"content", "text", "parts"} {
			if value, ok := m[key]; ok {
				types = append(types, contentTypes(value)...)
				contentLength += contentCharLength(value)
			}
		}
		role, _ := m["role"].(string)
		directory = append(directory, object{"index": i, "role": preview(role, 32), "content_types": types, "char_length": contentLength, "tool_call_names": toolNamesFromMessage(m)})
	}
	previewIndexes := []int{}
	if len(items) > 0 {
		previewIndexes = append(previewIndexes, 0)
	}
	for i := max(1, len(items)-2); i < len(items); i++ {
		if i < len(items) && i != 0 {
			previewIndexes = append(previewIndexes, i)
		}
	}
	previews := make([]object, 0, len(previewIndexes))
	for _, i := range previewIndexes {
		previews = append(previews, object{"index": i, "preview": preview(encode(redactJSON(items[i])), 300)})
	}
	return object{"count": len(items), "directory": directory, "directory_truncated": len(items) > 50, "previews": previews}
}

func toolNames(items []any) []string {
	out := []string{}
	for _, item := range items {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		if name == "" {
			f, _ := m["function"].(map[string]any)
			name, _ = f["name"].(string)
		}
		if name != "" {
			out = append(out, preview(name, 96))
			if len(out) == 50 {
				break
			}
		}
	}
	return out
}
func toolNamesFromMessage(m map[string]any) []string {
	if items, ok := m["tool_calls"].([]any); ok {
		return toolNames(items)
	}
	return nil
}

func contentCharLength(value any) int {
	switch v := value.(type) {
	case string:
		return utf8.RuneCountInString(v)
	case []any:
		n := 0
		for _, item := range v {
			n += contentCharLength(item)
		}
		return n
	case map[string]any:
		n := 0
		for _, key := range []string{"text", "thinking", "content", "parts", "output"} {
			n += contentCharLength(v[key])
		}
		return n
	default:
		return 0
	}
}

func contentTypes(value any) []string {
	if _, ok := value.(string); ok {
		return []string{"text"}
	}
	seen := map[string]struct{}{}
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			if kind, ok := v["type"].(string); ok && kind != "" && len(seen) < 8 {
				seen[preview(kind, 32)] = struct{}{}
			} else if v["text"] != nil {
				seen["text"] = struct{}{}
			}
			for _, item := range v {
				walk(item)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(value)
	out := make([]string, 0, len(seen))
	for kind := range seen {
		out = append(out, kind)
	}
	return out
}
func (h *Handler) inspect(ctx context.Context, in inspectInput) (object, error) {
	select {
	case h.reads <- struct{}{}:
		defer func() { <-h.reads }()
	default:
		return nil, problem("another payload inspection is in progress; retry shortly")
	}
	if in.CharOffset < 0 {
		return nil, problem("char_offset cannot be negative")
	}
	if in.ChunkOffset < 0 {
		return nil, problem("chunk_offset cannot be negative")
	}
	if in.MaxChars <= 0 {
		in.MaxChars = 8000
	}
	in.MaxChars = min(in.MaxChars, 24000)
	if in.ChunkLimit <= 0 {
		in.ChunkLimit = 10
	}
	in.ChunkLimit = min(in.ChunkLimit, 50)
	p, err := h.loadPayload(ctx, requestID{ID: in.ID, ExecutionID: in.ExecutionID}, in.Target)
	if err != nil {
		return nil, err
	}
	if p.oversized {
		return nil, payloadTooLarge
	}
	result := object{"available": p.reason == ""}
	if p.reason != "" {
		result["reason"] = p.reason
	}
	data := p.data
	if in.Target == "response_chunks" {
		count := len(p.chunks)
		start := min(in.ChunkOffset, count)
		end := min(start+in.ChunkLimit, count)
		result["chunk_count"], result["chunk_offset"], result["chunk_limit"] = count, start, in.ChunkLimit
		if end < count {
			result["next_chunk_offset"] = end
		}
		if count > 0 {
			data, err = json.Marshal(p.chunks[start:end])
			if err != nil {
				return nil, err
			}
		}
	}
	return inspectText(data, in, result), nil
}

func inspectText(data []byte, in inspectInput, result object) object {
	text := string(data)
	if json.Valid(data) {
		var decoded any
		if json.Unmarshal(data, &decoded) == nil {
			text = encode(redactJSON(decoded))
		}
	}
	if in.JSONPath != "" {
		var value any
		if json.Unmarshal([]byte(text), &value) == nil {
			value = path(value, strings.Split(in.JSONPath, "."))
			raw, _ := json.Marshal(value)
			text = string(raw)
		}
	}
	if in.ToolName != "" && len(data) > 0 {
		text = selectNamedTool(text, in.ToolName)
	}
	if in.MessageIndex != nil && len(data) > 0 {
		text = selectMessage(text, *in.MessageIndex)
	}
	text = collapseBase64(text)
	runes := []rune(text)
	start := min(in.CharOffset, len(runes))
	end := min(start+in.MaxChars, len(runes))
	result["content"], result["total_chars"], result["char_offset"], result["truncated"] = string(runes[start:end]), len(runes), start, end < len(runes)
	if end < len(runes) {
		result["next_offset"] = end
	}
	return result
}

func path(value any, parts []string) any {
	for _, part := range parts {
		switch v := value.(type) {
		case map[string]any:
			value = v[part]
		case []any:
			var i int
			if _, err := fmt.Sscan(part, &i); err != nil || i < 0 || i >= len(v) {
				return nil
			}
			value = v[i]
		default:
			return nil
		}
	}
	return value
}
func selectNamedTool(text, name string) string {
	var root map[string]any
	if json.Unmarshal([]byte(text), &root) != nil {
		return text
	}
	for _, key := range []string{"tools", "functions"} {
		items, _ := root[key].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m["name"] == name {
				return encode(m)
			}
			if function, ok := m["function"].(map[string]any); ok && function["name"] == name {
				return encode(function)
			}
		}
	}
	return "tool not found"
}

func encode(value any) string { raw, _ := json.Marshal(value); return string(raw) }

var normalizeKey = strings.NewReplacer("-", "", "_", "", ".", "")

func redactJSON(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			lower := strings.ToLower(normalizeKey.Replace(key))
			if strings.Contains(lower, "authorization") || strings.Contains(lower, "apikey") || strings.Contains(lower, "accesstoken") || strings.Contains(lower, "refreshtoken") || strings.Contains(lower, "password") || strings.Contains(lower, "secret") || strings.Contains(lower, "cookie") {
				out[key] = "[redacted]"
			} else if strings.Contains(lower, "base64") || lower == "b64json" || (lower == "data" && (v["type"] == "base64" || v["mimeType"] != nil || v["mime_type"] != nil)) {
				out[key] = "[omitted base64]"
			} else {
				out[key] = redactJSON(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactJSON(item)
		}
		return out
	default:
		return value
	}
}
func selectMessage(text string, index int) string {
	var value map[string]any
	if json.Unmarshal([]byte(text), &value) != nil {
		return text
	}
	for _, key := range []string{"messages", "input", "contents"} {
		if list, ok := value[key].([]any); ok {
			if index < 0 || index >= len(list) {
				return "message index out of range"
			}
			raw, _ := json.Marshal(list[index])
			return string(raw)
		}
	}
	return "no messages, input, or contents array found"
}

var base64Run = regexp.MustCompile(`(?i)data:[^,\s"'\\]*,[^\s"'\\]*|[A-Za-z0-9+/_-]{128,}={0,2}`)

func collapseBase64(text string) string {
	return base64Run.ReplaceAllStringFunc(text, func(raw string) string {
		if strings.EqualFold(raw[:5], "data:") {
			return "[omitted data URL]"
		}
		return fmt.Sprintf("[omitted base64, ~%d bytes]", len(raw)*3/4)
	})
}
