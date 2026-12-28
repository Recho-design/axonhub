package orchestrator

import (
	"context"
	"errors"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
)

func withModelCircuitBreaker(outbound *PersistentOutboundTransformer, modelCircuitBreaker *biz.ModelCircuitBreaker) pipeline.Middleware {
	return &modelCircuitBreakerTracker{
		outbound:            outbound,
		modelCircuitBreaker: modelCircuitBreaker,
	}
}

type modelCircuitBreakerTracker struct {
	pipeline.DummyMiddleware

	outbound            *PersistentOutboundTransformer
	modelCircuitBreaker *biz.ModelCircuitBreaker

	probeActive      bool
	probeChannelID   int
	probeModelID     string
	attemptChannelID int
	attemptModelID   string
	attemptSeq       uint64
	streamOwned      bool
	finished         bool
}

func (m *modelCircuitBreakerTracker) Name() string {
	return "model-circuit-breaker-tracker"
}

func (m *modelCircuitBreakerTracker) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	if !m.shouldTrack() {
		return request, nil
	}

	m.captureAttempt()
	channelID, modelID := m.attemptChannelID, m.attemptModelID
	if channelID == 0 || modelID == "" {
		return request, nil
	}
	m.outbound.circuit = m

	stats := m.modelCircuitBreaker.GetModelCircuitBreakerStats(ctx, channelID, modelID)
	if stats == nil || stats.State != biz.StateOpen {
		return request, nil
	}

	if !m.modelCircuitBreaker.TryBeginProbe(ctx, channelID, modelID) {
		log.Debug(ctx, "skipping candidate by circuit breaker: probe conditions not met or another probe in progress",
			log.Int("channel_id", channelID),
			log.String("model_id", modelID),
		)

		return nil, errSkipCandidateByCircuitBreaker
	}

	m.probeActive = true
	m.probeChannelID = channelID
	m.probeModelID = modelID

	return request, nil
}

func (m *modelCircuitBreakerTracker) captureAttempt() {
	m.attemptSeq = m.outbound.state.AttemptSeq
	m.finished, m.streamOwned = false, false
	m.attemptChannelID = 0
	if ch := m.outbound.GetCurrentChannel(); ch != nil {
		m.attemptChannelID = ch.ID
	}
	m.attemptModelID = m.outbound.GetCurrentModelID()
	if m.attemptModelID == "" {
		m.attemptModelID = m.outbound.GetRequestedModel()
	}
}

// Standalone middleware users have no managed inbound finalization callback.
func (m *modelCircuitBreakerTracker) OnOutboundLlmResponse(ctx context.Context, response *llm.Response) (*llm.Response, error) {
	if m.shouldTrack() && response != nil && streamLifecycleFromContext(ctx) == nil {
		if m.attemptChannelID == 0 {
			m.captureAttempt()
		}
		m.finish(ctx, streamTerminalCompleted)
	}
	return response, nil
}

// The inbound response has passed empty-response and content-error checks.
func (m *modelCircuitBreakerTracker) OnInboundRawResponse(ctx context.Context, response *httpclient.Response) (*httpclient.Response, error) {
	if m.shouldTrack() && !m.streamOwned && response != nil {
		m.finish(ctx, streamTerminalCompleted)
	}
	return response, nil
}

func (m *modelCircuitBreakerTracker) OnOutboundRawError(ctx context.Context, err error) {
	if isLocalAdmissionError(err) {
		m.releaseProbeLease()
		return
	}
	if !m.shouldTrack() {
		return
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, errSkipCandidateByCircuitBreaker) {
		m.finish(ctx, streamTerminalCanceled)
		return
	}
	m.finish(ctx, streamTerminalFailed)
}

func (m *modelCircuitBreakerTracker) finish(ctx context.Context, terminal streamTerminalState) {
	if m.finished || m.attemptSeq != m.outbound.state.AttemptSeq {
		return
	}
	m.finished = true
	defer m.releaseProbeLease()
	if m.attemptChannelID == 0 || m.attemptModelID == "" {
		return
	}
	switch terminal {
	case streamTerminalCompleted, streamTerminalIncomplete:
		m.modelCircuitBreaker.RecordSuccess(ctx, m.attemptChannelID, m.attemptModelID)
	case streamTerminalFailed:
		m.modelCircuitBreaker.RecordError(ctx, m.attemptChannelID, m.attemptModelID, m.probeActive)
	}
}

// A terminal event can precede a content error. Wait for the final body check
// and never release a later attempt's probe from an old stream.
func (m *modelCircuitBreakerTracker) streamFinalizer() func(context.Context, streamTerminalState) {
	m.streamOwned = true
	seq := m.attemptSeq
	return func(ctx context.Context, terminal streamTerminalState) {
		if seq != m.attemptSeq {
			return
		}
		m.finish(ctx, terminal)
	}
}

func (m *modelCircuitBreakerTracker) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	if !m.shouldTrack() || m.streamOwned {
		return stream, nil
	}

	// Legacy streams may bypass both raw middleware and persistence.
	if m.attemptChannelID == 0 {
		m.captureAttempt()
	}
	seq := m.attemptSeq
	return &probeReleasingStream{
		ctx:       ctx,
		stream:    stream,
		channelID: m.attemptChannelID,
		modelID:   m.attemptModelID,
		release: func() {
			if seq == m.attemptSeq {
				m.releaseProbeLease()
			}
		},
		modelCircuitBreaker: m.modelCircuitBreaker,
	}, nil
}

func (m *modelCircuitBreakerTracker) shouldTrack() bool {
	return m.outbound != nil &&
		m.outbound.state != nil &&
		m.outbound.state.RoutingPolicy.LoadBalancerStrategy == biz.LoadBalancerStrategyCircuitBreaker &&
		m.modelCircuitBreaker != nil
}

func (m *modelCircuitBreakerTracker) releaseProbeLease() {
	if m.outbound == nil || m.outbound.state == nil || m.modelCircuitBreaker == nil {
		return
	}

	if !m.probeActive {
		return
	}

	m.modelCircuitBreaker.EndProbe(m.probeChannelID, m.probeModelID)
	m.probeActive = false
}

//nolint:containedctx // Checked.
type probeReleasingStream struct {
	ctx      context.Context
	stream   streams.Stream[*llm.Response]
	release  func()
	released bool
	recorded bool

	modelCircuitBreaker *biz.ModelCircuitBreaker
	channelID           int
	modelID             string
}

func (s *probeReleasingStream) Next() bool {
	return s.stream.Next()
}

func (s *probeReleasingStream) Current() *llm.Response {
	event := s.stream.Current()
	if event == nil {
		return nil
	}

	if s.modelCircuitBreaker == nil {
		return event
	}

	if !s.recorded {
		if tokenCount := event.Usage.GetCompletionTokens(); tokenCount != nil && *tokenCount > 0 {
			if s.channelID != 0 && s.modelID != "" {
				s.modelCircuitBreaker.RecordSuccess(s.ctx, s.channelID, s.modelID)
			}
			s.recorded = true
		}
	}

	return event
}

func (s *probeReleasingStream) Err() error {
	return s.stream.Err()
}

func (s *probeReleasingStream) Close() error {
	if !s.released && s.release != nil {
		s.released = true
		s.release()
	}

	return s.stream.Close()
}
