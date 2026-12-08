package credential

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AliyunContainerService/ack-ram-tool/pkg/credentials/provider"
	apiErr "github.com/AliyunContainerService/terway/pkg/aliyun/client/errors"
	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"
	"k8s.io/apimachinery/pkg/util/cache"
)

type roleCacheClock struct{ now time.Time }

func (c *roleCacheClock) Now() time.Time { return c.now }

type staticRoleProvider struct{ cred *provider.Credentials }

func (p *staticRoleProvider) Credentials(context.Context) (*provider.Credentials, error) {
	return p.cred.DeepCopy(), nil
}

type blockingRoleProvider struct {
	started chan struct{}
	release chan struct{}
	calls   *atomic.Int32
}

func (p *blockingRoleProvider) Credentials(ctx context.Context) (*provider.Credentials, error) {
	if p.calls.Add(1) == 1 {
		close(p.started)
	}
	select {
	case <-p.release:
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRoleProviderReplaysChain(t *testing.T) {
	for _, hops := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(hops), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !assert.NoError(t, r.ParseForm()) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				step := calls % hops
				generation := calls / hops
				calls++
				expectedKey, expectedToken := "source-key", "source-token"
				if generation > 0 {
					expectedKey, expectedToken = "new-source-key", "new-source-token"
				}
				if step > 0 {
					prefix := fmt.Sprintf("generation-%d-hop-%d", generation, step-1)
					expectedKey, expectedToken = prefix+"-key", prefix+"-token"
				}
				assert.Equal(t, expectedKey, r.Header.Get("x-acs-accesskey-id"))
				assert.Equal(t, expectedToken, r.Header.Get("x-acs-security-token"))
				assert.Empty(t, r.Header.Values("x-acsproxy-ascm-context"))
				assert.True(t, strings.HasPrefix(r.Header.Get("Authorization"), "ACS3-HMAC-SHA256 Credential="+expectedKey+",SignedHeaders="))
				assert.False(t, r.URL.Query().Has("AccessKeyId"))
				assert.False(t, r.URL.Query().Has("SecurityToken"))
				assert.False(t, r.URL.Query().Has("Signature"))
				assert.Equal(t, "cn-test", r.Form.Get("RegionId"))
				assert.Equal(t, fmt.Sprintf("acs:ram::%d:role/role", step+100), r.Form.Get("RoleArn"))
				sessionName := r.Form.Get("RoleSessionName")
				assert.Regexp(t, `^terway-controlplane-[0-9]+$`, sessionName)
				assert.LessOrEqual(t, len(sessionName), 32)
				var sessionTime int64
				_, err := fmt.Sscanf(sessionName, "terway-controlplane-%d", &sessionTime)
				assert.NoError(t, err)
				assert.WithinDuration(t, time.Now(), time.Unix(sessionTime, 0), time.Minute)
				assert.Equal(t, "3600", r.Form.Get("DurationSeconds"))
				w.Header().Set("Content-Type", "application/json")
				prefix := fmt.Sprintf("generation-%d-hop-%d", generation, step)
				_, _ = fmt.Fprintf(w, `{"RequestId":"test-request","Credentials":{"AccessKeyId":%q,"AccessKeySecret":%q,"SecurityToken":%q,"Expiration":%q}}`, prefix+"-key", prefix+"-secret", prefix+"-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			}))
			defer server.Close()
			t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
			t.Setenv("STS_SCHEME", "HTTP")
			t.Setenv("X-ACSPROXY-ASCM-CONTEXT", "test-context")
			source := &staticRoleProvider{&provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret", SecurityToken: "source-token"}}
			var roles []role.AssumeRoleProxyChain
			for i := 0; i < hops; i++ {
				roles = append(roles, role.AssumeRoleProxyChain{CloudAccountID: fmt.Sprint(i + 100), RoleNameForPlay: "Role", RoleType: "user"})
			}
			p := newRoleProvider(source, roles, ClientConfig{RegionID: "cn-test", Scheme: "HTTP"})
			first, err := p.Credentials(context.Background())
			require.NoError(t, err)
			require.Equal(t, hops, calls)
			_, err = p.Credentials(context.Background())
			require.NoError(t, err)
			require.Equal(t, hops, calls)
			first.AccessKeyId = "caller-mutation"
			p.current.Expiration = time.Now().Add(-time.Second)
			source.cred.AccessKeyId, source.cred.SecurityToken = "new-source-key", "new-source-token"
			source.cred.AccessKeySecret = "new-source-secret"
			_, err = p.Credentials(context.Background())
			require.NoError(t, err)
			require.Equal(t, 2*hops, calls)
		})
	}
}

func TestRoleProviderSTSUsesCommonScheme(t *testing.T) {
	source := &staticRoleProvider{&provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret"}}
	t.Setenv("ALICLOUD_CLIENT_SCHEME", "HTTPS")
	t.Setenv("ECS_SCHEME", "HTTP")
	t.Setenv("STS_SCHEME", "")
	client, err := InitializeClientMgr("cn-test", source)
	require.NoError(t, err)
	owner, err := client.ClientForRole(role.Config{UserID: "100", RoleName: "role", RoleType: "user"})
	require.NoError(t, err)
	rp := owner.(*ClientMgr).provider.(*roleProvider)
	require.Equal(t, "HTTPS", rp.config.Scheme)
}

func TestRoleCacheKeyAndClientForRoleSafety(t *testing.T) {
	source := &staticRoleProvider{&provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret"}}
	mgr, err := InitializeClientMgr("cn-test", source)
	require.NoError(t, err)

	upper := role.Config{UserID: "200", RoleName: "TenantRole", RoleType: "user", AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "ProxyRole", RoleType: "user"}}}
	lower := role.Config{UserID: "200", RoleName: "tenantrole", RoleType: "user", AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "proxyrole", RoleType: "user"}}}
	c1, err := mgr.ClientForRole(upper)
	require.NoError(t, err)
	c2, err := mgr.ClientForRole(lower)
	require.NoError(t, err)
	require.Same(t, c1, c2, "case-insensitive RAM role names must share the cached owner client")

	otherAccount := upper
	otherAccount.AssumeRoleProxyChain = []role.AssumeRoleProxyChain{{CloudAccountID: "101", RoleNameForPlay: "ProxyRole", RoleType: "user"}}
	c3, err := mgr.ClientForRole(otherAccount)
	require.NoError(t, err)
	require.NotSame(t, c1, c3)

	twoHops := upper
	twoHops.AssumeRoleProxyChain = []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "OtherRole", RoleType: "user"}, {CloudAccountID: "100", RoleNameForPlay: "ProxyRole", RoleType: "user"}}
	reordered := upper
	reordered.AssumeRoleProxyChain = []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "ProxyRole", RoleType: "user"}, {CloudAccountID: "100", RoleNameForPlay: "OtherRole", RoleType: "user"}}
	c4, err := mgr.ClientForRole(twoHops)
	require.NoError(t, err)
	c5, err := mgr.ClientForRole(reordered)
	require.NoError(t, err)
	require.NotSame(t, c4, c5)

	// Role-derived ClientMgr leaves EFLO clients unset; getters must return nil safely.
	require.Nil(t, c1.EFLO())
	require.Nil(t, c1.EFLOV2())
	require.Nil(t, c1.EFLOController())
}

