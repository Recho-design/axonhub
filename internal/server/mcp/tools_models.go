// 职责: 提供聚合模型查询、基础字段管理和单条关联规则变更。
// 关联文件:
//
//	internal/server/mcp/server.go
//	internal/server/biz/model.go
//	internal/server/biz/model_association_matcher.go
//	internal/objects/model.go
//	.agents/specs/channel-model-multi-model-association.md
// 注意事项: associationsInput 不能直接引用 objects.ModelAssociation，其内嵌的 objects.Condition 为自递归结构，会导致启动时 mcp.AddTool 生成 JSON Schema 失败并 panic。
package mcp

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

type modelsFilter struct {
	Pagination
	Status    string `json:"status,omitempty" jsonschema:"Optional model lifecycle status"`
	Developer string `json:"developer,omitempty" jsonschema:"Optional exact developer"`
	Type      string `json:"type,omitempty" jsonschema:"Optional model type"`
	Keyword   string `json:"keyword,omitempty" jsonschema:"Search model ID and name"`
}
type modelLookup struct {
	ID      *int   `json:"id,omitempty" jsonschema:"Numeric model ID"`
	ModelID string `json:"model_id,omitempty" jsonschema:"Public model ID"`
}
type upsertModel struct {
	ID                                  *int    `json:"id,omitempty" jsonschema:"Existing model ID; omit to create"`
	ModelID                             *string `json:"model_id,omitempty" jsonschema:"Public model identifier"`
	Name                                *string `json:"name,omitempty" jsonschema:"Display name"`
	Developer                           *string `json:"developer,omitempty" jsonschema:"Developer name"`
	Type                                *string `json:"type,omitempty" jsonschema:"chat, embedding, rerank, image_generation, or video_generation"`
	Group                               *string `json:"group,omitempty" jsonschema:"Model group"`
	Icon                                *string `json:"icon,omitempty" jsonschema:"Model icon identifier"`
	Status                              *string `json:"status,omitempty" jsonschema:"enabled, disabled, or archived"`
	Remark                              *string `json:"remark,omitempty" jsonschema:"Administrator note"`
	LoadBalancerStrategy                *string `json:"load_balancer_strategy,omitempty" jsonschema:"Connection load-balancer strategy"`
	TraceStickyMode                     *string `json:"trace_sticky_mode,omitempty" jsonschema:"Trace stickiness mode"`
	DisableDeveloperSettingsInheritance *bool   `json:"disable_developer_settings_inheritance,omitempty" jsonschema:"Disable developer-level association inheritance"`
	AutoFillFromCatalog                 *bool   `json:"auto_fill_from_catalog,omitempty" jsonschema:"Auto-fill model card (and omitted create metadata) from catalog. Defaults to true on create and when model_id or developer changes on update; pass true to force refresh on update even when model_id is unchanged, or false to disable."`
}
type associationsInput struct {
	ID           int      `json:"id" jsonschema:"Numeric model ID"`
	Action       string   `json:"action" jsonschema:"add, update_at, remove_at, reorder, or replace_all"`
	Index        *int     `json:"index,omitempty" jsonschema:"Zero-based local associations index from get_model; never use effective_associations"`
	Order        []int    `json:"order,omitempty" jsonschema:"Complete zero-based index order for reorder"`
	Association  object   `json:"association,omitempty" jsonschema:"Association object for add or update_at (same shape as get_model associations items)"`
	Associations []object `json:"associations,omitempty" jsonschema:"Complete replacement association list; required for replace_all"`
}
type deleteModel struct {
	ID             int    `json:"id" jsonschema:"Numeric model ID"`
	ConfirmModelID string `json:"confirm_model_id" jsonschema:"Exact current public model ID"`
}

func (h *Handler) modelTools(s *mcp.Server) {
	add(s, "list_models", "List aggregate model metadata.", h.listModels)
	add(s, "get_model", "associations are editable local rules in zero-based storage order. effective_associations are read-only, inherited and sorted by priority.", h.getModel)
	add(s, "upsert_model", "Create a model or update the supplied base fields by ID, optionally auto-filling model card and omitted create metadata from the catalog.", h.upsertModel)
	add(s, "patch_model_associations", "Edit local rules by zero-based associations index. replace_all replaces all local rules.", h.patchModelAssociations)
	add(s, "delete_model", "Soft-delete a model after exact public model ID confirmation.", h.deleteModel)
}

