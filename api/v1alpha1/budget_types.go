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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BudgetScope says whether the limits are per agent or shared.
// +kubebuilder:validation:Enum=PerAgent;Shared
type BudgetScope string

const (
	// BudgetPerAgent gives each selected agent the full limits.
	BudgetPerAgent BudgetScope = "PerAgent"
	// BudgetShared makes all the selected agents draw from the same limits.
	BudgetShared BudgetScope = "Shared"
)

// BudgetPeriod is how often usage starts again from zero (UTC).
// +kubebuilder:validation:Enum=Daily;Weekly;Monthly
type BudgetPeriod string

const (
	BudgetDaily   BudgetPeriod = "Daily"
	BudgetWeekly  BudgetPeriod = "Weekly"
	BudgetMonthly BudgetPeriod = "Monthly"
)

// BudgetAction is what happens when a limit is reached.
// +kubebuilder:validation:Enum=Deny;Pause
type BudgetAction string

const (
	// BudgetDeny refuses further model calls until the next period.
	BudgetDeny BudgetAction = "Deny"
	// BudgetPause also pauses the agent's sessions.
	BudgetPause BudgetAction = "Pause"
)

// BudgetLimits caps the usage of a period.
// +kubebuilder:validation:XValidation:rule="has(self.tokens) || has(self.costEUR)",message="set tokens, costEUR or both"
type BudgetLimits struct {
	// Tokens, input plus output.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Tokens *int64 `json:"tokens,omitempty"`

	// CostEUR in euros, from the prices of the ModelProviders.
	// +optional
	CostEUR *resource.Quantity `json:"costEUR,omitempty"`
}

// BudgetSpec limits what the selected agents spend on models per period.
type BudgetSpec struct {
	// AgentSelector matches the labels of Agents in this namespace. Omitted:
	// every agent of the namespace.
	// +optional
	AgentSelector *metav1.LabelSelector `json:"agentSelector,omitempty"`

	// +kubebuilder:default=PerAgent
	// +optional
	Scope BudgetScope `json:"scope,omitempty"`

	// +kubebuilder:default=Monthly
	// +optional
	Period BudgetPeriod `json:"period,omitempty"`

	Limits BudgetLimits `json:"limits"`

	// AlertThresholds are percentages of a limit at which an alert is raised.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:Minimum=1
	// +kubebuilder:validation:items:Maximum=100
	// +listType=set
	// +optional
	AlertThresholds []int32 `json:"alertThresholds,omitempty"`

	// +kubebuilder:default=Deny
	// +optional
	OnExceeded BudgetAction `json:"onExceeded,omitempty"`
}

// BudgetUsage is what has been spent in the current period.
type BudgetUsage struct {
	// Agent the usage belongs to; empty for a Shared budget.
	// +optional
	Agent string `json:"agent,omitempty"`

	// +optional
	Tokens int64 `json:"tokens,omitempty"`

	// +optional
	CostEUR *resource.Quantity `json:"costEUR,omitempty"`

	// Exceeded is true once a limit has been reached.
	// +optional
	Exceeded bool `json:"exceeded,omitempty"`
}

// BudgetStatus is the observed state of a Budget.
type BudgetStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// PeriodStart is when the current period began.
	// +optional
	PeriodStart *metav1.Time `json:"periodStart,omitempty"`

	// +listType=atomic
	// +optional
	Usage []BudgetUsage `json:"usage,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Period",type=string,JSONPath=`.spec.period`
// +kubebuilder:printcolumn:name="Tokens",type=integer,JSONPath=`.spec.limits.tokens`
// +kubebuilder:printcolumn:name="Cost",type=string,JSONPath=`.spec.limits.costEUR`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Budget caps the tokens and the cost of some agents of a namespace.
type Budget struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BudgetSpec   `json:"spec"`
	Status BudgetStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// BudgetList is a list of Budgets.
type BudgetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Budget `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Budget{}, &BudgetList{})
}
