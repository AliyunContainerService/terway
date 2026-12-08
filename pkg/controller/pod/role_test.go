package pod

import (
	"context"

	"github.com/aliyun/alibaba-cloud-sdk-go/services/vpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	aliyun "github.com/AliyunContainerService/terway/pkg/aliyun/client"
	"github.com/AliyunContainerService/terway/pkg/aliyun/client/mocks"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	vswpool "github.com/AliyunContainerService/terway/pkg/vswitch"
	terwayTypes "github.com/AliyunContainerService/terway/types"
	"github.com/AliyunContainerService/terway/types/controlplane"
)

func newRoleTestNode(name string, lingJun bool) *corev1.Node {
	labels := map[string]string{
		corev1.LabelTopologyRegion:     "cn-test",
		corev1.LabelTopologyZone:       "cn-test-a",
		corev1.LabelInstanceTypeStable: "ecs.g7.large",
	}
	providerID := "cn-test.i-test"
	if lingJun {
		labels[terwayTypes.LingJunNodeLabelKey] = "true"
		providerID = "i-lingjun"
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{ProviderID: providerID},
	}
}

var _ = Describe("Pod role persistence and preflight", func() {
	It("parses pod-networks role chain, queries vSwitch with owner role, persists ExtraConfig, and retains role on rollback", func() {
		ctx := context.Background()
		wantRole := role.Config{
			UserID:               "200",
			RoleName:             "tenant",
			RoleType:             "user",
			AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "proxy", RoleType: "user"}},
		}
		wantExtra := map[string]string{}
		controlplane.SetUserID(wantExtra, wantRole.UserID)
		controlplane.SetRoleName(wantExtra, wantRole.RoleName)
		controlplane.SetRoleType(wantExtra, wantRole.RoleType)
		Expect(controlplane.SetAssumeRoleProxyChain(wantExtra, wantRole.AssumeRoleProxyChain)).To(Succeed())

		ownerCtx := mock.MatchedBy(func(ctx context.Context) bool {
			got, err := role.FromContext(ctx)
			return err == nil && got.UserID == wantRole.UserID && got.RoleName == wantRole.RoleName && len(got.AssumeRoleProxyChain) == 1
		})

		vpcMock := mocks.NewVPC(GinkgoT())
		vpcMock.On("DescribeVSwitchByID", ownerCtx, "vsw-role").Return(&vpc.VSwitch{
			VSwitchId:               "vsw-role",
			ZoneId:                  "cn-test-a",
			CidrBlock:               "10.0.0.0/24",
			AvailableIpAddressCount: 16,
		}, nil).Once()

		eniID := "eni-role-persist"
		api := mocks.NewOpenAPI(GinkgoT())
		api.On("GetVPC").Return(vpcMock).Maybe()
		api.On("CreateNetworkInterfaceV2", ownerCtx, mock.Anything).Return(&aliyun.NetworkInterface{
			NetworkInterfaceID: eniID,
			Type:               "Secondary",
			Status:             "Available",
		}, nil).Twice()
		api.On("DeleteNetworkInterfaceV2", ownerCtx, eniID).Return(nil).Once()

		swPool, err := vswpool.NewSwitchPool(100, "10m")
		Expect(err).NotTo(HaveOccurred())
		controlplane.SetConfig(&controlplane.Config{})
		r := &ReconcilePod{client: k8sClient, aliyun: api, swPool: swPool, record: events.NewFakeRecorder(100)}

		node := newRoleTestNode("role-parse-node", false)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "role-persist",
				Namespace: "default",
				Annotations: map[string]string{
					terwayTypes.PodNetworks: `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-role"],"securityGroupIDs":["sg-role"],"userID":"200","roleName":"tenant","roleType":"user","assumeRoleProxyChain":[{"cloudAccountID":"100","roleNameForPlay":"proxy","roleType":"user"}]}]}`,
				},
			},
		}

		nodeInfo, allocs, err := r.parse(ctx, pod, node)
		Expect(err).NotTo(HaveOccurred())
		Expect(allocs).To(HaveLen(1))
		Expect(allocs[0].ExtraConfig).To(Equal(wantExtra))
		Expect(allocs[0].ENI.VSwitchID).To(Equal("vsw-role"))

		DeferCleanup(func() {
			ni := &v1beta1.NetworkInterface{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: eniID}, ni); err == nil {
				if controllerutil.RemoveFinalizer(ni, terwayTypes.FinalizerENI) {
					_ = k8sClient.Update(ctx, ni)
				}
				_ = k8sClient.Delete(ctx, ni)
			}
		})

		podENI := &v1beta1.PodENI{ObjectMeta: metav1.ObjectMeta{Name: pod.Name, Namespace: pod.Namespace}}
		Expect(r.createENI(ctx, &allocs, pod, podENI, nodeInfo)).To(Succeed())
		Expect(podENI.Spec.Allocations[0].ExtraConfig).To(Equal(wantExtra))

		stored := &v1beta1.NetworkInterface{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: eniID}, stored)).To(Succeed())
		Expect(stored.Spec.ExtraConfig).To(Equal(wantExtra))
		Expect(controlplane.GetUserID(stored.Spec.ExtraConfig)).To(Equal(wantRole.UserID))
		Expect(controlplane.GetRoleName(stored.Spec.ExtraConfig)).To(Equal(wantRole.RoleName))
		Expect(controlplane.GetRoleType(stored.Spec.ExtraConfig)).To(Equal(wantRole.RoleType))
		Expect(controlplane.GetAssumeRoleProxyChain(stored.Spec.ExtraConfig)).To(Equal(wantRole.AssumeRoleProxyChain))

		// Duplicate NetworkInterface CR fails creation; rollback must retain owner role identity.
		retryAllocs := []*v1beta1.Allocation{{
			ExtraConfig: wantExtra,
			ENI:         v1beta1.ENI{VSwitchID: "vsw-role", SecurityGroupIDs: []string{"sg-role"}},
		}}
		Expect(r.createENI(ctx, &retryAllocs, pod, &v1beta1.PodENI{ObjectMeta: metav1.ObjectMeta{Name: pod.Name, Namespace: pod.Namespace}}, nodeInfo)).NotTo(Succeed())
	})

	It("rejects unsupported backends and invalid role metadata during parse before any VSwitch or ENI cloud call", func() {
		ctx := context.Background()
		vpcMock := mocks.NewVPC(GinkgoT())
		api := mocks.NewOpenAPI(GinkgoT())
		api.On("GetVPC").Return(vpcMock).Maybe()

		swPool, err := vswpool.NewSwitchPool(100, "10m")
		Expect(err).NotTo(HaveOccurred())
		r := &ReconcilePod{client: k8sClient, aliyun: api, swPool: swPool}

		node := newRoleTestNode("role-reject-node", true)
		mixedRolePod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "role-hdeni-pod",
				Namespace: "default",
				Annotations: map[string]string{
					terwayTypes.PodNetworks: `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"]},{"interface":"eth1","vSwitchOptions":["vsw-2"],"securityGroupIDs":["sg-2"],"userID":"200","roleName":"tenant","roleType":"user"}]}`,
				},
			},
		}

		// EFLO backends (LENI and EFLO HDENI) must be rejected before DescribeVSwitchByID runs.
		_, _, err = r.parse(aliyun.SetBackendAPI(ctx, aliyun.BackendAPIEFLO), mixedRolePod, node)
		Expect(err).To(MatchError(ContainSubstring("only support ECS backend")))
		_, _, err = r.parse(aliyun.SetBackendAPI(ctx, aliyun.BackendAPIEFLOHDENI), mixedRolePod, node)
		Expect(err).To(MatchError(ContainSubstring("only support ECS backend")))

		// Invalid partial role metadata in a mixed batch must fail before DescribeVSwitchByID runs.
		invalidMixedPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "role-invalid-pod",
				Namespace: "default",
				Annotations: map[string]string{
					terwayTypes.PodNetworks: `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"],"userID":"200","roleName":"tenant","roleType":"user"},{"interface":"eth1","vSwitchOptions":["vsw-2"],"securityGroupIDs":["sg-2"],"userID":"200"}]}`,
				},
			},
		}
		_, _, err = r.parse(ctx, invalidMixedPod, newRoleTestNode("role-invalid-node", false))
		Expect(err).To(HaveOccurred())

		vpcMock.AssertNotCalled(GinkgoT(), "DescribeVSwitchByID", mock.Anything, mock.Anything)
		api.AssertNotCalled(GinkgoT(), "CreateNetworkInterfaceV2", mock.Anything, mock.Anything)
	})

	DescribeTable("preflights the destination before transferring a retained ENI", func(name string, enoAPI *string, roleName, wantErr string) {
		ctx := context.Background()
		key := types.NamespacedName{Name: "fixed-rebind-" + name, Namespace: "default"}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-node", Labels: map[string]string{terwayTypes.LingJunNodeLabelKey: "true"}}}
		if enoAPI != nil {
			crNode := &v1beta1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: node.Name, Annotations: map[string]string{terwayTypes.ENOApi: *enoAPI}},
				Spec: v1beta1.NodeSpec{NodeMetadata: v1beta1.NodeMetadata{
					InstanceID: "i-test", InstanceType: "ecs.test", RegionID: "cn-test", ZoneID: "cn-test-a",
				}},
			}
			Expect(k8sClient.Create(ctx, crNode)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, crNode) })
		}

		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Annotations: map[string]string{terwayTypes.PodENI: "true"}},
			Spec:       corev1.PodSpec{NodeName: node.Name, Containers: []corev1.Container{{Name: "app", Image: "test"}}},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, pod) })

		extra := map[string]string{}
		controlplane.SetUserID(extra, "200")
		controlplane.SetRoleName(extra, roleName)
		controlplane.SetRoleType(extra, "user")
		podENI := &v1beta1.PodENI{
			ObjectMeta: metav1.ObjectMeta{
				Name:        key.Name,
				Namespace:   key.Namespace,
				Finalizers:  []string{terwayTypes.FinalizerPodENIV2},
				Annotations: map[string]string{terwayTypes.PodUID: "old-uid"},
			},
			Spec: v1beta1.PodENISpec{Allocations: []v1beta1.Allocation{{
				Interface:      "eth0",
				ExtraConfig:    extra,
				AllocationType: v1beta1.AllocationType{Type: v1beta1.IPAllocTypeFixed},
				ENI: v1beta1.ENI{
					ID: "eni-" + key.Name, VSwitchID: "vsw-test", SecurityGroupIDs: []string{"sg-test"},
					AttachmentOptions: v1beta1.AttachmentOptions{Trunk: ptr.To(true)},
				},
			}}},
		}
		Expect(k8sClient.Create(ctx, podENI)).To(Succeed())
		DeferCleanup(func() {
			cur := &v1beta1.PodENI{}
			if err := k8sClient.Get(ctx, key, cur); err == nil {
				if controllerutil.RemoveFinalizer(cur, terwayTypes.FinalizerPodENIV2) {
					_ = k8sClient.Update(ctx, cur)
				}
				_ = k8sClient.Delete(ctx, cur)
			}
		})

		podENI.Status.Phase = v1beta1.ENIPhaseUnbind
		Expect(k8sClient.Status().Update(ctx, podENI)).To(Succeed())
		previousVersion := podENI.ResourceVersion

		api := mocks.NewOpenAPI(GinkgoT())
		r := &ReconcilePod{client: k8sClient, aliyun: api, record: events.NewFakeRecorder(100)}
		_, err := r.reConfig(ctx, pod, podENI, node)
		stored := &v1beta1.PodENI{}
		Expect(k8sClient.Get(ctx, key, stored)).To(Succeed())
		if wantErr == "" {
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.Annotations[terwayTypes.PodUID]).To(Equal(string(pod.UID)))
			Expect(stored.Annotations[terwayTypes.ENOApi]).To(Equal(*enoAPI))
			_, err = r.reConfig(ctx, pod, stored, node)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.Status.Phase).To(Equal(v1beta1.Phase(v1beta1.ENIPhaseBinding)))
		} else {
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(stored.ResourceVersion).To(Equal(previousVersion))
			Expect(stored.Status.Phase).To(Equal(v1beta1.Phase(v1beta1.ENIPhaseUnbind)))
		}
		api.AssertNotCalled(GinkgoT(), "AttachNetworkInterfaceV2", mock.Anything, mock.Anything)
	}, Entry("ECS HDENI", "ecs-hd", ptr.To(terwayTypes.APIEcsHDeni), "tenant", ""),
		Entry("EFLO HDENI", "eflo-hd", ptr.To(terwayTypes.APIEnoHDeni), "tenant", "only support ECS backend"),
		Entry("LENI", "leni", ptr.To(""), "tenant", "only support ECS backend"),
		Entry("ordinary ECS on LingJun", "ecs-member", ptr.To(terwayTypes.APIEcs), "tenant", ""),
		Entry("missing destination Node CR", "missing-cr", (*string)(nil), "tenant", "not found"),
		Entry("invalid persisted role metadata", "invalid-role", ptr.To(terwayTypes.APIEcs), "", "invalid ENI owner role metadata"))
})
