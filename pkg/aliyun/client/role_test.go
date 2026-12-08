package client

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	"github.com/AliyunContainerService/terway/pkg/aliyun/credential"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/feature"
	"github.com/AliyunContainerService/terway/types/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/util/wait"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func extraFromRoleConfig(t *testing.T, c role.Config) map[string]string {
	t.Helper()
	extra := map[string]string{}
	controlplane.SetUserID(extra, c.UserID)
	controlplane.SetRoleName(extra, c.RoleName)
	controlplane.SetRoleType(extra, c.RoleType)
	require.NoError(t, controlplane.SetAssumeRoleProxyChain(extra, c.AssumeRoleProxyChain))
	return extra
}

type testRoleSource struct{}

func (*testRoleSource) Credentials(context.Context) (*provider.Credentials, error) {
	return &provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret", SecurityToken: "source-token"}, nil
}

func TestRoleAPIIdentities(t *testing.T) {
	for _, mode := range []string{"exclusive", "member"} {
		t.Run(mode, func(t *testing.T) { testRoleAPIIdentities(t, mode == "member") })
	}
}

func testRoleAPIIdentities(t *testing.T, member bool) {
	status := ENIStatusAvailable
	var trunkID *string
	if member {
		trunkID = ptr.To("trunk-test")
	}
	deleted := false
	var actions []string
	var attributes atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		action := r.Form.Get("Action")
		if action == "" {
			action = r.Header.Get("x-acs-action")
		}
		actions = append(actions, action)
		key, token := r.Form.Get("AccessKeyId"), r.Form.Get("SecurityToken")
		if key == "" {
			auth := r.Header.Get("Authorization")
			for _, k := range []string{"source-key", "proxy-key", "tenant-key"} {
				if strings.Contains(auth, k) {
					key = k
				}
			}
			token = r.Header.Get("x-acs-security-token")
		}
		expected := "tenant"
		if action == "AttachNetworkInterface" || action == "DetachNetworkInterface" {
			expected = "source"
		}
		if action == "AssumeRole" {
			if strings.Contains(r.Form.Get("RoleArn"), "::100:") {
				expected = "source"
			} else {
				expected = "proxy"
			}
		}
		assert.Equal(t, expected+"-key", key, action)
		assert.Equal(t, expected+"-token", token, action)
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "AssumeRole":
			next := "tenant"
			if expected == "source" {
				next = "proxy"
			}
			_, _ = fmt.Fprintf(w, `{"RequestId":"test","Credentials":{"AccessKeyId":%q,"AccessKeySecret":"test-secret","SecurityToken":%q,"Expiration":%q}}`, next+"-key", next+"-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "DescribeVSwitches":
			_, _ = fmt.Fprint(w, `{"RequestId":"test","VSwitches":{"VSwitch":[{"VSwitchId":"vsw-test","ZoneId":"zone-test","AvailableIpAddressCount":10}]}}`)
		case "CreateNetworkInterface":
			assert.Equal(t, "vsw-test", r.Form.Get("VSwitchId"))
			assert.Equal(t, "sg-test", r.Form.Get("SecurityGroupIds.1"))
			assert.NotEmpty(t, r.Form.Get("ClientToken"))
			assert.Equal(t, "Secondary", r.Form.Get("InstanceType"))
			_, _ = fmt.Fprint(w, `{"RequestId":"create-req","NetworkInterfaceId":"eni-test","Status":"Available"}`)
		case "AttachNetworkInterface", "DetachNetworkInterface":
			assert.Equal(t, "eni-test", r.Form.Get("NetworkInterfaceId"))
			assert.Equal(t, "instance-test", r.Form.Get("InstanceId"))
			assert.Equal(t, ptr.Deref(trunkID, ""), r.Form.Get("TrunkNetworkInstanceId"))
			if action == "AttachNetworkInterface" {
				status = ENIStatusInUse
			} else {
				status = ENIStatusAvailable
			}
			_, _ = fmt.Fprint(w, `{"RequestId":"attach-req"}`)
		case "DescribeNetworkInterfaces":
			if deleted {
				_, _ = fmt.Fprint(w, `{"RequestId":"test","TotalCount":0,"NetworkInterfaceSets":{"NetworkInterfaceSet":[]}}`)
				return
			}
			eniType := ENITypeSecondary
			if member && status == ENIStatusInUse {
				eniType = ENITypeMember
			}
			_, _ = fmt.Fprintf(w, `{"RequestId":"desc-req","TotalCount":1,"NetworkInterfaceSets":{"NetworkInterfaceSet":[{"NetworkInterfaceId":"eni-test","Status":%q,"Type":%q}]}}`, status, eniType)
		case "DescribeNetworkInterfaceAttribute":
			id := "attr-req-1"
			if attributes.Add(1) > 1 {
				id = "known-attribute-request"
			}
			_, _ = fmt.Fprintf(w, `{"RequestId":%q,"NetworkInterfaceId":"eni-test","Status":%q,"Type":"Secondary"}`, id, status)
		case "DeleteNetworkInterface":
			deleted = true
			_, _ = fmt.Fprint(w, `{"RequestId":"known-delete-request"}`)
		default:
			t.Errorf("unexpected API %q", action)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	for _, service := range []string{"ECS", "VPC", "STS"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			action := r.Header.Get("x-acs-action")
			switch service {
			case "VPC":
				assert.Equal(t, "DescribeVSwitches", action)
			case "STS":
				assert.Equal(t, "AssumeRole", action)
			case "ECS":
				assert.NotContains(t, []string{"DescribeVSwitches", "AssumeRole"}, action)
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		endpoint := service + "_ENDPOINT"
		if service == "STS" {
			endpoint = "ALIBABA_CLOUD_STS_ENDPOINT"
		}
		t.Setenv(endpoint, server.URL)
		t.Setenv(service+"_SCHEME", "HTTP")
	}
	t.Setenv("ALICLOUD_CLIENT_SCHEME", "HTTP")
	source, err := credential.InitializeClientMgr("cn-test", &testRoleSource{})
	require.NoError(t, err)
	api := NewAPIFacade(source, nil)
	c := role.Config{UserID: "200", RoleName: "Tenant", RoleType: "user", AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "Proxy", RoleType: "user"}}}
	extra := extraFromRoleConfig(t, c)
	var logs bytes.Buffer
	baseCtx := log.IntoContext(t.Context(), zap.New(zap.WriteTo(&logs)))
	ctx := role.WithExtra(baseCtx, extra)
	owner1, err := source.ClientForRole(c)
	require.NoError(t, err)
	require.True(t, owner1.ECS().GetCloseTrace())
	require.True(t, owner1.VPC().GetCloseTrace())
	require.False(t, source.ECS().GetCloseTrace())
	require.False(t, source.VPC().GetCloseTrace())
	owner2, err := source.ClientForRole(c)
	require.NoError(t, err)
	require.Same(t, owner1, owner2)
	other := c
	other.AssumeRoleProxyChain = nil
	owner3, err := source.ClientForRole(other)
	require.NoError(t, err)
	require.NotSame(t, owner1, owner3)
	_, err = api.GetVPC().DescribeVSwitchByID(ctx, "vsw-test")
	require.NoError(t, err)
	_, err = api.CreateNetworkInterfaceV2(ctx, &CreateNetworkInterfaceOptions{NetworkInterfaceOptions: &NetworkInterfaceOptions{VSwitchID: "vsw-test", SecurityGroupIDs: []string{"sg-test"}, IPCount: 1}})
	require.NoError(t, err)
	eni, err := api.WaitForNetworkInterfaceV2(ctx, "eni-test", ENIStatusAvailable, wait.Backoff{Steps: 1}, false)
	require.NoError(t, err)
	require.Equal(t, ENIStatusAvailable, eni.Status)
	require.NoError(t, api.AttachNetworkInterfaceV2(ctx, &AttachNetworkInterfaceOptions{NetworkInterfaceID: ptr.To("eni-test"), InstanceID: ptr.To("instance-test"), TrunkNetworkInstanceID: trunkID}))
	eni, err = api.WaitForNetworkInterfaceV2(ctx, "eni-test", ENIStatusInUse, wait.Backoff{Steps: 1}, false)
	require.NoError(t, err)
	require.Empty(t, eni.InstanceID) // Owner responses need not expose the resource instance.
	if member {
		require.Equal(t, ENITypeMember, eni.Type)
	}
	_, err = api.DescribeNetworkInterfaceV2(ctx, &DescribeNetworkInterfaceOptions{NetworkInterfaceIDs: &[]string{"eni-test"}})
	require.NoError(t, err)
	t.Run("single ENI attribute", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, feature.ENIAttributeBasic, true)
		for range 2 {
			_, err := api.DescribeNetworkInterfaceV2(ctx, &DescribeNetworkInterfaceOptions{NetworkInterfaceIDs: &[]string{"eni-test"}})
			require.NoError(t, err)
		}
	})
	require.Contains(t, actions, "DescribeNetworkInterfaceAttribute")
	// Restore from persisted metadata with a fresh client manager, as after restart.
	fresh, err := credential.InitializeClientMgr("cn-test", &testRoleSource{})
	require.NoError(t, err)
	api = NewAPIFacade(fresh, nil)
	ctx = role.WithExtra(baseCtx, extra)
	require.NoError(t, api.DetachNetworkInterfaceV2(ctx, &DetachNetworkInterfaceOptions{NetworkInterfaceID: ptr.To("eni-test"), InstanceID: ptr.To("instance-test"), TrunkID: trunkID}))
	_, err = api.WaitForNetworkInterfaceV2(ctx, "eni-test", ENIStatusAvailable, wait.Backoff{Steps: 1}, false)
	require.NoError(t, err)
	require.NoError(t, api.DeleteNetworkInterfaceV2(ctx, "eni-test"))
	require.Contains(t, actions, "DescribeNetworkInterfaces")
	require.Contains(t, actions, "DeleteNetworkInterface")
	require.Contains(t, logs.String(), "known-delete-request")
	require.Contains(t, logs.String(), "known-attribute-request")
	for _, probe := range []string{"test-secret", "source-token", "tenant-key", "tenant-token"} {
		require.NotContains(t, logs.String(), probe)
	}
}

