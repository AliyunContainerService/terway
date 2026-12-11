package client

import (
	"context"
	"fmt"

	"github.com/AliyunContainerService/terway/pkg/aliyun/credential"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
)

func roleFromECSContext(ctx context.Context) (role.Config, bool, error) {
	c, err := role.FromContext(ctx)
	if err != nil || !c.HasRole() {
		return role.Config{}, false, err
	}
	if GetBackendAPI(ctx) != BackendAPIECS {
		return role.Config{}, false, fmt.Errorf("ENI owner roles only support ECS backend")
	}
	return c, true, nil
}

func resolveOwnerClient(source credential.Client, c role.Config) (credential.Client, error) {
	manager, ok := source.(interface {
		ClientForRole(role.Config) (credential.Client, error)
	})
	if !ok {
		return nil, fmt.Errorf("client does not support ENI owner roles")
	}
	return manager.ClientForRole(c)
}

func ownerClient(ctx context.Context, source credential.Client) (credential.Client, error) {
	c, ok, err := roleFromECSContext(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return source, nil
	}
	return resolveOwnerClient(source, c)
}

func (a *APIFacade) ownerECS(ctx context.Context) (ECS, error) {
	c, ok, err := roleFromECSContext(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return a.ecsService, nil
	}
	service, ok := a.ecsService.(*ECSService)
	if !ok {
		return nil, fmt.Errorf("roles require managed ECS service")
	}
	owner, err := resolveOwnerClient(service.ClientSet, c)
	if err != nil {
		return nil, err
	}
	cp := *service
	cp.ClientSet = owner
	return &cp, nil
}

func validateRoleBackend(ctx context.Context) error {
	_, _, err := roleFromECSContext(ctx)
	return err
}
