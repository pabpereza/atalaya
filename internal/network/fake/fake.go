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

// Package fake is an in-memory NetworkProvider for tests. It needs no
// cluster and records the agents it was asked about.
package fake

import (
	"context"
	"sync"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

// Provider is a NetworkProvider that keeps everything in memory.
type Provider struct {
	// Err, when set, is returned by SandboxNetwork: the network is not ready.
	Err error

	mu      sync.Mutex
	ensured map[string]int
}

var _ network.NetworkProvider = (*Provider)(nil)

// ProxyURL is where the fake network sends the agents.
const ProxyURL = "http://192.0.2.10:3128"

func (p *Provider) Name() string { return "fake" }

func (p *Provider) SandboxNetwork(context.Context, *atalayav1.Agent) (network.SandboxNetwork, error) {
	if p.Err != nil {
		return network.SandboxNetwork{}, p.Err
	}
	proxy := []networkingv1.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: "fake-platform"}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{atalayav1.LabelComponent: atalayav1.ComponentEgressProxy}},
	}}
	n := network.SandboxNetwork{
		Egress: []networkingv1.NetworkPolicyEgressRule{{
			To:    proxy,
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(3128))}},
		}},
	}
	for _, name := range network.ProxyEnvVars {
		n.Env = append(n.Env, corev1.EnvVar{Name: name, Value: ProxyURL})
	}
	for _, name := range network.NoProxyEnvVars {
		n.Env = append(n.Env, corev1.EnvVar{Name: name, Value: "localhost,127.0.0.1"})
	}
	return n, nil
}

func (p *Provider) EnsureAgent(_ context.Context, agent *atalayav1.Agent) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ensured == nil {
		p.ensured = map[string]int{}
	}
	p.ensured[agent.Namespace+"/"+agent.Name]++
	return nil
}

// Ensured tells how many times EnsureAgent ran for an agent.
func (p *Provider) Ensured(namespace, name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ensured[namespace+"/"+name]
}

func (p *Provider) AgentObjects() []client.Object { return nil }
