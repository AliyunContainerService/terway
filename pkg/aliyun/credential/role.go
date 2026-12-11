package credential

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/alibabacloud-go/tea/dara"
	"golang.org/x/sync/singleflight"
	"k8s.io/apimachinery/pkg/util/cache"
)

const (
	roleClientCacheSize     = 1024
	roleClientIdleTTL       = time.Hour
	roleChainTimeout        = time.Minute
	roleRefreshWindow       = 5 * time.Minute
	roleMinFallbackValidity = 30 * time.Second
	roleFailureRetryWait    = time.Second
	roleFallbackRetryWait   = 30 * time.Second
)

// roleProvider refreshes synchronously from the current source provider. Intermediate
// tokens are never cached, so expiry always replays the complete chain.
type roleProvider struct {
	source        provider.CredentialsProvider
	roles         []role.AssumeRoleProxyChain
	config        ClientConfig
	waitForSTS    func(context.Context) error
	mu            sync.RWMutex
	current       *provider.Credentials
	refreshAt     time.Time
	fallbackUntil time.Time
	retryUntil    time.Time
	retryErr      error
	sf            singleflight.Group
}

func newRoleProvider(source provider.CredentialsProvider, roles []role.AssumeRoleProxyChain, config ClientConfig) *roleProvider {
	return &roleProvider{source: source, roles: roles, config: config}
}

func (p *roleProvider) cached() (*provider.Credentials, error, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	if p.current != nil && now.Before(p.refreshAt) && now.Before(p.current.Expiration) {
		return p.current.DeepCopy(), nil, true
	}
	if p.current != nil && now.Before(p.fallbackUntil) && p.current.Expiration.After(now.Add(roleMinFallbackValidity)) {
		return p.current.DeepCopy(), nil, true
	}
	if now.Before(p.retryUntil) && p.retryErr != nil {
		return nil, p.retryErr, true
	}
	return nil, nil, false
}

func (p *roleProvider) refreshAndStore(ctx context.Context) (*provider.Credentials, error) {
	cred, err := p.refresh(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		now := time.Now()
		canFallback := p.current != nil && p.current.Expiration.After(now.Add(roleMinFallbackValidity))
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			if canFallback {
				// Back off proactive refresh while cached credentials remain safely valid
				// so upstream STS stalls or throttling do not stall every reconcile.
				p.fallbackUntil = now.Add(roleFallbackRetryWait)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				p.retryErr = err
				p.retryUntil = now.Add(roleFailureRetryWait)
			}
		}
		if canFallback {
			return p.current.DeepCopy(), nil
		}
		return nil, err
	}
	p.current = cred
	p.refreshAt = cred.Expiration.Add(-min(roleRefreshWindow, time.Until(cred.Expiration)/2))
	p.fallbackUntil = time.Time{}
	p.retryErr = nil
	p.retryUntil = time.Time{}
	return cred.DeepCopy(), nil
}

func (p *roleProvider) Credentials(ctx context.Context) (*provider.Credentials, error) {
	if cred, err, ok := p.cached(); ok {
		return cred, err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("AssumeRole: wait for token refresh: %w", err)
		}
		return nil, err
	}
	ch := p.sf.DoChan("refresh", func() (any, error) {
		if cred, err, ok := p.cached(); ok {
			return cred, err
		}
		refreshCtx, cancel := context.WithTimeout(ctx, roleChainTimeout)
		defer cancel()
		return p.refreshAndStore(refreshCtx)
	})
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("AssumeRole: wait for token refresh: %w", ctx.Err())
		}
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*provider.Credentials).DeepCopy(), nil
	}
}

func (p *roleProvider) refresh(ctx context.Context) (*provider.Credentials, error) {
	cred, err := p.source.Credentials(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("AssumeRole: source provider: %w", context.DeadlineExceeded)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("AssumeRole: source provider failed: %w", err)
	}
	for i, r := range p.roles {
		if cred == nil || cred.AccessKeyId == "" || cred.AccessKeySecret == "" {
			return nil, fmt.Errorf("AssumeRole hop %d: incomplete source credentials", i+1)
		}
		if err := p.waitForAssumeRole(ctx); err != nil {
			cause := ctx.Err()
			if cause == nil {
				// Wait(1) can reject a reservation that would outlast the
				// caller's deadline before the context actually expires.
				cause = context.DeadlineExceeded
			}
			return nil, fmt.Errorf("AssumeRole hop %d: wait for STS capacity: %w", i+1, cause)
		}
		resp, err := assumeRole(ctx, p.config, r.ARN(), cred)
		if err != nil {
			if isTimeoutError(err) && !errors.Is(err, context.DeadlineExceeded) {
				return nil, fmt.Errorf("AssumeRole hop %d: %w (%v)", i+1, context.DeadlineExceeded, err)
			}
			return nil, fmt.Errorf("AssumeRole hop %d: %w", i+1, err)
		}
		v := resp.Credentials
		if v == nil {
			return nil, fmt.Errorf("AssumeRole hop %d: invalid credentials response (requestID=%s)", i+1, dara.StringValue(resp.RequestId))
		}
		expiry, err := time.Parse(time.RFC3339, dara.StringValue(v.Expiration))
		if err != nil || dara.StringValue(v.AccessKeyId) == "" || dara.StringValue(v.AccessKeySecret) == "" || dara.StringValue(v.SecurityToken) == "" || !expiry.After(time.Now()) {
			return nil, fmt.Errorf("AssumeRole hop %d: invalid credentials response (requestID=%s)", i+1, dara.StringValue(resp.RequestId))
		}
		cred = &provider.Credentials{
			AccessKeyId:     dara.StringValue(v.AccessKeyId),
			AccessKeySecret: dara.StringValue(v.AccessKeySecret),
			SecurityToken:   dara.StringValue(v.SecurityToken),
			Expiration:      expiry,
		}
	}
	return cred, nil
}

