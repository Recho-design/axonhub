// 职责: 提供渠道的分页查询、脱敏详情和确认式管理工具。
// 关联文件:
//   internal/server/mcp/server.go
//   internal/server/biz/channel.go
//   internal/ent/channel.go
// 注意事项: 仅在锁定并核对名称后跳过软删除；设置只允许更新明确列出的字段。
//   OverrideOperation 内含自递归 Condition，必须用 []object 接收并运行期解码，避免 mcp.AddTool 生成 JSON Schema 时 panic。

package mcp

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

type channelFilter struct {
	Pagination
	Status string `json:"status,omitempty" jsonschema:"Optional lifecycle status"`
	Type   string `json:"type,omitempty" jsonschema:"Optional provider type"`
	Tag    string `json:"tag,omitempty" jsonschema:"Optional exact tag"`
	Model  string `json:"model,omitempty" jsonschema:"Optional supported model"`
	Name   string `json:"name,omitempty" jsonschema:"Optional case-insensitive name search"`
}
type channelID struct {
	ID int `json:"channel_id" jsonschema:"Channel numeric ID"`
}
type createChannel struct {
	Name    string  `json:"name" jsonschema:"Unique display name"`
	Type    string  `json:"type" jsonschema:"Supported channel provider type"`
	BaseURL *string `json:"base_url,omitempty" jsonschema:"Provider API base URL"`
	ChannelSecrets
	Settings         *channelSettings `json:"settings,omitempty" jsonschema:"Initial model mappings, transform options, header and body override operations, and request body pass-through settings"`
	SupportedModels  []string         `json:"supported_models,omitempty" jsonschema:"Provider model IDs"`
	Tags             []string         `json:"tags,omitempty" jsonschema:"Channel tags"`
	OrderingWeight   *int             `json:"ordering_weight,omitempty" jsonschema:"Routing order weight"`
	DefaultTestModel string           `json:"default_test_model,omitempty" jsonschema:"Health-check model"`
	Remark           *string          `json:"remark,omitempty" jsonschema:"Administrator note"`
}
type updateChannel struct {
	ID      int     `json:"channel_id" jsonschema:"Channel numeric ID"`
	Name    *string `json:"name,omitempty" jsonschema:"New display name"`
	Status  *string `json:"status,omitempty" jsonschema:"enabled, disabled, or archived"`
	BaseURL *string `json:"base_url,omitempty" jsonschema:"New provider API base URL"`
	ChannelSecrets
	SupportedModels  []string         `json:"supported_models,omitempty" jsonschema:"Replace model IDs"`
	Tags             []string         `json:"tags,omitempty" jsonschema:"Replace channel tags"`
	OrderingWeight   *int             `json:"ordering_weight,omitempty" jsonschema:"New routing weight"`
	DefaultTestModel *string          `json:"default_test_model,omitempty" jsonschema:"New health-check model"`
	Remark           *string          `json:"remark,omitempty" jsonschema:"New administrator note"`
	Settings         *channelSettings `json:"settings,omitempty" jsonschema:"Patch only specified model mappings, transform options, override operations, and request body pass-through settings"`
}
type deleteChannel struct {
	ID          int    `json:"channel_id" jsonschema:"Channel numeric ID"`
	ConfirmName string `json:"confirm_name" jsonschema:"Exact current channel name"`
}

type ChannelSecrets struct {
	APIKey      *string  `json:"api_key,omitempty" jsonschema:"Replace keys with one provider key"`
	APIKeys     []string `json:"api_keys,omitempty" jsonschema:"Replace keys with this non-empty list"`
	Credentials object   `json:"credentials,omitempty" jsonschema:"Complete provider credentials using apiKey, apiKeys, oauth or provider-specific fields; exclusive with api_key and api_keys"`
}

