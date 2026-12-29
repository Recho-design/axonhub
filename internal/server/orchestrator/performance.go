package orchestrator

import (
	"context"
	"errors"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
)

const errorMatchBodyLimit = 8 * 1024

// withPerformanceRecording creates a unified middleware that handles all performance tracking.
// It initializes metrics, tracks first token in streams, and records final metrics.
func withPerformanceRecording(outbound *PersistentOutboundTransformer) pipeline.Middleware {
	return &performanceRecording{
		outbound: outbound,
	}
}

// performanceRecording is a unified middleware that handles all performance tracking.
type performanceRecording struct {
	pipeline.DummyMiddleware

	outbound *PersistentOutboundTransformer
}

func (m *performanceRecording) Name() string {
	return "record-performance"
}

func (m *performanceRecording) OnInboundLlmRequest(ctx context.Context, request *llm.Request) (*llm.Request, error) {
	if m.outbound.state.Perf == nil {
		m.outbound.state.Perf = &biz.PerformanceRecord{}
	}

	if request.Stream != nil {
		m.outbound.state.Perf.Stream = *request.Stream
	} else {
		m.outbound.state.Perf.Stream = false
	}

	return request, nil
}

func (m *performanceRecording) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	// Initialize performance metrics at the start of request
	channel := m.outbound.GetCurrentChannel()
	if channel == nil {
		return request, nil
	}

	// Preserve Stream flag from existing PerformanceRecord (set in OnInboundLlmRequest)
	var streamFlag bool
	if m.outbound.state.Perf != nil {
		streamFlag = m.outbound.state.Perf.Stream
	}

	// Create a new PerformanceRecord instance for each request.
	perf := biz.PerformanceRecord{}
	perf.StartTime = time.Now()
	perf.ChannelID = channel.ID
	perf.Model = m.outbound.GetCurrentModelID()
	perf.AttemptSeq = m.outbound.state.AttemptSeq
	perf.Success = false
	perf.RequestCompleted = false
	perf.Stream = streamFlag

	// Get the API key used for this request from context (set by TraceStickyKeyProvider).
	// OAuth channels authenticate from Credentials.OAuth and never pass through the
	// key provider, so they carry no context key. Identify them by the fixed OAuth
	// credential ref instead, which lets auto-disable and scheduled recovery treat an
	// OAuth channel as an ordinary one-credential channel.
	if apiKey, ok := contexts.GetChannelAPIKey(ctx); ok {
		perf.APIKey = apiKey
	} else if channel.Credentials.IsOAuth() {
		perf.APIKey = objects.OAuthCredentialRef
	}

	m.outbound.state.Perf = &perf

	log.Debug(ctx, "Started performance tracking",
		log.Int("channel_id", channel.ID),
		log.String("channel_name", channel.Name),
	)

	return request, nil
}

func (m *performanceRecording) OnOutboundRawResponse(ctx context.Context, response *httpclient.Response) (*httpclient.Response, error) {
	return response, nil
}

func (m *performanceRecording) OnOutboundLlmResponse(ctx context.Context, response *llm.Response) (*llm.Response, error) {
	if m.outbound.state.Perf == nil {
		return response, nil
	}

	if response != nil && response.Usage != nil {
		if tokenCount := response.Usage.GetCompletionTokens(); tokenCount != nil && *tokenCount > 0 {
			m.outbound.state.Perf.CompletionTokens = *tokenCount
		}
	}

	m.outbound.state.Perf.MarkSuccess()

	return response, nil
}

// Publish only after content validation. A premature success would reset the
// failure counter before every HTTP 200 response containing an upstream error.
func (m *performanceRecording) OnInboundRawResponse(ctx context.Context, response *httpclient.Response) (*httpclient.Response, error) {
	state := m.outbound.state
	if response != nil && state.Perf != nil && state.Perf.AttemptSeq == state.AttemptSeq && state.Perf.Success {
		publishPerformance(ctx, state, state.Perf)
	}
	return response, nil
}

func (m *performanceRecording) OnOutboundRawStream(ctx context.Context, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*httpclient.StreamEvent], error) {
	return stream, nil
}

