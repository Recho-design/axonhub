// 职责: 按用户跨项目权限查询渠道覆写可选的 API Key，返回安全的名称与项目摘要。
// 关联文件:
//
//	internal/server/gql/axonhub.graphql
//	internal/server/gql/axonhub.resolvers.go
//	internal/ent/schema/api_key.go
//
// 注意事项: 非 Owner 的 personal Key 仅创建者可见，查询和结果均不包含密钥。
package gql

import (
	"context"
	"fmt"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/predicate"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

type ChannelOverrideAPIKeyOption struct {
	ID          objects.GUID
	Name        string
	Status      apikey.Status
	ProjectID   objects.GUID
	ProjectName string
}

func channelOverrideAPIKeyAccess(ctx context.Context) ([]predicate.APIKey, error) {
	user, ok := contexts.GetUser(ctx)
	if !ok || user == nil {
		return nil, fmt.Errorf("API key options require an authenticated user")
	}
	filters := []predicate.APIKey{apikey.TypeNEQ(apikey.TypeNoauth)}
	if scopes.IsDirectOwner(ctx) {
		return filters, nil
	}
	filters = append(filters, apikey.Or(apikey.TypeNEQ(apikey.TypePersonal), apikey.UserIDEQ(user.ID)))
	if scopes.EffectiveSystemScope(ctx, user, scopes.ScopeReadAPIKeys) {
		return filters, nil
	}
	projectIDs := make([]int, 0, len(user.Edges.ProjectUsers))
	for _, membership := range user.Edges.ProjectUsers {
		if scopes.EffectiveProjectScope(ctx, user, membership.ProjectID, scopes.ScopeReadAPIKeys) {
			projectIDs = append(projectIDs, membership.ProjectID)
		}
	}
	return append(filters, apikey.ProjectIDIn(projectIDs...)), nil
}

func resolveChannelOverrideAPIKeyOptions(r *queryResolver, ctx context.Context, search *string, ids []*objects.GUID, includeArchived *bool, first *int) ([]*ChannelOverrideAPIKeyOption, error) {
	filters, err := channelOverrideAPIKeyAccess(ctx)
	if err != nil {
		return nil, err
	}
	limit := 100
	if first != nil {
		limit = *first
	}
	if limit < 0 || limit > 200 {
		return nil, fmt.Errorf("first must be between 0 and 200")
	}
	if len(ids) > 200 {
		return nil, fmt.Errorf("ids must contain at most 200 API key IDs")
	}
	if limit == 0 {
		return []*ChannelOverrideAPIKeyOption{}, nil
	}
	if search != nil && *search != "" {
		filters = append(filters, apikey.NameContains(*search))
	}
	if includeArchived == nil || !*includeArchived {
		filters = append(filters, apikey.StatusNEQ(apikey.StatusArchived))
	}
	if ids != nil {
		keyIDs := make([]int, 0, len(ids))
		for _, id := range ids {
			if id == nil || id.Type != "APIKey" || id.ID <= 0 {
				return nil, fmt.Errorf("ids must contain valid APIKey IDs")
			}
			keyIDs = append(keyIDs, id.ID)
		}
		filters = append(filters, apikey.IDIn(keyIDs...))
	}
	// Access is fully constrained above; the host reads project names without
	// requiring a separate read_projects grant and never loads the key column.
	return authz.RunAsHost(ctx, r.client, "channel override API key options", func(host context.Context) ([]*ChannelOverrideAPIKeyOption, error) {
		return r.readChannelOverrideAPIKeyOptions(host, filters, limit)
	})
}

func (r *queryResolver) readChannelOverrideAPIKeyOptions(ctx context.Context, filters []predicate.APIKey, limit int) ([]*ChannelOverrideAPIKeyOption, error) {
	keys, err := r.client.APIKey.Query().Where(filters...).
		Select(apikey.FieldID, apikey.FieldName, apikey.FieldStatus, apikey.FieldProjectID).
		Order(ent.Asc(apikey.FieldName), ent.Asc(apikey.FieldID)).Limit(limit).
		WithProject(func(query *ent.ProjectQuery) { query.Select(project.FieldID, project.FieldName) }).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query channel override API key options: %w", err)
	}
	options := make([]*ChannelOverrideAPIKeyOption, 0, len(keys))
	for _, key := range keys {
		if key.Edges.Project == nil {
			continue
		}
		options = append(options, &ChannelOverrideAPIKeyOption{
			ID: objects.GUID{Type: "APIKey", ID: key.ID}, Name: key.Name, Status: key.Status,
			ProjectID: objects.GUID{Type: "Project", ID: key.ProjectID}, ProjectName: key.Edges.Project.Name,
		})
	}
	return options, nil
}
