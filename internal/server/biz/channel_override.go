package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xregexp"
)

// GetBodyOverrideOperations returns the cached override operations for the channel.
// If the operations haven't been parsed yet, it parses and caches them.
// Supports both legacy map format and new operation array format.
//
// WARNING: The returned slice is internal cached state.
// DO NOT modify the returned slice or its contents.
// Modifications will not persist and may cause data inconsistency.
func (c *Channel) GetBodyOverrideOperations() []objects.OverrideOperation {
	if c.cachedOverrideOps != nil {
		return c.cachedOverrideOps
	}

	if c.Settings != nil {
		// New schema field takes precedence. Even an explicit empty slice means "no overrides".
		if c.Settings.BodyOverrideOperations != nil {
			c.cachedOverrideOps = c.Settings.BodyOverrideOperations
			return c.cachedOverrideOps
		}
	}

	if c.Settings == nil || c.Settings.OverrideParameters == "" {
		c.cachedOverrideOps = make([]objects.OverrideOperation, 0)
		return c.cachedOverrideOps
	}

	ops, err := objects.ParseOverrideOperations(c.Settings.OverrideParameters)
	if err != nil {
		log.Warn(context.Background(), "failed to parse override operations",
			log.String("channel", c.Name),
			log.Cause(err),
		)
		c.cachedOverrideOps = make([]objects.OverrideOperation, 0)

		return c.cachedOverrideOps
	}

	c.cachedOverrideOps = ops

	return c.cachedOverrideOps
}

// GetHeaderOverrideOperations returns the cached override headers for the channel.
// If the headers haven't been loaded yet, it loads and caches them.
//
// WARNING: The returned slice is internal cached state.
// DO NOT modify the returned slice or its elements.
// Modifications will not persist and may cause data inconsistency.
func (c *Channel) GetHeaderOverrideOperations() []objects.OverrideOperation {
	if c.cachedOverrideHeaders != nil {
		return c.cachedOverrideHeaders
	}

	c.cachedOverrideHeaders = channelHeaderOverrideOperations(c.Channel)
	return c.cachedOverrideHeaders
}

func channelHeaderOverrideOperations(ch *ent.Channel) []objects.OverrideOperation {
	if ch.Settings == nil || (ch.Settings.HeaderOverrideOperations == nil && len(ch.Settings.OverrideHeaders) == 0) {
		return []objects.OverrideOperation{}
	}
	if ch.Settings.HeaderOverrideOperations != nil {
		return ch.Settings.HeaderOverrideOperations
	}
	return objects.HeaderEntriesToOverrideOperations(ch.Settings.OverrideHeaders)
}

const ClearHeaderDirective = "__AXONHUB_CLEAR__"

// MergeOverrideHeaders merges existing header operations with a template.
// - For set/set_if_absent/delete ops, matching is by Path and normalized condition.
// - For rename/copy ops, they are always appended.
// - Existing ops not mentioned in the template are preserved.
func MergeOverrideHeaders(existing, template []objects.OverrideOperation) []objects.OverrideOperation {
	result := make([]objects.OverrideOperation, 0, len(existing)+len(template))
	result = append(result, existing...)

	for _, op := range template {
		if op.Op == objects.OverrideOpRename || op.Op == objects.OverrideOpCopy {
			result = append(result, op)
			continue
		}

		_, index, found := lo.FindIndexOf(result, func(item objects.OverrideOperation) bool {
			return isReplacingHeaderOverrideOperation(item.Op) &&
				strings.EqualFold(item.Path, op.Path) && overrideConditionsEqual(item, op)
		})
		if !found {
			result = append(result, op)
			continue
		}

		result[index] = op
	}

	return result
}

