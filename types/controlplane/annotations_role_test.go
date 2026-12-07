package controlplane

import (
	"encoding/json"
	"testing"

	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/types"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodNetworksRoles(t *testing.T) {
	for _, tc := range []struct {
		name, raw       string
		valid, wantRole bool
	}{
		{"legacy", `{"podNetworks":[{"interface":"eth0"}]}`, true, false},
		{"single", `{"podNetworks":[{"eniOptions":{"eniType":"ENI"},"userID":"200","roleName":"Tenant","roleType":"user"}]}`, true, true},
		{"empty-chain", `{"podNetworks":[{"USERID":"200","roleName":"Tenant","roleType":"user","assumeRoleProxyChain":[]}]}`, true, true},
		{"null-chain-with-final", `{"podNetworks":[{"userID":"200","roleName":"Tenant","roleType":"user","assumeRoleProxyChain":null}]}`, true, true},
		{"chain", `{"podNetworks":[{"eniOptions":{"eniType":"ENI"},"userID":"200","roleName":"Tenant","roleType":"user","assumeRoleProxyChain":[{"cloudAccountID":"100","roleNameForPlay":"Proxy","roleType":"user"}]}]}`, true, true},
		{"incomplete", `{"podNetworks":[{"userID":"200"}]}`, false, false},
		{"empty-user-id", `{"podNetworks":[{"userID":""}]}`, true, false},
		{"missing-account", `{"podNetworks":[{"userID":"","roleName":"Tenant","roleType":"user"}]}`, false, false},
		{"empty-role", `{"podNetworks":[{"USERID":"","roleName":"","roleType":""}]}`, true, false},
		{"null-role", `{"podNetworks":[{"userID":null,"roleName":null,"roleType":null}]}`, true, false},
		{"empty-chain-without-final", `{"podNetworks":[{"assumeRoleProxyChain":[]}]}`, true, false},
		{"null-chain-without-final", `{"podNetworks":[{"assumeRoleProxyChain":null}]}`, true, false},
		{"bad-json", `{"podNetworks":[{"assumeRoleProxyChain":"[]"}]}`, false, false},
		{"bad-hop", `{"podNetworks":[{"assumeRoleProxyChain":[{}]}]}`, false, false},
		{"member", `{"podNetworks":[{"eniOptions":{"eniType":"Trunk"},"userID":"200","roleName":"Tenant","roleType":"user"}]}`, true, true},
		{"default-mode", `{"podNetworks":[{"userID":"200","roleName":"Tenant","roleType":"user"}]}`, true, true},
		{"invalid-role-type", `{"podNetworks":[{"eniOptions":{"eniType":"ENI"},"userID":"200","roleName":"Tenant","roleType":"invalid"}]}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{types.PodNetworks: tc.raw}}}
			parsed, err := ParsePodNetworksFromAnnotation(pod)
			var direct PodNetworksAnnotation
			directErr := json.Unmarshal([]byte(tc.raw), &direct)
			if !tc.valid {
				require.Error(t, err)
				require.Error(t, directErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, directErr)
			roundtrip, err := json.Marshal(parsed)
			require.NoError(t, err)
			if tc.name != "chain" {
				require.NotContains(t, string(roundtrip), "assumeRoleProxyChain")
			}
			require.Equal(t, tc.wantRole, parsed.PodNetworks[0].HasRole())
			if !tc.wantRole {
				require.NotContains(t, string(roundtrip), "userID")
				require.NotContains(t, string(roundtrip), "roleName")
				require.NotContains(t, string(roundtrip), "roleType")
			} else {
				require.Contains(t, string(roundtrip), `"userID":"200"`)
			}
		})
	}
}

func TestPodNetworksDecodePreservesUnrelatedFields(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      string
		wantRole role.Config
	}{
		{
			name: "with-role",
			raw:  `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-test"],"securityGroupIDs":["sg-test"],"defaultRoute":true,"userID":"200","roleName":"Tenant","roleType":"user","assumeRoleProxyChain":[{"cloudAccountID":"100","roleNameForPlay":"Proxy","roleType":"user"}]}]}`,
			wantRole: role.Config{
				UserID:               "200",
				RoleName:             "Tenant",
				RoleType:             "user",
				AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "Proxy", RoleType: "user"}},
			},
		},
		{
			name:     "legacy",
			raw:      `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-test"],"securityGroupIDs":["sg-test"],"defaultRoute":true}]}`,
			wantRole: role.Config{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{types.PodNetworks: tc.raw}}}
			parsed, err := ParsePodNetworksFromAnnotation(pod)
			require.NoError(t, err)
			require.Len(t, parsed.PodNetworks, 1)
			network := parsed.PodNetworks[0]
			require.Equal(t, "eth0", network.Interface)
			require.Equal(t, []string{"vsw-test"}, network.VSwitchOptions)
			require.Equal(t, []string{"sg-test"}, network.SecurityGroupIDs)
			require.True(t, network.DefaultRoute)
			require.Equal(t, tc.wantRole, network.Config)
		})
	}
}

func TestExtraRoleFields(t *testing.T) {
	extra := map[string]string{}
	require.Empty(t, GetUserID(extra))
	require.Empty(t, GetRoleName(extra))
	require.Empty(t, GetRoleType(extra))
	require.Nil(t, GetAssumeRoleProxyChain(extra))

	SetUserID(extra, "")
	SetRoleName(extra, "")
	SetRoleType(extra, "")
	require.NoError(t, SetAssumeRoleProxyChain(extra, nil))
	require.Empty(t, extra)

	SetUserID(extra, "200")
	SetRoleName(extra, "TenantRole")
	SetRoleType(extra, "user")
	SetUserID(extra, "")
	SetRoleName(extra, "")
	SetRoleType(extra, "")
	require.Equal(t, "200", GetUserID(extra))
	require.Equal(t, "TenantRole", GetRoleName(extra))
	require.Equal(t, "user", GetRoleType(extra))

	chains := []role.AssumeRoleProxyChain{
		{CloudAccountID: "100", RoleNameForPlay: "ProxyRole", RoleType: "user"},
	}
	require.NoError(t, SetAssumeRoleProxyChain(extra, chains))
	require.Equal(t, chains, GetAssumeRoleProxyChain(extra))

	restored, err := role.FromExtra(extra)
	require.NoError(t, err)
	require.Equal(t, role.Config{
		UserID:               "200",
		RoleName:             "TenantRole",
		RoleType:             "user",
		AssumeRoleProxyChain: chains,
	}, restored)

	require.Nil(t, GetAssumeRoleProxyChain(map[string]string{"assumeRoleProxyChain": "not-json"}))
}
