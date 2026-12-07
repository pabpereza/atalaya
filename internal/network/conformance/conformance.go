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

// Package conformance holds the checks every NetworkProvider must pass.
// Each implementation runs them from its own tests.
package conformance

import (
	"context"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

// Agent builds an agent for the checks.
func Agent(namespace, name string) *atalayav1.Agent {
	return &atalayav1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + name), Labels: map[string]string{"role": "test"}},
		Spec:       atalayav1.AgentSpec{Image: "example/agent:1"},
	}
}

// Run checks a provider. newProvider must return a provider that is ready to
// render networks (for the standard one, with the egress proxy in place).
// A provider that writes objects of its own (EnsureAgent) checks them in its
// own tests: the suite only knows the portable part.
func Run(t *testing.T, newProvider func(t *testing.T) network.NetworkProvider) {
	ctx := context.Background()
	agent := Agent("team-a", "agent-a")

	t.Run("has a name", func(t *testing.T) {
		if newProvider(t).Name() == "" {
			t.Fatal("empty provider name")
		}
	})

	t.Run("rendering is deterministic and per agent", func(t *testing.T) {
		p := newProvider(t)
		first, err := p.SandboxNetwork(ctx, agent)
		if err != nil {
			t.Fatal(err)
		}
		second, err := p.SandboxNetwork(ctx, agent)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatal("two renderings of the same agent differ: the operator would update the sandboxes for ever")
		}
		if _, err := p.SandboxNetwork(ctx, Agent("team-b", "agent-b")); err != nil {
			t.Fatalf("second agent: %v", err)
		}
	})

	t.Run("egress is closed except towards selected pods", func(t *testing.T) {
		n := render(t, newProvider(t), agent)
		for i, rule := range n.Egress {
			if len(rule.To) == 0 {
				t.Errorf("egress rule %d has no peers: it allows every destination", i)
			}
			if len(rule.Ports) == 0 {
				t.Errorf("egress rule %d has no ports: it allows every port", i)
			}
			for _, peer := range rule.To {
				checkPeer(t, "egress", i, peer)
			}
			for _, port := range rule.Ports {
				if port.Port != nil && port.Port.IntValue() == 53 {
					t.Errorf("egress rule %d opens port 53: the sandbox must not reach any DNS directly", i)
				}
				if port.Protocol != nil && *port.Protocol != corev1.ProtocolTCP {
					t.Errorf("egress rule %d allows %s: only TCP towards the platform is expected", i, *port.Protocol)
				}
			}
		}
	})

	t.Run("ingress is closed except from selected pods", func(t *testing.T) {
		n := render(t, newProvider(t), agent)
		for i, rule := range n.Ingress {
			if len(rule.From) == 0 {
				t.Errorf("ingress rule %d has no peers: it allows every source", i)
			}
			for _, peer := range rule.From {
				checkPeer(t, "ingress", i, peer)
			}
		}
	})

	// A provider either sends the agent through the egress proxy (every proxy
	// variable set, in both cases, to one address) or filters in the cluster
	// network and sets none of them. Half of them would leave some clients
	// going out one way and some the other.
	t.Run("proxy variables are all set or all absent, and are addresses", func(t *testing.T) {
		n := render(t, newProvider(t), agent)
		env := map[string]string{}
		for _, e := range n.Env {
			if e.ValueFrom != nil {
				t.Errorf("%s comes from a reference: the network must not pull values (or secrets) into the sandbox", e.Name)
			}
			if _, dup := env[e.Name]; dup {
				t.Errorf("%s is set twice", e.Name)
			}
			env[e.Name] = e.Value
		}
		set := 0
		for _, name := range append(append([]string(nil), network.ProxyEnvVars...), network.NoProxyEnvVars...) {
			if env[name] != "" {
				set++
			}
		}
		if set == 0 {
			// No proxy: nothing in the portable rules may lead to one.
			for i, rule := range n.Egress {
				for _, peer := range rule.To {
					if peer.PodSelector != nil && peer.PodSelector.MatchLabels[atalayav1.LabelComponent] == atalayav1.ComponentEgressProxy {
						t.Errorf("egress rule %d opens the egress proxy, but no proxy variable is set", i)
					}
				}
			}
		} else {
			proxy := env[network.ProxyEnvVars[0]]
			for _, name := range network.ProxyEnvVars {
				if env[name] == "" || env[name] != proxy {
					t.Errorf("%s = %q, want the proxy URL %q", name, env[name], proxy)
				}
			}
			u, err := url.Parse(proxy)
			if err != nil || u.Scheme != "http" || u.Port() == "" {
				t.Fatalf("proxy URL %q is not http://host:port", proxy)
			}
			if _, err := netip.ParseAddr(u.Hostname()); err != nil {
				t.Errorf("proxy host %q is a name: the sandbox has no DNS to resolve it", u.Hostname())
			}
			if u.User != nil {
				t.Error("the proxy URL carries credentials")
			}
			noProxy := env[network.NoProxyEnvVars[0]]
			for _, name := range network.NoProxyEnvVars {
				if env[name] == "" || env[name] != noProxy {
					t.Errorf("%s = %q, want %q", name, env[name], noProxy)
				}
			}
		}
		// The platform is always reached by address, whatever the provider
		// does about names: its gateways must not depend on any DNS.
		if gw := env[network.GatewayURLEnvVar]; gw != "" {
			u, err := url.Parse(gw)
			if err != nil || u.User != nil {
				t.Fatalf("gateway URL %q is not a plain URL", gw)
			}
			if _, err := netip.ParseAddr(u.Hostname()); err != nil {
				t.Errorf("gateway host %q is a name", u.Hostname())
			}
		}
	})

	// The package mirror is optional (docs/package-mirror.md). A provider that
	// points the sandboxes at it sets every variable of the package managers,
	// to one address, opens exactly that component, and keeps it out of the
	// egress proxy; a provider that does not sets none and opens nothing. Run
	// the suite with and without the mirror installed.
	t.Run("the package mirror's variables are all set or all absent, and its rule goes with them", func(t *testing.T) {
		n := render(t, newProvider(t), agent)
		env := map[string]string{}
		for _, e := range n.Env {
			env[e.Name] = e.Value
		}
		set := 0
		for _, name := range network.PackageMirrorEnvVars {
			if env[name] != "" {
				set++
			}
		}
		opened := false
		for _, rule := range n.Egress {
			for _, peer := range rule.To {
				if peer.PodSelector != nil && peer.PodSelector.MatchLabels[atalayav1.LabelComponent] == atalayav1.ComponentPackageMirror {
					opened = true
				}
			}
		}
		if set == 0 {
			if opened {
				t.Error("an egress rule opens the package mirror, but no registry variable is set")
			}
			return
		}
		if set != len(network.PackageMirrorEnvVars) {
			t.Errorf("%d of the %d package mirror variables are set: some package managers would look for the public registries", set, len(network.PackageMirrorEnvVars))
		}
		if !opened {
			t.Error("the registry variables point at the package mirror, but no egress rule opens it")
		}
		var host string
		for _, name := range []string{"NPM_CONFIG_REGISTRY", "npm_config_registry", "BUN_CONFIG_REGISTRY", "YARN_NPM_REGISTRY_SERVER", "PIP_INDEX_URL", "UV_DEFAULT_INDEX", "UV_INDEX_URL"} {
			u, err := url.Parse(env[name])
			if err != nil || u.Scheme != "http" || u.Port() == "" || u.User != nil {
				t.Errorf("%s = %q is not a plain http://host:port URL", name, env[name])
				continue
			}
			if _, err := netip.ParseAddr(u.Hostname()); err != nil {
				t.Errorf("%s names the host %q: the sandbox reaches the platform by address", name, u.Hostname())
			}
			if host == "" {
				host = u.Hostname()
			} else if u.Hostname() != host {
				t.Errorf("%s points at %q and another variable at %q", name, u.Hostname(), host)
			}
		}
		// With an egress proxy, the mirror is called directly, not through it.
		if env[network.ProxyEnvVars[0]] != "" {
			for _, name := range network.NoProxyEnvVars {
				found := false
				for _, entry := range strings.Split(env[name], ",") {
					found = found || entry == host
				}
				if !found {
					t.Errorf("%s = %q lacks the mirror's address %q: installs would go through the egress proxy, which refuses them", name, env[name], host)
				}
			}
		}
	})

	// Name servers, when the provider sets them, are addresses too, and the
	// search list is not widened: a sandbox learns no names from its pod spec.
	t.Run("DNS settings name no servers and no search domains", func(t *testing.T) {
		n := render(t, newProvider(t), agent)
		if n.DNSConfig == nil {
			return
		}
		if len(n.DNSConfig.Nameservers) != 0 || len(n.DNSConfig.Searches) != 0 {
			t.Errorf("DNSConfig = %+v: name servers and search domains are the cluster's business", n.DNSConfig)
		}
	})

	t.Run("EnsureAgent is idempotent", func(t *testing.T) {
		p := newProvider(t)
		for i := 0; i < 3; i++ {
			if err := p.EnsureAgent(ctx, agent); err != nil {
				t.Fatalf("call %d: %v", i+1, err)
			}
		}
	})
}

func render(t *testing.T, p network.NetworkProvider, agent *atalayav1.Agent) network.SandboxNetwork {
	t.Helper()
	n, err := p.SandboxNetwork(context.Background(), agent)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A peer must name pods of one namespace: no IP blocks, no whole namespaces
// and no "every namespace".
func checkPeer(t *testing.T, direction string, rule int, peer networkingv1.NetworkPolicyPeer) {
	t.Helper()
	if peer.IPBlock != nil {
		t.Errorf("%s rule %d uses an IP block (%s)", direction, rule, peer.IPBlock.CIDR)
	}
	if empty(peer.NamespaceSelector) {
		t.Errorf("%s rule %d does not pin the namespace", direction, rule)
	}
	if empty(peer.PodSelector) {
		t.Errorf("%s rule %d does not select pods: it opens a whole namespace", direction, rule)
	}
}

func empty(s *metav1.LabelSelector) bool {
	return s == nil || (len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0)
}
