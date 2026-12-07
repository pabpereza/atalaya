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

// ConcurrencyPolicy says what a schedule does when a run is due and the
// previous one has not finished.
// +kubebuilder:validation:Enum=Forbid;Allow;Replace
type ConcurrencyPolicy string

const (
	// ConcurrencyForbid skips the new run while one is active.
	ConcurrencyForbid ConcurrencyPolicy = "Forbid"
	// ConcurrencyAllow starts the new run alongside the active ones.
	ConcurrencyAllow ConcurrencyPolicy = "Allow"
	// ConcurrencyReplace cancels the active runs and starts the new one.
	ConcurrencyReplace ConcurrencyPolicy = "Replace"
)

// LabelSchedule is set on every AgentSession a schedule creates, with the
// schedule's name.
const LabelSchedule = "agents.tfg.dev/schedule"

// AgentScheduleSpec runs an agent of the namespace again and again.
// Each run is an AgentSession with the same input: the system prompt,
// the model and the connectors are the Agent's own.
// +kubebuilder:validation:XValidation:rule="!self.schedule.startsWith('@every')",message="@every is not supported: use a cron expression (one minute at the finest)"
type AgentScheduleSpec struct {
	// Agent in the same namespace that runs every session.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Agent string `json:"agent"`

	// Input is the user's prompt: the first message of every session.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=16384
	Input string `json:"input"`

	// Schedule is a five-field cron expression ("0 8 * * 1-5") or one of
	// @hourly, @daily, @weekly, @monthly.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Schedule string `json:"schedule"`

	// TimeZone of the schedule, an IANA name ("Europe/Madrid"). UTC if empty.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	TimeZone string `json:"timeZone,omitempty"`

	// Suspend stops new runs; the active ones go on.
	// +optional
	Suspend bool `json:"suspend,omitempty"`

	// +kubebuilder:default=Forbid
	// +optional
	ConcurrencyPolicy ConcurrencyPolicy `json:"concurrencyPolicy,omitempty"`

	// Limits of every session.
	// +optional
	Limits SessionLimits `json:"limits,omitempty"`

	// HistoryLimit is how many finished sessions are kept; older ones are
	// deleted.
	// +kubebuilder:default=5
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	HistoryLimit *int32 `json:"historyLimit,omitempty"`
}

// AgentScheduleStatus is written by the operator alone.
type AgentScheduleStatus struct {
	// LastScheduleTime is the last time a run was due.
	// +optional
	LastScheduleTime *metav1.Time `json:"lastScheduleTime,omitempty"`

	// NextScheduleTime is when the next run is due (empty while suspended or
	// invalid).
	// +optional
	NextScheduleTime *metav1.Time `json:"nextScheduleTime,omitempty"`

	// LastSession is the name of the last session the schedule created.
	// +optional
	LastSession string `json:"lastSession,omitempty"`

	// Active lists the sessions of the schedule that have not finished.
	// +listType=set
	// +optional
	Active []string `json:"active,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready, with the reason when the expression, the time zone
	// or the agent are not valid.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agent`
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=`.spec.schedule`
// +kubebuilder:printcolumn:name="Suspend",type=boolean,JSONPath=`.spec.suspend`
// +kubebuilder:printcolumn:name="Last",type=date,JSONPath=`.status.lastScheduleTime`
// +kubebuilder:printcolumn:name="Next",type=date,JSONPath=`.status.nextScheduleTime`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`

// AgentSchedule runs an agent on a schedule. Its name is at most 63
// characters: it is the value of the LabelSchedule label of its sessions.
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63",message="the name of an AgentSchedule is at most 63 characters (it labels its sessions)"
type AgentSchedule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentScheduleSpec   `json:"spec"`
	Status AgentScheduleStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AgentScheduleList is a list of AgentSchedule.
type AgentScheduleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentSchedule `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AgentSchedule{}, &AgentScheduleList{})
}
