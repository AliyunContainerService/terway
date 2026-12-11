package webhook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	"github.com/AliyunContainerService/terway/types"
	"github.com/AliyunContainerService/terway/types/controlplane"
)

func TestMutatingWebhookPodNetworksRoleRoundTripAndValidation(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1beta1.AddToScheme(scheme))

	cfg := &controlplane.Config{
		EnableTrunk:                 ptr.To(true),
		EnableWebhookInjectResource: ptr.To(false),
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	admit := func(t *testing.T, annotation string) webhook.AdmissionResponse {
		t.Helper()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "role-pod",
				Namespace: "default",
				Annotations: map[string]string{
					types.PodNetworks: annotation,
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "nginx"}},
			},
		}
		raw, err := json.Marshal(pod)
		require.NoError(t, err)

		return podWebhook(context.Background(), &webhook.AdmissionRequest{
			AdmissionRequest: v1.AdmissionRequest{
				Namespace: "default",
				Object:    runtime.RawExtension{Raw: raw},
			},
		}, fakeClient, cfg)
	}
	patchedAnnotation := func(t *testing.T, resp webhook.AdmissionResponse) string {
		t.Helper()
		require.True(t, resp.Allowed, "expected allowed response, got: %v", resp.Result)
		for _, patch := range resp.Patches {
			if patch.Path == "/metadata/annotations/k8s.aliyun.com~1pod-networks" {
				require.Equal(t, "replace", patch.Operation)
				patchedNetworks, ok := patch.Value.(string)
				require.True(t, ok, "expected a JSON string for the pod-networks annotation")
				require.NotEmpty(t, patchedNetworks)
				return patchedNetworks
			}
		}
		t.Fatal("expected webhook replace patch on pod-networks annotation")
		return ""
	}

	t.Run("preserves valid role chain fields through webhook patch", func(t *testing.T) {
		resp := admit(t, `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"],"userID":"200","roleName":"tenant","roleType":"user","assumeRoleProxyChain":[{"cloudAccountID":"100","roleNameForPlay":"proxy","roleType":"user"}]}]}`)
		parsed, err := controlplane.ParsePodNetworksFromAnnotation(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{types.PodNetworks: patchedAnnotation(t, resp)}},
		})
		require.NoError(t, err)
		require.Len(t, parsed.PodNetworks, 1)
		require.Equal(t, role.Config{
			UserID:               "200",
			RoleName:             "tenant",
			RoleType:             "user",
			AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "proxy", RoleType: "user"}},
		}, parsed.PodNetworks[0].Config)
	})

	t.Run("omits empty role fields from webhook patch", func(t *testing.T) {
		for _, chain := range []string{"null", "[]"} {
			t.Run(chain, func(t *testing.T) {
				resp := admit(t, `{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"],"userID":"","roleName":"","roleType":"","assumeRoleProxyChain":`+chain+`}]}`)
				patchedNetworks := patchedAnnotation(t, resp)
				for _, field := range []string{`"userID"`, `"roleName"`, `"roleType"`, `"assumeRoleProxyChain"`} {
					require.NotContains(t, patchedNetworks, field)
				}
			})
		}
	})

	t.Run("denies invalid role metadata at admission", func(t *testing.T) {
		for _, rawAnno := range []string{
			`{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"],"userID":"200","roleName":"tenant","roleType":"service"}]}`,
			`{"podNetworks":[{"interface":"eth0","vSwitchOptions":["vsw-1"],"securityGroupIDs":["sg-1"],"roleName":"tenant"}]}`,
		} {
			require.False(t, admit(t, rawAnno).Allowed)
		}
	})
}
