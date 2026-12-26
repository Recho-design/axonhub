// 职责: 提供项目与 API 密钥的查询和管理工具，并只在新建时回传一次密钥明文。
// 关联文件:
//
//	internal/server/mcp/server.go
//	internal/server/biz/api_key.go
//	internal/ent/project.go
//	internal/ent/apikey.go
package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/objects"
)

type projectsInput struct{ Pagination }
type keysFilter struct {
	Pagination
	ProjectID *int   `json:"project_id,omitempty" jsonschema:"Optional project ID; omit for all visible projects"`
	Status    string `json:"status,omitempty" jsonschema:"Optional enabled, disabled, or archived state"`
	Name      string `json:"name,omitempty" jsonschema:"Optional case-insensitive key name filter"`
}
type createKey struct {
	ProjectID  int      `json:"project_id" jsonschema:"Target project numeric ID"`
	Name       string   `json:"name" jsonschema:"Key display name"`
	Type       string   `json:"type,omitempty" jsonschema:"Key type; defaults to user"`
	Scopes     []string `json:"scopes,omitempty" jsonschema:"Granted service-account scopes"`
	AllowedIPs []string `json:"allowed_ips,omitempty" jsonschema:"Allowed client IPs or CIDRs"`
}
type updateKey struct {
	ID         int            `json:"api_key_id" jsonschema:"API key numeric ID"`
	Name       *string        `json:"name,omitempty" jsonschema:"New display name"`
	Status     *string        `json:"status,omitempty" jsonschema:"enabled, disabled, or archived"`
	Scopes     *[]string      `json:"scopes,omitempty" jsonschema:"Replace service-account scopes"`
	AllowedIPs *[]string      `json:"allowed_ips,omitempty" jsonschema:"Replace allowed IPs"`
	Profiles   map[string]any `json:"profiles,omitempty" jsonschema:"Profile configuration object"`
}
type deleteKey struct {
	ID          int    `json:"api_key_id" jsonschema:"API key numeric ID"`
	ConfirmName string `json:"confirm_name" jsonschema:"Exact current key name"`
}

func (h *Handler) keyTools(s *mcp.Server) {
	add(s, "list_projects", "List visible projects.", func(ctx context.Context, in projectsInput) (object, error) {
		offset, limit := in.bounds()
		rows, err := h.DB.Project.Query().Order(ent.Desc(project.FieldCreatedAt)).Offset(offset).Limit(limit + 1).All(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]object, 0, len(rows))
		for _, p := range rows {
			items = append(items, object{"id": p.ID, "name": p.Name, "description": p.Description, "status": p.Status, "created_at": p.CreatedAt})
		}
		return page(items, limit), nil
	})
	add(s, "list_api_keys", "List API keys with all key values masked.", func(ctx context.Context, in keysFilter) (object, error) {
		q := h.DB.APIKey.Query()
		if in.ProjectID != nil {
			q = q.Where(apikey.ProjectIDEQ(*in.ProjectID))
		}
		if in.Status != "" {
			q = q.Where(apikey.StatusEQ(apikey.Status(in.Status)))
		}
		if in.Name != "" {
			q = q.Where(apikey.NameContainsFold(in.Name))
		}
		offset, limit := in.bounds()
		rows, err := q.Order(ent.Desc(apikey.FieldUpdatedAt)).Offset(offset).Limit(limit + 1).All(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]object, 0, len(rows))
		for _, key := range rows {
			items = append(items, object{"id": key.ID, "project_id": key.ProjectID, "name": key.Name, "type": key.Type, "status": key.Status, "key": mask(key.Key), "scopes": key.Scopes, "allowed_ips": key.AllowedIps, "created_at": key.CreatedAt, "updated_at": key.UpdatedAt})
		}
		return page(items, limit), nil
	})
	add(s, "create_api_key", "Create an API key; the plaintext key is returned exactly once.", func(ctx context.Context, in createKey) (object, error) {
		if strings.TrimSpace(in.Name) == "" {
			return nil, problem("name is required")
		}
		typ := apikey.TypeUser
		if in.Type != "" {
			typ = apikey.Type(in.Type)
		}
		key, err := h.Keys.CreateAPIKey(ctx, ent.CreateAPIKeyInput{Name: in.Name, Type: &typ, Scopes: in.Scopes, AllowedIps: in.AllowedIPs, ProjectID: in.ProjectID})
		if err != nil {
			return nil, err
		}
		return object{"id": key.ID, "project_id": key.ProjectID, "name": key.Name, "type": key.Type, "status": key.Status, "key": key.Key, "warning": "This key is shown once. Copy it now."}, nil
	})
	add(s, "update_api_key", "Update key fields; profiles are preserved unless the API key supports direct profile updates.", func(ctx context.Context, in updateKey) (object, error) {
		if in.Profiles != nil && (in.Name != nil || in.Scopes != nil || in.AllowedIPs != nil || in.Status != nil) {
			return nil, problem("profiles must be updated in a separate call")
		}
		var key *ent.APIKey
		err := h.Keys.RunInTransaction(ctx, func(ctx context.Context) error {
			var err error
			if in.Profiles != nil {
				raw, err := json.Marshal(in.Profiles)
				if err != nil {
					return problem("profiles must be valid JSON")
				}
				var profiles objects.APIKeyProfiles
				if err = json.Unmarshal(raw, &profiles); err != nil {
					return problem("profiles must match the API key profile shape")
				}
				key, err = h.Keys.UpdateAPIKeyProfiles(ctx, in.ID, profiles)
				return err
			}
			patch := ent.UpdateAPIKeyInput{Name: in.Name}
			if in.Scopes != nil {
				patch.Scopes = *in.Scopes
				patch.ClearScopes = len(*in.Scopes) == 0
			}
			if in.AllowedIPs != nil {
				patch.AllowedIps = *in.AllowedIPs
				patch.ClearAllowedIps = len(*in.AllowedIPs) == 0
			}
			if in.Name != nil || in.Scopes != nil || in.AllowedIPs != nil {
				key, err = h.Keys.UpdateAPIKey(ctx, in.ID, patch)
				if err != nil {
					return err
				}
			}
			if in.Status != nil {
				key, err = h.Keys.UpdateAPIKeyStatus(ctx, in.ID, apikey.Status(*in.Status))
			}
			if err == nil && key == nil {
				key, err = h.DB.APIKey.Get(ctx, in.ID)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		return object{"id": key.ID, "project_id": key.ProjectID, "name": key.Name, "type": key.Type, "status": key.Status, "key": mask(key.Key), "scopes": key.Scopes, "allowed_ips": key.AllowedIps}, nil
	})
	add(s, "delete_api_key", "Archive a key after its exact name is confirmed; existing APIKeyService exposes no physical delete operation.", func(ctx context.Context, in deleteKey) (object, error) {
		var key *ent.APIKey
		err := h.Keys.RunInTransaction(ctx, func(ctx context.Context) error {
			q := ent.FromContext(ctx).APIKey.Query().Where(apikey.ID(in.ID))
			q.Modify(lockRow)
			var err error
			key, err = q.Only(ctx)
			if err != nil {
				return err
			}
			if key.Name != in.ConfirmName || in.ConfirmName == "" {
				return problem("confirm_name must exactly match the current API key name")
			}
			key, err = h.Keys.UpdateAPIKeyStatus(ctx, in.ID, apikey.StatusArchived)
			return err
		})
		if err != nil {
			return nil, err
		}
		return object{"archived": true, "id": key.ID, "name": key.Name}, nil
	})
}