func (m *performanceRecording) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	// The record is published by outbound finalization, once the aggregated body
	// has been inspected for content errors. Publishing on stream close would
	// report the terminal-event success before that inspection runs.
	return &recordPerformanceStream{
		stream: stream,
		state:  m.outbound.state,
	}, nil
}

func (m *performanceRecording) OnOutboundRawError(ctx context.Context, err error) {
	if isLocalAdmissionError(err) || errors.Is(err, errSkipCandidateByCircuitBreaker) {
		return
	}
	m.outbound.state.rawChannelFailure = m.outbound.skipFailedChannel(err)
	// Record performance metrics for failed requests
	if m.outbound.state.Perf == nil {
		return
	}

	perf := m.outbound.state.Perf
	if perf.AttemptSeq != m.outbound.state.AttemptSeq {
		// Pre-request middlewares can fail before this attempt installs its own
		// record. Never overwrite an earlier attempt's outcome.
		return
	}

	if errors.Is(err, context.Canceled) {
		perf.MarkCanceled()
	} else {
		errorCode := ExtractErrorCode(err)
		perf.MarkFailedWithMessage(errorCode, extractErrorMessageForMatching(err))
		// A buffered response can fail after its upstream stream reached a
		// successful terminal event. Preserve the rejection through stream close.
		if !perf.Stream && errors.Is(err, pipeline.ErrContentErrorMatch) {
			m.outbound.state.ContentErrorMatched = true
			m.outbound.state.ContentErrorMessage = perf.ErrorMessage
		}
		recordStickyOutcome(ctx, m.outbound.state, perf, false)
	}

	// Stream finalization may already have published this attempt. The helper
	// keeps the same-outcome duplicate out while still letting a success that
	// was marked before content detection be overridden by the failure.
	publishPerformance(ctx, m.outbound.state, perf)
}

// Read the target from the attempt snapshot, never from a later retry's cursor.
func recordStickyOutcome(ctx context.Context, state *PersistenceState, perf *biz.PerformanceRecord, success bool) {
	if state == nil || perf == nil || perf.AttemptSeq != state.AttemptSeq || perf.Canceled {
		return
	}
	if success && (!perf.Success || state.ContentErrorMatched) {
		return
	}
	apiKeyID := 0
	if state.APIKey != nil {
		apiKeyID = state.APIKey.ID
	}
	target := biz.StickyTarget{ChannelID: perf.ChannelID, ActualModel: perf.Model}
	updateStickyTarget(ctx, state.RequestService, state.RoutingPolicy, apiKeyID, state.OriginalModel, target, success)
}

func updateStickyTarget(ctx context.Context, service *biz.RequestService, policy EffectiveRoutingPolicy, apiKeyID int, requestedModel string, target biz.StickyTarget, success bool) {
	if service == nil || target.ChannelID <= 0 || target.ActualModel == "" || policy.TraceStickyMode != biz.TraceStickyPreferPreviousChannel {
		return
	}
	traceID, threadID := stickySessionIDs(ctx)
	if traceID > 0 || threadID > 0 || !supportsAPIKeySticky(policy.LoadBalancerStrategy) {
		apiKeyID = 0
	}
	if traceID == 0 && threadID == 0 && apiKeyID == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if success {
		service.CacheStickyTarget(ctx, traceID, threadID, apiKeyID, requestedModel, target)
	} else {
		service.ClearStickyTarget(ctx, traceID, threadID, apiKeyID, requestedModel, target)
	}
}

// recordPerformanceStream records performance metrics for a stream of responses.
type recordPerformanceStream struct {
	stream  streams.Stream[*llm.Response]
	state   *PersistenceState
	onClose func()
	closed  bool

	firstTokenSet     bool
	reasoningStartSet bool
	reasoningEndSet   bool
}

