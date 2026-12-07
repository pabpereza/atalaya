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
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// AgentPolicyID identifies an AgentPolicy in audit events and decisions.
func AgentPolicyID(namespace, name string) string { return "AgentPolicy/" + namespace + "/" + name }

// Selects tells whether the binding applies to an agent, given its effective
// labels (EffectiveAgentLabels, which carry its name under LabelAgentName).
// A selector that cannot be parsed selects nobody: a mistake only closes.
func (b *PolicyBinding) Selects(agentLabels map[string]string) bool {
	if b.DeletionTimestamp != nil {
		return false
	}
	name := agentLabels[LabelAgentName]
	for _, a := range b.Spec.Agents {
		if a == name && name != "" {
			return true
		}
	}
	if b.Spec.AgentSelector == nil {
		return false
	}
	s, err := metav1.LabelSelectorAsSelector(b.Spec.AgentSelector)
	if err != nil {
		return false
	}
	return s.Matches(labels.Set(agentLabels))
}

// BoundPolicies returns the names of the AgentPolicies the bindings apply to
// an agent, sorted and without repeats. bindings must be those of the agent's
// namespace. The policies themselves may not exist.
func BoundPolicies(bindings []PolicyBinding, agentLabels map[string]string) []string {
	seen := map[string]bool{}
	for i := range bindings {
		if !bindings[i].Selects(agentLabels) {
			continue
		}
		for _, ref := range bindings[i].Spec.Policies {
			seen[ref.Name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// PoliciesOf returns the AgentPolicies the bindings apply to an agent,
// sorted by name. policies and bindings must be those of its namespace.
func PoliciesOf(policies []AgentPolicy, bindings []PolicyBinding, agentLabels map[string]string) []AgentPolicy {
	bound := map[string]bool{}
	for _, n := range BoundPolicies(bindings, agentLabels) {
		bound[n] = true
	}
	var out []AgentPolicy
	for i := range policies {
		if bound[policies[i].Name] && policies[i].DeletionTimestamp == nil {
			out = append(out, policies[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
