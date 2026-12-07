/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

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

// Package network defines how the operator closes the network of the
// sandboxes. The controllers only talk to NetworkProvider; nothing outside an
// implementation package may depend on a particular CNI.
package network

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// ProxyEnvVars are set to the egress proxy URL in every sandbox. Both cases
// are needed: some clients (curl, for http:// URLs) only read the lower-case ones.
var ProxyEnvVars = []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"}

// NoProxyEnvVars list what must not go through the egress proxy.
var NoProxyEnvVars = []string{"NO_PROXY", "no_proxy"}

// GatewayURLEnvVar tells the agent where the platform's gateway is: tools are
// at $ATALAYA_GATEWAY_URL/connectors/<connector>/mcp and models at
// $ATALAYA_GATEWAY_URL/models/<provider>/v1. It is an address, not a name:
// sandboxes have no DNS.
const GatewayURLEnvVar = "ATALAYA_GATEWAY_URL"

// PackageMirrorService and PackageMirrorPort are where the package mirror is
// when it is installed (config/package-mirror). It is optional: a provider
// points the sandboxes at it only while its Service exists.
const (
	PackageMirrorService       = "atalaya-package-mirror"
	PackageMirrorPort    int32 = 8080
)

// PackageMirrorEnvVars are the variables that point the package managers of a
// sandbox at the package mirror. A provider sets all of them or none.
var PackageMirrorEnvVars = []string{
	"NPM_CONFIG_REGISTRY", "npm_config_registry", "YARN_NPM_REGISTRY_SERVER", "YARN_UNSAFE_HTTP_WHITELIST", "BUN_CONFIG_REGISTRY",
	"PIP_INDEX_URL", "PIP_TRUSTED_HOST", "PIP_DISABLE_PIP_VERSION_CHECK", "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INSECURE_HOST",
}

// SandboxNetwork is what every sandbox of an agent gets so that its only way
// out is through the platform. It uses the standard Kubernetes NetworkPolicy
// vocabulary, which every sandbox runtime and CNI understands.
type SandboxNetwork struct {
	// Ingress and Egress are the only traffic allowed; everything else is
	// denied. They are never "allow all": an empty list means nothing passes.
	Ingress []networkingv1.NetworkPolicyIngressRule
	Egress  []networkingv1.NetworkPolicyEgressRule

	// Env points the agent's HTTP clients at the egress proxy (when the
	// provider has one) and tells it where the gateway is.
	Env []corev1.EnvVar

	// DNSConfig is added to the pod when the provider lets the sandbox resolve
	// names under its own rules (the Cilium provider). Nil: the sandbox keeps
	// the cluster's defaults, which the standard provider leaves unreachable.
	DNSConfig *corev1.PodDNSConfig
}

// NetworkProvider turns the platform's egress model into what a cluster can enforce.
type NetworkProvider interface {
	// Name of the provider, as chosen at installation.
	Name() string
	// SandboxNetwork renders the network of an agent's sandboxes. On error
	// the agent must not get sandboxes: the platform fails closed.
	SandboxNetwork(ctx context.Context, agent *atalayav1.Agent) (SandboxNetwork, error)
	// EnsureAgent creates or updates the objects the provider itself owns for
	// an agent (none for the standard provider), and removes those that are
	// no longer needed. It is idempotent.
	EnsureAgent(ctx context.Context, agent *atalayav1.Agent) error
	// AgentObjects lists the types EnsureAgent creates, so that the operator
	// watches them.
	AgentObjects() []client.Object
}

// PolicyTranslator is implemented by the providers that turn AgentPolicies
// and ClusterEgressPolicies into objects of the cluster network (with the
// standard provider the egress proxy reads them itself). Their agents are
// reconciled again whenever one of those policies changes.
type PolicyTranslator interface {
	TranslatesEgressPolicies() bool
}
