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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EgressDenyRule denies connections to some hosts. It wins over any allow
// rule of any policy bound to the agent.
type EgressDenyRule struct {
	// Hosts by name; "*.example.com" covers every subdomain.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=set
	Hosts []HostPattern `json:"hosts"`

	// Ports denied on those hosts. Empty: every port.
	// +kubebuilder:validation:MaxItems=16
	// +listType=set
	// +optional
	Ports []Port `json:"ports,omitempty"`
}

// PolicyEgress is where the agents a policy is bound to may connect, and
// where they may not.
type PolicyEgress struct {
	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	// +optional
	Allow []EgressRule `json:"allow,omitempty"`

	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	// +optional
	Deny []EgressDenyRule `json:"deny,omitempty"`
}

// ToolMatch selects tool calls, to deny them or to hold them for approval.
// It names MCP tools (with optional conditions on the arguments) or, for
// http connectors, methods and paths.
// +kubebuilder:validation:XValidation:rule="(has(self.tools) && size(self.tools) > 0) != (has(self.methods) && size(self.methods) > 0)",message="a rule names tools, or HTTP methods and paths, but not both"
// +kubebuilder:validation:XValidation:rule="(has(self.methods) && size(self.methods) > 0) == (has(self.paths) && size(self.paths) > 0)",message="methods and paths go together"
// +kubebuilder:validation:XValidation:rule="!has(self.when) || size(self.when) == 0 || (has(self.tools) && size(self.tools) > 0)",message="conditions on the arguments only apply to tool rules"
type ToolMatch struct {
	// Name of the rule, unique in its object. Audit events refer to it.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Connector the rule is about, by name; "*" is every connector. Required
	// in an AgentPolicy; not allowed in a ConnectorGrant, whose connector it is.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Connector string `json:"connector,omitempty"`

	// Tools by exact name; "*" covers every tool.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=128
	// +listType=set
	// +optional
	Tools []string `json:"tools,omitempty"`

	// When lists conditions on the arguments; all must hold for the rule to
	// match. Empty: the rule matches whatever the arguments.
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +optional
	When []ArgumentCondition `json:"when,omitempty"`

	// Methods of an http connector call.
	// +kubebuilder:validation:MaxItems=6
	// +listType=set
	// +optional
	Methods []HTTPMethod `json:"methods,omitempty"`

	// Paths under the connector's base URL, as in HTTPRule.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:Pattern=`^/[^\s?#]*$`
	// +listType=set
	// +optional
	Paths []string `json:"paths,omitempty"`
}

// PolicyTools restricts tool calls. An AgentPolicy never gives access to a
// connector: only a ConnectorGrant does.
// +kubebuilder:validation:XValidation:rule="!has(self.deny) || !has(self.requireApproval) || self.deny.all(d, !self.requireApproval.exists(a, a.name == d.name))",message="rule names must be unique across deny and requireApproval"
type PolicyTools struct {
	// Deny refuses the calls it matches, whatever any grant allows.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	Deny []ToolMatch `json:"deny,omitempty"`

	// RequireApproval holds the calls it matches until a person approves
	// them, even when the grant that allows them does not ask for it.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	RequireApproval []ToolMatch `json:"requireApproval,omitempty"`

	// ApprovalTimeout is how long a call this policy holds waits for a person.
	// +kubebuilder:default="5m"
	// +optional
	ApprovalTimeout *metav1.Duration `json:"approvalTimeout,omitempty"`
}

// AgentPolicySpec is a reusable policy: what the agents it is bound to may
// and may not do. It names no agents; a PolicyBinding applies it.
// +kubebuilder:validation:XValidation:rule="!has(self.tools) || ((!has(self.tools.deny) || self.tools.deny.all(r, has(r.connector) && size(r.connector) > 0)) && (!has(self.tools.requireApproval) || self.tools.requireApproval.all(r, has(r.connector) && size(r.connector) > 0)))",message="every tool rule of an AgentPolicy names its connector (or \"*\")"
type AgentPolicySpec struct {
	// Description tells people what the policy is for.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// +optional
	Egress *PolicyEgress `json:"egress,omitempty"`

	// +optional
	Tools *PolicyTools `json:"tools,omitempty"`
}

// AgentPolicyStatus is the observed state of an AgentPolicy.
type AgentPolicyStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// BoundAgents is the number of agents the policy applies to, through
	// every PolicyBinding that names it.
	// +optional
	BoundAgents int32 `json:"boundAgents,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=apol
// +kubebuilder:printcolumn:name="Agents",type=integer,JSONPath=`.status.boundAgents`
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.conditions[?(@.type=="Accepted")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentPolicy is a reusable set of egress and tool rules.
type AgentPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec   AgentPolicySpec   `json:"spec,omitempty"`
	Status AgentPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentPolicyList is a list of AgentPolicies.
type AgentPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentPolicy `json:"items"`
}

// PolicyRef names an AgentPolicy of the binding's namespace.
type PolicyRef struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// PolicyBindingSpec applies AgentPolicies to agents of its namespace. An agent
// is bound if it is named in Agents or matches AgentSelector.
// +kubebuilder:validation:XValidation:rule="(has(self.agents) && size(self.agents) > 0) || has(self.agentSelector)",message="a binding needs agents, an agentSelector or both"
type PolicyBindingSpec struct {
	// Policies applied to the agents.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	Policies []PolicyRef `json:"policies"`

	// Agents by name.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	// +optional
	Agents []string `json:"agents,omitempty"`

	// AgentSelector matches the labels of Agents; {} matches every agent of
	// the namespace.
	// +optional
	AgentSelector *metav1.LabelSelector `json:"agentSelector,omitempty"`
}

// PolicyBindingStatus is the observed state of a PolicyBinding.
type PolicyBindingStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// MatchedAgents is the number of agents the binding applies to.
	// +optional
	MatchedAgents int32 `json:"matchedAgents,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=pb
// +kubebuilder:printcolumn:name="Agents",type=integer,JSONPath=`.status.matchedAgents`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PolicyBinding applies AgentPolicies to agents.
type PolicyBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PolicyBindingSpec   `json:"spec"`
	Status PolicyBindingStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PolicyBindingList is a list of PolicyBindings.
type PolicyBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PolicyBinding `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AgentPolicy{}, &AgentPolicyList{}, &PolicyBinding{}, &PolicyBindingList{})
}