func TestRoleProviderHopErrorAndCooldown(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1)%2 == 1 {
			assert.Equal(t, "test-token", r.Header.Get("x-acs-security-token"))
			_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"proxy-key","AccessKeySecret":"proxy-secret","SecurityToken":"proxy-token","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			return
		}
		assert.Equal(t, "proxy-token", r.Header.Get("x-acs-security-token"))
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"Code":"Denied","RequestId":"test-request","Message":"access denied"}`)
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")
	p := newRoleProvider(
		&staticRoleProvider{&provider.Credentials{AccessKeyId: "test-key", AccessKeySecret: "test-secret", SecurityToken: "test-token"}},
		[]role.AssumeRoleProxyChain{
			{CloudAccountID: "100", RoleNameForPlay: "proxy", RoleType: "user"},
			{CloudAccountID: "200", RoleNameForPlay: "denied-proxy", RoleType: "user"},
			{CloudAccountID: "300", RoleNameForPlay: "owner", RoleType: "user"},
		},
		ClientConfig{RegionID: "cn-test", Scheme: "HTTP"},
	)
	got, err := p.Credentials(t.Context())
	require.ErrorContains(t, err, "hop 2")
	require.ErrorContains(t, err, "test-request")
	require.True(t, apiErr.ErrorCodeIs(err, "Denied"))
	for _, secret := range []string{"test-secret", "test-token", "proxy-secret", "proxy-token"} {
		require.NotContains(t, err.Error(), secret)
	}
	require.EqualValues(t, 2, calls.Load())
	require.Nil(t, got)
	require.Nil(t, p.current)
	got, err = p.Credentials(t.Context())
	require.ErrorContains(t, err, "hop 2")
	require.Nil(t, got)
	require.EqualValues(t, 2, calls.Load(), "the brief failure cooldown must prevent another chain replay")
	p.retryUntil = time.Now().Add(-time.Second)
	got, err = p.Credentials(t.Context())
	require.ErrorContains(t, err, "hop 2")
	require.Nil(t, got)
	require.EqualValues(t, 4, calls.Load(), "the cooldown must expire and replay from the source")
}

func TestRoleProviderInvalidCredentialsRequestID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"RequestId":"sts-request-123","Credentials":{"AccessKeyId":"synthetic-key","AccessKeySecret":"synthetic-secret","SecurityToken":"synthetic-token","Expiration":"2000-01-01T00:00:00Z"}}`)
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")
	source := &staticRoleProvider{&provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret"}}
	p := newRoleProvider(source, []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}}, ClientConfig{RegionID: "cn-test", Scheme: "HTTP"})
	got, err := p.Credentials(t.Context())
	require.Nil(t, got)
	require.ErrorContains(t, err, "AssumeRole hop 1: invalid credentials response")
	require.ErrorContains(t, err, "sts-request-123")
	for _, secret := range []string{"synthetic-key", "synthetic-secret", "synthetic-token"} {
		require.NotContains(t, err.Error(), secret)
	}
}

