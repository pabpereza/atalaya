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

// EgressRule allows connections to some hosts on some ports.
type EgressRule struct {
	// Hosts by name; "*.example.com" covers every subdomain.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=set
	Hosts []HostPattern `json:"hosts"`

	// Ports allowed on those hosts.
	// +kubebuilder:default={443}
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +listType=set
	// +optional
	Ports []Port `json:"ports,omitempty"`
}

// EgressDeny is what no agent may reach.
type EgressDeny struct {
	// CIDRs no connection may end in, whatever name it was reached by. They
	// add to the ranges that are always denied: loopback, link-local
	// (including cloud metadata), private and cluster addresses.
	// +kubebuilder:validation:MaxItems=256
	// +listType=set
	// +optional
	CIDRs []CIDR `json:"cidrs,omitempty"`

	// Hosts no AgentPolicy can allow.
	// +kubebuilder:validation:MaxItems=256
	// +listType=set
	// +optional
	Hosts []HostPattern `json:"hosts,omitempty"`
}

// ClusterEgressPolicySpec is a ceiling over every AgentPolicy. When several
// exist, their denials add up and a port must be allowed by all of them.
type ClusterEgressPolicySpec struct {
	// +optional
	Deny EgressDeny `json:"deny,omitempty"`

	// AllowedPorts are the only ports an AgentPolicy can open. When no
	// ClusterEgressPolicy sets it, the ceiling is 80 and 443.
	// +kubebuilder:validation:MaxItems=64
	// +listType=set
	// +optional
	AllowedPorts []Port `json:"allowedPorts,omitempty"`
}

// ClusterEgressPolicyStatus is the observed state of a ClusterEgressPolicy.
type ClusterEgressPolicyStatus struct {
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
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.conditions[?(@.type=="Accepted")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ClusterEgressPolicy is the platform-wide ceiling on agent egress.
type ClusterEgressPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec   ClusterEgressPolicySpec   `json:"spec,omitempty"`
	Status ClusterEgressPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ClusterEgressPolicyList is a list of ClusterEgressPolicies.
type ClusterEgressPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterEgressPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ClusterEgressPolicy{}, &ClusterEgressPolicyList{})
}
