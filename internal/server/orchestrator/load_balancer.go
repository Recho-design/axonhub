package orchestrator

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

// metricsUnavailableReason marks debug details of a metrics-based score that
// fell back to a neutral value because the candidate had no metrics snapshot.
const metricsUnavailableReason = "metrics_unavailable"

// ChannelMetricsProvider provides channel performance metrics.
type ChannelMetricsProvider interface {
	GetChannelMetrics(ctx context.Context, channelID int) (*biz.AggregatedMetrics, error)
}

// ChannelSelectionTracker tracks channel selections for load balancing.
// This is used to increment request count at selection time rather than completion time,
// ensuring concurrent/burst requests don't all select the same channel.
type ChannelSelectionTracker interface {
	IncrementChannelSelection(channelID int)
}

type ChannelModelSelectionTracker interface {
	IncrementChannelModelSelection(channelID int, modelID string)
}

// LoadBalanceStrategy defines the interface for load balancing strategies.
// Each strategy can score and sort channels based on different criteria.
//
// metrics is the model (or legacy channel) snapshot fetched once for this
// candidate and shares across all strategies. It is nil when the load balancer
// has no metrics provider or the fetch failed; strategies that depend on
// metrics must fall back to a neutral score in that case.
type LoadBalanceStrategy interface {
	// Score calculates a score for a channel. Higher scores indicate higher priority.
	// Returns a score between 0 and 1000.
	// This is the production path with minimal overhead.
	Score(ctx context.Context, channel *biz.Channel, metrics *biz.AggregatedMetrics) float64

	// ScoreWithDebug calculates a score with detailed debug information.
	// Returns the score and a StrategyScore with debug details.
	// This should have identical logic to Score() except for debug logging.
	ScoreWithDebug(ctx context.Context, channel *biz.Channel, metrics *biz.AggregatedMetrics) (float64, StrategyScore)

	// Name returns the strategy name for debugging and logging.
	Name() string
}

// StrategyScore holds the detailed scoring information from a single strategy.
type StrategyScore struct {
	// StrategyName is the name of the strategy
	StrategyName string
	// Score is the score calculated by this strategy
	Score float64
	// Details contains strategy-specific information
	Details map[string]any
	// Duration is the time spent on scoring
	Duration time.Duration
}

// ChannelDecision holds detailed scoring information for a single channel.
type ChannelDecision struct {
	// Channel is the channel object
	Channel *biz.Channel
	// Candidate is the resolved channel/model candidate being scored.
	Candidate *ChannelModelsCandidate
	// OriginalIndex is the candidate's position before sorting.
	OriginalIndex int
	// TotalScore is the sum of all strategy scores
	TotalScore float64
	// StrategyScores contains scores from each strategy
	StrategyScores []StrategyScore
	// FinalRank is the final ranking (1 = highest priority)
	FinalRank int
}

// DecisionLog represents a complete load balancing decision.
type DecisionLog struct {
	// Timestamp when the decision was made
	Timestamp time.Time
	// ChannelCount is the number of channels considered
	ChannelCount int
	// TotalDuration is the time spent on load balancing
	TotalDuration time.Duration
	// Channels contains detailed information for each channel
	Channels []ChannelDecision
}

// Save the requested model ID in the context, to let model aware strategy use it, e.g. circuit breaker.
type modelContextKey struct{}
type candidateModelContextKey struct{}
type streamContextKey struct{}

// contextWithRequestedModel adds the requested model ID to the context.
func contextWithRequestedModel(ctx context.Context, modelID string) context.Context {
	return context.WithValue(ctx, modelContextKey{}, modelID)
}

// requestedModelFromContext extracts the requested model ID from the context.
func requestedModelFromContext(ctx context.Context) string {
	if model, ok := ctx.Value(modelContextKey{}).(string); ok {
		return model
	}

	return ""
}

// contextWithCandidateModel adds the first model of the candidate being scored
// to the context for model-aware strategies.
func contextWithCandidateModel(ctx context.Context, modelID string) context.Context {
	return context.WithValue(ctx, candidateModelContextKey{}, modelID)
}

