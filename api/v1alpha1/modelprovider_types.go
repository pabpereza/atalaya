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

// ModelProviderType is the API a model provider speaks.
// +kubebuilder:validation:Enum=openai-compatible;openai;anthropic
type ModelProviderType string

const (
	ModelProviderOpenAICompatible ModelProviderType = "openai-compatible"
	ModelProviderOpenAI           ModelProviderType = "openai"
	ModelProviderAnthropic        ModelProviderType = "anthropic"
)

// ModelProviderAuth is the provider's API key, kept by the LLM gateway.
type ModelProviderAuth struct {
	SecretRef SecretRef `json:"secretRef"`
}

// TokenPrice is the price in euros per million tokens.
type TokenPrice struct {
	// Input tokens.
	Input resource.Quantity `json:"input"`
	// Output tokens.
	Output resource.Quantity `json:"output"`
}

// Model is one model an agent may use.
type Model struct {
	// Name as the provider knows it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`

	// PriceEURPerMTokens is used to turn token usage into cost for budgets.
	// Without it the model counts as free.
	// +optional
	PriceEURPerMTokens *TokenPrice `json:"priceEURPerMTokens,omitempty"`
}

// ModelProviderSpec describes where models are served and what they cost.
// +kubebuilder:validation:XValidation:rule="self.type != 'openai-compatible' || has(self.url)",message="url is required for openai-compatible providers"
type ModelProviderSpec struct {
	Type ModelProviderType `json:"type"`

	// URL is the base URL of the provider's API. Optional for hosted providers
	// with a well-known endpoint.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	// +optional
	URL string `json:"url,omitempty"`

	// Auth is the credential the LLM gateway adds to each call. Omit it for
	// providers that need none (a local model).
	// +optional
	Auth *ModelProviderAuth `json:"auth,omitempty"`

	// Models available through this provider.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=name
	Models []Model `json:"models"`
}

// ModelProviderStatus is the observed state of a ModelProvider.
type ModelProviderStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ModelProvider is a source of LLMs that agents reach through the LLM gateway.
type ModelProvider struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelProviderSpec   `json:"spec"`
	Status ModelProviderStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ModelProviderList is a list of ModelProviders.
type ModelProviderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelProvider `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ModelProvider{}, &ModelProviderList{})
}
