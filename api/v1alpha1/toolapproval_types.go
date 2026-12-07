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

// ApprovalDecision is what a person decided about a held tool call.
// +kubebuilder:validation:Enum=Approved;Rejected
type ApprovalDecision string

const (
	ApprovalApproved ApprovalDecision = "Approved"
	ApprovalRejected ApprovalDecision = "Rejected"
)

// ApprovalPhase is where an approval stands.
// +kubebuilder:validation:Enum=Pending;Approved;Rejected;Expired
type ApprovalPhase string

const (
	ApprovalPhasePending  ApprovalPhase = "Pending"
	ApprovalPhaseApproved ApprovalPhase = "Approved"
	ApprovalPhaseRejected ApprovalPhase = "Rejected"
	// ApprovalPhaseExpired: nobody decided before spec.expiresAt; the call was rejected.
	ApprovalPhaseExpired ApprovalPhase = "Expired"
)

// ApprovalRule identifies the rule that asked for the approval.
type ApprovalRule struct {
	// Grant is the ConnectorGrant, or "AgentPolicy/<namespace>/<name>" for a
	// rule of an AgentPolicy.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Grant string `json:"grant"`

	// Name of the rule inside the grant or the policy.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`
}

// ToolApprovalSpec is a tool call waiting for a person. The
// decision service fills it in; the only thing anyone changes afterwards is
// decision (and comment), once.
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.decision) || (has(self.decision) && self.decision == oldSelf.decision)",message="decision cannot be changed once set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.decision) || (has(self.comment) == has(oldSelf.comment) && (!has(self.comment) || self.comment == oldSelf.comment))",message="comment cannot be changed after the decision"
type ToolApprovalSpec struct {
	// Session that made the call, in this namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="session is immutable"
	Session string `json:"session"`

	// Agent of the session.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="agent is immutable"
	Agent string `json:"agent"`

	// Connector the call goes to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="connector is immutable"
	Connector string `json:"connector"`

	// Tool being called.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="tool is immutable"
	Tool string `json:"tool"`

	// Arguments of the call, as a JSON object in a string, exactly as the
	// call will run if approved. Kept as a string so that it is immutable.
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=65536
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="arguments are immutable"
	Arguments string `json:"arguments"`

	// Rule that requires the approval.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="rule is immutable"
	Rule ApprovalRule `json:"rule"`

	// ExpiresAt is when the call is rejected if nobody has decided.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="expiresAt is immutable"
	ExpiresAt metav1.Time `json:"expiresAt"`

	// Decision is set by a person to approve or reject the call. Who may do
	// it is a matter of Kubernetes RBAC on this resource.
	// +optional
	Decision ApprovalDecision `json:"decision,omitempty"`

	// Comment explains the decision.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Comment string `json:"comment,omitempty"`
}

// ToolApprovalStatus is written by the decision service.
type ToolApprovalStatus struct {
	// +optional
	Phase ApprovalPhase `json:"phase,omitempty"`

	// DecidedAt is when the decision was observed or the approval expired.
	// +optional
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ta
// +kubebuilder:printcolumn:name="Session",type=string,JSONPath=`.spec.session`
// +kubebuilder:printcolumn:name="Connector",type=string,JSONPath=`.spec.connector`
// +kubebuilder:printcolumn:name="Tool",type=string,JSONPath=`.spec.tool`
// +kubebuilder:printcolumn:name="Decision",type=string,JSONPath=`.spec.decision`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.spec.expiresAt`

// ToolApproval is a tool call held until a person approves or rejects it.
type ToolApproval struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ToolApprovalSpec   `json:"spec"`
	Status ToolApprovalStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ToolApprovalList is a list of ToolApprovals.
type ToolApprovalList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ToolApproval `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ToolApproval{}, &ToolApprovalList{})
}
