package eni

import (
	"context"

	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	"github.com/AliyunContainerService/terway/pkg/controller/common"
)

func (r *ReconcileNetworkInterface) ownerContext(ctx context.Context, ni *v1beta1.NetworkInterface) (context.Context, error) {
	c, err := role.FromExtra(ni.Spec.ExtraConfig)
	if err != nil {
		return nil, err
	}
	if !c.HasRole() {
		return role.WithExtra(ctx, nil), nil
	}
	if err := common.ValidateRoleBackend(r.resolveBackendAPI(ctx, ni)); err != nil {
		return nil, err
	}
	return role.WithExtra(ctx, ni.Spec.ExtraConfig), nil
}
