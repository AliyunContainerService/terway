package credential

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	apiErr "github.com/AliyunContainerService/terway/pkg/aliyun/client/errors"
	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	sts "github.com/alibabacloud-go/sts-20150401/v2/client"
	"github.com/alibabacloud-go/tea/dara"
	"k8s.io/utils/ptr"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

func assumeRole(ctx context.Context, config ClientConfig, arn string, source *provider.Credentials) (*sts.AssumeRoleResponseBody, error) {
	if source == nil || source.AccessKeyId == "" || source.AccessKeySecret == "" {
		return nil, errors.New("incomplete STS source credentials")
	}
	endpoint := provider.GetSTSEndpoint(config.RegionID, config.NetworkType == "vpc")
	domain, err := parseURL(endpoint)
	if err != nil || domain == "" {
		return nil, errors.New("invalid STS endpoint")
	}
	scheme := config.Scheme
	switch {
	case strings.HasPrefix(endpoint, "http://"):
		scheme = schemeHTTP
	case strings.HasPrefix(endpoint, "https://"):
		scheme = schemeHTTPS
	}

	sdkConfig := provideSDKV2Config(config, nil)
	sdkConfig.Endpoint = &domain
	sdkConfig.Protocol = ptr.To(schemeFromEnv("STS_SCHEME", scheme))
	// Explicit per-hop credentials prevent the SDK from selecting a default
	// provider or reusing the credentials of an earlier role in the chain.
	sdkConfig.AccessKeyId = &source.AccessKeyId
	sdkConfig.AccessKeySecret = &source.AccessKeySecret
	sdkConfig.SecurityToken = &source.SecurityToken
	sdkConfig.GlobalParameters = &openapi.GlobalParameters{
		Queries: map[string]*string{"RegionId": &config.RegionID},
	}
	client, err := sts.NewClient(sdkConfig)
	if err != nil {
		return nil, fmt.Errorf("initialize STS SDK client failed: %w", err)
	}
	// Each hop passes through the shared STS limiter; avoid hidden SDK retries.
	client.RetryOptions = &dara.RetryOptions{MaxAttempts: 1}
	resp, err := client.AssumeRoleWithContext(ctx, &sts.AssumeRoleRequest{
		RoleArn:         &arn,
		RoleSessionName: ptr.To(fmt.Sprintf("terway-controlplane-%d", time.Now().Unix())),
		DurationSeconds: ptr.To(int64(3600)),
	}, &dara.RuntimeOptions{Autoretry: ptr.To(false)})
	l := logf.FromContext(ctx)
	if err != nil {
		l.Info("STS AssumeRole failed", "requestID", apiErr.ErrRequestID(err))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("empty STS SDK response")
	}
	l.Info("STS AssumeRole response received", "requestID", dara.StringValue(resp.Body.RequestId))
	return resp.Body, nil
}