func TestRoleProviderRejectsUnusableSource(t *testing.T) {
	sourceErr := errors.New("source is unavailable")
	for _, tc := range []struct {
		name, message string
		source        *fakeProvider
		cause         error
	}{
		{name: "provider failed", source: &fakeProvider{err: sourceErr}, cause: sourceErr, message: "source provider failed"},
		{name: "provider timed out", source: &fakeProvider{err: context.DeadlineExceeded}, cause: context.DeadlineExceeded, message: "source provider"},
		{name: "incomplete credentials", source: &fakeProvider{credentials: &provider.Credentials{AccessKeyId: "source-key"}}, message: "incomplete source credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRoleProvider(tc.source, []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}}, ClientConfig{RegionID: "cn-test"})
			p.waitForSTS = func(context.Context) error {
				t.Error("must validate source credentials before reserving STS capacity")
				return nil
			}

			got, err := p.Credentials(t.Context())
			require.ErrorContains(t, err, tc.message)
			if tc.cause != nil {
				require.ErrorIs(t, err, tc.cause)
			}
			require.Nil(t, got)
			require.Nil(t, p.current)
		})
	}
}

func TestRoleClientConcurrentReuseAndSlidingExpiry(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hop := (calls.Add(1) - 1) % 2
		assert.Equal(t, fmt.Sprintf("acs:ram::%d:role/role", 100+hop), r.Form.Get("RoleArn"))
		_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"key","AccessKeySecret":"secret","SecurityToken":"token-%d","Expiration":%q}}`, hop, time.Now().Add(2*time.Minute).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")
	source, err := InitializeClientMgr("cn-test", &staticRoleProvider{&provider.Credentials{AccessKeyId: "source-key", AccessKeySecret: "source-secret"}})
	require.NoError(t, err)
	clock := &roleCacheClock{now: time.Now()}
	source.roleClients = cache.NewLRUExpireCacheWithClock(128, clock)
	config := role.Config{UserID: "101", RoleName: "role", RoleType: "user", AssumeRoleProxyChain: []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "role", RoleType: "user"}}}
	owner, err := source.ClientForRole(config)
	require.NoError(t, err)
	for _, expectedCalls := range []int32{2, 4} {
		start := make(chan struct{})
		group, groupCtx := errgroup.WithContext(t.Context())
		for range 32 {
			group.Go(func() error {
				<-start
				for range 8 {
					client, err := source.ClientForRole(config)
					if err != nil {
						return err
					}
					if client != owner {
						return fmt.Errorf("concurrent lookup replaced the owner client")
					}
					cred, err := client.(*ClientMgr).provider.Credentials(groupCtx)
					if err != nil {
						return err
					}
					if cred.SecurityToken != "token-1" {
						return fmt.Errorf("caller received credentials other than the final hop")
					}
				}
				return nil
			})
		}
		close(start)
		require.NoError(t, group.Wait())
		require.Equal(t, expectedCalls, calls.Load())
		clock.now = clock.now.Add(55 * time.Minute)
		if expectedCalls == 2 {
			owner.(*ClientMgr).provider.(*roleProvider).refreshAt = time.Now().Add(-time.Second)
		}
	}
	client, err := source.ClientForRole(config)
	require.NoError(t, err)
	require.Same(t, owner, client, "reuse beyond the original TTL must retain the refreshed provider")
	clock.now = clock.now.Add(roleClientIdleTTL + time.Second)
	client, err = source.ClientForRole(config)
	require.NoError(t, err)
	require.NotSame(t, owner, client, "an idle owner client must expire")
}

func TestRoleProviderWaiterHonorsDeadline(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"key","AccessKeySecret":"secret","SecurityToken":"token","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	p := newRoleProvider(&staticRoleProvider{&provider.Credentials{AccessKeyId: "key", AccessKeySecret: "secret"}}, []role.AssumeRoleProxyChain{
		{CloudAccountID: "100", RoleNameForPlay: "role", RoleType: "user"},
	}, ClientConfig{RegionID: "cn-test", Scheme: "HTTP"})
	first := make(chan error, 1)
	go func() {
		_, err := p.Credentials(t.Context())
		first <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	got, err := p.Credentials(ctx)
	close(release)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "AssumeRole: wait for token refresh")
	require.Nil(t, got)
	require.NoError(t, <-first)
}

func TestRoleProviderSharesSTSBurstAcrossChains(t *testing.T) {
	limiter := rate.NewLimiter(1, 1)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"key","AccessKeySecret":"secret","SecurityToken":"token","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	source := &staticRoleProvider{&provider.Credentials{AccessKeyId: "key", AccessKeySecret: "secret"}}
	config := ClientConfig{RegionID: "cn-test", Scheme: "HTTP"}
	first := newRoleProvider(source, []role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "role", RoleType: "user"}}, config)
	first.waitForSTS = limiter.Wait
	_, err := first.Credentials(t.Context())
	require.NoError(t, err)
	second := newRoleProvider(source, []role.AssumeRoleProxyChain{{CloudAccountID: "200", RoleNameForPlay: "role", RoleType: "user"}}, config)
	second.waitForSTS = limiter.Wait
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	got, err := second.Credentials(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "AssumeRole hop 1: wait for STS capacity")
	require.Nil(t, got)
	require.NoError(t, ctx.Err(), "the limiter rejected the reservation before the deadline")
	require.EqualValues(t, 1, calls.Load())
	longCtx, longCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer longCancel()
	got, err = second.Credentials(longCtx)
	require.NoError(t, err)
	require.Equal(t, "token", got.SecurityToken)
	require.EqualValues(t, 2, calls.Load())
}

func TestRoleProviderFallbackToValidCredentialsDuringRefreshWindow(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"k1","AccessKeySecret":"s1","SecurityToken":"t1","Expiration":%q}}`, time.Now().Add(3*time.Minute).UTC().Format(time.RFC3339))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, `{"Code":"Throttling","RequestId":"req-throttle"}`)
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")

	p := newRoleProvider(
		&staticRoleProvider{&provider.Credentials{AccessKeyId: "src-k", AccessKeySecret: "src-s"}},
		[]role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}},
		ClientConfig{RegionID: "cn-test", Scheme: "HTTP"},
	)
	first, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", first.SecurityToken)

	// Enter refresh window while cached token still has > 30s remaining.
	p.refreshAt = time.Now().Add(-time.Second)
	fallback, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", fallback.SecurityToken)
	require.EqualValues(t, 2, calls.Load())
	require.True(t, time.Until(p.fallbackUntil) > 10*time.Second, "proactive refresh fallback must back off long enough to avoid repeated stalls")

	// During cooldown, continue serving the still-valid token without hitting STS.
	fallback2, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", fallback2.SecurityToken)
	require.EqualValues(t, 2, calls.Load())

	// Once cached token is nearly expired, surface the STS error instead.
	p.current.Expiration = time.Now().Add(5 * time.Second)
	_, err = p.Credentials(t.Context())
	require.Error(t, err)
	require.True(t, apiErr.ErrorCodeIs(err, "Throttling"))
	require.ErrorContains(t, err, "AssumeRole hop 1")
}

