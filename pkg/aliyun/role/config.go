// Package role contains non-sensitive ENI owner role metadata.
package role

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type AssumeRoleProxyChain struct {
	CloudAccountID  string `json:"cloudAccountID,omitempty"`
	RoleNameForPlay string `json:"roleNameForPlay,omitempty"`
	RoleType        string `json:"roleType,omitempty"`
}

// Config is flattened into each pod-networks element. UserID is a cloud account ID.
type Config struct {
	UserID               string                 `json:"userID,omitempty"`
	RoleName             string                 `json:"roleName,omitempty"`
	RoleType             string                 `json:"roleType,omitempty"`
	AssumeRoleProxyChain []AssumeRoleProxyChain `json:"assumeRoleProxyChain,omitempty"`
}

const (
	maxProxyChainDepth = 10
	maxRoleNameLength  = 64

	keyUserID               = "userID"
	keyRoleName             = "roleName"
	keyRoleType             = "roleType"
	keyAssumeRoleProxyChain = "assumeRoleProxyChain"

	roleTypeUser = "user"
)

var (
	accountPattern = regexp.MustCompile(`^[0-9]+$`)
	namePattern    = regexp.MustCompile(`^[a-zA-Z0-9.@_-]+$`)
)

// HasRole reports whether any ENI owner role field is populated.
func (c Config) HasRole() bool {
	return c.UserID != "" || c.RoleName != "" || c.RoleType != "" || len(c.AssumeRoleProxyChain) > 0
}

func (c Config) Roles() ([]AssumeRoleProxyChain, error) {
	if !c.HasRole() {
		return nil, nil
	}
	if len(c.AssumeRoleProxyChain) > maxProxyChainDepth {
		return nil, fmt.Errorf("assumeRoleProxyChain exceeds maximum depth of %d", maxProxyChainDepth)
	}
	roles := make([]AssumeRoleProxyChain, 0, len(c.AssumeRoleProxyChain)+1)
	roles = append(roles, c.AssumeRoleProxyChain...)
	roles = append(roles, AssumeRoleProxyChain{
		CloudAccountID:  c.UserID,
		RoleNameForPlay: c.RoleName,
		RoleType:        c.RoleType,
	})
	for i, r := range roles {
		if !accountPattern.MatchString(r.CloudAccountID) || len(r.RoleNameForPlay) > maxRoleNameLength || !namePattern.MatchString(r.RoleNameForPlay) {
			return nil, fmt.Errorf("role hop %d: cloud account ID and RAM role name are required and must be valid", i+1)
		}
		if r.RoleType != roleTypeUser {
			return nil, fmt.Errorf("role hop %d: only roleType=user is supported", i+1)
		}
	}
	return roles, nil
}

func (r AssumeRoleProxyChain) ARN() string {
	return "acs:ram::" + r.CloudAccountID + ":role/" + strings.ToLower(r.RoleNameForPlay)
}

func FromExtra(extra map[string]string) (Config, error) {
	userID, hasUserID := extra[keyUserID]
	roleName, hasRoleName := extra[keyRoleName]
	roleType, hasRoleType := extra[keyRoleType]
	raw, hasChain := extra[keyAssumeRoleProxyChain]
	if !hasUserID && !hasRoleName && !hasRoleType && !hasChain {
		return Config{}, nil
	}

	c := Config{UserID: userID, RoleName: roleName, RoleType: roleType}
	if hasChain {
		if err := json.Unmarshal([]byte(raw), &c.AssumeRoleProxyChain); err != nil {
			return Config{}, fmt.Errorf("invalid assumeRoleProxyChain JSON: %w", err)
		}
		if c.AssumeRoleProxyChain == nil {
			return Config{}, errors.New("assumeRoleProxyChain must be an array")
		}
		if len(c.AssumeRoleProxyChain) == 0 {
			c.AssumeRoleProxyChain = nil
		}
	}
	if !c.HasRole() {
		return Config{}, errors.New("explicit role configuration requires userID, roleName, and roleType")
	}
	if _, err := c.Roles(); err != nil {
		return Config{}, err
	}
	return c, nil
}

type contextKey struct{}

type contextValue struct {
	config Config
	err    error
}

func WithExtra(ctx context.Context, extra map[string]string) context.Context {
	c, err := FromExtra(extra)
	if err == nil && !c.HasRole() && ctx.Value(contextKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, contextValue{config: c, err: err})
}

func FromContext(ctx context.Context) (Config, error) {
	v, _ := ctx.Value(contextKey{}).(contextValue)
	return v.config, v.err
}
