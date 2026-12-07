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

// LabelAgentName is a synthetic label every Agent is treated as carrying,
// with its own metadata.name as the value, wherever a policy selects agents
// by their labels (ConnectorGrant, PolicyBinding, Budget). It lets a policy
// name one agent ({agents.tfg.dev/agent: sre-agent}) without anybody having
// to label it. The value is computed from the object: whatever a user wrote
// on that key is overridden, so labelling agent b with
// agents.tfg.dev/agent=a does not make b pass for a.
const LabelAgentName = "agents.tfg.dev/agent"

// EffectiveAgentLabels are the labels policies select an agent by: those of
// the object plus LabelAgentName set to its name. The result is a new map;
// the object is not modified. Every component that matches an agent against
// a selector must use it.
func EffectiveAgentLabels(a *Agent) map[string]string {
	if a == nil {
		return nil
	}
	out := make(map[string]string, len(a.Labels)+1)
	for k, v := range a.Labels {
		out[k] = v
	}
	out[LabelAgentName] = a.Name
	return out
}