// MergeOverrideParameters deep-merges two JSON object strings.
// - Both inputs must be JSON objects; otherwise, an error is returned.
// - Nested objects are merged recursively; scalars/arrays are overwritten by the template.
func MergeOverrideParameters(existing, template string) (string, error) {
	existingObj, err := parseJSONObject(existing)
	if err != nil {
		return "", fmt.Errorf("invalid existing override parameters: %w", err)
	}

	templateObj, err := parseJSONObject(template)
	if err != nil {
		return "", fmt.Errorf("invalid template override parameters: %w", err)
	}

	merged := deepMergeMap(existingObj, templateObj)

	bytes, err := json.Marshal(merged)
	if err != nil {
		return "", fmt.Errorf("failed to marshal merged override parameters: %w", err)
	}

	return string(bytes), nil
}

// NormalizeOverrideParameters converts empty or whitespace-only strings to "{}".
// This ensures consistent representation across the system.
func NormalizeOverrideParameters(params string) string {
	if strings.TrimSpace(params) == "" {
		return "{}"
	}

	return params
}

// ValidateOverrideParameters checks that params is valid JSON (object or array)
// and that it does not contain the "stream" field (frontend parity).
func ValidateOverrideParameters(params string) error {
	trimmed := strings.TrimSpace(params)
	if trimmed == "" {
		return nil
	}

	ops, err := objects.ParseOverrideOperations(trimmed)
	if err != nil {
		return err
	}

	for _, op := range ops {
		if (op.Op == objects.OverrideOpSet || op.Op == objects.OverrideOpSetIfAbsent) && strings.EqualFold(op.Path, "stream") {
			return fmt.Errorf("override parameters cannot contain the field \"stream\"")
		}
	}

	return nil
}

// ValidateBodyOverrideOperations validates body override operations.
// - set/set_if_absent/delete/array_*: require non-empty Path
// - set_if_absent: requires a non-empty Value
// - rename/copy: require non-empty From and To
// - array_insert: requires Index
// - array_remove: requires Match.Path and Match.Eq
// - set/set_if_absent/array_*: cannot target the "stream" field.
func ValidateBodyOverrideOperations(ops []objects.OverrideOperation) error {
	for i, op := range ops {
		if err := validateOverrideWhen(op, i); err != nil {
			return err
		}
		switch op.Op {
		case objects.OverrideOpSet, objects.OverrideOpSetIfAbsent:
			if strings.TrimSpace(op.Path) == "" {
				return fmt.Errorf("body operation at index %d (%s) has an empty path", i, op.Op)
			}

			if op.Op == objects.OverrideOpSetIfAbsent && strings.TrimSpace(op.Value) == "" {
				return fmt.Errorf("body operation at index %d (set_if_absent) has an empty value", i)
			}

			if strings.EqualFold(op.Path, "stream") {
				return fmt.Errorf("override parameters cannot contain the field \"stream\"")
			}
		case objects.OverrideOpDelete:
			if strings.TrimSpace(op.Path) == "" {
				return fmt.Errorf("body operation at index %d (delete) has an empty path", i)
			}
		case objects.OverrideOpRename, objects.OverrideOpCopy:
			if strings.TrimSpace(op.From) == "" || strings.TrimSpace(op.To) == "" {
				return fmt.Errorf("body operation at index %d (%s) requires non-empty from and to", i, op.Op)
			}
		case objects.OverrideOpArrayAppend, objects.OverrideOpArrayPrepend, objects.OverrideOpArrayInsert, objects.OverrideOpArrayRemove:
			if strings.TrimSpace(op.Path) == "" {
				return fmt.Errorf("body operation at index %d (%s) has an empty path", i, op.Op)
			}

			if strings.EqualFold(op.Path, "stream") {
				return fmt.Errorf("override parameters cannot contain the field \"stream\"")
			}

			if op.Op == objects.OverrideOpArrayInsert && op.Index == nil {
				return fmt.Errorf("body operation at index %d (array_insert) requires an index", i)
			}

			if op.Op == objects.OverrideOpArrayRemove {
				if op.Match == nil {
					return fmt.Errorf("body operation at index %d (array_remove) requires a match", i)
				}

				if strings.TrimSpace(op.Match.Path) == "" {
					return fmt.Errorf("body operation at index %d (array_remove) requires a match path", i)
				}

				if strings.TrimSpace(op.Match.Eq) == "" {
					return fmt.Errorf("body operation at index %d (array_remove) requires a match eq value", i)
				}
			}
		default:
			return fmt.Errorf("body operation at index %d has unknown op %q", i, op.Op)
		}
	}

	return nil
}