func (in ChannelSecrets) parse() (*objects.ChannelCredentials, error) {
	c := &objects.ChannelCredentials{}
	switch {
	case in.Credentials != nil:
		if in.APIKey != nil || in.APIKeys != nil || len(in.Credentials) == 0 {
			return nil, problem("provide only one non-empty credential source")
		}
		if err := decodeObject(in.Credentials, c); err != nil {
			return nil, err
		}
	case in.APIKey != nil:
		if in.APIKeys != nil || strings.TrimSpace(*in.APIKey) == "" {
			return nil, problem("provide only one non-empty credential source")
		}
		c.APIKey = *in.APIKey
	case in.APIKeys != nil:
		if len(in.APIKeys) == 0 {
			return nil, problem("api_keys cannot be empty")
		}
		c.APIKeys = in.APIKeys
	default:
		return nil, nil
	}
	if len(c.GetAllCredentialRefs()) == 0 && c.GCP == nil && c.Azure == nil {
		return nil, problem("credentials contain no usable key")
	}
	return c, nil
}

type channelSettings struct {
	Mappings                 []objects.ModelMapping   `json:"model_mappings,omitempty" jsonschema:"Replacement mappings with from and to model names"`
	Prefix                   *string                  `json:"extra_model_prefix,omitempty" jsonschema:"Alternate model prefix"`
	HideOriginal             *bool                    `json:"hide_original_models,omitempty" jsonschema:"Hide original names"`
	HideMapped               *bool                    `json:"hide_mapped_models,omitempty" jsonschema:"Hide mapped names"`
	Lowercase                *bool                    `json:"lowercase_model_id,omitempty" jsonschema:"Match lowercase model IDs"`
	TransformOptions         *channelTransformOptions `json:"transform_options,omitempty" jsonschema:"Patch only specified transform options"`
	HeaderOverrideOperations []object                 `json:"header_override_operations,omitempty" jsonschema:"Replace header override operations (pass empty array [] to clear). Each item uses OverrideOperation JSON shape (op, path, from, to, value, condition, when)."`
	BodyOverrideOperations   []object                 `json:"body_override_operations,omitempty" jsonschema:"Replace body override operations (pass empty array [] to clear). Each item uses OverrideOperation JSON shape (op, path, from, to, value, condition, when, match, index, splat)."`
	PassThroughBody          *bool                    `json:"pass_through_body,omitempty" jsonschema:"Force enable or disable raw request body pass-through for this channel"`
	InheritPassThroughBody   *bool                    `json:"inherit_pass_through_body,omitempty" jsonschema:"Set true to clear channel-level pass_through_body override and inherit global setting"`
}

type channelTransformOptions struct {
	ForceArrayInstructions              *bool                        `json:"force_array_instructions,omitempty"`
	ForceArrayInputs                    *bool                        `json:"force_array_inputs,omitempty"`
	ForceArrayStop                      *bool                        `json:"force_array_stop,omitempty"`
	ReplaceDeveloperRoleWithSystem      *bool                        `json:"replace_developer_role_with_system,omitempty"`
	ReplaceNonLeadingSystemRoleWithUser *bool                        `json:"replace_non_leading_system_role_with_user,omitempty"`
	InjectEmptyToolPlaceholder          *bool                        `json:"inject_empty_tool_placeholder,omitempty"`
	ReasoningEffortMapping              []llm.ReasoningEffortMapping `json:"reasoning_effort_mapping,omitempty"`
	MaxImages                           *int                         `json:"max_images,omitempty"`
	ClearMaxImages                      *bool                        `json:"clear_max_images,omitempty"`
	ImagePruneBatchSize                 *int                         `json:"image_prune_batch_size,omitempty"`
	ClearImagePruneBatchSize            *bool                        `json:"clear_image_prune_batch_size,omitempty"`
}

