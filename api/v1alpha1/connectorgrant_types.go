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

// GrantSubject selects agents. Within one subject both selectors must match
// (AND); a grant applies to an agent that matches any of its subjects (OR).
// +kubebuilder:validation:XValidation:rule="has(self.namespaceSelector) || has(self.agentSelector)",message="a subject needs a namespaceSelector, an agentSelector or both"
type GrantSubject struct {
	// NamespaceSelector matches the labels of the agent's namespace. Omitted:
	// any namespace.
	// +optional
	NamespaceSelector *metav1.LabelSelector `json:"namespaceSelector,omitempty"`

	// AgentSelector matches the labels of the Agent object. Omitted: every
	// agent of the selected namespaces.
	// +optional
	AgentSelector *metav1.LabelSelector `json:"agentSelector,omitempty"`
}

// ArgumentOperator compares an argument of a tool call with the values of a condition.
// +kubebuilder:validation:Enum=In;NotIn;Matches;NotMatches;HasPrefix;LessOrEqual;GreaterOrEqual;Exists;DoesNotExist
type ArgumentOperator string

const (
	// ArgumentIn: the argument equals one of the values.
	ArgumentIn ArgumentOperator = "In"
	// ArgumentNotIn: the argument equals none of the values.
	ArgumentNotIn ArgumentOperator = "NotIn"
	// ArgumentMatches: the argument fully matches one of the regular expressions (RE2).
	ArgumentMatches ArgumentOperator = "Matches"
	// ArgumentNotMatches: the argument matches none of the regular expressions.
	ArgumentNotMatches ArgumentOperator = "NotMatches"
	// ArgumentHasPrefix: the argument starts with one of the values.
	ArgumentHasPrefix ArgumentOperator = "HasPrefix"
	// ArgumentLessOrEqual: the argument is a number not above the single value.
	ArgumentLessOrEqual ArgumentOperator = "LessOrEqual"
	// ArgumentGreaterOrEqual: the argument is a number not below the single value.
	ArgumentGreaterOrEqual ArgumentOperator = "GreaterOrEqual"
	// ArgumentExists: the argument is present.
	ArgumentExists ArgumentOperator = "Exists"
	// ArgumentDoesNotExist: the argument is absent.
	ArgumentDoesNotExist ArgumentOperator = "DoesNotExist"
)

// ArgumentCondition is one test on an argument of the call. Except for
// DoesNotExist and NotIn/NotMatches, a missing argument fails the condition.
// +kubebuilder:validation:XValidation:rule="self.operator in ['Exists', 'DoesNotExist'] ? !has(self.values) || size(self.values) == 0 : has(self.values) && size(self.values) > 0",message="Exists and DoesNotExist take no values; every other operator needs at least one"
// +kubebuilder:validation:XValidation:rule="!(self.operator in ['LessOrEqual', 'GreaterOrEqual']) || (has(self.values) && size(self.values) == 1)",message="LessOrEqual and GreaterOrEqual take exactly one value"
type ArgumentCondition struct {
	// Argument name. Dots reach into nested objects ("filter.owner").
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Argument string `json:"argument"`

	Operator ArgumentOperator `json:"operator"`

	// Values to compare with, written as strings.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=512
	// +listType=atomic
	// +optional
	Values []string `json:"values,omitempty"`
}

// ToolRule allows calls to some tools of the connector.
type ToolRule struct {
	// Name of the rule, unique in the grant. Audit events and approvals refer
	// to a rule as "<grant>/<name>".
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Tools this rule covers, by exact name; "*" covers every tool.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=128
	// +listType=set
	Tools []string `json:"tools"`

	// When lists conditions on the arguments; all must hold for the rule to
	// match. Empty: the rule matches whatever the arguments.
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +optional
	When []ArgumentCondition `json:"when,omitempty"`

	// RequireApproval holds the call until a person approves it.
	// +optional
	RequireApproval bool `json:"requireApproval,omitempty"`
}

// HTTPRule allows calls to an http connector by method and path.
type HTTPRule struct {
	// Name of the rule, unique in the grant (see ToolRule).
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Name string `json:"name"`

	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=6
	// +listType=set
	Methods []HTTPMethod `json:"methods"`

	// Paths under the connector's base URL. "*" matches one path segment and
	// a trailing "/**" matches everything below.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:Pattern=`^/[^\s?#]*$`
	// +listType=set
	Paths []string `json:"paths"`

	// RequireApproval holds the call until a person approves it.
	// +optional
	RequireApproval bool `json:"requireApproval,omitempty"`
}

// ConnectorGrantSpec says which agents may use which tools of a connector.
// Without a matching grant rule every call is denied. For one call, the rules
// of all the grants of the agent and of its AgentPolicies are evaluated:
// any matching deny rule refuses it; otherwise it is allowed if
// an allow rule matches, and it needs approval if any matching rule asks.
// +kubebuilder:validation:XValidation:rule="(has(self.tools) && size(self.tools) > 0) || (has(self.http) && size(self.http) > 0)",message="at least one rule is required in tools or http"
// +kubebuilder:validation:XValidation:rule="!has(self.tools) || !has(self.http) || self.tools.all(t, !self.http.exists(h, h.name == t.name))",message="rule names must be unique across tools and http"
// +kubebuilder:validation:XValidation:rule="!has(self.deny) || self.deny.all(d, (!has(self.tools) || !self.tools.exists(t, t.name == d.name)) && (!has(self.http) || !self.http.exists(h, h.name == d.name)))",message="rule names must be unique across tools, http and deny"
// +kubebuilder:validation:XValidation:rule="!has(self.deny) || self.deny.all(d, !has(d.connector) || size(d.connector) == 0)",message="deny rules of a grant apply to its own connector and name none"
type ConnectorGrantSpec struct {
	// Connector this grant gives access to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="connector is immutable"
	Connector string `json:"connector"`

	// Subjects are the agents the grant applies to (logical OR).
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Subjects []GrantSubject `json:"subjects"`

	// Tools are the rules for MCP tools, including "exec" of ssh connectors
	// and the named operations of http connectors.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	Tools []ToolRule `json:"tools,omitempty"`

	// HTTP are the rules by method and path, only for http connectors.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	HTTP []HTTPRule `json:"http,omitempty"`

	// Deny refuses the calls it matches, whatever any rule allows.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	Deny []ToolMatch `json:"deny,omitempty"`

	// ApprovalTimeout is how long a call waits for approval before it is
	// rejected.
	// +kubebuilder:default="5m"
	// +optional
	ApprovalTimeout *metav1.Duration `json:"approvalTimeout,omitempty"`
}

// ConnectorGrantStatus is the observed state of a ConnectorGrant. The
// resulting permissions of each agent are in Agent.status.effectivePermissions.
type ConnectorGrantStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// MatchedAgents is the number of agents the subjects select.
	// +optional
	MatchedAgents int32 `json:"matchedAgents,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Connector",type=string,JSONPath=`.spec.connector`
// +kubebuilder:printcolumn:name="Agents",type=integer,JSONPath=`.status.matchedAgents`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ConnectorGrant lets a set of agents use tools of a Connector.
type ConnectorGrant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ConnectorGrantSpec   `json:"spec"`
	Status ConnectorGrantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ConnectorGrantList is a list of ConnectorGrants.
type ConnectorGrantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ConnectorGrant `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ConnectorGrant{}, &ConnectorGrantList{})
}