func TestAssumeRoleUsesOpenAPILimit(t *testing.T) {
	source, err := credential.InitializeClientMgr("cn-test", &testRoleSource{})
	require.NoError(t, err)
	api := NewAPIFacade(source, FromMap(map[string]int{"AssumeRole": 0}))
	ctx := role.WithExtra(t.Context(), map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"})

	_, err = api.GetVPC().DescribeVSwitchByID(ctx, "vsw-test")
	require.ErrorContains(t, err, "AssumeRole hop 1: wait for STS capacity")
}

func TestRoleUnsupportedModes(t *testing.T) {
	ctx := role.WithExtra(context.Background(), map[string]string{"userID": "200", "roleName": "tenant", "roleType": "user"})
	api := &APIFacade{}
	for _, backend := range []BackendAPI{BackendAPIEFLO, BackendAPIEFLOHDENI} {
		_, err := api.CreateNetworkInterfaceV2(SetBackendAPI(ctx, backend))
		require.Error(t, err)
		require.Error(t, api.AttachNetworkInterfaceV2(SetBackendAPI(ctx, backend)))
		require.Error(t, api.DetachNetworkInterfaceV2(SetBackendAPI(ctx, backend)))
	}
	bad := role.WithExtra(context.Background(), map[string]string{"assumeRoleProxyChain": "{"})
	require.Error(t, api.AttachNetworkInterfaceV2(bad))
	require.Error(t, api.DeleteNetworkInterfaceV2(bad, "eni-test"))
}

func TestRoleConcurrentSDKAndLegacyCalls(t *testing.T) {
	var stsCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("x-acs-action") {
		case "AssumeRole":
			stsCalls.Add(1)
			writeRoleTestCredentials(w)
		case "DescribeVSwitches":
			_, _ = fmt.Fprint(w, `{"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-test","ZoneId":"zone-test"}]}}`)
		default:
			_, _ = fmt.Fprint(w, `{"RequestId":"request-1","NetworkInterfaceId":"eni-test","Status":"Available"}`)
		}
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")
	t.Setenv("ECS_ENDPOINT", server.URL)
	t.Setenv("ECS_SCHEME", "HTTP")
	t.Setenv("VPC_ENDPOINT", server.URL)
	t.Setenv("VPC_SCHEME", "HTTP")
	api, ctx := newRoleV2TestAPI(t)
	group, groupCtx := errgroup.WithContext(ctx)
	start := make(chan struct{})
	for i := range 16 {
		group.Go(func() error {
			<-start
			if i%2 == 0 {
				return roleTestECSCall(groupCtx, api, "create")
			}
			return roleTestECSCall(groupCtx, api, "attribute")
		})
	}
	group.Go(func() error {
		<-start
		if _, err := api.GetVPC().DescribeVSwitchByID(groupCtx, "vsw-test"); err != nil {
			return err
		}
		_, err := api.GetVPC().DescribeVSwitchByID(role.WithExtra(groupCtx, nil), "vsw-test")
		return err
	})
	close(start)
	require.NoError(t, group.Wait())
	require.EqualValues(t, 2, stsCalls.Load())
}

func newRoleV2TestAPI(t *testing.T) (*APIFacade, context.Context) {
	t.Helper()
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, feature.ENIAttributeBasic, true)
	source, err := credential.InitializeClientMgr("cn-test", &testRoleSource{})
	require.NoError(t, err)
	config := role.Config{
		UserID: "200", RoleName: "owner", RoleType: "user",
		AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "proxy", RoleType: "user"}},
	}
	extra := extraFromRoleConfig(t, config)
	return NewAPIFacade(source, nil), role.WithExtra(t.Context(), extra)
}