func (h *Handler) listModels(ctx context.Context, in modelsFilter) (object, error) {
	q := h.DB.Model.Query()
	if in.Status != "" {
		q = q.Where(model.StatusEQ(model.Status(in.Status)))
	}
	if in.Developer != "" {
		q = q.Where(model.DeveloperEQ(in.Developer))
	}
	if in.Type != "" {
		q = q.Where(model.TypeEQ(model.Type(in.Type)))
	}
	if in.Keyword != "" {
		q = q.Where(model.Or(model.ModelIDContainsFold(in.Keyword), model.NameContainsFold(in.Keyword)))
	}
	offset, limit := in.bounds()
	rows, err := q.Order(ent.Desc(model.FieldUpdatedAt), ent.Desc(model.FieldID)).Offset(offset).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, err
	}
	pageRows := rows[:min(len(rows), limit)]
	items, err := h.modelPage(ctx, pageRows)
	if err != nil {
		return nil, err
	}
	return object{"items": items, "has_more": len(rows) > limit}, nil
}

func (h *Handler) getModel(ctx context.Context, in modelLookup) (object, error) {
	row, err := lookupModel(ctx, h, in)
	if err != nil {
		return nil, err
	}
	associations, connections, err := resolvedModelConnections(ctx, h, row)
	if err != nil {
		return nil, err
	}
	return object{
		"model": modelSummary(row, connectionCount(connections)), "settings": row.Settings,
		"associations": indexed(modelAssociations(row)), "effective_associations": associations,
		"matched_channels": connectionPreview(connections),
	}, nil
}

type catalogFillMeta struct {
	matched  bool
	status   string
	source   string
	provider string
}

func (h *Handler) upsertModel(ctx context.Context, in upsertModel) (object, error) {
	if in.ID == nil {
		return h.createModelWithCatalog(ctx, in)
	}
	return h.updateModelWithCatalog(ctx, in)
}

func (h *Handler) lookupCatalog(ctx context.Context, developer, modelID string) (*biz.CatalogModelMatch, catalogFillMeta) {
	match, err := h.Models.LookupCatalogModel(ctx, developer, modelID)
	if err != nil {
		log.Warn(ctx, "MCP catalog lookup failed", log.String("model_id", modelID), log.Cause(err))
		return nil, catalogFillMeta{status: "error"}
	}
	if match == nil {
		return nil, catalogFillMeta{status: "not_found"}
	}
	return match, catalogFillMeta{matched: true, status: "matched", source: match.Source, provider: match.Developer}
}

func (h *Handler) createModelWithCatalog(ctx context.Context, in upsertModel) (object, error) {
	modelID := strings.TrimSpace(value(in.ModelID))
	if modelID == "" {
		return nil, problem("model_id is required when creating")
	}
	var match *biz.CatalogModelMatch
	meta := catalogFillMeta{status: "skipped"}
	if in.AutoFillFromCatalog == nil || *in.AutoFillFromCatalog {
		match, meta = h.lookupCatalog(ctx, value(in.Developer), modelID)
	}
	createInput, err := buildCreateModelInput(in, modelID, match)
	if err != nil {
		return nil, err
	}
	var result object
	err = h.Models.RunInTransaction(ctx, func(ctx context.Context) error {
		row, err := h.Models.CreateModel(ctx, createInput)
		if err != nil {
			return err
		}
		if in.Status != nil && model.Status(*in.Status) != row.Status {
			row, err = h.Models.UpdateModelStatus(ctx, row.ID, model.Status(*in.Status))
			if err != nil {
				return err
			}
		}
		_, connections, err := resolvedModelConnections(ctx, h, row)
		if err != nil {
			return err
		}
		result = appendCatalogMeta(modelSummary(row, connectionCount(connections)), meta)
		return nil
	})
	return result, err
}

