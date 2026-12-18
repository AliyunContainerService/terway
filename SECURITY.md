# Security Policy

## Trust Boundary

Terway provides network configuration and supports controls such as NetworkPolicy and security groups. It does not establish a tenant authorization boundary in a shared cluster.

Pod network declarations, including annotations, labels, configuration values, and resource references, do not provide tenant isolation. Terway may validate and apply these declarations, but cannot determine from the Pod object whether the submitting tenant is authorized to use the requested configuration or resources.

PodNetworking is cluster-scoped. Its selectors match workloads to network configurations; they do not authorize tenants. When the controller reads a PodNetworking name from a Pod annotation, it does not recheck those selectors. Admission processing and other declaration paths may behave differently. RBAC restrictions on PodNetworking alone do not prevent Pod creators or editors from attempting to reference it. Pod labels controlled by workload authors must not be treated as tenant identity.

In shared clusters, operators should deploy an admission webhook or equivalent policy to authorize network declarations and references on Pod creation and updates, and apply appropriate controls to workload Pod templates. Protect namespace labels used for authorization and restrict changes to network configuration resources. Apply these controls alongside NetworkPolicy, security groups, and other isolation measures; use separate clusters where the required isolation cannot otherwise be met.

## Supported Versions

| Version | Supported          |
| ------- | ------------------ |
| >= v1.6.0  | :white_check_mark: |
| < 1.6.0    | :x:                |

## Reporting a Vulnerability

DO NOT CREATE AN ISSUE to report a security problem. Instead, please send an email to [kubernetes-security@service.aliyun.com](mailto:kubernetes-security@service.aliyun.com)

## Vulnerability Management Plans

### Critical Updates And Security Notices

We learn about critical software updates and security threats from these sources

1. GitHub Security Alerts
2. [Dependabot](https://dependabot.com/) Dependency Updates