// candidateModelFromContext extracts the candidate model being scored.
func candidateModelFromContext(ctx context.Context) string {
	if model, ok := ctx.Value(candidateModelContextKey{}).(string); ok {
		return model
	}

	return ""
}

// candidateScoreContext adds the candidate's first model to the context so
// model-aware strategies can score the exact upstream model being attempted.
func candidateScoreContext(ctx context.Context, candidate *ChannelModelsCandidate) context.Context {
	if modelID := healthModelOf(candidate); modelID != "" {
		return contextWithCandidateModel(ctx, modelID)
	}

	return ctx
}

func contextWithRequestStream(ctx context.Context, stream bool) context.Context {
	return context.WithValue(ctx, streamContextKey{}, stream)
}

func requestStreamFromContext(ctx context.Context) bool {
	stream, _ := ctx.Value(streamContextKey{}).(bool)

	return stream
}

// LoadBalancer applies multiple strategies to sort channels by priority.
type LoadBalancer struct {
	strategies             []LoadBalanceStrategy
	metricsProvider        ChannelMetricsProvider
	selectionTracker       ChannelSelectionTracker
	weightTieBreaker       bool
	roundRobinHealthFilter *RoundRobinHealthStrategy
	debug                  bool
}

// NewLoadBalancer creates a new load balancer with the given strategies.
// All strategy scores are summed with equal weight; registration order does not affect scoring.
// metricsProvider may be nil when no strategy reads channel metrics; the load
// balancer then skips the per-candidate metrics fetch entirely.
func NewLoadBalancer(metricsProvider ChannelMetricsProvider, selectionTracker ChannelSelectionTracker, strategies ...LoadBalanceStrategy) *LoadBalancer {
	debug := strings.EqualFold(os.Getenv("AXONHUB_DEBUG_LOAD_BALANCER_ENABLED"), "true")

	return &LoadBalancer{
		strategies:       strategies,
		metricsProvider:  metricsProvider,
		selectionTracker: selectionTracker,
		weightTieBreaker: true,
		debug:            debug,
	}
}

// WithoutWeightTieBreaker disables OrderingWeight as a tie-breaker and uses
// input order when scores are equal.
func (lb *LoadBalancer) WithoutWeightTieBreaker() *LoadBalancer {
	lb.weightTieBreaker = false

	return lb
}

// WithRoundRobinHealthFilter moves recently failing models/channels behind
// healthy round-robin and failover candidates after their order is calculated.
func (lb *LoadBalancer) WithRoundRobinHealthFilter(filter *RoundRobinHealthStrategy) *LoadBalancer {
	lb.roundRobinHealthFilter = filter

	return lb
}

type healthTier int

const (
	healthyCandidate healthTier = iota
	coolingCandidate
	unavailableCandidate
)

type candidateScore struct {
	candidate *ChannelModelsCandidate
	score     float64
	index     int
	tier      healthTier
	decision  *ChannelDecision
}

// Sort sorts candidates according to the configured strategies.
// Returns a new slice with the top topK candidates sorted by descending priority.
// A topK of zero or less, or one at least len(candidates), sorts every candidate.
func (lb *LoadBalancer) Sort(ctx context.Context, candidates []*ChannelModelsCandidate, model string, stream bool, topK int) []*ChannelModelsCandidate {
	return lb.sort(ctx, candidates, model, stream, topK, true)
}

// SortWithoutTracking sorts candidates without recording a channel selection.
// It is used when a sticky candidate is already selected and the remaining
// candidates are only fallbacks.
func (lb *LoadBalancer) SortWithoutTracking(ctx context.Context, candidates []*ChannelModelsCandidate, model string, stream bool, topK int) []*ChannelModelsCandidate {
	return lb.sort(ctx, candidates, model, stream, topK, false)
}

// TrackSelection records the first actual model, with a channel-only fallback for legacy callers.
func (lb *LoadBalancer) TrackSelection(candidate *ChannelModelsCandidate) {
	if candidate != nil && candidate.Channel != nil {
		trackSelection(lb.selectionTracker, candidate.Channel.ID, healthModelOf(candidate))
	}
}