func (h *Handler) updateModelWithCatalog(ctx context.Context, in upsertModel) (object, error) {
	existing, err := h.DB.Model.Query().Where(model.IDEQ(*in.ID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	targetDev, targetModelID := resolveModelTarget(in, existing)
	identityChanged := targetModelID != existing.ModelID || targetDev != existing.Developer
	var match *biz.CatalogModelMatch
	meta := catalogFillMeta{status: "skipped"}
	if (in.AutoFillFromCatalog != nil && *in.AutoFillFromCatalog) || (in.AutoFillFromCatalog == nil && identityChanged) {
		match, meta = h.lookupCatalog(ctx, targetDev, targetModelID)
	}
	var result object
	err = h.Models.RunInTransaction(ctx, func(ctx context.Context) error {
		q := ent.FromContext(ctx).Model.Query().Where(model.ID(*in.ID))
		q.Modify(lockRow)
		current, err := q.Only(ctx)
		if err != nil {
			return err
		}
		finalDev, finalModelID := resolveModelTarget(in, current)
		if match != nil && (finalDev != targetDev || finalModelID != targetModelID) {
			match = nil
			meta = catalogFillMeta{status: "skipped"}
		}
		row, err := h.applyModelUpdate(ctx, in, current, match)
		if err != nil {
			return err
		}
		_, connections, err := resolvedModelConnections(ctx, h, row)
		if err != nil {
			return err
		}
		result = appendCatalogMeta(modelSummary(row, connectionCount(connections)), meta)
		return nil
	})
	return result, err
}

func (h *Handler) patchModelAssociations(ctx context.Context, in associationsInput) (object, error) {
	var result object
	err := h.Models.RunInTransaction(ctx, func(ctx context.Context) error {
		q := ent.FromContext(ctx).Model.Query().Where(model.ID(in.ID))
		q.Modify(lockRow)
		row, err := q.Only(ctx)
		if err != nil {
			return err
		}
		settings := row.Settings
		if settings == nil {
			settings = &objects.ModelSettings{}
		}
		if err := in.apply(settings); err != nil {
			return err
		}
		updated, err := h.Models.UpdateModel(ctx, row.ID, &ent.UpdateModelInput{Settings: settings})
		if err != nil {
			return err
		}
		_, connections, err := resolvedModelConnections(ctx, h, updated)
		if err != nil {
			return err
		}
		result = object{"associations": indexed(modelAssociations(updated)), "matched_channels": connectionPreview(connections)}
		return nil
	})
	return result, err
}

func (h *Handler) deleteModel(ctx context.Context, in deleteModel) (object, error) {
	var row *ent.Model
	err := h.Models.RunInTransaction(ctx, func(ctx context.Context) error {
		q := ent.FromContext(ctx).Model.Query().Where(model.ID(in.ID))
		q.Modify(lockRow)
		var err error
		row, err = q.Only(ctx)
		if err != nil {
			return err
		}
		if row.ModelID != in.ConfirmModelID || in.ConfirmModelID == "" {
			return problem("confirm_model_id must exactly match the current model_id")
		}
		return h.Models.DeleteModel(ctx, row.ID)
	})
	if err != nil {
		return nil, err
	}
	return object{"deleted": true, "id": row.ID, "model_id": row.ModelID, "deletion": "soft delete"}, nil
}

// 仅对锁定行的本地存储顺序应用索引，继承和排序只参与渠道匹配。
func (in associationsInput) apply(settings *objects.ModelSettings) error {
	items := settings.Associations
	index := len(items)
	if in.Index != nil {
		index = *in.Index
	}
	switch in.Action {
	case "add":
		if in.Association == nil {
			return problem("association is required for add")
		}
		if index < 0 || index > len(items) {
			return problem("index is outside the insertion range")
		}
		assoc, err := decodeAssociation(in.Association)
		if err != nil {
			return err
		}
		items = append(items, nil)
		copy(items[index+1:], items[index:])
		items[index] = assoc
	case "update_at", "remove_at":
		if index < 0 || index >= len(items) {
			return problem("valid local association index is required")
		}
		if in.Action == "remove_at" {
			items = append(items[:index], items[index+1:]...)
		} else if in.Association != nil {
			assoc, err := decodeAssociation(in.Association)
			if err != nil {
				return err
			}
			items[index] = assoc
		} else {
			return problem("association is required for update_at")
		}
	case "reorder":
		return in.reorder(settings)
	case "replace_all":
		if in.Associations == nil {
			return problem("associations is required for replace_all")
		}
		next, err := decodeAssociations(in.Associations)
		if err != nil {
			return err
		}
		items = next
	default:
		return problem("unsupported association action")
	}
	settings.Associations = items
	return nil
}

func (in associationsInput) reorder(settings *objects.ModelSettings) error {
	items := settings.Associations
	if len(in.Order) != len(items) {
		return problem("order must contain every association index exactly once")
	}
	seen := make([]bool, len(items))
	ordered := make([]*objects.ModelAssociation, len(items))
	for i, idx := range in.Order {
		if idx < 0 || idx >= len(items) || seen[idx] {
			return problem("order contains an invalid or duplicate association index")
		}
		seen[idx] = true
		ordered[i] = items[idx]
	}
	settings.Associations = ordered
	return nil
}

func decodeAssociation(in object) (*objects.ModelAssociation, error) {
	if in == nil {
		return nil, problem("association cannot be null")
	}
	var assoc objects.ModelAssociation
	if err := decodeObject(in, &assoc); err != nil {
		return nil, err
	}
	return &assoc, nil
}

func decodeAssociations(list []object) ([]*objects.ModelAssociation, error) {
	out := make([]*objects.ModelAssociation, 0, len(list))
	for _, raw := range list {
		assoc, err := decodeAssociation(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, assoc)
	}
	return out, nil
}

func (h *Handler) modelPage(ctx context.Context, rows []*ent.Model) ([]object, error) {
	items := make([]object, 0, len(rows))
	if len(rows) == 0 {
		return items, nil
	}
	settings, err := h.System.ModelSettings(ctx)
	if err != nil {
		return nil, err
	}
	var channels []*biz.Channel
	for _, row := range rows {
		associations := biz.EffectiveModelAssociations(settings, row)
		// 只在本页首次遇到规则时取渠道，空结果也复用。
		if len(associations) > 0 && channels == nil {
			found, err := h.DB.Channel.Query().Where(channel.StatusIn(channel.StatusEnabled, channel.StatusDisabled)).All(ctx)
			if err != nil {
				return nil, err
			}
			channels = make([]*biz.Channel, len(found))
			for i, ch := range found {
				channels[i] = &biz.Channel{Channel: ch}
			}
		}
		connections := biz.MatchConnections(associations, channels)
		items = append(items, modelSummary(row, connectionCount(connections)))
	}
	return items, nil
}

func (in upsertModel) mergeSettings(current *objects.ModelSettings) *objects.ModelSettings {
	settings := &objects.ModelSettings{}
	if current != nil {
		*settings = *current
	}
	if in.LoadBalancerStrategy != nil {
		settings.LoadBalancerStrategy = *in.LoadBalancerStrategy
	}
	if in.TraceStickyMode != nil {
		settings.TraceStickyMode = *in.TraceStickyMode
	}
	if in.DisableDeveloperSettingsInheritance != nil {
		settings.DisableDeveloperSettingsInheritance = *in.DisableDeveloperSettingsInheritance
	}
	return settings
}

func buildCreateModelInput(in upsertModel, modelID string, match *biz.CatalogModelMatch) (ent.CreateModelInput, error) {
	var fallbackName, fallbackDev, fallbackGroup, fallbackIcon string
	var modelType *model.Type
	card := &objects.ModelCard{}
	if match != nil {
		fallbackName, fallbackDev, fallbackGroup, fallbackIcon = match.Name, match.Developer, match.Group, match.Icon
		modelType = match.Type
		if match.ModelCard != nil {
			card = match.ModelCard
		}
	}
	name := pickString(in.Name, fallbackName)
	if strings.TrimSpace(name) == "" {
		return ent.CreateModelInput{}, problem("model_id and name are required when creating")
	}
	if in.Type != nil {
		modelType = (*model.Type)(in.Type)
	}
	return ent.CreateModelInput{
		ModelID: modelID, Name: name, Icon: pickString(in.Icon, fallbackIcon), Group: pickString(in.Group, fallbackGroup),
		Developer: pickString(in.Developer, fallbackDev), Remark: in.Remark, Type: modelType,
		ModelCard: card, Settings: in.mergeSettings(nil),
	}, nil
}

func resolveModelTarget(in upsertModel, current *ent.Model) (string, string) {
	dev, modelID := current.Developer, current.ModelID
	if in.Developer != nil {
		dev = *in.Developer
	}
	if in.ModelID != nil {
		modelID = *in.ModelID
	}
	return dev, modelID
}

func (h *Handler) applyModelUpdate(ctx context.Context, in upsertModel, current *ent.Model, match *biz.CatalogModelMatch) (*ent.Model, error) {
	patch := &ent.UpdateModelInput{
		ModelID: in.ModelID, Name: in.Name, Developer: in.Developer, Icon: in.Icon, Group: in.Group,
		Remark: in.Remark, Type: (*model.Type)(in.Type), Status: (*model.Status)(in.Status),
	}
	if in.LoadBalancerStrategy != nil || in.TraceStickyMode != nil || in.DisableDeveloperSettingsInheritance != nil {
		patch.Settings = in.mergeSettings(current.Settings)
	}
	if match != nil {
		patch.ModelCard = match.ModelCard
		return h.Models.UpdateModelWithCatalogCard(ctx, current.ID, patch)
	}
	return h.Models.UpdateModel(ctx, current.ID, patch)
}

func appendCatalogMeta(summary object, meta catalogFillMeta) object {
	summary["catalog_matched"] = meta.matched
	summary["catalog_status"] = meta.status
	if meta.source != "" {
		summary["catalog_source"] = meta.source
	}
	if meta.provider != "" {
		summary["catalog_provider"] = meta.provider
	}
	return summary
}

func pickString(explicit *string, fallback string) string {
	if v := value(explicit); strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

func value(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func lookupModel(ctx context.Context, h *Handler, in modelLookup) (*ent.Model, error) {
	if in.ID != nil {
		return h.DB.Model.Query().Where(model.IDEQ(*in.ID)).Only(ctx)
	}
	if in.ModelID != "" {
		return h.DB.Model.Query().Where(model.ModelIDEQ(in.ModelID)).Only(ctx)
	}
	return nil, problem("id or model_id is required")
}
func modelAssociations(m *ent.Model) []*objects.ModelAssociation {
	if m.Settings == nil {
		return nil
	}
	return m.Settings.Associations
}

func resolvedModelConnections(ctx context.Context, h *Handler, m *ent.Model) ([]*objects.ModelAssociation, []*biz.ModelChannelConnection, error) {
	settings, err := h.System.ModelSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	associations := biz.EffectiveModelAssociations(settings, m)
	connections, err := h.Models.QueryModelChannelConnections(ctx, associations)
	return associations, connections, err
}
func modelSummary(m *ent.Model, count int) object {
	return object{"id": m.ID, "model_id": m.ModelID, "name": m.Name, "developer": m.Developer, "type": m.Type, "group": m.Group, "status": m.Status, "associated_channel_count": count, "remark": m.Remark}
}

func connectionCount(items []*biz.ModelChannelConnection) int {
	seen := make(map[int]struct{}, len(items))
	for _, item := range items {
		if item != nil && item.Channel != nil {
			seen[item.Channel.ID] = struct{}{}
		}
	}
	return len(seen)
}
func indexed(items []*objects.ModelAssociation) []object {
	out := make([]object, 0, len(items))
	for i, item := range items {
		out = append(out, object{"index": i, "association": item})
	}
	return out
}
func connectionPreview(items []*biz.ModelChannelConnection) []object {
	out := make([]object, 0, len(items))
	for _, c := range items {
		if c == nil || c.Channel == nil {
			continue
		}
		models := make([]string, 0, len(c.Models))
		for _, m := range c.Models {
			models = append(models, m.RequestModel)
		}
		out = append(out, object{"channel_id": c.Channel.ID, "channel_name": c.Channel.Name, "models": models, "priority": c.Priority})
	}
	return out
}