func (in *channelSettings) merge(s *objects.ChannelSettings) (*objects.ChannelSettings, error) {
	if in == nil {
		return nil, nil
	}
	if s == nil {
		s = &objects.ChannelSettings{}
	}
	if in.PassThroughBody != nil && in.InheritPassThroughBody != nil && *in.InheritPassThroughBody {
		return nil, problem("pass_through_body cannot be combined with inherit_pass_through_body=true")
	}
	if in.Mappings != nil {
		s.ModelMappings = in.Mappings
	}
	if in.Prefix != nil {
		s.ExtraModelPrefix = *in.Prefix
	}
	if in.HideOriginal != nil {
		s.HideOriginalModels = *in.HideOriginal
	}
	if in.HideMapped != nil {
		s.HideMappedModels = *in.HideMapped
	}
	if in.Lowercase != nil {
		s.LowercaseModelID = *in.Lowercase
	}
	if in.HeaderOverrideOperations != nil {
		ops, err := decodeChannelOverrideOperations(in.HeaderOverrideOperations, "header_override_operations", true)
		if err != nil {
			return nil, err
		}
		s.HeaderOverrideOperations, s.OverrideHeaders = ops, nil
	}
	if in.BodyOverrideOperations != nil {
		ops, err := decodeChannelOverrideOperations(in.BodyOverrideOperations, "body_override_operations", false)
		if err != nil {
			return nil, err
		}
		s.BodyOverrideOperations, s.OverrideParameters = ops, ""
	}
	if in.PassThroughBody != nil {
		s.PassThroughBody = in.PassThroughBody
	} else if in.InheritPassThroughBody != nil && *in.InheritPassThroughBody {
		s.PassThroughBody = nil
	}
	if err := in.TransformOptions.apply(&s.TransformOptions); err != nil {
		return nil, err
	}
	return s, nil
}

func (in *channelTransformOptions) apply(options *objects.TransformOptions) error {
	if in == nil {
		return nil
	}
	if in.ClearMaxImages != nil && *in.ClearMaxImages && in.MaxImages != nil {
		return problem("clear_max_images cannot be combined with max_images")
	}
	if in.ClearImagePruneBatchSize != nil && *in.ClearImagePruneBatchSize && in.ImagePruneBatchSize != nil {
		return problem("clear_image_prune_batch_size cannot be combined with image_prune_batch_size")
	}
	if in.ForceArrayInstructions != nil {
		options.ForceArrayInstructions = *in.ForceArrayInstructions
	}
	if in.ForceArrayInputs != nil {
		options.ForceArrayInputs = *in.ForceArrayInputs
	}
	if in.ForceArrayStop != nil {
		options.ForceArrayStop = *in.ForceArrayStop
	}
	if in.ReplaceDeveloperRoleWithSystem != nil {
		options.ReplaceDeveloperRoleWithSystem = *in.ReplaceDeveloperRoleWithSystem
	}
	if in.ReplaceNonLeadingSystemRoleWithUser != nil {
		options.ReplaceNonLeadingSystemRoleWithUser = *in.ReplaceNonLeadingSystemRoleWithUser
	}
	if in.InjectEmptyToolPlaceholder != nil {
		options.InjectEmptyToolPlaceholder = *in.InjectEmptyToolPlaceholder
	}
	if in.ReasoningEffortMapping != nil {
		options.ReasoningEffortMapping = in.ReasoningEffortMapping
	}
	if in.ImagePruneBatchSize != nil {
		options.ImagePruneBatchSize = in.ImagePruneBatchSize
	}
	if in.MaxImages != nil {
		options.MaxImages = in.MaxImages
	}
	if in.ClearMaxImages != nil && *in.ClearMaxImages {
		options.MaxImages, options.ImagePruneBatchSize = nil, nil
	}
	if in.ClearImagePruneBatchSize != nil && *in.ClearImagePruneBatchSize {
		options.ImagePruneBatchSize = nil
	}
	return nil
}

const redactedPlaceholder = "[redacted]"

