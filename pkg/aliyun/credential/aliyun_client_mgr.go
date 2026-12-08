package credential

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	ecs20140526 "github.com/alibabacloud-go/ecs-20140526/v7/client"
	eflo20220530 "github.com/alibabacloud-go/eflo-20220530/v2/client"
	eflocontroller20221215 "github.com/alibabacloud-go/eflo-controller-20221215/v3/client"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth/credentials"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/eflo"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/vpc"
	credential "github.com/aliyun/credentials-go/credentials"
	"k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/utils/ptr"
)

// Client provides Alibaba Cloud SDK clients. V2 SDK getters (ECSV2, EFLOV2,
// EFLOController) return a per-call shallow copy and must not be cached across
// goroutines.
type Client interface {
	ECS() *ecs.Client
	ECSV2() *ecs20140526.Client
	VPC() *vpc.Client
	EFLO() *eflo.Client
	EFLOV2() *eflo20220530.Client
	EFLOController() *eflocontroller20221215.Client
	RegionID() string
}

var (
	kubernetesAlicloudIdentity = "Kubernetes.Alicloud"
)

var _ credentials.CredentialsProvider = &V1Warp{}

const (
	v1CredentialTimeout = 15 * time.Second
	v1RequestTimeout    = 20 * time.Second
)

type V1Warp struct {
	providers provider.CredentialsProvider
	timeout   time.Duration
}

