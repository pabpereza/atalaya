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

package agentsandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

// The pod's DNS settings are the network provider's: none by default, and
// exactly what the provider renders otherwise.
func TestTemplateTakesDNSConfigFromTheNetwork(t *testing.T) {
	agent := &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "agent-a"}, Spec: atalayav1.AgentSpec{Image: "example/agent:1"}}
	if got := TemplateSpec(agent, "", network.SandboxNetwork{}).PodTemplate.Spec.DNSConfig; got != nil {
		t.Errorf("DNSConfig = %+v without one in the network", got)
	}
	dns := &corev1.PodDNSConfig{Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr.To("1")}}}
	if got := TemplateSpec(agent, "", network.SandboxNetwork{DNSConfig: dns}).PodTemplate.Spec.DNSConfig; got != dns {
		t.Errorf("DNSConfig = %+v, want the network's", got)
	}
}
