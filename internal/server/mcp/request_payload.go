// 职责: 按请求或执行记录读取受限的原始正文和流式事件，供概览和分页检查共用。
// 关联文件:
//
//	internal/server/mcp/tools_requests.go
//	internal/server/mcp/request_overview.go
//	internal/server/biz/request.go
//	internal/server/biz/request_body_chunks.go
//
// 注意事项: 正文大小和读取范围必须在同一条查询内确定，避免请求完成时读入超限内容。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm"
)

const payloadTooLarge = problem("payload exceeds the 20 MiB inspection limit")

type payloadRow struct {
	ID            int    `sql:"id"`
	ProjectID     int    `sql:"project_id"`
	DataStorageID int    `sql:"data_storage_id"`
	Status        string `sql:"status"`
	Stream        bool   `sql:"stream"`
	Format        string `sql:"format"`
	Chunked       bool   `sql:"request_body_chunked"`
	Size          int    `sql:"payload_size"`
	Data          []byte `sql:"payload_data"`
}

type payload struct {
	data      []byte
	chunks    []objects.JSONRawMessage
	reason    string
	oversized bool
}

func (h *Handler) payloadRow(ctx context.Context, in requestID, target string) (payloadRow, error) {
	switch target {
	case "request_body", "response_body", "response_chunks", "request_headers", "response_headers":
	default:
		return payloadRow{}, problem("unsupported payload target")
	}
	selectBounded := func(s *sql.Selector) {
		field := s.C(target)
		size := "LENGTH(" + field + ")"
		switch s.Dialect() {
		case "postgres":
			field += "::text"
			size = "octet_length(" + field + ")"
		case "sqlite3":
			size = "LENGTH(CAST(" + field + " AS BLOB))"
		}
		s.AppendSelectAs("COALESCE("+size+",0)", "payload_size")
		s.AppendSelectAs(fmt.Sprintf("CASE WHEN %s > %d THEN SUBSTR(%s,1,2048) ELSE %s END", size, maxInspectableBody, field, field), "payload_data")
	}
	var rows []payloadRow
	var err error
	q := h.DB.Request.Query().Where(request.IDEQ(in.ID))
	if in.ExecutionID == nil {
		err = q.Select(request.FieldID, request.FieldProjectID, request.FieldDataStorageID, request.FieldStatus,
			request.FieldFormat, request.FieldStream, request.FieldRequestBodyChunked).Modify(selectBounded).Scan(ctx, &rows)
	} else {
		if _, err := q.OnlyID(ctx); err != nil {
			return payloadRow{}, err
		}
		err = h.DB.RequestExecution.Query().Where(requestexecution.IDEQ(*in.ExecutionID), requestexecution.RequestIDEQ(in.ID)).
			Select(requestexecution.FieldID, requestexecution.FieldProjectID, requestexecution.FieldDataStorageID, requestexecution.FieldStatus,
				requestexecution.FieldFormat, requestexecution.FieldStream, requestexecution.FieldRequestBodyChunked).Modify(selectBounded).Scan(ctx, &rows)
	}
	if err != nil {
		return payloadRow{}, err
	}
	if len(rows) != 1 {
		return payloadRow{}, problem("request or execution not found")
	}
	return rows[0], nil
}

func (h *Handler) loadPayload(ctx context.Context, in requestID, target string) (payload, error) {
	row, err := h.payloadRow(ctx, in, target)
	if err != nil {
		return payload{}, err
	}
	if target == "response_chunks" && !row.Stream {
		return payload{reason: "non-streaming request or execution"}, nil
	}
	realtime := in.ExecutionID == nil && row.Format == llm.APIFormatOpenAIRealtime.String() && target == "response_body"
	if target == "response_body" && !realtime && row.Status != string(request.StatusCompleted) {
		return payload{reason: "response body is unavailable because the request or execution has not completed successfully"}, nil
	}
	live := target == "response_chunks" && row.Status == string(request.StatusProcessing)
	chunked := target == "request_body" && row.Chunked
	if !live && !realtime && !chunked && target != "request_headers" && target != "response_headers" {
		if err := h.checkStorage(ctx, row.DataStorageID); err != nil {
			return payload{}, err
		}
	}
	if row.Size > maxInspectableBody && !live {
		return payload{oversized: true, data: row.Data}, nil
	}
	return h.resolvePayload(ctx, in, target, row)
}