// ValidateOverrideHeaders validates override header operations.
// - set/delete: require non-empty Path
// - rename/copy: require non-empty From and To.
func ValidateOverrideHeaders(ops []objects.OverrideOperation) error {
	for i, op := range ops {
		if err := validateOverrideWhen(op, i); err != nil {
			return err
		}
		switch op.Op {
		case objects.OverrideOpSet:
			if strings.TrimSpace(op.Path) == "" {
				return fmt.Errorf("header operation at index %d (set) has an empty path", i)
			}
		case objects.OverrideOpDelete:
			if strings.TrimSpace(op.Path) == "" {
				return fmt.Errorf("header operation at index %d (delete) has an empty path", i)
			}
		case objects.OverrideOpRename, objects.OverrideOpCopy:
			if strings.TrimSpace(op.From) == "" || strings.TrimSpace(op.To) == "" {
				return fmt.Errorf("header operation at index %d (%s) requires non-empty from and to", i, op.Op)
			}
		case objects.OverrideOpSetIfAbsent:
			return fmt.Errorf("header operation at index %d (%s) is not supported on headers; it only applies to the body", i, op.Op)
		case objects.OverrideOpArrayAppend, objects.OverrideOpArrayPrepend, objects.OverrideOpArrayInsert, objects.OverrideOpArrayRemove:
			return fmt.Errorf("header operation at index %d (%s) is not supported on headers; array ops only apply to the body", i, op.Op)
		default:
			return fmt.Errorf("header operation at index %d has unknown op %q", i, op.Op)
		}
	}

	return nil
}

func validateOverrideWhen(op objects.OverrideOperation, index int) error {
	if op.When == nil {
		return nil
	}
	if strings.TrimSpace(op.Condition) != "" {
		return fmt.Errorf("override operation at index %d cannot set both condition and when", index)
	}
	if op.When.Type != objects.ConditionTypeGroup {
		return fmt.Errorf("override operation at index %d when root must be a group", index)
	}
	return validateOverrideConditionNode(op.When, 1)
}

func validateOverrideConditionNode(condition *objects.Condition, groupDepth int) error {
	if condition.Type == objects.ConditionTypeGroup {
		if groupDepth > 2 {
			return fmt.Errorf("override condition nesting must not exceed 2 group levels")
		}
		if len(condition.Conditions) == 0 {
			return fmt.Errorf("override condition group must contain at least one child")
		}
		if logic := strings.ToLower(strings.TrimSpace(condition.Logic)); logic != "" && logic != "and" && logic != "or" {
			return fmt.Errorf("unsupported condition logic %q", condition.Logic)
		}
		for i := range condition.Conditions {
			child := &condition.Conditions[i]
			depth := groupDepth
			if child.Type == objects.ConditionTypeGroup {
				depth++
			}
			if err := validateOverrideConditionNode(child, depth); err != nil {
				return err
			}
		}
		return nil
	}
	if condition.Type != objects.ConditionTypeCondition {
		return fmt.Errorf("unsupported override condition type %q", condition.Type)
	}
	return validateOverrideConditionLeaf(condition)
}

