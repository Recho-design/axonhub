// 职责: 验证渠道覆写 API Key 选项查询的跨项目权限和密钥隔离。
// 关联文件:
//
//	internal/server/gql/channel_override_api_key_option.go
//	internal/ent/schema/api_key.go
package gql

import (
	"context"
	"testing"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/stretchr/testify/require"
)

func TestChannelOverrideAPIKeyOptionsRespectAccessAndHideSecrets(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:channel-key-options?mode=memory&_fk=1")
	t.Cleanup(func() { _ = db.Close() })
	setup := authz.WithTestBypass(ent.NewContext(context.Background(), db))
	owner := db.User.Create().SetEmail("owner@test.local").SetPassword("password").SetIsOwner(true).SaveX(setup)
	member := db.User.Create().SetEmail("member@test.local").SetPassword("password").SaveX(setup)
	projectA := db.Project.Create().SetName("Project A").SaveX(setup)
	projectB := db.Project.Create().SetName("Project B").SaveX(setup)
	memberScopes := []string{string(scopes.ScopeReadAPIKeys)}
	membership := db.UserProject.Create().SetUserID(member.ID).SetProjectID(projectA.ID).SetScopes(memberScopes).SaveX(setup)
	member.Edges.ProjectUsers = []*ent.UserProject{membership}
	makeKey := func(name, value string, projectID, userID int, keyType apikey.Type) *ent.APIKey {
		return db.APIKey.Create().SetName(name).SetKey(value).SetProjectID(projectID).SetUserID(userID).SetType(keyType).SetStatus(apikey.StatusEnabled).SaveX(setup)
	}
	visible := makeKey("visible-user", "secret-visible", projectA.ID, owner.ID, apikey.TypeUser)
	personalMine := makeKey("my-personal", "secret-mine", projectA.ID, member.ID, apikey.TypePersonal)
	personalOther := makeKey("other-personal", "secret-other", projectA.ID, owner.ID, apikey.TypePersonal)
	foreignProject := makeKey("foreign-project", "secret-foreign", projectB.ID, owner.ID, apikey.TypeUser)
	noAuth := makeKey("no-auth", "secret-noauth", projectA.ID, member.ID, apikey.TypeNoauth)
	r := &queryResolver{Resolver: &Resolver{client: db}}

	memberCtx := authz.NewUserContext(ent.NewContext(context.Background(), db), member.ID)
	memberCtx = contexts.WithUser(memberCtx, member)
	options, err := r.ChannelOverrideAPIKeyOptions(memberCtx, nil, nil, nil, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []int{visible.ID, personalMine.ID}, optionIDs(options))
	for _, option := range options {
		require.NotContains(t, option.Name, "secret")
		require.NotContains(t, option.ProjectName, "secret")
	}
	byID, err := r.ChannelOverrideAPIKeyOptions(memberCtx, nil, []*objects.GUID{{Type: "APIKey", ID: foreignProject.ID}, {Type: "APIKey", ID: noAuth.ID}}, nil, nil)
	require.NoError(t, err)
	require.Empty(t, byID)

	ownerCtx := authz.NewUserContext(ent.NewContext(context.Background(), db), owner.ID)
	ownerCtx = contexts.WithUser(ownerCtx, owner)
	ownerOptions, err := r.ChannelOverrideAPIKeyOptions(ownerCtx, nil, nil, nil, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []int{visible.ID, personalMine.ID, personalOther.ID, foreignProject.ID}, optionIDs(ownerOptions))
	for _, option := range ownerOptions {
		require.NotContains(t, option.Name, "secret")
	}
}

func optionIDs(options []*ChannelOverrideAPIKeyOption) []int {
	ids := make([]int, len(options))
	for i, option := range options {
		ids[i] = option.ID.ID
	}
	return ids
}