func decodeChannelOverrideOperations(raw []object, field string, checkHeaderValue bool) ([]objects.OverrideOperation, error) {
	ops := make([]objects.OverrideOperation, 0, len(raw))
	for i, item := range raw {
		if item == nil {
			return nil, problem("override operation at index " + strconv.Itoa(i) + " cannot be null")
		}
		var op objects.OverrideOperation
		if err := decodeObject(item, &op); err != nil {
			return nil, err
		}
		if checkHeaderValue && (op.Op == objects.OverrideOpSet || op.Op == objects.OverrideOpSetIfAbsent) && isSensitiveOverrideHeader(op.Path) && op.Value == redactedPlaceholder {
			return nil, problem("cannot write redacted placeholder to sensitive header " + op.Path + "; supply the real value or omit " + field)
		}
		if hasRedactedSensitiveCondition(op.When) {
			return nil, problem("cannot write redacted placeholder in sensitive request_header condition; supply the real value or omit " + field)
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func isSensitiveOverrideHeader(name string) bool {
	lower := strings.ToLower(name)
	return httpclient.IsSensitiveHeader(name) || strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password") || strings.Contains(lower, "credential")
}

func (h *Handler) channelTools(s *mcp.Server) {
	add(s, "list_channels", "List provider channels without credentials.", h.listChannels)
	add(s, "get_channel", "Get channel configuration with all credential values removed.", func(ctx context.Context, in channelID) (object, error) {
		row, err := h.DB.Channel.Get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return channelDetail(row), nil
	})
	add(s, "create_channel", "Create a provider channel. Supply api_key, api_keys or credentials.", h.createChannel)
	add(s, "update_channel", "Apply supplied channel fields; omitted credentials stay unchanged.", h.updateChannel)
	add(s, "delete_channel", "Permanently delete a channel after exact-name confirmation. This cannot be undone.", h.deleteChannel)
}

func (h *Handler) listChannels(ctx context.Context, in channelFilter) (object, error) {
	q := h.DB.Channel.Query()
	if in.Status != "" {
		q = q.Where(channel.StatusEQ(channel.Status(in.Status)))
	}
	if in.Type != "" {
		q = q.Where(channel.TypeEQ(channel.Type(in.Type)))
	}
	if in.Tag != "" {
		q.Where(func(s *sql.Selector) { s.Where(sqljson.ValueContains(channel.FieldTags, in.Tag)) })
	}
	if in.Model != "" {
		q.Where(func(s *sql.Selector) { s.Where(sqljson.ValueContains(channel.FieldSupportedModels, in.Model)) })
	}
	if in.Name != "" {
		q = q.Where(channel.NameContainsFold(in.Name))
	}
	offset, limit := in.bounds()
	rows, err := q.Order(ent.Desc(channel.FieldID)).Offset(offset).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]object, 0, len(rows))
	for _, row := range rows {
		items = append(items, channelSummary(row))
	}
	return page(items, limit), nil
}

func (h *Handler) createChannel(ctx context.Context, in createChannel) (object, error) {
	if strings.TrimSpace(in.Name) == "" {
		return nil, problem("name is required")
	}
	cred, err := in.parse()
	if err != nil {
		return nil, err
	}
	if cred == nil {
		return nil, problem("provide api_key, api_keys or credentials")
	}
	if in.SupportedModels == nil {
		in.SupportedModels = []string{}
	}
	settings, err := in.Settings.merge(nil)
	if err != nil {
		return nil, err
	}
	var row *ent.Channel
	err = h.Channels.RunInTransaction(ctx, func(ctx context.Context) error {
		var err error
		row, err = h.Channels.CreateChannel(ctx, ent.CreateChannelInput{Name: in.Name, Type: channel.Type(in.Type), BaseURL: in.BaseURL,
			Credentials: *cred, SupportedModels: in.SupportedModels, Tags: in.Tags, Settings: settings, DefaultTestModel: in.DefaultTestModel, Remark: in.Remark})
		if err == nil && in.OrderingWeight != nil {
			row, err = h.Channels.UpdateChannel(ctx, row.ID, &ent.UpdateChannelInput{OrderingWeight: in.OrderingWeight})
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return channelDetail(row), nil
}

func (h *Handler) updateChannel(ctx context.Context, in updateChannel) (object, error) {
	cred, err := in.parse()
	if err != nil {
		return nil, err
	}
	patch := &ent.UpdateChannelInput{Name: in.Name, BaseURL: in.BaseURL, OrderingWeight: in.OrderingWeight, DefaultTestModel: in.DefaultTestModel,
		Remark: in.Remark, Credentials: cred, SupportedModels: in.SupportedModels, Tags: in.Tags}
	var row *ent.Channel
	err = h.Channels.RunInTransaction(ctx, func(ctx context.Context) error {
		if in.Credentials != nil || in.APIKey != nil || in.APIKeys != nil {
			q := ent.FromContext(ctx).Channel.Query().Where(channel.ID(in.ID))
			q.Modify(lockRow)
			current, err := q.Only(ctx)
			if err != nil {
				return err
			}
			if in.Credentials == nil {
				merged := current.Credentials
				if in.APIKey != nil {
					merged.APIKey = *in.APIKey
					merged.APIKeys = nil
				} else {
					merged.APIKey = ""
					merged.APIKeys = in.APIKeys
				}
				patch.Credentials = &merged
			}
		}
		if in.Settings != nil {
			q := ent.FromContext(ctx).Channel.Query().Where(channel.ID(in.ID))
			q.Modify(lockRow)
			existing, err := q.Only(ctx)
			if err != nil {
				return err
			}
			patch.Settings, err = in.Settings.merge(existing.Settings)
			if err != nil {
				return err
			}
		}
		var err error
		row, err = h.Channels.UpdateChannel(ctx, in.ID, patch)
		if err == nil && in.Status != nil {
			row, err = h.Channels.UpdateChannelStatus(ctx, in.ID, channel.Status(*in.Status))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return channelDetail(row), nil
}

func (h *Handler) deleteChannel(ctx context.Context, in deleteChannel) (object, error) {
	err := h.Channels.RunInTransaction(ctx, func(ctx context.Context) error {
		q := ent.FromContext(ctx).Channel.Query().Where(channel.ID(in.ID))
		q.Modify(lockRow)
		row, err := q.Only(ctx)
		if err != nil {
			return err
		}
		if row.Name != in.ConfirmName || in.ConfirmName == "" {
			return problem("confirm_name must exactly match the current channel name")
		}
		return h.Channels.DeleteChannel(schematype.SkipSoftDelete(ctx), row.ID)
	})
	return object{"deleted": true, "channel_id": in.ID}, err
}

func mask(secret string) string {
	if secret == "" {
		return ""
	}
	r := []rune(secret)
	if len(r) < 12 {
		return "••••"
	}
	return string(r[:3]) + "..." + string(r[len(r)-4:])
}

var secretAssignment = regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password)(["'=:\s]+)[^\s,"'}]+`)

func redact(text string) string { return secretAssignment.ReplaceAllString(text, "$1$2[redacted]") }

func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return "[redacted]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
func channelSummary(c *ent.Channel) object {
	models := c.SupportedModels
	if len(models) > 8 {
		models = models[:8]
	}
	message := value(c.ErrorMessage)
	for _, key := range credentialSecrets(c.Credentials) {
		message = strings.ReplaceAll(message, key, "[redacted]")
	}
	return object{"id": c.ID, "name": c.Name, "type": c.Type, "status": c.Status, "base_url": safeURL(c.BaseURL), "tags": c.Tags, "supported_models_count": len(c.SupportedModels), "supported_models": models, "ordering_weight": c.OrderingWeight, "error_message": redact(message), "updated_at": c.UpdatedAt}
}

func credentialSecrets(credentials objects.ChannelCredentials) []string {
	raw, err := json.Marshal(credentials)
	if err != nil {
		return nil
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	secrets := map[string]struct{}{}
	var walk func(any, string)
	walk = func(value any, key string) {
		switch v := value.(type) {
		case map[string]any:
			for child, item := range v {
				walk(item, child)
			}
		case []any:
			for _, item := range v {
				walk(item, key)
			}
		case string:
			lower := strings.ToLower(key)
			sensitive := strings.Contains(lower, "key") || strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password") || strings.Contains(lower, "credential") || strings.Contains(lower, "cookie")
			if sensitive && v != "" {
				secrets[v] = struct{}{}
			}
		}
	}
	walk(value, "")
	out := make([]string, 0, len(secrets))
	for secret := range secrets {
		out = append(out, secret)
	}
	return out
}
func channelDetail(c *ent.Channel) object {
	cred := c.Credentials
	keys := cred.GetAllAPIKeys()
	preview := make([]string, 0, min(len(keys), 8))
	for _, key := range keys {
		preview = append(preview, mask(key))
	}
	disabled := make([]string, 0, min(len(c.DisabledAPIKeys), 8))
	for _, key := range c.DisabledAPIKeys {
		disabled = append(disabled, mask(key.Key))
	}
	out := channelSummary(c)
	out["credentials"] = object{"configured": len(cred.GetAllCredentialRefs()) > 0 || cred.GCP != nil || cred.Azure != nil, "key_count": len(keys), "previews": preview, "oauth": cred.IsOAuth(), "service_accounts": len(cred.VertexServiceAccounts)}
	out["disabled_api_keys"] = object{"count": len(disabled), "previews": disabled}
	out["supported_models"], out["manual_models"] = c.SupportedModels, c.ManualModels
	out["default_test_model"], out["remark"], out["created_at"] = c.DefaultTestModel, c.Remark, c.CreatedAt
	out["auto_sync_supported_models"], out["auto_sync_model_pattern"] = c.AutoSyncSupportedModels, c.AutoSyncModelPattern
	out["auto_disabled_at"], out["auto_disable_expires_at"] = c.AutoDisabledAt, c.AutoDisableExpiresAt
	out["policies"] = c.Policies
	for i, e := range c.Endpoints {
		c.Endpoints[i].BaseURL = safeURL(e.BaseURL)
		c.Endpoints[i].Path = safeURL(e.Path)
	}
	out["endpoints"] = c.Endpoints
	if c.Settings != nil {
		settings := *c.Settings
		settings.Proxy = nil
		settings.ProviderQuota = nil
		if len(settings.HeaderOverrideOperations) == 0 && len(settings.OverrideHeaders) > 0 {
			settings.HeaderOverrideOperations = objects.HeaderEntriesToOverrideOperations(settings.OverrideHeaders)
		}
		if len(settings.BodyOverrideOperations) == 0 && settings.OverrideParameters != "" {
			if ops, err := objects.ParseOverrideOperations(settings.OverrideParameters); err == nil {
				settings.BodyOverrideOperations = ops
			}
		}
		settings.OverrideHeaders = nil
		settings.OverrideParameters = ""
		settings.HeaderOverrideOperations = redactOverrideOperations(settings.HeaderOverrideOperations, true)
		settings.BodyOverrideOperations = redactOverrideOperations(settings.BodyOverrideOperations, false)
		out["settings"] = settings
	}
	return out
}

func redactOverrideOperations(ops []objects.OverrideOperation, redactHeaderValue bool) []objects.OverrideOperation {
	if len(ops) == 0 {
		return ops
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return nil
	}
	var copied []objects.OverrideOperation
	if err := json.Unmarshal(data, &copied); err != nil {
		return nil
	}
	for i := range copied {
		op := &copied[i]
		if redactHeaderValue && isSensitiveHeaderOperation(*op) {
			op.Value = redactedPlaceholder
		}
		redactSensitiveCondition(op.When)
	}
	return copied
}

func isSensitiveHeaderOperation(op objects.OverrideOperation) bool {
	if op.Value == "" {
		return false
	}
	if isSensitiveOverrideHeader(op.Path) {
		return true
	}
	return (op.Op == objects.OverrideOpRename || op.Op == objects.OverrideOpCopy) &&
		(isSensitiveOverrideHeader(op.From) || isSensitiveOverrideHeader(op.To))
}

func isSensitiveConditionHeader(field string) bool {
	trimmed := strings.TrimSpace(field)
	if !strings.HasPrefix(trimmed, objects.ModelAssociationConditionFieldRequestHeaderPrefix) {
		return false
	}
	return isSensitiveOverrideHeader(strings.TrimPrefix(trimmed, objects.ModelAssociationConditionFieldRequestHeaderPrefix))
}

func redactSensitiveCondition(c *objects.Condition) {
	if c == nil {
		return
	}
	if c.Type == objects.ConditionTypeGroup {
		for i := range c.Conditions {
			redactSensitiveCondition(&c.Conditions[i])
		}
		return
	}
	if isSensitiveConditionHeader(c.Field) && c.Value != nil {
		c.Value = redactedPlaceholder
	}
}

func hasRedactedSensitiveCondition(c *objects.Condition) bool {
	if c == nil {
		return false
	}
	if c.Type == objects.ConditionTypeGroup {
		for i := range c.Conditions {
			if hasRedactedSensitiveCondition(&c.Conditions[i]) {
				return true
			}
		}
		return false
	}
	if isSensitiveConditionHeader(c.Field) {
		if s, isStr := c.Value.(string); isStr && s == redactedPlaceholder {
			return true
		}
	}
	return false
}
