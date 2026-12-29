// 职责: 为 Command Code 渠道出站转换器注入稳定的 CommandCode-Session-Id 请求头。
// 关联文件:
//   llm/transformer/commandcode/headers.go
//   llm/transformer/shared/session.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   /v1/systemone（Decision）与图片生成接口无需注入会话头；包装器需保留底层转换器的 CustomizeExecutor、FinalizeTransportRequest、Stop 能力。

package commandcode

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// sessionHeaderOutbound adds Command Code's required session header to an outbound transformer.
type sessionHeaderOutbound struct {
	transformer.Outbound
}

// sessionHeaderCustomizedOutbound preserves customized executor behavior for
// outbounds such as OpenAI Responses while adding Command Code session headers.
type sessionHeaderCustomizedOutbound struct {
	*sessionHeaderOutbound

	customizer pipeline.ChannelCustomizedExecutor
}

// WithSessionHeader decorates an outbound transformer so every Command Code
// chat, responses, or messages request carries a valid CommandCode-Session-Id header.
func WithSessionHeader(outbound transformer.Outbound) transformer.Outbound {
	if outbound == nil {
		return nil
	}

	wrapped := &sessionHeaderOutbound{Outbound: outbound}
	if customizer, ok := outbound.(pipeline.ChannelCustomizedExecutor); ok {
		return &sessionHeaderCustomizedOutbound{
			sessionHeaderOutbound: wrapped,
			customizer:            customizer,
		}
	}

	return wrapped
}

func (t *sessionHeaderOutbound) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	httpReq, err := t.Outbound.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}

	setSessionHeader(ctx, llmReq, httpReq)

	return httpReq, nil
}

// FinalizeTransportRequest forwards transport cleanup when supported.
func (t *sessionHeaderOutbound) FinalizeTransportRequest(request *httpclient.Request) *httpclient.Request {
	if finalizer, ok := t.Outbound.(transformer.TransportRequestFinalizer); ok {
		return finalizer.FinalizeTransportRequest(request)
	}

	return request
}

// Stop releases resources owned by the wrapped outbound when supported.
func (t *sessionHeaderOutbound) Stop() {
	if stoppable, ok := t.Outbound.(interface{ Stop() }); ok {
		stoppable.Stop()
	}
}

// CustomizeExecutor forwards executor customization to the wrapped outbound.
func (t *sessionHeaderCustomizedOutbound) CustomizeExecutor(executor pipeline.Executor) pipeline.Executor {
	return t.customizer.CustomizeExecutor(executor)
}

func setSessionHeader(ctx context.Context, llmReq *llm.Request, httpReq *httpclient.Request) {
	if httpReq == nil || !requiresSessionHeader(llmReq) {
		return
	}

	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}

	httpReq.Headers.Set(SessionHeader, resolveSessionID(ctx, llmReq))
}

func requiresSessionHeader(llmReq *llm.Request) bool {
	if llmReq == nil {
		return true
	}

	return llmReq.APIFormat != llm.APIFormatTypeSafeSystemOne && llmReq.RequestType != llm.RequestTypeImage
}

func resolveSessionID(ctx context.Context, llmReq *llm.Request) string {
	if llmReq != nil {
		if sessionID := sessionIDFromRequest(llmReq); sessionID != "" {
			return sessionID
		}
	}

	if sessionID, ok := shared.GetSessionID(ctx); ok {
		if sessionID = normalizeSessionID(sessionID); sessionID != "" {
			return sessionID
		}
	}

	return uuid.NewString()
}

func sessionIDFromRequest(llmReq *llm.Request) string {
	if llmReq.RawRequest != nil {
		if sessionID := GetSessionIDFromHeaders(llmReq.RawRequest.Headers); sessionID != "" {
			return sessionID
		}
	}

	if llmReq.PromptCacheKey != nil {
		return normalizeSessionID(*llmReq.PromptCacheKey)
	}

	return ""
}
