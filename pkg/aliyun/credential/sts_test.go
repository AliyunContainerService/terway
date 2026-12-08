package credential

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	apiErr "github.com/AliyunContainerService/terway/pkg/aliyun/client/errors"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/stretchr/testify/require"
)

func TestSTSSDKFailsClosedAndDoesNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name, body, code, requestID string
		status                      int
	}{
		{name: "throttled", status: http.StatusTooManyRequests, code: "Throttling.User", requestID: "sts-rate-limit",
			body: `{"Code":"Throttling.User","RequestId":"sts-rate-limit","Message":"throttled"}`},
		{name: "empty", status: http.StatusOK},
		{name: "truncated", status: http.StatusOK, body: `{"Credentials":`},
		{name: "missing credentials", status: http.StatusOK, body: `{"RequestId":"sts-missing"}`, requestID: "sts-missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
			source := &staticRoleProvider{&provider.Credentials{
				AccessKeyId: "test-key", AccessKeySecret: "test-secret", SecurityToken: "test-token",
			}}
			p := newRoleProvider(source, []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}}, ClientConfig{RegionID: "cn-test"})
			got, err := p.Credentials(t.Context())
			require.Error(t, err)
			require.Nil(t, got)
			require.Nil(t, p.current)
			require.EqualValues(t, 1, calls.Load(), "SDK retries must not bypass per-hop throttling")
			if tc.requestID != "" {
				require.ErrorContains(t, err, tc.requestID)
			}
			if tc.code != "" {
				require.True(t, apiErr.ErrorCodeIsAny(err, tc.code))
			}
			for _, secret := range []string{"test-key", "test-secret", "test-token"} {
				require.NotContains(t, err.Error(), secret)
			}
		})
	}
}
