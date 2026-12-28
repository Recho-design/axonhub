package orchestrator

import (
	"context"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm"
)

// QuotaRoutingGate applies the quota routing policy for one request.
type QuotaRoutingGate struct {
	provider     ProviderQuotaStatusProvider
	defaultMode  objects.QuotaRoutingMode
	droppedCount int
}

func NewQuotaRoutingGate(provider ProviderQuotaStatusProvider, settings biz.QuotaRoutingSettings) *QuotaRoutingGate {
	return &QuotaRoutingGate{
		provider:    provider,
		defaultMode: settings.DefaultMode,
	}
}

// DroppedCount reports how many candidates were removed from the preferred
// routing list by the last Filter call. Reserved last-resort candidates count
// as dropped for this metric: they are not routed to while the preferred list
// is usable, they are only retried after it is exhausted.
func (g *QuotaRoutingGate) DroppedCount() int {
	if g == nil {
		return 0
	}

	return g.droppedCount
}

// Filter evaluates every candidate before applying the two-phase routing rule.
// It returns the candidates eligible for the preferred routing list plus the
// pressured (sticky-only) candidates that backpressure removed only because an
// open candidate exists. The caller appends those after the preferred
// candidates, so a request whose preferred candidates all fail can still fall
// back to a channel that is close to its quota but not exhausted. Exhausted
// candidates are never returned as fallbacks: retrying them cannot succeed
// before the quota window resets.
func (g *QuotaRoutingGate) Filter(
	ctx context.Context,
	candidates []*ChannelModelsCandidate,
	req *llm.Request,
	stickyID int,
) (preferred, lastResort []*ChannelModelsCandidate) {
	return g.FilterWithStickyTarget(ctx, candidates, req, biz.StickyTarget{ChannelID: stickyID})
}

func (g *QuotaRoutingGate) FilterWithStickyTarget(
	ctx context.Context,
	candidates []*ChannelModelsCandidate,
	req *llm.Request,
	stickyTarget biz.StickyTarget,
) (preferred, lastResort []*ChannelModelsCandidate) {
	eligible, pressured := g.eligible(ctx, candidates, req)
	return g.admit(eligible, pressured, stickyTarget)
}

func (g *QuotaRoutingGate) eligible(ctx context.Context, candidates []*ChannelModelsCandidate, req *llm.Request) ([]*ChannelModelsCandidate, map[*ChannelModelsCandidate]bool) {
	if g != nil {
		g.droppedCount = 0
	}
	if g == nil || g.provider == nil || len(candidates) == 0 {
		return candidates, nil
	}

	limitType := provider_quota.RequestModality(req.Image != nil)
	eligible := make([]*ChannelModelsCandidate, 0, len(candidates))
	pressured := make(map[*ChannelModelsCandidate]bool)
	for _, candidate := range candidates {
		if candidate == nil || candidate.Channel == nil {
			continue
		}
		decision := g.evaluate(ctx, candidate, limitType, 0)
		if decision.keepPhaseOne || decision.keepPhaseTwo {
			eligible = append(eligible, candidate)
			if !decision.keepPhaseOne {
				pressured[candidate] = true
			}
		}
		g.logDecision(ctx, candidate, decision, false)
	}
	g.droppedCount = len(candidates) - len(eligible)
	return eligible, pressured
}

// Admit only the matching pressured target while open alternatives exist.
func (g *QuotaRoutingGate) admit(eligible []*ChannelModelsCandidate, pressured map[*ChannelModelsCandidate]bool, target biz.StickyTarget) (preferred, lastResort []*ChannelModelsCandidate) {
	if len(pressured) == 0 {
		return eligible, nil
	}
	for _, c := range eligible {
		if !pressured[c] || quotaStickyMatches(c, target) {
			preferred = append(preferred, c)
		} else {
			lastResort = append(lastResort, c)
		}
	}
	if len(preferred) == 0 {
		return eligible, nil
	}
	g.droppedCount += len(lastResort)
	return preferred, lastResort
}

type quotaRoutingDecision struct {
	candidate    *ChannelModelsCandidate
	mode         objects.QuotaRoutingMode
	state        provider_quota.RoutingState
	reason       string
	keepPhaseOne bool
	keepPhaseTwo bool
}