func (p *roleProvider) waitForAssumeRole(ctx context.Context) error {
	if p.waitForSTS == nil {
		return ctx.Err()
	}
	return p.waitForSTS(ctx)
}

func isTimeoutError(err error) bool {
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}

// roleCacheKey encodes the full ordered canonical chain with lowercased role ARNs
// and never includes temporary credentials.
func roleCacheKey(roles []role.AssumeRoleProxyChain) string {
	var b strings.Builder
	for i, r := range roles {
		if i > 0 {
			b.WriteByte('|')
		}
		b.WriteString(r.RoleType)
		b.WriteByte(':')
		b.WriteString(r.ARN())
	}
	return b.String()
}

// SetAssumeRoleWait installs the optional OpenAPI limiter for all role chains.
func (c *ClientMgr) SetAssumeRoleWait(wait func(context.Context) error) {
	c.Lock()
	defer c.Unlock()
	c.assumeRoleWait = wait
}

func (c *ClientMgr) waitForAssumeRole(ctx context.Context) error {
	c.RLock()
	wait := c.assumeRoleWait
	c.RUnlock()
	if wait == nil {
		return ctx.Err()
	}
	return wait(ctx)
}

// ClientForRole retains the source endpoints/region and shares its refreshing
// provider. The bounded cache owns no goroutines and contains no token in keys.
func (c *ClientMgr) ClientForRole(config role.Config) (Client, error) {
	roles, err := config.Roles()
	if err != nil {
		return nil, err
	}
	if len(roles) == 0 {
		return c, nil
	}
	key := roleCacheKey(roles)
	c.Lock()
	defer c.Unlock()
	if c.roleClients == nil {
		c.roleClients = cache.NewLRUExpireCache(roleClientCacheSize)
	}
	if v, ok := c.roleClients.Get(key); ok {
		c.roleClients.Add(key, v, roleClientIdleTTL)
		return v.(Client), nil
	}
	ecsConfig, ok := c.ecsClient.(*ecsClientImpl)
	if !ok {
		return nil, fmt.Errorf("role client requires managed ECS client")
	}
	ecsv2Config, ok := c.ecsV2Client.(*ecsV2ClientImpl)
	if !ok {
		return nil, fmt.Errorf("role client requires managed ECS v2 client")
	}
	vpcConfig, ok := c.vpcClient.(*vpcClientImpl)
	if !ok {
		return nil, fmt.Errorf("role client requires managed VPC client")
	}
	p := newRoleProvider(c.provider, roles, ClientConfig{
		RegionID:    c.regionID,
		NetworkType: ecsConfig.config.NetworkType,
		Scheme:      string(NewScheme()),
	})
	p.waitForSTS = c.waitForAssumeRole
	ownerV1Credential := &V1Warp{providers: p, timeout: roleChainTimeout}
	ecsClient, err := NewECSClient(ecsConfig.config, ownerV1Credential)
	if err != nil {
		return nil, err
	}
	ownerV2Credential := &v2Warp{providers: p, timeout: roleChainTimeout}
	ecsv2Client, err := NewECSV2Client(ecsv2Config.config, ownerV2Credential)
	if err != nil {
		return nil, err
	}
	vpcClient, err := NewVPCClient(vpcConfig.config, ownerV1Credential)
	if err != nil {
		return nil, err
	}
	// The v1 SDK uses the signed request URI as the OpenTracing span name.
	ecsClient.GetClient().SetCloseTrace(true)
	vpcClient.GetClient().SetCloseTrace(true)
	owner := &ClientMgr{regionID: c.regionID, provider: p, ecsClient: ecsClient, ecsV2Client: ecsv2Client, vpcClient: vpcClient}
	c.roleClients.Add(key, owner, roleClientIdleTTL)
	return owner, nil
}
