package common

import (
	"testing"

	aliyunClient "github.com/AliyunContainerService/terway/pkg/aliyun/client"
	"github.com/stretchr/testify/require"
)

func TestValidateAllocationRole(t *testing.T) {
	configured, err := ValidateAllocationRole(map[string]string{"unrelated": "value"})
	require.NoError(t, err)
	require.False(t, configured)

	configured, err = ValidateAllocationRole(map[string]string{"userID": "200", "roleName": "owner", "roleType": "user"})
	require.NoError(t, err)
	require.True(t, configured)

	configured, err = ValidateAllocationRole(map[string]string{"userID": "200", "assumeRoleProxyChain": "{"})
	require.ErrorContains(t, err, "invalid ENI owner role metadata")
	require.False(t, configured)
}

func TestValidateRoleBackend(t *testing.T) {
	require.NoError(t, ValidateRoleBackend(aliyunClient.BackendAPIECS))
	for _, backend := range []aliyunClient.BackendAPI{aliyunClient.BackendAPIEFLO, aliyunClient.BackendAPIEFLOHDENI} {
		require.ErrorContains(t, ValidateRoleBackend(backend), "ENI owner roles only support ECS backend")
	}
}