func trackSelection(tracker ChannelSelectionTracker, channelID int, modelID string) {
	if models, ok := tracker.(ChannelModelSelectionTracker); ok && modelID != "" {
		models.IncrementChannelModelSelection(channelID, modelID)
	} else if tracker != nil {
		tracker.IncrementChannelSelection(channelID)
	}
}

func (lb *LoadBalancer) sort(ctx context.Context, candidates []*ChannelModelsCandidate, model string, stream bool, topK int, track bool) []*ChannelModelsCandidate {
	ranked := lb.rank(ctx, candidates, model, stream, false, topK)
	result := make([]*ChannelModelsCandidate, len(ranked))
	for i, item := range ranked {
		result[i] = item.candidate
	}
	if track && len(result) > 0 {
		lb.TrackSelection(result[0])
	}
	return result
}

// rank shares each snapshot across scoring, health tiers and sticky admission.
// Ordering by tier then priority is equivalent to concatenating the three
// partitions of each sorted priority group. Truncate only after sorting.
func (lb *LoadBalancer) rank(ctx context.Context, candidates []*ChannelModelsCandidate, model string, stream, byPriority bool, topK int) []candidateScore {
	ctx = contextWithRequestStream(contextWithRequestedModel(ctx, model), stream)
	started := time.Now()
	debug := lb != nil && (lb.debug || IsDebugEnabled(ctx))
	ranked := make([]candidateScore, 0, len(candidates))
	for i, c := range candidates {
		if c == nil || c.Channel == nil {
			continue
		}
		item := candidateScore{candidate: c, index: i}
		if lb != nil {
			lb.scoreCandidate(candidateScoreContext(ctx, c), &item, debug, byPriority)
		}
		ranked = append(ranked, item)
	}
	slices.SortStableFunc(ranked, lb.compareCandidates(byPriority))
	if topK > 0 && topK < len(ranked) {
		ranked = ranked[:topK]
	}
	if debug {
		decisions := make([]ChannelDecision, len(ranked))
		for i, item := range ranked {
			decisions[i] = *item.decision
			decisions[i].FinalRank = i + 1
		}
		lb.logDecision(ctx, candidates, model, decisions, len(decisions), time.Since(started))
	}
	return ranked
}

func (lb *LoadBalancer) compareCandidates(byPriority bool) func(candidateScore, candidateScore) int {
	return func(a, b candidateScore) int {
		if a.tier != b.tier {
			return cmp.Compare(a.tier, b.tier)
		}
		if byPriority && a.candidate.Priority != b.candidate.Priority {
			return cmp.Compare(a.candidate.Priority, b.candidate.Priority)
		}
		if diff := cmp.Compare(b.score, a.score); diff != 0 {
			return diff
		}
		if lb != nil && lb.weightTieBreaker {
			if diff := cmp.Compare(b.candidate.Channel.OrderingWeight, a.candidate.Channel.OrderingWeight); diff != 0 {
				return diff
			}
		}
		return cmp.Compare(a.index, b.index)
	}
}

func (lb *LoadBalancer) scoreCandidate(ctx context.Context, item *candidateScore, debug, byPriority bool) {
	c := item.candidate
	metrics, err := lb.candidateMetrics(ctx, c)
	if debug {
		if err != nil {
			log.Warn(ctx, "failed to get candidate metrics", log.Int("channel_id", c.Channel.ID), log.String("actual_model", healthModelOf(c)), log.Cause(err))
		}
		item.decision = &ChannelDecision{Channel: c.Channel, Candidate: c, OriginalIndex: item.index}
	}
	var circuitScored bool
	for _, strategy := range lb.strategies {
		score := item.strategyScore(ctx, strategy, metrics)
		item.score += score
		// A zero effective weight means the circuit is open and its probe
		// is not available. Reuse this decision instead of racing a second read.
		if _, ok := strategy.(*ModelAwareCircuitBreakerStrategy); ok {
			circuitScored = true
			if score == 0 {
				item.tier = unavailableCandidate
			}
		}
	}
	if debug {
		item.decision.TotalScore = item.score
	}
	if isHardUnavailableScore(item.score) {
		item.tier = unavailableCandidate
	} else if !circuitScored && lb.isCandidateUnhealthy(metrics, byPriority) {
		item.tier = coolingCandidate
	}
}

