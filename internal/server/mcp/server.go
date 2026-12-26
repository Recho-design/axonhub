// 职责: 创建无状态 MCP 服务，统一注册工具并控制错误输出。
// 关联文件:
//
//	internal/server/routes.go
//	internal/server/mcp/auth.go
//	internal/server/mcp/tools_channels.go
//	internal/server/mcp/tools_models.go
//	internal/server/mcp/tools_requests.go
//
// 注意事项: 反向代理可能以本机地址回源并保留公网 Host，访问控制由网关负责。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type Services struct {
	fx.In
	DB       *ent.Client
	System   *biz.SystemService
	Channels *biz.ChannelService
	Keys     *biz.APIKeyService
	Models   *biz.ModelService
	Requests *biz.RequestService
}

type Handler struct {
	DB       *ent.Client
	System   *biz.SystemService
	Channels *biz.ChannelService
	Keys     *biz.APIKeyService
	Models   *biz.ModelService
	Requests *biz.RequestService

	transport http.Handler
	failures  failureLimiter
	checks    chan struct{}
	reads     chan struct{}
}

func NewHandler(s Services) *Handler {
	h := &Handler{
		DB:       s.DB,
		System:   s.System,
		Channels: s.Channels,
		Keys:     s.Keys,
		Models:   s.Models,
		Requests: s.Requests,
		checks:   make(chan struct{}, 4),
		reads:    make(chan struct{}, 2),
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "axonhub", Version: "1.0.0"}, nil)
	h.channelTools(server)
	h.keyTools(server)
	h.modelTools(server)
	h.requestTools(server)
	h.transport = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, DisableLocalhostProtection: true, MaxRequestBodyBytes: 4 << 20,
	})
	return h
}

type object = map[string]any
type problem string

func (p problem) Error() string { return string(p) }

// Never echo provider errors or duplicate a one-time key in two result channels.
func add[I any](s *mcp.Server, name, description string, fn func(context.Context, I) (object, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, any, error) {
		out, err := fn(ctx, in)
		if err != nil {
			var safe problem
			switch {
			case errors.As(err, &safe):
				return nil, nil, safe
			case ent.IsNotFound(err):
				return nil, nil, problem("record not found")
			case errors.Is(err, context.DeadlineExceeded):
				return nil, nil, problem("deadline exceeded; check current state before retrying")
			default:
				log.Warn(ctx, "MCP operation failed", log.String("tool", name))
				return nil, nil, problem("operation failed; check field values, permissions and current record before retrying")
			}
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, nil, problem("result encoding failed")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil, nil
	})
}

type Pagination struct {
	Page  int `json:"page,omitempty" jsonschema:"One-based page number, default 1"`
	Limit int `json:"limit,omitempty" jsonschema:"Rows per page, default 20, maximum 100"`
}

func (p Pagination) bounds() (int, int) {
	if p.Limit <= 0 {
		p.Limit = 20
	}
	size := min(p.Limit, 100)
	return (min(max(p.Page, 1), 1000000) - 1) * size, size
}

func page(items []object, limit int) object {
	return object{"items": items[:min(len(items), limit)], "has_more": len(items) > limit}
}

// Only used inside a transaction. SQLite already serializes writers.
func lockRow(s *sql.Selector) {
	if s.Dialect() != dialect.SQLite {
		s.ForUpdate()
	}
}

func decodeObject(in object, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return problem("invalid JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return problem("unknown or invalid field; use the documented JSON shape")
	}
	return nil
}
