package common

import (
	"fmt"

	aliyunClient "github.com/AliyunContainerService/terway/pkg/aliyun/client"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
)

// ValidateAllocationRole validates persisted role metadata and reports whether a role is configured.
func ValidateAllocationRole(extra map[string]string) (bool, error) {
	c, err := role.FromExtra(extra)
	if err != nil {
		return false, fmt.Errorf("invalid ENI owner role metadata: %w", err)
	}
	return c.HasRole(), nil
}

func ValidateRoleBackend(backend aliyunClient.BackendAPI) error {
	if backend != aliyunClient.BackendAPIECS {
		return fmt.Errorf("ENI owner roles only support ECS backend")
	}
	return nil
}
