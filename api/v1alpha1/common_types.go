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

package v1alpha1

// SecretStore is where a credential lives.
// +kubebuilder:validation:Enum=openbao;kubernetes
type SecretStore string

const (
	// SecretStoreOpenBao is a path in the platform's OpenBao.
	SecretStoreOpenBao SecretStore = "openbao"
	// SecretStoreKubernetes is a Secret in the platform namespace, which only
	// the gateways can read. Never a Secret in an agent's namespace.
	SecretStoreKubernetes SecretStore = "kubernetes"
)

// SecretRef points at a credential. Manifests only ever carry references:
// the value is read by the gateways and never reaches a sandbox.
type SecretRef struct {
	// Store that holds the secret.
	// +kubebuilder:default=openbao
	// +optional
	Store SecretStore `json:"store,omitempty"`

	// Path of the secret: a path in OpenBao, or the name of a Secret in the
	// platform namespace when the store is "kubernetes".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Path string `json:"path"`

	// Key inside the secret. When empty the consumer uses its default key.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Key string `json:"key,omitempty"`
}

// HostPattern is a DNS name ("api.example.com") or a wildcard for all its
// subdomains ("*.example.com"; the bare domain is not included). IP addresses
// and single-label names are not valid.
// +kubebuilder:validation:MaxLength=253
// +kubebuilder:validation:Pattern=`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`
type HostPattern string

// Port is a TCP port.
// +kubebuilder:validation:Minimum=1
// +kubebuilder:validation:Maximum=65535
type Port int32

// CIDR is an IPv4 or IPv6 network in CIDR notation.
// +kubebuilder:validation:MaxLength=43
// +kubebuilder:validation:XValidation:rule="isCIDR(self)",message="must be a valid CIDR"
type CIDR string

// Condition types shared by the Atalaya kinds.
const (
	// ConditionReady: the object is reconciled and in effect.
	ConditionReady = "Ready"
	// ConditionAccepted: the object is valid and has been taken into account.
	ConditionAccepted = "Accepted"
	// ConditionEgressEnforced: the network provider's policy is applied to the
	// agent's sandboxes, so they cannot bypass the egress proxy.
	ConditionEgressEnforced = "EgressEnforced"
)

// Labels the operator puts on what it generates.
const (
	// LabelAgent is the name of the Agent, on its generated objects and on
	// the pods of its sandboxes.
	LabelAgent = "atalaya.dev/agent"
	// LabelSession is the name of the AgentSession, on the objects of a session.
	LabelSession = "atalaya.dev/session"
	// LabelComponent marks the platform's own pods. The network of the
	// sandboxes only lets them reach the components below.
	LabelComponent = "atalaya.dev/component"
	// ComponentEgressProxy is the value of LabelComponent on the egress proxy.
	ComponentEgressProxy = "egress-proxy"
	// ComponentGateway is the value of LabelComponent on the gateways.
	ComponentGateway = "gateway"
	// ComponentPackageMirror is the value of LabelComponent on the package
	// mirror, an optional component the sandboxes install packages through.
	ComponentPackageMirror = "package-mirror"
)