func validateOverrideConditionLeaf(condition *objects.Condition) error {
	field := strings.TrimSpace(condition.Field)
	if strings.HasPrefix(field, objects.ModelAssociationConditionFieldRequestHeaderPrefix) {
		return validateRequestHeaderLeaf(*condition)
	}
	switch field {
	case objects.ConditionFieldAPIKeyID:
		switch condition.Operator {
		case "eq", "ne":
			value, ok := filterValueToInt64(condition.Value)
			if !ok || value <= 0 {
				return fmt.Errorf("api_key_id value must be a positive integer")
			}
			condition.Value = value
		case "in", "not_in":
			values, err := normalizeOverrideAPIKeyIDs(condition.Value)
			if err != nil {
				return err
			}
			condition.Value = values
		default:
			return fmt.Errorf("unsupported condition operator %q for api_key_id", condition.Operator)
		}
	case objects.ConditionFieldRequestModel, objects.ConditionFieldModel:
		if err := validateOverrideStringValue(*condition); err != nil {
			return err
		}
		switch condition.Operator {
		case "eq", "ne", "contains", "not_contains", "start_with", "end_with":
		case "regex", "not_regex":
			if err := xregexp.ValidateSearchRegex(condition.Value.(string)); err != nil {
				return fmt.Errorf("invalid override condition regex: %w", err)
			}
		default:
			return fmt.Errorf("unsupported condition operator %q for %s", condition.Operator, field)
		}
	case objects.ConditionFieldReasoningEffort, objects.ConditionFieldRequestFormat:
		if err := validateOverrideStringValue(*condition); err != nil {
			return err
		}
		if condition.Operator != "eq" && condition.Operator != "ne" {
			return fmt.Errorf("unsupported condition operator %q for %s", condition.Operator, field)
		}
	case objects.ConditionFieldStream:
		if condition.Operator != "eq" && condition.Operator != "ne" {
			return fmt.Errorf("unsupported condition operator %q for %s", condition.Operator, field)
		}
		return validateBoolEqualityLeaf(*condition, field)
	default:
		return fmt.Errorf("unsupported override condition field %q", field)
	}
	return nil
}

func normalizeOverrideAPIKeyIDs(value any) ([]int64, error) {
	var values []any
	switch items := value.(type) {
	case []any:
		values = items
	case []int:
		for _, item := range items {
			values = append(values, item)
		}
	case []int64:
		for _, item := range items {
			values = append(values, item)
		}
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("api_key_id value must be a non-empty positive integer array")
	}
	result := make([]int64, len(values))
	for i, item := range values {
		number, ok := filterValueToInt64(item)
		if !ok || number <= 0 {
			return nil, fmt.Errorf("api_key_id values must be positive integers")
		}
		result[i] = number
	}
	return result, nil
}

func validateOverrideStringValue(condition objects.Condition) error {
	value, ok := condition.Value.(string)
	if !ok || strings.TrimSpace(value) == "" {
		return fmt.Errorf("condition value for %s must be a non-empty string", condition.Field)
	}
	return nil
}

func isReplacingHeaderOverrideOperation(op string) bool {
	return op == objects.OverrideOpSet || op == objects.OverrideOpSetIfAbsent || op == objects.OverrideOpDelete
}

func overrideConditionsEqual(left, right objects.OverrideOperation) bool {
	leftCondition, leftErr := normalizedOverrideCondition(left)
	rightCondition, rightErr := normalizedOverrideCondition(right)
	return leftErr == nil && rightErr == nil && leftCondition == rightCondition
}

func normalizedOverrideCondition(op objects.OverrideOperation) (string, error) {
	var when *objects.Condition
	if op.When != nil {
		copy := normalizeOverrideCondition(*op.When)
		when = &copy
	}
	data, err := json.Marshal(struct {
		When      *objects.Condition `json:"when"`
		Condition string             `json:"condition"`
	}{when, op.Condition})
	return string(data), err
}

func normalizeOverrideCondition(condition objects.Condition) objects.Condition {
	condition.Logic = strings.ToLower(strings.TrimSpace(condition.Logic))
	condition.Field = strings.TrimSpace(condition.Field)
	condition.Operator = strings.ToLower(strings.TrimSpace(condition.Operator))
	condition.Value = normalizeOverrideConditionValue(condition.Value)
	if condition.Type == objects.ConditionTypeGroup {
		if condition.Logic == "" {
			condition.Logic = "and"
		}
		children := make([]objects.Condition, len(condition.Conditions))
		for i, child := range condition.Conditions {
			children[i] = normalizeOverrideCondition(child)
		}
		condition.Conditions = children
	}
	if strings.HasPrefix(condition.Field, objects.ModelAssociationConditionFieldRequestHeaderPrefix) {
		name := strings.TrimSpace(strings.TrimPrefix(condition.Field, objects.ModelAssociationConditionFieldRequestHeaderPrefix))
		condition.Field = objects.ModelAssociationConditionFieldRequestHeaderPrefix + http.CanonicalHeaderKey(name)
	}
	return condition
}

