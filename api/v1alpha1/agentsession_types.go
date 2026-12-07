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

// SessionPhase is the lifecycle phase of a session.
// +kubebuilder:validation:Enum=Pending;Working;AwaitingInput;AwaitingApproval;Paused;Completed;Failed;Cancelled
type SessionPhase string

const (
	SessionPending          SessionPhase = "Pending"
	SessionWorking          SessionPhase = "Working"
	SessionAwaitingInput    SessionPhase = "AwaitingInput"
	SessionAwaitingApproval SessionPhase = "AwaitingApproval"
	SessionPaused           SessionPhase = "Paused"
	SessionCompleted        SessionPhase = "Completed"
	SessionFailed           SessionPhase = "Failed"
	SessionCancelled        SessionPhase = "Cancelled"
)

// SessionLimits bound a session.
type SessionLimits struct {
	// MaxDuration ends the session after this long.
	// +kubebuilder:default="30m"
	// +optional
	MaxDuration *metav1.Duration `json:"maxDuration,omitempty"`
}

// Annotations on an AgentSession with which the BFF, the A2A client of every
// session, reports the state of the session's task to the operator.
// The operator turns them into status.phase: only it writes the
// status. An admission policy (config/admission) lets nobody but the BFF
// write them, and lets the BFF write nothing else.
const (
	// AnnotationTaskState is the A2A state of the session's task: one of the
	// TaskState values below.
	AnnotationTaskState = "a2a.atalaya.dev/task-state"
	// AnnotationTaskID is the identifier of that task in the agent.
	AnnotationTaskID = "a2a.atalaya.dev/task-id"
	// AnnotationTaskMessage explains a failed or rejected task.
	AnnotationTaskMessage = "a2a.atalaya.dev/task-message"
)

// States of an A2A task, as AnnotationTaskState carries them.
const (
	TaskStateSubmitted     = "submitted"
	TaskStateWorking       = "working"
	TaskStateInputRequired = "input-required"
	TaskStateAuthRequired  = "auth-required"
	TaskStateCompleted     = "completed"
	TaskStateFailed        = "failed"
	TaskStateRejected      = "rejected"
	TaskStateCanceled      = "canceled"
)

// ConditionRouted: the gateway serves the way to the session's agent, so
// the consoles can talk to it.
const ConditionRouted = "Routed"

// AgentSessionSpec is one unit of work of an agent.
// +kubebuilder:validation:XValidation:rule="self.agent == oldSelf.agent",message="agent is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.cancelRequested) || !oldSelf.cancelRequested || (has(self.cancelRequested) && self.cancelRequested)",message="a requested cancellation cannot be withdrawn"
type AgentSessionSpec struct {
	// Agent in the same namespace that runs this session.
	// +kubebuilder:validation:MinLength=1
	Agent string `json:"agent"`

	// Input is the first message for the agent.
	// +optional
	Input string `json:"input,omitempty"`

	// +optional
	Limits SessionLimits `json:"limits,omitempty"`

	// CancelRequested asks the platform to end the session: the operator
	// moves it to Cancelled and frees its sandbox. Once true it stays true.
	// Who may cancel is whoever may update the session (Kubernetes RBAC).
	// +optional
	CancelRequested bool `json:"cancelRequested,omitempty"`
}

// PendingApproval is a ToolApproval of the session that nobody has decided yet.
type PendingApproval struct {
	// Name of the ToolApproval, in the session's namespace.
	Name string `json:"name"`
	// +optional
	Connector string `json:"connector,omitempty"`
	// +optional
	Tool string `json:"tool,omitempty"`
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// AgentSessionStatus is the observed state of a session.
type AgentSessionStatus struct {
	// +optional
	Phase SessionPhase `json:"phase,omitempty"`

	// Sandbox that runs the session, as reported by the sandbox provider.
	// +optional
	Sandbox string `json:"sandbox,omitempty"`

	// StartedAt is when the sandbox became ready.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// CompletedAt is when the session ended.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// PendingApprovals mirrors the undecided ToolApprovals of the session.
	// Only the operator writes it.
	// +listType=map
	// +listMapKey=name
	// +optional
	PendingApprovals []PendingApproval `json:"pendingApprovals,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=as
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agent`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Sandbox",type=string,JSONPath=`.status.sandbox`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AgentSession is a working session of an agent, in its own sandbox.
type AgentSession struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSessionSpec   `json:"spec"`
	Status AgentSessionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentSessionList is a list of AgentSessions.
type AgentSessionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentSession `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AgentSession{}, &AgentSessionList{})
}
