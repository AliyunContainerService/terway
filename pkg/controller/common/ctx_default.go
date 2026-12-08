package common

import (
	"context"

	"github.com/AliyunContainerService/terway/pkg/aliyun/role"

	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
)

// WithCtx extract fields from v1beta1.Allocation and set to context.Context
func WithCtx(ctx context.Context, alloc *v1beta1.Allocation) context.Context {
	if alloc == nil {
		return ctx
	}
	return role.WithExtra(ctx, alloc.ExtraConfig)
}

var PodENIPreStartDone = make(chan struct{})