func (s *recordPerformanceStream) Current() *llm.Response {
	event := s.stream.Current()
	if event == nil {
		return event
	}

	if !s.firstTokenSet && s.state.Perf != nil && hasMeaningfulStreamOutput(event) {
		s.state.Perf.MarkFirstToken()
		s.firstTokenSet = true
	}

	if s.state.Perf != nil && len(event.Choices) > 0 {
		delta := event.Choices[0].Delta
		if delta != nil {
			if delta.ReasoningContent != nil && *delta.ReasoningContent != "" {
				if !s.reasoningStartSet {
					s.state.Perf.MarkReasoningStart()
					s.reasoningStartSet = true
				}
			} else if (delta.Content.Content != nil && *delta.Content.Content != "") || len(delta.Content.MultipleContent) > 0 || len(delta.ToolCalls) > 0 {
				if s.reasoningStartSet && !s.reasoningEndSet {
					s.state.Perf.MarkReasoningEnd()
					s.reasoningEndSet = true
				}
			}
		}
	}

	if tokenCount := event.Usage.GetCompletionTokens(); tokenCount != nil && *tokenCount > 0 {
		s.state.Perf.CompletionTokens = *tokenCount
	}

	return event
}

// hasMeaningfulStreamOutput reports whether a normalized stream event contains
// model output. Provider lifecycle events (for example Anthropic's
// message_start) may carry usage snapshots but do not count as the first token.
func hasMeaningfulStreamOutput(event *llm.Response) bool {
	if event == nil {
		return false
	}

	for _, choice := range event.Choices {
		delta := choice.Delta
		if delta == nil {
			continue
		}

		if delta.Content.Content != nil && *delta.Content.Content != "" ||
			len(delta.Content.MultipleContent) > 0 ||
			len(delta.ToolCalls) > 0 ||
			delta.ReasoningContent != nil && *delta.ReasoningContent != "" ||
			delta.Reasoning != nil && *delta.Reasoning != "" ||
			len(delta.ReasoningItems) > 0 ||
			len(delta.InlineToolResults) > 0 ||
			delta.Audio != nil ||
			delta.Refusal != "" {
			return true
		}
	}

	return false
}

func (s *recordPerformanceStream) Next() bool {
	return s.stream.Next()
}

func (s *recordPerformanceStream) Close() error {
	if s.closed {
		return nil
	}

	s.closed = true
	if s.onClose != nil {
		s.onClose()
	}

	return s.stream.Close()
}

// publishPerformance submits the current attempt's completed record to the
// metrics worker at most once per attempt and outcome. Stream finalization and
// the pipeline error callback can both observe the same attempt — for example
// when preReadLlmStream closes the stream and then reports the error — so an
// unconditional enqueue would count one attempt twice. A changed outcome is
// still published: the non-streaming content-error path marks the response
// successful first and reclassifies it as failed afterwards.
//
// The queued value is a snapshot. The worker is asynchronous, so a later
// reclassification of the same record must not rewrite an outcome that was
// already submitted.
func publishPerformance(ctx context.Context, state *PersistenceState, perf *biz.PerformanceRecord) {
	if state == nil || state.ChannelService == nil || perf == nil || !perf.RequestCompleted {
		return
	}

	state.perfPublishMu.Lock()
	if state.perfPublished && state.perfPublishedSeq == perf.AttemptSeq &&
		state.perfPublishedResult == perf.Success {
		state.perfPublishMu.Unlock()
		return
	}
	state.perfPublished = true
	state.perfPublishedSeq = perf.AttemptSeq
	state.perfPublishedResult = perf.Success
	snapshot := *perf
	state.perfPublishMu.Unlock()

	state.ChannelService.AsyncRecordPerformance(ctx, &snapshot)
}

func (s *recordPerformanceStream) Err() error {
	return s.stream.Err()
}

// ExtractErrorCode classifies failures for performance records and auto-disable rules.
func ExtractErrorCode(err error) int {
	if errors.Is(err, pipeline.ErrContentErrorMatch) {
		return pipeline.StatusCodeContentError
	}

	// Check if error is an HTTP error
	httpErr := &httpclient.Error{}
	if errors.As(err, &httpErr) {
		code := httpErr.StatusCode
		return code
	}

	// Default to 500
	return 500
}

func extractErrorMessageForMatching(err error) string {
	message := ExtractErrorMessage(err)
	httpErr := &httpclient.Error{}
	if !errors.As(err, &httpErr) || len(httpErr.Body) == 0 {
		return message
	}

	body := httpErr.Body
	if len(body) > errorMatchBodyLimit {
		body = body[:errorMatchBodyLimit]
	}

	return message + "\n" + string(body)
}

type NoopPerformanceRecording struct {
	pipeline.DummyMiddleware
}

func (m *NoopPerformanceRecording) Name() string {
	return "noop-performance"
}