func (g *QuotaRoutingGate) evaluate(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	limitType provider_quota.QuotaLimitType,
	stickyID int,
) quotaRoutingDecision {
	mode := g.defaultMode
	if candidate.Channel.Settings != nil && candidate.Channel.Settings.QuotaRoutingMode != "" {
		mode = candidate.Channel.Settings.QuotaRoutingMode
	}
	if mode != objects.QuotaRoutingModeRemoveOnExhausted &&
		mode != objects.QuotaRoutingModeBackpressure &&
		mode != objects.QuotaRoutingModeIgnoreQuota {
		mode = objects.QuotaRoutingModeRemoveOnExhausted
	}

	decision := quotaRoutingDecision{
		candidate: candidate,
		mode:      mode,
		state:     provider_quota.RoutingUnknown,
	}
	if mode == objects.QuotaRoutingModeIgnoreQuota {
		decision.keepPhaseOne = true
		decision.keepPhaseTwo = true
		decision.reason = "ignore_quota"
		return decision
	}

	status := g.provider.GetQuotaStatus(ctx, candidate.Channel.ID)
	if status == nil {
		decision.keepPhaseOne = true
		decision.keepPhaseTwo = true
		decision.reason = "quota_status_unknown"
		return decision
	}

	now := time.Now()
	if len(candidate.Models) > 0 {
		usableModels := make([]biz.ChannelModelEntry, 0, len(candidate.Models))
		usableStates := make([]provider_quota.RoutingState, 0, len(candidate.Models))
		usableReasons := make([]string, 0, len(candidate.Models))
		var usableFormats []string
		hasFormats := len(candidate.modelAPIFormats) == len(candidate.Models)

		for i, entry := range candidate.Models {
			limits := provider_quota.FilterLimitsForModel(status.Limits, entry.ActualModel)
			state, reason := provider_quota.EvaluateQuotaRouting(
				limits,
				string(status.Status),
				limitType,
				now,
			)
			if state != provider_quota.RoutingExhausted {
				usableModels = append(usableModels, entry)
				usableStates = append(usableStates, state)
				usableReasons = append(usableReasons, reason)
				if hasFormats {
					usableFormats = append(usableFormats, candidate.modelAPIFormats[i])
				}
			}
		}

		if len(usableModels) == 0 {
			decision.state = provider_quota.RoutingExhausted
			decision.reason = "exhausted"
			return decision
		}

		candidate.Models = usableModels
		if hasFormats {
			candidate.modelAPIFormats = usableFormats
			candidate.APIFormat = usableFormats[0]
		}
		decision.state = usableStates[0]
		decision.reason = usableReasons[0]
	} else {
		decision.state, decision.reason = provider_quota.EvaluateQuotaRouting(
			status.Limits,
			string(status.Status),
			limitType,
			now,
		)
		if decision.state == provider_quota.RoutingExhausted {
			decision.reason = "exhausted"
			return decision
		}
	}

	switch mode {
	case objects.QuotaRoutingModeRemoveOnExhausted:
		decision.keepPhaseOne = true
		decision.keepPhaseTwo = true
	case objects.QuotaRoutingModeBackpressure:
		decision.keepPhaseOne = decision.state == provider_quota.RoutingOpen ||
			decision.state == provider_quota.RoutingUnknown ||
			(decision.state == provider_quota.RoutingStickyOnly && stickyID > 0 && candidate.Channel.ID == stickyID)
		decision.keepPhaseTwo = decision.state == provider_quota.RoutingStickyOnly
	default:
		decision.keepPhaseOne = true
		decision.keepPhaseTwo = true
	}

	return decision
}

func quotaStickyMatches(candidate *ChannelModelsCandidate, target biz.StickyTarget) bool {
	if candidate == nil || candidate.Channel == nil || target.ChannelID == 0 || candidate.Channel.ID != target.ChannelID {
		return false
	}
	return target.ActualModel == "" || healthModelOf(candidate) == target.ActualModel
}

func (g *QuotaRoutingGate) logDecision(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	decision quotaRoutingDecision,
	phaseTwo bool,
) {
	if !log.DebugEnabled(ctx) {
		return
	}

	reason := decision.reason
	if phaseTwo {
		reason = "no_alternative_fallback"
	}
	log.Debug(ctx, "quota routing candidate decision",
		log.Int("channel_id", candidate.Channel.ID),
		log.String("actual_model", healthModelOf(candidate)),
		log.String("mode", string(decision.mode)),
		log.String("state", string(decision.state)),
		log.String("reason", reason),
		log.Bool("phase_two", phaseTwo),
	)
}

// QuotaRoutingSelector keeps quota routing enabled when no load balancer is configured.
type QuotaRoutingSelector struct {
	wrapped CandidateSelector
	gate    *QuotaRoutingGate
}

// WithQuotaRoutingSelector keeps quota routing enabled when no load balancer is
// configured.
func WithQuotaRoutingSelector(wrapped CandidateSelector, gate *QuotaRoutingGate) *QuotaRoutingSelector {
	return &QuotaRoutingSelector{wrapped: wrapped, gate: gate}
}

func (s *QuotaRoutingSelector) Select(ctx context.Context, req *llm.Request) ([]*ChannelModelsCandidate, error) {
	candidates, err := s.wrapped.Select(ctx, req)
	if err != nil {
		return nil, err
	}

	preferred, lastResort := s.gate.Filter(ctx, candidates, req, 0)
	if pinned, remaining := extractStickyCandidate(preferred, guardianReviewParentChannelID(ctx)); pinned != nil {
		preferred = append([]*ChannelModelsCandidate{pinned}, remaining...)
	}
	if len(lastResort) == 0 {
		return preferred, nil
	}

	// This selector has no retry policy to bound the appended candidates; the
	// pipeline stops switching at the configured channel retry budget anyway.
	result := make([]*ChannelModelsCandidate, 0, len(preferred)+len(lastResort))
	result = append(result, preferred...)
	result = append(result, quotaFallbackCandidates(lastResort, len(lastResort))...)

	return result, nil
}
