package credential

import (
	"os"

	ecs20140526 "github.com/alibabacloud-go/ecs-20140526/v7/client"
	eflo20220530 "github.com/alibabacloud-go/eflo-20220530/v2/client"
	eflocontroller20221215 "github.com/alibabacloud-go/eflo-controller-20221215/v3/client"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/eflo"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/vpc"
	credential "github.com/aliyun/credentials-go/credentials"
	"k8s.io/utils/ptr"
)

type ECSClient interface {
	GetClient() *ecs.Client
}

type ECSV2Client interface {
	GetClient() *ecs20140526.Client
}

type VPCClient interface {
	GetClient() *vpc.Client
}

type EFLOClient interface {
	GetClient() *eflo.Client
}

type EFLOV2Client interface {
	GetClient() *eflo20220530.Client
}

type EFLOControllerClient interface {
	GetClient() *eflocontroller20221215.Client
}

type ClientConfig struct {
	RegionID     string
	Scheme       string
	EndpointType string
	NetworkType  string
	Domain       string
}

type ecsClientImpl struct {
	config ClientConfig
	client *ecs.Client
}

type ecsV2ClientImpl struct {
	config ClientConfig
	client *ecs20140526.Client
}

type vpcClientImpl struct {
	config ClientConfig
	client *vpc.Client
}

type efloClientImpl struct {
	config ClientConfig
	client *eflo.Client
}

type efloV2ClientImpl struct {
	config ClientConfig
	client *eflo20220530.Client
}

type efloControllerClientImpl struct {
	config ClientConfig
	client *eflocontroller20221215.Client
}

func NewECSClient(config ClientConfig, credential auth.Credential) (ECSClient, error) {
	domain, err := parseURL(os.Getenv("ECS_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("ECS_SCHEME", config.Scheme)

	sdkConfig := provideSDKConfig(config)

	client, err := ecs.NewClientWithOptions(config.RegionID, sdkConfig, credential)
	if err != nil {
		return nil, err
	}
	client.SetEndpointRules(client.EndpointMap, config.EndpointType, config.NetworkType)
	if config.Domain != "" {
		client.Domain = config.Domain
	}

	return &ecsClientImpl{
		config: config,
		client: client,
	}, nil
}

func NewECSV2Client(config ClientConfig, credential credential.Credential) (ECSV2Client, error) {
	domain, err := parseURL(os.Getenv("ECS_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("ECS_SCHEME", config.Scheme)

	regionID := os.Getenv("ECS_ENDPOINT")
	if regionID != "" {
		config.RegionID = regionID
	}

	sdkConfig := provideSDKV2Config(config, credential)

	client, err := ecs20140526.NewClient(sdkConfig)
	if err != nil {
		return nil, err
	}

	var endpoint *string
	if config.Domain != "" {
		endpoint = &config.Domain
	}
	ep, err := client.GetEndpoint(ptr.To("ecs"), &config.RegionID, &config.EndpointType, &config.NetworkType, nil, nil, endpoint)
	if err != nil {
		return nil, err
	}
	client.Endpoint = ep

	return &ecsV2ClientImpl{
		config: config,
		client: client,
	}, nil
}

func NewVPCClient(config ClientConfig, credential auth.Credential) (VPCClient, error) {
	domain, err := parseURL(os.Getenv("VPC_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("VPC_SCHEME", config.Scheme)

	sdkConfig := provideSDKConfig(config)

	client, err := vpc.NewClientWithOptions(config.RegionID, sdkConfig, credential)
	if err != nil {
		return nil, err
	}
	client.SetEndpointRules(client.EndpointMap, config.EndpointType, config.NetworkType)
	if config.Domain != "" {
		client.Domain = config.Domain
	}

	return &vpcClientImpl{
		config: config,
		client: client,
	}, nil
}

func NewEFLOClient(config ClientConfig, credential auth.Credential) (EFLOClient, error) {
	domain, err := parseURL(os.Getenv("EFLO_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("EFLO_SCHEME", config.Scheme)

	regionID := os.Getenv("EFLO_REGION_ID")
	if regionID != "" {
		config.RegionID = regionID
	}
	sdkConfig := provideSDKConfig(config)
	client, err := eflo.NewClientWithOptions(config.RegionID, sdkConfig, credential)
	if err != nil {
		return nil, err
	}
	client.SetEndpointRules(client.EndpointMap, config.EndpointType, config.NetworkType)
	if config.Domain != "" {
		client.Domain = config.Domain
	}

	return &efloClientImpl{
		config: config,
		client: client,
	}, nil
}

func NewEFLOV2Client(config ClientConfig, credential credential.Credential) (EFLOV2Client, error) {
	domain, err := parseURL(os.Getenv("EFLO_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("EFLO_SCHEME", config.Scheme)

	regionID := os.Getenv("EFLO_REGION_ID")
	if regionID != "" {
		config.RegionID = regionID
	}

	sdkConfig := provideSDKV2Config(config, credential)

	client, err := eflo20220530.NewClient(sdkConfig)
	if err != nil {
		return nil, err
	}

	var endpoint *string
	if config.Domain != "" {
		endpoint = &config.Domain
	}
	ep, err := client.GetEndpoint(ptr.To("eflo"), &config.RegionID, &config.EndpointType, &config.NetworkType, nil, nil, endpoint)
	if err != nil {
		return nil, err
	}
	client.Endpoint = ep

	return &efloV2ClientImpl{
		config: config,
		client: client,
	}, nil
}

func NewEFLOControllerClient(config ClientConfig, credential credential.Credential) (EFLOControllerClient, error) {
	domain, err := parseURL(os.Getenv("EFLO_CONTROLLER_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	if domain != "" {
		config.Domain = domain
	}
	config.Scheme = schemeFromEnv("EFLO_CONTROLLER_SCHEME", config.Scheme)

	regionID := os.Getenv("EFLO_CONTROLLER_REGION_ID")
	if regionID != "" {
		config.RegionID = regionID
	}

	sdkConfig := provideSDKV2Config(config, credential)

	client, err := eflocontroller20221215.NewClient(sdkConfig)
	if err != nil {
		return nil, err
	}

	var endpoint *string
	if config.Domain != "" {
		endpoint = &config.Domain
	}
	ep, err := client.GetEndpoint(ptr.To("eflo-controller"), &config.RegionID, &config.EndpointType, &config.NetworkType, nil, nil, endpoint)
	if err != nil {
		return nil, err
	}
	client.Endpoint = ep

	return &efloControllerClientImpl{
		config: config,
		client: client,
	}, nil
}

func (e *ecsClientImpl) GetClient() *ecs.Client {
	return e.client
}

func (e *ecsV2ClientImpl) GetClient() *ecs20140526.Client {
	if e.client == nil {
		return nil
	}
	// Shallow copy avoids darabonba-openapi's unsynchronized client.Headers write race.
	cp := *e.client
	return &cp
}

func (v *vpcClientImpl) GetClient() *vpc.Client {
	return v.client
}

func (e *efloClientImpl) GetClient() *eflo.Client {
	return e.client
}

func (e *efloV2ClientImpl) GetClient() *eflo20220530.Client {
	if e.client == nil {
		return nil
	}
	cp := *e.client
	return &cp
}

func (e *efloControllerClientImpl) GetClient() *eflocontroller20221215.Client {
	if e.client == nil {
		return nil
	}
	cp := *e.client
	return &cp
}
