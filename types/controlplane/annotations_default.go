/*
Copyright 2021 Terway Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controlplane

import (
	"encoding/json"

	"github.com/AliyunContainerService/terway/pkg/aliyun/role"
	"github.com/AliyunContainerService/terway/pkg/apis/network.alibabacloud.com/v1beta1"
	"github.com/AliyunContainerService/terway/types/route"
)

type PodNetworks struct {
	role.Config
	VSwitchOptions              []string                     `json:"vSwitchOptions"`
	SecurityGroupIDs            []string                     `json:"securityGroupIDs"`
	Interface                   string                       `json:"interface"`
	ExtraRoutes                 []route.Route                `json:"extraRoutes,omitempty"`
	ENIOptions                  v1beta1.ENIOptions           `json:"eniOptions,omitempty"`
	VSwitchSelectOptions        v1beta1.VSwitchSelectOptions `json:"vSwitchSelectOptions,omitempty"`
	ResourceGroupID             string                       `json:"resourceGroupID"`
	NetworkInterfaceTrafficMode string                       `json:"networkInterfaceTrafficMode"` // "Standard"|"HighPerformance"
	DefaultRoute                bool                         `json:"defaultRoute"`

	AllocationType *v1beta1.AllocationType `json:"allocationType"`
}

func (n *PodNetworks) UnmarshalJSON(data []byte) error {
	type network PodNetworks
	if err := json.Unmarshal(data, (*network)(n)); err != nil {
		return err
	}
	_, err := n.Roles()
	return err
}

const (
	extraKeyUserID               = "userID"
	extraKeyRoleName             = "roleName"
	extraKeyRoleType             = "roleType"
	extraKeyAssumeRoleProxyChain = "assumeRoleProxyChain"
)

func GetUserID(extra map[string]string) string {
	return extra[extraKeyUserID]
}

func SetUserID(extra map[string]string, id string) {
	if id == "" {
		return
	}
	extra[extraKeyUserID] = id
}

func GetRoleName(extra map[string]string) string {
	return extra[extraKeyRoleName]
}

func SetRoleName(extra map[string]string, name string) {
	if name == "" {
		return
	}
	extra[extraKeyRoleName] = name
}

func GetRoleType(extra map[string]string) string {
	return extra[extraKeyRoleType]
}

func SetRoleType(extra map[string]string, roleType string) {
	if roleType == "" {
		return
	}
	extra[extraKeyRoleType] = roleType
}

func SetAssumeRoleProxyChain(extraConfig map[string]string, assumeRoleProxyChains []role.AssumeRoleProxyChain) error {
	if len(assumeRoleProxyChains) == 0 {
		return nil
	}
	out, err := json.Marshal(assumeRoleProxyChains)
	if err != nil {
		return err
	}
	extraConfig[extraKeyAssumeRoleProxyChain] = string(out)
	return nil
}

func GetAssumeRoleProxyChain(extraConfig map[string]string) []role.AssumeRoleProxyChain {
	raw := extraConfig[extraKeyAssumeRoleProxyChain]
	if raw == "" {
		return nil
	}
	var assumeRoleProxyChains []role.AssumeRoleProxyChain
	if err := json.Unmarshal([]byte(raw), &assumeRoleProxyChains); err != nil {
		return nil
	}
	return assumeRoleProxyChains
}
