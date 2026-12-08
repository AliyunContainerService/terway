package credential

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	sts "github.com/alibabacloud-go/sts-20150401/v2/client"
	"github.com/alibabacloud-go/tea/dara"
	"k8s.io/utils/ptr"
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
		scheme = "HTTP"
	case strings.HasPrefix(endpoint, "https://"):
		scheme = "HTTPS"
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
	if value := os.Getenv("X-ACSPROXY-ASCM-CONTEXT"); value != "" {
		sdkConfig.GlobalParameters.Headers = map[string]*string{"x-acsproxy-ascm-context": &value}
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
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("empty STS SDK response")
	}
	return resp.Body, nil
}
