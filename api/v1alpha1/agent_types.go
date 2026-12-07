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

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IsolationLevel is the isolation guarantee an agent needs. The
// operator maps it to a RuntimeClass; the API never names one.
// +kubebuilder:validation:Enum=container;userspace-kernel;microvm
type IsolationLevel string

const (
	IsolationContainer       IsolationLevel = "container"
	IsolationUserspaceKernel IsolationLevel = "userspace-kernel"
	IsolationMicroVM         IsolationLevel = "microvm"
)

// AgentRequirements are the guarantees the agent's runtime must provide.
type AgentRequirements struct {
	// Isolation level of the sandbox.
	// +kubebuilder:default=userspace-kernel
	// +optional
	Isolation IsolationLevel `json:"isolation,omitempty"`
}

// WarmPool keeps sandboxes ready so that sessions start fast.
type WarmPool struct {
	// Replicas is the number of ready, unclaimed sandboxes. Zero means every
	// session starts cold.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=50
	// +optional
	Replicas int32 `json:"replicas,omitempty"`
}

// ModelRef names a model of a ModelProvider.
type ModelRef struct {
	// Provider is the name of a ModelProvider.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Provider string `json:"provider"`

	// Name of one of the provider's models.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
}

// EffectivePermission is what the grants give an agent on one connector.
type EffectivePermission struct {
	// Connector the permission is about.
	Connector string `json:"connector"`

	// Tools the agent may call: tool names, "*", or "METHOD path" for the
	// method-and-path rules of http connectors. Rules with conditions on the
	// arguments are listed too; the conditions are in the grants.
	// +listType=set
	// +optional
	Tools []string `json:"tools,omitempty"`

	// ApprovalRequired is the subset of Tools that waits for a person: some
	// rule that covers it asks for approval.
	// +listType=set
	// +optional
	ApprovalRequired []string `json:"approvalRequired,omitempty"`

	// Denied are the tools a deny rule without conditions refuses, whatever
	// the grants allow: tool names, "*", or "METHOD path".
	// +listType=set
	// +optional
	Denied []string `json:"denied,omitempty"`

	// Grants the permission comes from.
	// +listType=set
	// +optional
	Grants []string `json:"grants,omitempty"`
}

// AgentSpec defines an agent: what runs in its sandbox and what it needs.
type AgentSpec struct {
	// Image of the agent container.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Command overrides the image entrypoint.
	// +optional
	Command []string `json:"command,omitempty"`

	// Adapter tells how the platform talks to the agent.
	// +kubebuilder:validation:Enum=a2a-native
	// +kubebuilder:default=a2a-native
	// +optional
	Adapter string `json:"adapter,omitempty"`

	// Model the agent uses through the LLM gateway.
	// +optional
	Model *ModelRef `json:"model,omitempty"`

	// +optional
	Requirements AgentRequirements `json:"requirements,omitempty"`

	// Resources of the agent container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// +optional
	WarmPool WarmPool `json:"warmPool,omitempty"`
}

// AgentStatus is the observed state of an Agent.
type AgentStatus struct {
	// ObservedGeneration is the last generation the operator acted on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ReadySandboxes is the number of warm sandboxes ready to be claimed.
	// +optional
	ReadySandboxes int32 `json:"readySandboxes,omitempty"`

	// EffectivePermissions is what the ConnectorGrants that select this agent
	// and its AgentPolicies add up to, per connector.
	// Computed by the operator.
	// +listType=map
	// +listMapKey=connector
	// +optional
	EffectivePermissions []EffectivePermission `json:"effectivePermissions,omitempty"`

	// Policies are the AgentPolicies bound to this agent.
	// +listType=set
	// +optional
	Policies []string `json:"policies,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Isolation",type=string,JSONPath=`.spec.requirements.isolation`
// +kubebuilder:printcolumn:name="Warm",type=integer,JSONPath=`.status.readySandboxes`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Agent is the definition of an AI agent that sessions run.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec"`
	Status AgentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentList is a list of Agents.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Agent `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Agent{}, &AgentList{})
}
