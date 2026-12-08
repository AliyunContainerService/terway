package credential

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	apiErr "github.com/AliyunContainerService/terway/pkg/aliyun/client/errors"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/log"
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

func TestSTSLogsRequestID(t *testing.T) {
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{
			name: "success", status: http.StatusOK, message: "STS AssumeRole response received",
			body: `{"RequestId":"sts-test-id","Credentials":{"AccessKeyId":"hidden-key","AccessKeySecret":"hidden-secret","SecurityToken":"hidden-token"}}`,
		},
		{
			name: "failure", status: http.StatusForbidden, message: "STS AssumeRole failed",
			body: `{"RequestId":"sts-test-id","Code":"Forbidden.RAM","Message":"hidden-error-details"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)

			var logs []string
			logger := funcr.NewJSON(func(line string) { logs = append(logs, line) }, funcr.Options{})
			ctx := log.IntoContext(t.Context(), logger)
			config := ClientConfig{RegionID: "cn-test"}
			source := &provider.Credentials{AccessKeyId: "test-key", AccessKeySecret: "test-secret"}
			_, err := assumeRole(ctx, config, "acs:ram::100:role/owner", source)
			if tc.status == http.StatusOK {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "hidden-error-details")
			}

			require.Len(t, logs, 1)
			var fields map[string]any
			require.NoError(t, json.Unmarshal([]byte(logs[0]), &fields))
			require.Equal(t, tc.message, fields["msg"])
			require.Equal(t, "sts-test-id", fields["requestID"])
			require.NotContains(t, logs[0], "hidden-")
		})
	}
}

func TestSTSRejectsInvalidInput(t *testing.T) {
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", "http://[invalid")
	config := ClientConfig{RegionID: "cn-test"}
	const arn = "acs:ram::100:role/owner"

	_, err := assumeRole(t.Context(), config, arn, nil)
	require.ErrorContains(t, err, "incomplete STS source credentials")

	source := &provider.Credentials{AccessKeyId: "test-key", AccessKeySecret: "test-secret"}
	_, err = assumeRole(t.Context(), config, arn, source)
	require.ErrorContains(t, err, "invalid STS endpoint")
}
