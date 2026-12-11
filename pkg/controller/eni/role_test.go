package eni

import (
	"context"
	"fmt"
	"testing"

	aliyun "github.com/AliyunContainerService/terway/pkg/aliyun/client"
	"github.com/AliyunContainerService/terway/pkg/aliyun/client/mocks"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	terwayTypes "github.com/AliyunContainerService/terway/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
)

func TestRoleOwnerContext(t *testing.T) {
	r := &ReconcileNetworkInterface{}
	for _, name := range []string{"leni-test", "hdeni-test"} {
		ni := &v1beta1.NetworkInterface{ObjectMeta: metav1.ObjectMeta{Name: name}}
		ni.Spec.ExtraConfig = map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"}
		_, err := r.ownerContext(context.Background(), ni)
		require.Error(t, err)
	}
	ni := &v1beta1.NetworkInterface{}
	ni.Spec.ExtraConfig = map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"}
	ni.Status.TrunkENIID = "trunk-test"
	ni.Status.ENIInfo.Type = v1beta1.ENITypeMember
	_, err := r.ownerContext(context.Background(), ni)
	require.NoError(t, err)

	// ECS-backed HDENI uses BackendAPIECS and is supported.
	ni.Name = "hdeni-ecs"
	ni.Annotations = map[string]string{terwayTypes.ENOApi: terwayTypes.APIEcsHDeni}
	ni.Status.TrunkENIID = "DenseModeTrunkEniId"
	_, err = r.ownerContext(context.Background(), ni)
	require.NoError(t, err)

	// EFLO HDENI uses BackendAPIEFLOHDENI and is rejected.
	ni.Annotations = map[string]string{terwayTypes.ENOApi: terwayTypes.APIEnoHDeni}
	_, err = r.ownerContext(context.Background(), ni)
	require.Error(t, err)

	ni.Name = "eni-bad"
	ni.Annotations = nil
	ni.Spec.ExtraConfig = map[string]string{"assumeRoleProxyChain": "{"}
	_, err = r.ownerContext(context.Background(), ni)
	require.Error(t, err)
}

func TestDeleteEmitsDeleteENIFailedEvent(t *testing.T) {
	recorder := events.NewFakeRecorder(10)
	api := mocks.NewOpenAPI(t)
	ni := &v1beta1.NetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "eni-del-fail"},
		Spec:       v1beta1.NetworkInterfaceSpec{ExtraConfig: map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"}},
	}
	api.On("DeleteNetworkInterfaceV2", mock.Anything, "eni-del-fail").Return(fmt.Errorf("AssumeRole hop 1: Forbidden.RAM")).Once()
	r := &ReconcileNetworkInterface{aliyun: api, record: recorder}
	require.Error(t, r.delete(context.Background(), ni))
	ev := <-recorder.Events
	require.Contains(t, ev, terwayTypes.EventDeleteENIFailed)
	require.Contains(t, ev, "AssumeRole hop 1: Forbidden.RAM")
}

var _ = Describe("ENI owner recovery", func() {
	DescribeTable("uses persisted roles without a Pod through attach, detach, and delete", func(member bool) {
		ctx := context.Background()
		extra := map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user", "assumeRoleProxyChain": "[]"}
		ownerCtx := mock.MatchedBy(func(ctx context.Context) bool {
			c, err := role.FromContext(ctx)
			return err == nil && c.UserID == "200" && c.RoleName == "tenant"
		})
		ni := &v1beta1.NetworkInterface{ObjectMeta: metav1.ObjectMeta{Name: "eni-role-recovery", Finalizers: []string{terwayTypes.FinalizerENI}}}
		eniType := "Secondary"
		if member {
			ni.Name += "-member"
			eniType = "Member"
		}
		ni.Spec.ExtraConfig = extra
		Expect(k8sClient.Create(ctx, ni)).To(Succeed())
		ni.Status.InstanceID = "instance-test"
		if member {
			ni.Status.TrunkENIID = "trunk-test"
		}
		ni.Status.Phase = v1beta1.ENIPhaseBinding
		Expect(k8sClient.Status().Update(ctx, ni)).To(Succeed())
		api := mocks.NewOpenAPI(GinkgoT())
		api.On("AttachNetworkInterfaceV2", ownerCtx, mock.MatchedBy(func(o *aliyun.AttachNetworkInterfaceOptions) bool {
			return ptr.Deref(o.TrunkNetworkInstanceID, "") == ni.Status.TrunkENIID
		})).Return(nil).Once()
		api.On("DescribeNetworkInterfaceV2", ownerCtx, mock.Anything).Return([]*aliyun.NetworkInterface{{NetworkInterfaceID: ni.Name, Status: "InUse", Type: eniType}}, nil).Once()
		r := &ReconcileNetworkInterface{client: k8sClient, aliyun: api, resourceBackoff: NewBackoffManager()}
		_, err := r.attach(ctx, ni)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ni.Name}, ni)).To(Succeed())
		Expect(ni.Spec.ExtraConfig).To(Equal(extra))
		Expect(ni.Status.InstanceID).To(Equal("instance-test"))
		api.On("DetachNetworkInterfaceV2", ownerCtx, mock.MatchedBy(func(o *aliyun.DetachNetworkInterfaceOptions) bool {
			return ptr.Deref(o.TrunkID, "") == ni.Status.TrunkENIID
		})).Return(nil).Once()
		api.On("DescribeNetworkInterfaceV2", ownerCtx, mock.Anything).Return([]*aliyun.NetworkInterface{{NetworkInterfaceID: ni.Name, Status: "Available", Type: "Secondary"}}, nil).Once()
		_, err = r.detach(ctx, ni)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ni.Name}, ni)).To(Succeed())
		Expect(k8sClient.Delete(ctx, ni)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ni.Name}, ni)).To(Succeed())
		api.On("DeleteNetworkInterfaceV2", ownerCtx, ni.Name).Return(nil).Once()
		Expect(r.delete(ctx, ni)).To(Succeed())
	}, Entry("exclusive", false), Entry("member", true))
})
