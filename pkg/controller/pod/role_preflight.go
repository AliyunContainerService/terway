package pod

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aliyunClient "github.com/AliyunContainerService/terway/pkg/aliyun/client"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	"github.com/AliyunContainerService/terway/pkg/controller/common"
	"github.com/AliyunContainerService/terway/pkg/utils"
	"github.com/AliyunContainerService/terway/types"
)

type nodeBackend struct {
	api       aliyunClient.BackendAPI
	enoAPI    string
	hasENOAPI bool
}

func (m *ReconcilePod) resolveNodeBackend(ctx context.Context, node *corev1.Node) (nodeBackend, error) {
	if !utils.ISLingJunNode(node.Labels) {
		return nodeBackend{api: aliyunClient.BackendAPIECS}, nil
	}
	crNode := &v1beta1.Node{}
	if err := m.client.Get(ctx, client.ObjectKey{Name: node.Name}, crNode); err != nil {
		return nodeBackend{}, err
	}
	enoAPI, ok := crNode.Annotations[types.ENOApi]
	switch enoAPI {
	case types.APIEcsHDeni, types.APIEcs:
		return nodeBackend{api: aliyunClient.BackendAPIECS, enoAPI: enoAPI, hasENOAPI: ok}, nil
	case types.APIEnoHDeni:
		return nodeBackend{api: aliyunClient.BackendAPIEFLOHDENI, enoAPI: enoAPI, hasENOAPI: ok}, nil
	default:
		return nodeBackend{api: aliyunClient.BackendAPIEFLO, enoAPI: enoAPI, hasENOAPI: ok}, nil
	}
}

func validatePodENIRoleBackend(podENI *v1beta1.PodENI, backend aliyunClient.BackendAPI) error {
	for i := range podENI.Spec.Allocations {
		hasRole, err := common.ValidateAllocationRole(podENI.Spec.Allocations[i].ExtraConfig)
		if err != nil {
			return err
		}
		if hasRole {
			if err := common.ValidateRoleBackend(backend); err != nil {
				return err
			}
		}
	}
	return nil
}