func roleTestECSCall(ctx context.Context, api *APIFacade, action string) error {
	if action == "create" {
		_, err := api.CreateNetworkInterfaceV2(ctx, &CreateNetworkInterfaceOptions{
			NetworkInterfaceOptions: &NetworkInterfaceOptions{VSwitchID: "vsw-test", SecurityGroupIDs: []string{"sg-test"}, IPCount: 1},
		})
		return err
	}
	_, err := api.DescribeNetworkInterfaceV2(ctx, &DescribeNetworkInterfaceOptions{NetworkInterfaceIDs: &[]string{"eni-test"}})
	return err
}

func writeRoleTestCredentials(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"owner-key","AccessKeySecret":"owner-secret","SecurityToken":"owner-token","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

func TestRoleDeleteConfirmsOwnerNotFound(t *testing.T) {
	for _, attribute := range []bool{false, true} {
		t.Run(fmt.Sprintf("attribute=%t", attribute), func(t *testing.T) {
			featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, feature.ENIAttributeBasic, attribute)
			var polls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !assert.NoError(t, r.ParseForm()) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch action := r.Header.Get("x-acs-action"); action {
				case "AssumeRole":
					_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"owner-key","AccessKeySecret":"owner-secret","SecurityToken":"owner-token","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				case "DeleteNetworkInterface":
					assert.Equal(t, "owner-token", r.Form.Get("SecurityToken"))
					_, _ = fmt.Fprint(w, `{"RequestId":"delete-request"}`)
				case "DescribeNetworkInterfaceAttribute", "DescribeNetworkInterfaces":
					if attribute {
						assert.Equal(t, "DescribeNetworkInterfaceAttribute", action)
						assert.Equal(t, "owner-token", r.Header.Get("x-acs-security-token"))
					} else {
						assert.Equal(t, "DescribeNetworkInterfaces", action)
						assert.Equal(t, "owner-token", r.Form.Get("SecurityToken"))
					}
					if polls.Add(1) == 1 {
						w.WriteHeader(http.StatusForbidden)
						_, _ = fmt.Fprint(w, `{"Code":"Forbidden.RAM","RequestId":"denied-poll","Message":"token-bearing error text"}`)
						return
					}
					if attribute {
						w.WriteHeader(http.StatusNotFound)
						_, _ = fmt.Fprint(w, `{"Code":"InvalidEniId.NotFound","RequestId":"absent-poll","Message":"token-bearing error text"}`)
						return
					}
					_, _ = fmt.Fprint(w, `{"RequestId":"absent-poll","NetworkInterfaceSets":{"NetworkInterfaceSet":[]}}`)
				default:
					t.Errorf("unexpected API %q", action)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
			t.Setenv("STS_SCHEME", "HTTP")
			t.Setenv("ECS_ENDPOINT", server.URL)
			t.Setenv("ECS_SCHEME", "HTTP")
			source, err := credential.InitializeClientMgr("cn-test", &testRoleSource{})
			require.NoError(t, err)
			api := NewAPIFacade(source, nil)
			var logs bytes.Buffer
			ctx := log.IntoContext(role.WithExtra(t.Context(), map[string]string{"userID": "100", "roleName": "owner", "roleType": "user"}), zap.New(zap.WriteTo(&logs)))
			require.NoError(t, api.DeleteNetworkInterfaceV2(ctx, "eni-test"))
			require.EqualValues(t, 2, polls.Load())
			require.Contains(t, logs.String(), "denied-poll")
			require.Contains(t, logs.String(), "absent-poll")
		})
	}
}