func TestRoleProviderProactiveRefreshTimeoutCooldown(t *testing.T) {
	var calls atomic.Int32
	unblock := make(chan struct{})
	defer close(unblock)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"k1","AccessKeySecret":"s1","SecurityToken":"t1","Expiration":%q}}`, time.Now().Add(3*time.Minute).UTC().Format(time.RFC3339))
		case 2:
			select {
			case <-unblock:
			case <-r.Context().Done():
			}
		default:
			_, _ = fmt.Fprintf(w, `{"Credentials":{"AccessKeyId":"k2","AccessKeySecret":"s2","SecurityToken":"t2","Expiration":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		}
	}))
	defer server.Close()
	t.Setenv("ALIBABA_CLOUD_STS_ENDPOINT", server.URL)
	t.Setenv("STS_SCHEME", "HTTP")

	// Use a short-timeout client for the second STS call so the test runs fast.
	origClient := defaultV2HTTPClient
	defaultV2HTTPClient = &v2HTTPClient{client: &http.Client{
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		Timeout:   150 * time.Millisecond,
	}}
	defer func() { defaultV2HTTPClient = origClient }()

	p := newRoleProvider(
		&staticRoleProvider{&provider.Credentials{AccessKeyId: "src-k", AccessKeySecret: "src-s"}},
		[]role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}},
		ClientConfig{RegionID: "cn-test", Scheme: "HTTP"},
	)
	first, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", first.SecurityToken)

	// Enter refresh window: STS times out, falls back to t1, and sets proactive cooldown.
	p.refreshAt = time.Now().Add(-time.Second)
	fallback, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", fallback.SecurityToken)
	require.EqualValues(t, 2, calls.Load())
	require.True(t, time.Until(p.fallbackUntil) > 10*time.Second)

	// Next serial request inside cooldown must reuse t1 without hitting STS.
	fallback2, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t1", fallback2.SecurityToken)
	require.EqualValues(t, 2, calls.Load())

	// If cached token drops below fallback validity during timeout cooldown,
	// cached() must not return a nil error and must refresh immediately.
	p.current.Expiration = time.Now().Add(5 * time.Second)
	refreshed, err := p.Credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "t2", refreshed.SecurityToken)
	require.EqualValues(t, 3, calls.Load())
}

func TestV2WarpConcurrentAndTimeoutClassification(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	p := newRoleProvider(
		&blockingRoleProvider{started: started, release: release, calls: &calls},
		[]role.AssumeRoleProxyChain{{CloudAccountID: "100", RoleNameForPlay: "owner", RoleType: "user"}},
		ClientConfig{RegionID: "cn-test", Scheme: "HTTP"},
	)
	warp := &v2Warp{providers: p, timeout: 80 * time.Millisecond}

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := warp.GetCredential()
			errs <- err
		}()
	}
	<-started
	wg.Wait()
	close(errs)

	require.EqualValues(t, 1, calls.Load(), "v2Warp must coalesce concurrent refreshes without SemaphoreProvider serialization")
	for err := range errs {
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
}

func TestV2HTTPClientIgnoresPerRequestTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()

	c := newV2HTTPClient()
	// Pass a broken dummy transport on the first call; v2HTTPClient must ignore
	// dara's per-request transport and use its own cloned http.DefaultTransport.
	broken := &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("must not be used")
		},
	}
	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := c.Call(req, broken)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
}
