// 职责: 按模型健康、关联优先级和会话粘性选择首选与备用目标。
// 关联文件:
//
//	internal/server/orchestrator/candidates.go
//	internal/server/orchestrator/load_balancer.go
//	internal/server/orchestrator/candidates_quota.go
//	internal/server/biz/request.go
//
// 注意事项: 先置顶再截断，避免同渠道多个模型占满重试名额。
package orchestrator

import (
	"cmp"
	"context"
	"slices"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

func (s *LoadBalancedSelector) sortCandidates(ctx context.Context, lb *LoadBalancer, candidates []*ChannelModelsCandidate, req *llm.Request, requiredCount, quotaLimit int, track bool) []*ChannelModelsCandidate {
	// Remove exhausted models before comparing priorities. A pressured model
	// can still qualify for its own sticky exemption.
	eligible, pressured := s.quotaGate.eligible(ctx, candidates, req)
	ranked := lb.rank(ctx, eligible, req.Model, reqStream(req), true, 0)
	target := s.resolveStickyTarget(ctx, req, ranked, pressured)
	ordered := make([]*ChannelModelsCandidate, len(ranked))
	for i, item := range ranked {
		ordered[i] = item.candidate
	}
	preferred, reserved := s.quotaGate.admit(ordered, pressured, target)
	preferred = prioritizeSticky(ctx, preferred, target, track)
	result := retryDiverseShortlist(preferred, requiredCount)
	if track && lb != nil && len(result) > 0 {
		lb.TrackSelection(result[0])
		if lb.debug || IsDebugEnabled(ctx) {
			log.Info(ctx, "Selected routing target after quota and sticky checks",
				log.Int("channel_id", result[0].Channel.ID), log.String("actual_model", healthModelOf(result[0])),
				log.Int("priority", result[0].Priority), log.Bool("sticky", result[0].TraceSticky))
		}
	}
	return append(result, rankedQuotaFallback(reserved, quotaLimit, result)...)
}

func prioritizeSticky(ctx context.Context, preferred []*ChannelModelsCandidate, target biz.StickyTarget, track bool) []*ChannelModelsCandidate {
	pinned, remaining := extractStickyCandidate(preferred, guardianReviewParentChannelID(ctx))
	if pinned == nil && target.ChannelID > 0 {
		pinned, remaining = extractStickyTargetCandidate(preferred, target)
		// SelectAll callers keep endpoint data keyed by candidate pointer.
		if pinned != nil && track {
			clone := *pinned
			clone.TraceSticky = true
			pinned = &clone
		}
	}
	if pinned != nil {
		preferred = append([]*ChannelModelsCandidate{pinned}, remaining...)
	}
	return preferred
}

func stickySessionIDs(ctx context.Context) (traceID, threadID int) {
	if trace, ok := contexts.GetTrace(ctx); ok && trace != nil {
		traceID, threadID = trace.ID, trace.ThreadID
	}
	if thread, ok := contexts.GetThread(ctx); ok && thread != nil && thread.ID > 0 {
		threadID = thread.ID
	}
	return traceID, threadID
}

func supportsAPIKeySticky(strategy string) bool {
	return strategy == biz.LoadBalancerStrategyFailover || strategy == biz.LoadBalancerStrategyCircuitBreaker
}

func (s *LoadBalancedSelector) resolveStickyTarget(ctx context.Context, req *llm.Request, ranked []candidateScore, pressured map[*ChannelModelsCandidate]bool) biz.StickyTarget {
	if s.previousChannelProvider == nil || s.retryPolicy == nil || len(ranked) == 0 {
		return biz.StickyTarget{}
	}
	mode, strategy := s.retryPolicy.TraceStickyMode, s.retryPolicy.LoadBalancerStrategy
	if policy := s.effectiveRoutingPolicy; policy != nil {
		mode, strategy = policy.TraceStickyMode, policy.LoadBalancerStrategy
	}
	if mode != biz.TraceStickyPreferPreviousChannel {
		return biz.StickyTarget{}
	}
	traceID, threadID := stickySessionIDs(ctx)
	usable := func(target biz.StickyTarget, found bool) bool {
		return found && target.ChannelID > 0 && stickyAdmissible(ranked, pressured, target)
	}
	provider, v2 := s.previousChannelProvider.(PreviousTargetProvider)
	if !v2 {
		return s.legacyStickyTarget(ctx, traceID, threadID, usable)
	}
	if service, ok := provider.(*biz.RequestService); ok && service == nil {
		return biz.StickyTarget{}
	}
	if traceID == 0 && threadID == 0 {
		if s.apiKey != nil && s.apiKey.ID > 0 && req.Model != "" && supportsAPIKeySticky(strategy) {
			if target, ok := provider.GetPreviousTargetByAPIKeyModel(ctx, s.apiKey.ID, req.Model); usable(target, ok) {
				return target
			}
		}
		return biz.StickyTarget{}
	}
	return s.sessionStickyTarget(ctx, provider, traceID, threadID, usable)
}

func (s *LoadBalancedSelector) sessionStickyTarget(ctx context.Context, provider PreviousTargetProvider, traceID, threadID int, usable func(biz.StickyTarget, bool) bool) biz.StickyTarget {
	hasTarget := false
	if traceID > 0 {
		target, ok := provider.GetPreviousTargetByTrace(ctx, traceID)
		hasTarget = ok
		if usable(target, ok) {
			return target
		}
	}
	if threadID > 0 {
		target, ok := provider.GetPreviousTargetByThread(ctx, threadID)
		hasTarget = hasTarget || ok
		if usable(target, ok) {
			return target
		}
	}
	// Only the legacy trace selector accepts channel-only history on a cold
	// cache. Policy-based routing never promotes a provisional assignment.
	if s.effectiveRoutingPolicy == nil && !hasTarget {
		return s.legacyStickyTarget(ctx, traceID, threadID, usable)
	}
	return biz.StickyTarget{}
}

func (s *LoadBalancedSelector) legacyStickyTarget(ctx context.Context, traceID, threadID int, usable func(biz.StickyTarget, bool) bool) biz.StickyTarget {
	if traceID > 0 {
		id, err := s.previousChannelProvider.GetPreviousChannelID(ctx, traceID)
		if err != nil {
			log.Warn(ctx, "failed to get previous trace channel", log.Int("trace_id", traceID), log.Cause(err))
		} else if target := (biz.StickyTarget{ChannelID: id}); usable(target, true) {
			return target
		}
	}
	if threadID > 0 {
		id, err := s.previousChannelProvider.GetPreviousChannelIDByThread(ctx, threadID)
		if err != nil {
			log.Warn(ctx, "failed to get previous thread channel", log.Int("thread_id", threadID), log.Cause(err))
		} else if target := (biz.StickyTarget{ChannelID: id}); usable(target, true) {
			return target
		}
	}
	return biz.StickyTarget{}
}

func stickyAdmissible(ranked []candidateScore, pressured map[*ChannelModelsCandidate]bool, target biz.StickyTarget) bool {
	var matched *candidateScore
	best, hasHealthy := 0, false
	for i, item := range ranked {
		c := item.candidate
		matches := quotaStickyMatches(c, target)
		if matches && (matched == nil || c.Priority < matched.candidate.Priority) {
			matched = &ranked[i]
		}
		if item.tier != healthyCandidate || (pressured[c] && !matches && len(pressured) < len(ranked)) {
			continue
		}
		if !hasHealthy || c.Priority < best {
			best, hasHealthy = c.Priority, true
		}
	}
	return matched != nil && matched.tier == healthyCandidate && (!hasHealthy || matched.candidate.Priority <= best)
}

func extractStickyTargetCandidate(candidates []*ChannelModelsCandidate, target biz.StickyTarget) (*ChannelModelsCandidate, []*ChannelModelsCandidate) {
	if target.ActualModel == "" {
		return extractStickyCandidate(candidates, target.ChannelID)
	}
	for i, c := range candidates {
		if quotaStickyMatches(c, target) {
			return c, append(candidates[:i:i], candidates[i+1:]...)
		}
	}
	return nil, candidates
}

// extractStickyCandidate returns the highest-priority candidate for channelID
// and removes every candidate for that channel from the fallback set. This
// prevents a sticky channel from receiving another retry budget through a
// duplicate association entry after its same-channel retries are exhausted.
func extractStickyCandidate(
	candidates []*ChannelModelsCandidate,
	channelID int,
) (*ChannelModelsCandidate, []*ChannelModelsCandidate) {
	if channelID == 0 {
		return nil, candidates
	}

	var stickyCandidate *ChannelModelsCandidate
	remainingCandidates := make([]*ChannelModelsCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == nil || candidate.Channel == nil || candidate.Channel.ID != channelID {
			remainingCandidates = append(remainingCandidates, candidate)
			continue
		}

		if stickyCandidate == nil || candidate.Priority < stickyCandidate.Priority {
			stickyCandidate = candidate
		}
	}

	if stickyCandidate == nil {
		return nil, candidates
	}

	return stickyCandidate, remainingCandidates
}

// quotaFallbackLimit bounds how many last-resort candidates a request may
// append. Channel switching stops at MaxChannelRetries, so candidates beyond
// that budget could never be reached; disabled retries append nothing.
func quotaFallbackLimit(policy *biz.RetryPolicy) int {
	if policy == nil || !policy.Enabled || policy.MaxChannelRetries <= 0 {
		return 0
	}

	return policy.MaxChannelRetries
}

// quotaFallbackCandidates returns the pressured candidates that the quota gate
// kept out of the preferred list, appended after every preferred candidate so
// only a request that exhausted them can reach these channels. The routing
// priority order is preserved and each channel/model pair appears once.
func quotaFallbackCandidates(candidates []*ChannelModelsCandidate, limit int) []*ChannelModelsCandidate {
	ordered := slices.Clone(candidates)
	ordered = slices.DeleteFunc(ordered, func(c *ChannelModelsCandidate) bool { return c == nil || c.Channel == nil })
	slices.SortStableFunc(ordered, func(a, b *ChannelModelsCandidate) int { return cmp.Compare(a.Priority, b.Priority) })
	return rankedQuotaFallback(ordered, limit, nil)
}

// The policy selector has already sorted by health, priority and score.
func rankedQuotaFallback(candidates []*ChannelModelsCandidate, limit int, preferred []*ChannelModelsCandidate) []*ChannelModelsCandidate {
	if len(candidates) == 0 || limit <= 0 {
		return nil
	}
	seenChannels := make(map[int]bool)
	for _, c := range preferred {
		seenChannels[c.Channel.ID] = true
	}
	fallback := make([]*ChannelModelsCandidate, 0, min(len(candidates), limit))
	seenModels := make(map[biz.StickyTarget]bool, len(candidates))
	for _, candidate := range candidates {
		if len(fallback) >= limit && len(seenChannels) >= limit+1 {
			break
		}

		key := biz.StickyTarget{ChannelID: candidate.Channel.ID, ActualModel: healthModelOf(candidate)}
		if seenModels[key] || (len(fallback) >= limit && (len(preferred) == 0 || seenChannels[key.ChannelID])) {
			continue
		}

		seenModels[key] = true
		seenChannels[key.ChannelID] = true
		fallback = append(fallback, candidate)
	}

	return fallback
}

func retryDiverseShortlist(candidates []*ChannelModelsCandidate, requiredCount int) []*ChannelModelsCandidate {
	if requiredCount <= 0 {
		return nil
	}
	if len(candidates) <= requiredCount {
		return candidates
	}
	selected := make([]*ChannelModelsCandidate, 0, requiredCount)
	seen := make(map[*ChannelModelsCandidate]struct{}, requiredCount)
	seenChannels := make(map[int]struct{}, requiredCount)

	// Keep the highest-ranked target first, then use the remaining retry budget
	// for distinct channels before spending it on additional models from a channel.
	selected = append(selected, candidates[0])
	seen[candidates[0]] = struct{}{}
	if candidates[0] != nil && candidates[0].Channel != nil {
		seenChannels[candidates[0].Channel.ID] = struct{}{}
	}

	for _, candidate := range candidates[1:] {
		if len(selected) >= requiredCount {
			break
		}
		if candidate == nil || candidate.Channel == nil {
			continue
		}
		if _, exists := seenChannels[candidate.Channel.ID]; exists {
			continue
		}
		selected = append(selected, candidate)
		seen[candidate] = struct{}{}
		seenChannels[candidate.Channel.ID] = struct{}{}
	}

	for _, candidate := range candidates[1:] {
		if len(selected) >= requiredCount {
			break
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		selected = append(selected, candidate)
		seen[candidate] = struct{}{}
	}

	return selected
}
