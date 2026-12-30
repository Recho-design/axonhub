package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// Process executes the non-streaming LLM pipeline
// Steps: outbound transform -> HTTP request -> outbound response transform -> inbound response transform.
func (p *pipeline) notStream(
	ctx context.Context,
	executor Executor,
	request *httpclient.Request,
) (*httpclient.Response, error) {
	httpResp, err := executor.Do(ctx, request)
	if err != nil {
		// Apply error response middlewares
		p.applyRawErrorResponseMiddlewares(ctx, err)

		if httpErr, ok := errors.AsType[*httpclient.Error](err); ok {
			return nil, WrapUpstreamError(p.Outbound.TransformError(ctx, httpErr))
		}

		return nil, WrapUpstreamError(fmt.Errorf("failed to do request: %w", err))
	}

	// Apply raw response middlewares
	httpResp, err = p.applyRawResponseMiddlewares(ctx, httpResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, fmt.Errorf("failed to apply raw response middlewares: %w", err)
	}
	responseHeaders := httpclient.MergeForwardResponseHeaders(nil, httpResp.Headers)

	llmResp, err := p.Outbound.TransformResponse(ctx, httpResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, WrapUpstreamError(fmt.Errorf("failed to transform response: %w", err))
	}

	// Apply LLM response middlewares
	llmResp, err = p.applyLlmResponseMiddlewares(ctx, llmResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, fmt.Errorf("failed to apply llm response middlewares: %w", err)
	}

	if p.emptyResponseDetection && !hasResponseContent(llmResp) {
		p.applyRawErrorResponseMiddlewares(ctx, ErrEmptyResponse)

		return nil, ErrEmptyResponse
	}

	// Some providers answer with HTTP 200 and put the upstream error text into the
	// assistant content. Such a response must not reach the caller: fail the
	// attempt so the retry flow can try another channel or model.
	if match := p.contentErrorMatcher.DetectContentError(llmResp); match != nil {
		slog.WarnContext(ctx, "non-streaming response content matched an error pattern",
			slog.String("pattern", match.Pattern),
			slog.Bool("regex", match.Regex),
			slog.String("content_preview", match.ContentPreview()),
		)

		finalResp, transformErr := p.Inbound.TransformResponse(ctx, withTransformerMetadata(request.TransformerMetadata, llmResp))
		body := httpResp.Body
		if transformErr == nil && finalResp != nil && len(finalResp.Body) > 0 {
			body = finalResp.Body
		}
		err := WrapContentErrorMatchWithBody(match, body)
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, err
	}

	slog.DebugContext(ctx, "LLM response", slog.Any("response", llmResp))

	llmResp = withTransformerMetadata(request.TransformerMetadata, llmResp)
	finalResp, err := p.Inbound.TransformResponse(ctx, llmResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, fmt.Errorf("failed to transform final response: %w", err)
	}
	preserveCodexTurnStateHeader(finalResp, httpResp)

	// Apply inbound raw response middlewares after final response transformation
	finalResp, err = p.applyInboundRawResponseMiddlewares(ctx, finalResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, fmt.Errorf("failed to apply inbound raw response middlewares: %w", err)
	}
	finalResp.Headers = httpclient.MergeForwardResponseHeaders(finalResp.Headers, responseHeaders)

	return finalResp, nil
}

func (p *pipeline) autoAggregateStream(
	ctx context.Context,
	executor Executor,
	request *httpclient.Request,
) (*httpclient.Response, error) {
	inboundStream, err := p.stream(ctx, executor, request, 0)
	if err != nil {
		return nil, err
	}
	defer inboundStream.Close()
	upstreamHeaders := httpclient.GetResponseHeaders(inboundStream)

	chunks := make([]*httpclient.StreamEvent, 0, 8)
	for inboundStream.Next() {
		event := inboundStream.Current()
		if event != nil {
			chunks = append(chunks, event)
		}
	}

	if err := inboundStream.Err(); err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, err
	}

	body, err := p.aggregateStreamBody(ctx, chunks)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, err
	}

	responseHeaders := aggregatedResponseHeaders(upstreamHeaders, chunks)
	resp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Headers:    responseHeaders,
		Body:       body,
	}

	resp, err = p.applyInboundRawResponseMiddlewares(ctx, resp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, fmt.Errorf("failed to apply inbound raw response middlewares: %w", err)
	}
	resp.Headers = httpclient.MergeForwardResponseHeaders(resp.Headers, responseHeaders)
	if observer, ok := inboundStream.(streams.DeliveryAcknowledger); ok {
		observer.AcknowledgeDelivery()
	}

	return resp, nil
}

func (p *pipeline) aggregateStreamBody(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, error) {
	if len(chunks) == 0 {
		return nil, ErrEmptyStreamChunks
	}
	body, _, err := p.Inbound.AggregateStreamChunks(ctx, chunks)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, ErrEmptyAggregatedBody
	}

	// Aggregation produces the client body directly, bypassing notStream's
	// llm.Response check. Reject it before any middleware publishes success.
	if match := p.contentErrorMatcher.DetectContentErrorInBody(body); match != nil {
		slog.WarnContext(ctx, "auto-aggregated response content matched an error pattern",
			slog.String("pattern", match.Pattern),
			slog.Bool("regex", match.Regex),
		)
		return nil, WrapContentErrorMatchWithBody(match, body)
	}

	return body, nil
}

func aggregatedResponseHeaders(upstreamHeaders http.Header, chunks []*httpclient.StreamEvent) http.Header {
	responseHeaders := http.Header{
		"Content-Type":  []string{"application/json"},
		"Cache-Control": []string{"no-cache"},
	}
	responseHeaders = httpclient.MergeForwardResponseHeaders(responseHeaders, upstreamHeaders)
	for _, chunk := range chunks {
		if chunk == nil {
			continue
		}
		if value := chunk.Headers.Get("X-Codex-Turn-State"); value != "" {
			responseHeaders.Set("X-Codex-Turn-State", value)
			break
		}
	}

	return responseHeaders
}

func preserveCodexTurnStateHeader(dst, src *httpclient.Response) {
	if dst == nil || src == nil {
		return
	}
	if value := src.Headers.Get("X-Codex-Turn-State"); value != "" {
		if dst.Headers == nil {
			dst.Headers = make(http.Header)
		}
		dst.Headers.Set("X-Codex-Turn-State", value)
	}
}