func (a *V1Warp) GetCredentials() (*credentials.Credentials, error) {
	timeout := a.timeout
	if timeout <= 0 {
		timeout = v1CredentialTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cr, err := a.providers.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	cre := &credentials.Credentials{
		AccessKeyId:     cr.AccessKeyId,
		AccessKeySecret: cr.AccessKeySecret,
		SecurityToken:   cr.SecurityToken,
	}

	return cre, nil
}
func (a *V1Warp) GetProviderName() string {
	return "chaining"
}

var _ credential.Credential = &v2Warp{}

// v2Warp adapts a CredentialsProvider for the v2 OpenAPI SDK directly without
// wrapping it in ack-ram-tool's SemaphoreProvider(MaxWeight: 1), preserving
// concurrent cached reads, singleflight refresh dedup and timeout error types.
type v2Warp struct {
	providers provider.CredentialsProvider
	timeout   time.Duration
}

func (a *v2Warp) GetCredential() (*credential.CredentialModel, error) {
	timeout := a.timeout
	if timeout <= 0 {
		timeout = v1CredentialTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cr, err := a.providers.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	return &credential.CredentialModel{
		AccessKeyId:     ptr.To(cr.AccessKeyId),
		AccessKeySecret: ptr.To(cr.AccessKeySecret),
		SecurityToken:   ptr.To(cr.SecurityToken),
		Type:            ptr.To("role_chain"),
	}, nil
}

func (a *v2Warp) GetAccessKeyId() (*string, error) {
	cr, err := a.GetCredential()
	if err != nil {
		return nil, err
	}
	return cr.AccessKeyId, nil
}

func (a *v2Warp) GetAccessKeySecret() (*string, error) {
	cr, err := a.GetCredential()
	if err != nil {
		return nil, err
	}
	return cr.AccessKeySecret, nil
}

func (a *v2Warp) GetSecurityToken() (*string, error) {
	cr, err := a.GetCredential()
	if err != nil {
		return nil, err
	}
	return cr.SecurityToken, nil
}

func (a *v2Warp) GetBearerToken() *string {
	return nil
}

func (a *v2Warp) GetType() *string {
	return ptr.To("role_chain")
}

type headerTransport struct {
	headers map[string]string
}

func (m *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for k, v := range m.headers {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func provideSDKConfig(config ClientConfig) *sdk.Config {
	sdkConfig := &sdk.Config{
		Timeout:   v1RequestTimeout,
		Transport: http.DefaultTransport,
		UserAgent: kubernetesAlicloudIdentity,
		Scheme:    config.Scheme,
	}
	if os.Getenv("X-ACSPROXY-ASCM-CONTEXT") != "" {
		sdkConfig.Transport = &headerTransport{
			headers: map[string]string{
				"x-acsproxy-ascm-context": os.Getenv("X-ACSPROXY-ASCM-CONTEXT"),
			},
		}
	}

	return sdkConfig
}

// v2HTTPClient implements dara.HttpClient on top of a cloned http.DefaultTransport
// so concurrent v2 SDK calls avoid tea/dara's httpClient.Timeout data race while
// keeping per-request ProxyFromEnvironment evaluation and bounded timeouts.
type v2HTTPClient struct {
	client *http.Client
}

func newV2HTTPClient() *v2HTTPClient {
	return &v2HTTPClient{
		client: &http.Client{
			Transport: http.DefaultTransport.(*http.Transport).Clone(),
			Timeout:   v1RequestTimeout,
		},
	}
}

func (c *v2HTTPClient) Call(req *http.Request, _ *http.Transport) (*http.Response, error) {
	return c.client.Do(req)
}

var defaultV2HTTPClient = newV2HTTPClient()

func provideSDKV2Config(config ClientConfig, credential credential.Credential) *openapi.Config {
	return &openapi.Config{
		UserAgent:    ptr.To(kubernetesAlicloudIdentity),
		Protocol:     ptr.To(config.Scheme),
		RegionId:     ptr.To(config.RegionID),
		Network:      ptr.To(config.NetworkType),
		Credential:   credential,
		EndpointType: ptr.To(config.EndpointType),
		HttpClient:   defaultV2HTTPClient,
	}
}

func ProviderV1(providers provider.CredentialsProvider) auth.Credential {
	return &V1Warp{providers: providers}
}

func ProviderV2(providers provider.CredentialsProvider) credential.Credential {
	return provider.NewCredentialForV2SDK(providers, provider.CredentialForV2SDKOptions{
		CredentialRetrievalTimeout: 10 * time.Minute,
	})
}

// ClientMgr manager of aliyun openapi clientset
type ClientMgr struct {
	roleClients    *cache.LRUExpireCache
	assumeRoleWait func(context.Context) error
	provider       provider.CredentialsProvider

	regionID string

	ecsClient            ECSClient
	ecsV2Client          ECSV2Client
	vpcClient            VPCClient
	efloClient           EFLOClient
	efloV2Client         EFLOV2Client
	efloControllerClient EFLOControllerClient

	sync.RWMutex
}

func (c *ClientMgr) RegionID() string {
	return c.regionID
}

func (c *ClientMgr) ECS() *ecs.Client {
	if c.ecsClient == nil {
		return nil
	}
	return c.ecsClient.GetClient()
}

func (c *ClientMgr) ECSV2() *ecs20140526.Client {
	if c.ecsV2Client == nil {
		return nil
	}
	return c.ecsV2Client.GetClient()
}

func (c *ClientMgr) VPC() *vpc.Client {
	if c.vpcClient == nil {
		return nil
	}
	return c.vpcClient.GetClient()
}

func (c *ClientMgr) EFLO() *eflo.Client {
	if c.efloClient == nil {
		return nil
	}
	return c.efloClient.GetClient()
}

func (c *ClientMgr) EFLOV2() *eflo20220530.Client {
	if c.efloV2Client == nil {
		return nil
	}
	return c.efloV2Client.GetClient()
}

func (c *ClientMgr) EFLOController() *eflocontroller20221215.Client {
	if c.efloControllerClient == nil {
		return nil
	}
	return c.efloControllerClient.GetClient()
}

type ClientScheme string
type NetworkType string

const (
	schemeHTTP  = "HTTP"
	schemeHTTPS = "HTTPS"
)

// schemeFromEnv returns the scheme from the given environment variable when
// it is set to a valid value, otherwise it keeps the fallback (the shared
// ALICLOUD_CLIENT_SCHEME carried in ClientConfig).
func schemeFromEnv(key, fallback string) string {
	if scheme := normalizeScheme(os.Getenv(key)); scheme != "" {
		return scheme
	}
	return fallback
}

func normalizeScheme(scheme string) string {
	switch strings.ToUpper(strings.TrimSpace(scheme)) {
	case schemeHTTP:
		return schemeHTTP
	case schemeHTTPS:
		return schemeHTTPS
	default:
		return ""
	}
}

func parseURL(str string) (string, error) {
	if str == "" {
		return "", nil
	}
	if !strings.HasPrefix(str, "http") {
		str = "http://" + str
	}
	u, err := url.Parse(str)
	if err != nil {
		return "", err
	}
	return u.Host, nil
}