func normalizeOverrideConditionValue(value any) any {
	switch number := value.(type) {
	case json.Number:
		if parsed, err := number.Int64(); err == nil {
			return parsed
		}
		if parsed, err := number.Float64(); err == nil {
			return parsed
		}
	case int:
		return int64(number)
	case int8:
		return int64(number)
	case int16:
		return int64(number)
	case int32:
		return int64(number)
	case []any:
		result := make([]any, len(number))
		for i, item := range number {
			result[i] = normalizeOverrideConditionValue(item)
		}
		return result
	case map[string]any:
		result := make(map[string]any, len(number))
		for key, item := range number {
			result[key] = normalizeOverrideConditionValue(item)
		}
		return result
	}
	return value
}

func ValidateOverrideHeaderEntries(headers []objects.HeaderEntry) error {
	ops := objects.HeaderEntriesToOverrideOperations(headers)
	return ValidateOverrideHeaders(ops)
}

func parseJSONObject(input string) (map[string]any, error) {
	if strings.TrimSpace(input) == "" {
		return map[string]any{}, nil
	}

	var parsed any
	if err := json.Unmarshal([]byte(input), &parsed); err != nil {
		return nil, fmt.Errorf("must be valid JSON: %w", err)
	}

	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, fmt.Errorf("override parameters must be a JSON object")
	}

	return obj, nil
}

func deepMergeMap(base, override map[string]any) map[string]any {
	result := make(map[string]any, len(base)+len(override))

	maps.Copy(result, base)

	for k, overrideVal := range override {
		if baseVal, exists := result[k]; exists {
			baseMap, baseIsMap := baseVal.(map[string]any)
			overrideMap, overrideIsMap := overrideVal.(map[string]any)

			if baseIsMap && overrideIsMap {
				result[k] = deepMergeMap(baseMap, overrideMap)
				continue
			}
		}

		result[k] = overrideVal
	}

	return result
}

// ApplyModelFetchHeaderOverrides applies the channel's header override operations to an
// HTTP request used for model-list probing.
//
// Model probing runs outside the LLM request pipeline, so there is no RenderContext to
// evaluate against: operations guarded by a Condition and set-values containing a template
// placeholder ("{{") are skipped. Unconditional literal operations use the same semantics as
// the chat/completion path (applyOverrideOperationToHeaders in
// internal/server/orchestrator/override.go): set, delete, rename, copy. The legacy
// "__AXONHUB_CLEAR__" value deletes the header.
func ApplyModelFetchHeaderOverrides(headers http.Header, ops []objects.OverrideOperation) {
	if headers == nil || len(ops) == 0 {
		return
	}

	for _, op := range ops {
		if op.Condition != "" || op.When != nil {
			continue
		}

		switch op.Op {
		case objects.OverrideOpSet:
			if strings.Contains(op.Value, "{{") {
				// A templated value cannot be rendered without an LLM request context;
				// sending the raw template would corrupt the probe request.
				continue
			}

			if op.Value == ClearHeaderDirective {
				headers.Del(op.Path)
				continue
			}

			headers.Set(op.Path, op.Value)
		case objects.OverrideOpDelete:
			headers.Del(op.Path)
		case objects.OverrideOpRename:
			values := headers.Values(op.From)
			if len(values) == 0 {
				continue
			}

			headers.Del(op.From)

			for _, v := range values {
				headers.Add(op.To, v)
			}
		case objects.OverrideOpCopy:
			for _, v := range headers.Values(op.From) {
				headers.Add(op.To, v)
			}
		}
	}
}
