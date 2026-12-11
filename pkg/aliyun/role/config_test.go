package role

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfig(t *testing.T) {
	c := Config{
		UserID:   "200",
		RoleName: "TenantRole",
		RoleType: "user",
		AssumeRoleProxyChain: []AssumeRoleProxyChain{
			{CloudAccountID: "100", RoleNameForPlay: "ProxyRole", RoleType: "user"},
		},
	}
	require.True(t, c.HasRole())
	roles, err := c.Roles()
	require.NoError(t, err)
	require.Equal(t, "acs:ram::100:role/proxyrole", roles[0].ARN())
	require.Equal(t, "acs:ram::200:role/tenantrole", roles[1].ARN())

	emptyCfg, err := FromExtra(map[string]string{})
	require.NoError(t, err)
	require.False(t, emptyCfg.HasRole())

	extra := map[string]string{
		"userID":               "200",
		"roleName":             "TenantRole",
		"roleType":             "user",
		"assumeRoleProxyChain": `[{"cloudAccountID":"100","roleNameForPlay":"ProxyRole","roleType":"user"}]`,
	}
	ctx := WithExtra(context.Background(), extra)
	extra["roleName"] = "changed"
	restored, err := FromContext(ctx)
	require.NoError(t, err)
	require.Equal(t, c, restored)

	cleared, err := FromContext(WithExtra(ctx, nil))
	require.NoError(t, err)
	require.False(t, cleared.HasRole())
}

func TestInvalidExtraFailsClosed(t *testing.T) {
	for _, extra := range []map[string]string{
		{"userID": ""},
		{"roleName": ""},
		{"roleType": ""},
		{"userID": "200"},
		{"roleType": "service", "userID": "200", "roleName": "tenant"},
		{"roleType": "invalid", "userID": "200", "roleName": "tenant"},
		{"userID": "200:bad", "roleName": "tenant", "roleType": "user"},
		{"userID": "200", "roleName": "tenant/injected", "roleType": "user"},
		{"userID": "200", "roleName": "tenant:injected", "roleType": "user"},
		{"userID": "200", "roleName": "tenant role", "roleType": "user"},
		{"assumeRoleProxyChain": ""},
		{"assumeRoleProxyChain": "[]"},
		{"assumeRoleProxyChain": "null"},
		{"assumeRoleProxyChain": "{"},
		{"assumeRoleProxyChain": `{}`},
		{"assumeRoleProxyChain": `[{"cloudAccountID":"100"}]`},
		{"userID": "200", "roleName": "tenant", "roleType": "user", "assumeRoleProxyChain": "null"},
		{"userID": "200", "roleName": "tenant", "roleType": "user", "assumeRoleProxyChain": `[null]`},
	} {
		_, err := FromContext(WithExtra(context.Background(), extra))
		require.Error(t, err, "%v", extra)
	}
	c, err := FromExtra(nil)
	require.NoError(t, err)
	require.False(t, c.HasRole())
}

func TestExtraWithoutProxyHops(t *testing.T) {
	c := Config{UserID: "200", RoleName: "tenant", RoleType: "user"}
	extra := map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"}
	withoutChain, err := FromExtra(extra)
	require.NoError(t, err)
	require.Equal(t, c, withoutChain)

	extra["assumeRoleProxyChain"] = "[]"
	emptyChain, err := FromExtra(extra)
	require.NoError(t, err)
	require.Equal(t, c, emptyChain)
}

func TestChainDepthAndRoleNameBounds(t *testing.T) {
	maxName := strings.Repeat("a", maxRoleNameLength)
	okChain := make([]AssumeRoleProxyChain, maxProxyChainDepth)
	for i := range okChain {
		okChain[i] = AssumeRoleProxyChain{CloudAccountID: "100", RoleNameForPlay: maxName, RoleType: "user"}
	}
	c := Config{UserID: "200", RoleName: maxName, RoleType: "user", AssumeRoleProxyChain: okChain}
	roles, err := c.Roles()
	require.NoError(t, err)
	require.Len(t, roles, maxProxyChainDepth+1)

	tooDeep := c
	tooDeep.AssumeRoleProxyChain = append(append([]AssumeRoleProxyChain(nil), okChain...), AssumeRoleProxyChain{CloudAccountID: "100", RoleNameForPlay: "extra", RoleType: "user"})
	_, err = tooDeep.Roles()
	require.ErrorContains(t, err, "maximum depth")

	tooLongFinal := Config{UserID: "200", RoleName: maxName + "a", RoleType: "user"}
	_, err = tooLongFinal.Roles()
	require.Error(t, err)

	tooLongHop := Config{UserID: "200", RoleName: "tenant", RoleType: "user", AssumeRoleProxyChain: []AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: maxName + "a", RoleType: "user"}}}
	_, err = tooLongHop.Roles()
	require.Error(t, err)
}