func (item *candidateScore) strategyScore(ctx context.Context, strategy LoadBalanceStrategy, metrics *biz.AggregatedMetrics) float64 {
	if item.decision == nil {
		return strategy.Score(ctx, item.candidate.Channel, metrics)
	}
	start := time.Now()
	score, detail := strategy.ScoreWithDebug(ctx, item.candidate.Channel, metrics)
	detail.Duration = time.Since(start)
	item.decision.StrategyScores = append(item.decision.StrategyScores, detail)
	return score
}

func isHardUnavailableScore(score float64) bool {
	return score <= rateLimitExhaustedScore/2
}

// channelMetrics fetches the channel's metrics snapshot once so every strategy
// scores the candidate from the same data. It returns nil metrics when the load
// balancer has no metrics provider.
func (lb *LoadBalancer) channelMetrics(ctx context.Context, channel *biz.Channel) (*biz.AggregatedMetrics, error) {
	if lb.metricsProvider == nil || channel == nil {
		return nil, nil
	}

	metrics, err := lb.metricsProvider.GetChannelMetrics(ctx, channel.ID)
	if err != nil {
		return nil, err
	}

	return metrics, nil
}

// candidateMetrics uses the complete model snapshot, including load and latency.
func (lb *LoadBalancer) candidateMetrics(ctx context.Context, candidate *ChannelModelsCandidate) (*biz.AggregatedMetrics, error) {
	if candidate == nil || candidate.Channel == nil {
		return nil, nil
	}

	if provider, ok := lb.metricsProvider.(ChannelModelMetricsProvider); ok {
		if modelID := healthModelOf(candidate); modelID != "" {
			return provider.GetChannelModelMetrics(ctx, candidate.Channel.ID, modelID)
		}
	}

	return lb.channelMetrics(ctx, candidate.Channel)
}

func (lb *LoadBalancer) isCandidateUnhealthy(metrics *biz.AggregatedMetrics, byPriority bool) bool {
	if lb.roundRobinHealthFilter != nil {
		return lb.roundRobinHealthFilter.IsUnhealthy(metrics)
	}
	return byPriority && NewFailoverHealthStrategy().IsUnhealthy(metrics)
}

// logDecision logs the complete load balancing decision.
func (lb *LoadBalancer) logDecision(ctx context.Context, candidates []*ChannelModelsCandidate, model string, decisions []ChannelDecision, topK int, totalDuration time.Duration) {
	// Log summary
	if len(decisions) > 0 {
		topChannel := decisions[0]
		log.Info(ctx, "Load balancing decision completed",
			log.Int("total_channels", len(candidates)),
			log.Int("selected_channels", topK),
			log.Duration("duration", totalDuration),
			log.Int("top_channel_id", topChannel.Channel.ID),
			log.String("top_actual_model", healthModelOf(topChannel.Candidate)),
			log.String("top_channel_name", topChannel.Channel.Name),
			log.Float64("top_channel_score", topChannel.TotalScore),
			log.String("model", model),
		)
	}

	// Log individual channel details
	for _, info := range decisions {
		// Create a simplified log entry with strategy breakdown
		strategySummary := make(map[string]any)
		for _, s := range info.StrategyScores {
			strategySummary[s.StrategyName] = map[string]any{
				"score":    s.Score,
				"duration": s.Duration,
			}
		}

		log.Info(ctx, "Channel load balancing details",
			log.Int("channel_id", info.Channel.ID),
			log.String("channel_name", info.Channel.Name),
			log.String("actual_model", healthModelOf(info.Candidate)),
			log.Float64("total_score", info.TotalScore),
			log.Int("final_rank", info.FinalRank),
			log.Any("strategy_breakdown", strategySummary),
			log.String("model", model),
		)
	}
}