func (h *Handler) resolvePayload(ctx context.Context, in requestID, target string, row payloadRow) (payload, error) {
	r := &ent.Request{ID: in.ID, ProjectID: row.ProjectID, DataStorageID: row.DataStorageID, Status: request.Status(row.Status),
		Stream: row.Stream, Format: row.Format, RequestBodyChunked: row.Chunked}
	var e *ent.RequestExecution
	if in.ExecutionID != nil {
		e = &ent.RequestExecution{ID: row.ID, RequestID: in.ID, ProjectID: row.ProjectID, DataStorageID: row.DataStorageID,
			Status: requestexecution.Status(row.Status), Stream: row.Stream, Format: row.Format, RequestBodyChunked: row.Chunked}
	}
	if target == "response_chunks" {
		return h.loadChunks(ctx, r, e, row.Data, r.Status == request.StatusProcessing)
	}
	data := row.Data
	if target == "request_body" && row.Chunked {
		return h.loadChunkedBody(ctx, r, e, data)
	}
	if target == "response_body" {
		var err error
		if e == nil {
			r.ResponseBody = data
			data, err = h.Requests.LoadResponseBody(ctx, r)
		} else {
			e.ResponseBody = data
			data, err = h.Requests.LoadRequestExecutionResponseBody(ctx, e)
		}
		if err != nil {
			return payload{}, err
		}
	}
	return bodyPayload(data), nil
}

func (h *Handler) checkStorage(ctx context.Context, id int) error {
	if ent.FromContext(ctx) == nil {
		ctx = ent.NewContext(ctx, h.DB)
	}
	var storage *ent.DataStorage
	var err error
	if id == 0 {
		storage, err = h.Requests.DataStorageService.GetPrimaryDataStorage(ctx)
	} else {
		storage, err = h.Requests.DataStorageService.GetDataStorageByID(ctx, id)
	}
	if err != nil {
		return problem("request storage configuration is unavailable")
	}
	if storage != nil && !storage.Primary {
		return problem("payload is in external storage; bounded streaming access is unavailable, so it was not loaded")
	}
	return nil
}

func bodyPayload(data []byte) payload {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, xjson.EmptyJSONRawMessage) || bytes.Equal(trimmed, []byte("null")) ||
		bytes.Equal(trimmed, []byte(`""`)) || (trimmed[0] == '{' && bytes.Equal(bytes.TrimSpace(trimmed[1:]), []byte("}"))) ||
		(trimmed[0] == '[' && bytes.Equal(bytes.TrimSpace(trimmed[1:]), []byte("]"))) {
		return payload{reason: "payload was not stored, was cleared, or contains only an empty placeholder"}
	}
	return payload{data: data, oversized: len(data) > maxInspectableBody}
}

func (h *Handler) loadChunkedBody(ctx context.Context, r *ent.Request, e *ent.RequestExecution, manifest []byte) (payload, error) {
	var metadata struct {
		Size int `json:"size"`
	}
	if len(manifest) > 4096 || json.Unmarshal(manifest, &metadata) != nil || metadata.Size <= 0 {
		return payload{}, problem("invalid request body manifest")
	}
	if metadata.Size > maxInspectableBody {
		requestID, executionID := r.ID, 0
		if e != nil {
			requestID, executionID = 0, e.ID
		}
		prefix, err := h.Requests.LoadRequestBodyPrefix(ctx, r.ProjectID, requestID, executionID)
		if err != nil {
			return payload{}, problem("request body exceeds 20 MiB and its prefix is unavailable")
		}
		return payload{oversized: true, data: prefix}, nil
	}
	var data []byte
	var err error
	if e == nil {
		r.RequestBody = manifest
		data, err = h.Requests.LoadRequestBody(ctx, r)
	} else {
		e.RequestBody = manifest
		data, err = h.Requests.LoadRequestExecutionRequestBody(ctx, e)
	}
	if err != nil {
		return payload{}, err
	}
	return bodyPayload(data), nil
}

func (h *Handler) loadChunks(ctx context.Context, r *ent.Request, e *ent.RequestExecution, data []byte, live bool) (payload, error) {
	var chunks []objects.JSONRawMessage
	if !live && len(data) > 0 && json.Unmarshal(data, &chunks) != nil {
		return payload{}, problem("invalid stored response chunks")
	}
	var err error
	if e == nil {
		r.ResponseChunks = chunks
		chunks, err = h.Requests.LoadResponseChunks(ctx, r)
	} else {
		e.ResponseChunks = chunks
		chunks, err = h.Requests.LoadRequestExecutionResponseChunks(ctx, e)
	}
	if err != nil {
		return payload{}, err
	}
	if len(chunks) == 0 {
		if live {
			return payload{reason: "no live chunks are available yet"}, nil
		}
		if enabled, err := h.System.StoreChunks(ctx); err == nil && !enabled {
			return payload{reason: "response chunk storage is disabled"}, nil
		}
		return payload{reason: "no stored chunks remain; they may have been cleaned up or never recorded"}, nil
	}
	size := 0
	for _, chunk := range chunks {
		size += len(chunk)
		if size > maxInspectableBody {
			return payload{}, payloadTooLarge
		}
	}
	return payload{chunks: chunks}, nil
}
