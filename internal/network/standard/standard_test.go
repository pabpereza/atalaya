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

package standard

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/network/conformance"
	"github.com/pabpereza/atalaya/internal/pkgmirror"
)

func service(name, ip string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "atalaya-system", Name: name}, Spec: corev1.ServiceSpec{ClusterIP: ip}}
}

func provider(objs ...client.Object) *Provider {
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(objs...).Build()
	return &Provider{Reader: c, Config: DefaultConfig("atalaya-system")}
}

func TestConformance(t *testing.T) {
	conformance.Run(t, func(*testing.T) network.NetworkProvider {
		return provider(service("atalaya-egress-proxy", "10.43.7.7"))
	})
}

// The same checks with the package mirror installed.
func TestConformanceWithPackageMirror(t *testing.T) {
	conformance.Run(t, func(*testing.T) network.NetworkProvider {
		return provider(service("atalaya-egress-proxy", "10.43.7.7"), service(network.PackageMirrorService, "10.43.8.8"))
	})
}

// The mirror is optional: only while its Service exists do the sandboxes get
// its variables, its address in NO_PROXY and the rule that opens it.
func TestPackageMirror(t *testing.T) {
	ctx := context.Background()
	agent := conformance.Agent("team-a", "agent-a")
	render := func(p *Provider) (map[string]string, []string) {
		t.Helper()
		n, err := p.SandboxNetwork(ctx, agent)
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{}
		for _, e := range n.Env {
			env[e.Name] = e.Value
		}
		var components []string
		for _, rule := range n.Egress {
			components = append(components, rule.To[0].PodSelector.MatchLabels[atalayav1.LabelComponent]+":"+rule.Ports[0].Port.String())
		}
		return env, components
	}

	env, components := render(provider(service("atalaya-egress-proxy", "10.43.7.7")))
	if got := strings.Join(components, " "); got != "egress-proxy:3128 gateway:8080" {
		t.Errorf("without the mirror the rules are %q", got)
	}
	for _, name := range network.PackageMirrorEnvVars {
		if _, set := env[name]; set {
			t.Errorf("%s is set without a package mirror", name)
		}
	}

	env, components = render(provider(service("atalaya-egress-proxy", "10.43.7.7"), service(network.PackageMirrorService, "10.43.8.8")))
	if got := strings.Join(components, " "); got != "egress-proxy:3128 gateway:8080 package-mirror:8080" {
		t.Errorf("with the mirror the rules are %q", got)
	}
	if env["NPM_CONFIG_REGISTRY"] != "http://10.43.8.8:8080/npm/" || env["PIP_INDEX_URL"] != "http://10.43.8.8:8080/pypi/simple/" || env["PIP_TRUSTED_HOST"] != "10.43.8.8:8080" {
		t.Errorf("registry variables: npm %q, pip %q, trusted host %q", env["NPM_CONFIG_REGISTRY"], env["PIP_INDEX_URL"], env["PIP_TRUSTED_HOST"])
	}
	for _, name := range network.NoProxyEnvVars {
		if !strings.Contains(","+env[name]+",", ",10.43.8.8,") {
			t.Errorf("%s = %q lacks the mirror's address", name, env[name])
		}
	}

	// A mirror without an address is half a configuration: no sandboxes.
	if _, err := provider(service("atalaya-egress-proxy", "10.43.7.7"), service(network.PackageMirrorService, "None")).SandboxNetwork(ctx, agent); err == nil {
		t.Error("rendered a network with a headless package mirror Service")
	}
	// And a platform that never uses the mirror ignores the Service.
	off := provider(service("atalaya-egress-proxy", "10.43.7.7"), service(network.PackageMirrorService, "10.43.8.8"))
	off.Config.PackageMirrorService = ""
	if env, _ := render(off); env["NPM_CONFIG_REGISTRY"] != "" {
		t.Error("the mirror's variables are set although the provider is configured without it")
	}
}

// Without the proxy there is no network to render: the agent must not start.
func TestFailsClosedWithoutProxy(t *testing.T) {
	agent := conformance.Agent("team-a", "agent-a")
	if _, err := provider().SandboxNetwork(context.Background(), agent); err == nil {
		t.Fatal("rendered a network without an egress proxy Service")
	}
	if _, err := provider(service("atalaya-egress-proxy", "None")).SandboxNetwork(context.Background(), agent); err == nil {
		t.Fatal("rendered a network with a headless proxy Service")
	}
}

func TestOnlyPlatformComponentsAreReachable(t *testing.T) {
	p := provider(service("atalaya-egress-proxy", "10.43.7.7"), service("gateway", "10.43.9.9"))
	p.Config.GatewayServices = []string{"gateway", "not-installed"}
	n, err := p.SandboxNetwork(context.Background(), conformance.Agent("team-a", "agent-a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Egress) != 2 {
		t.Fatalf("want 2 egress rules (proxy and gateways), got %d", len(n.Egress))
	}
	wantComponent := []string{atalayav1.ComponentEgressProxy, atalayav1.ComponentGateway}
	for i, rule := range n.Egress {
		peer := rule.To[0]
		if got := peer.NamespaceSelector.MatchLabels[corev1.LabelMetadataName]; got != "atalaya-system" {
			t.Errorf("rule %d targets namespace %q", i, got)
		}
		if got := peer.PodSelector.MatchLabels[atalayav1.LabelComponent]; got != wantComponent[i] {
			t.Errorf("rule %d targets component %q, want %q", i, got, wantComponent[i])
		}
	}
	if got := n.Egress[0].Ports[0].Port.IntValue(); got != 3128 {
		t.Errorf("proxy port = %d", got)
	}
	for _, e := range n.Env {
		switch e.Name {
		case "HTTPS_PROXY", "http_proxy":
			if e.Value != "http://10.43.7.7:3128" {
				t.Errorf("%s = %q", e.Name, e.Value)
			}
		case "NO_PROXY":
			if !strings.Contains(e.Value, "10.43.9.9") || !strings.Contains(e.Value, "127.0.0.1") {
				t.Errorf("NO_PROXY = %q, want the gateway address and loopback", e.Value)
			}
		}
	}
}

// With a gateway configured the agent learns its address, calls it directly,
// and gets no sandboxes while the gateway has no address.
func TestGatewayAddress(t *testing.T) {
	agent := conformance.Agent("team-a", "agent-a")
	p := provider(service("atalaya-egress-proxy", "10.43.7.7"), service("atalaya-gateway", "10.43.9.9"))
	p.Config.Gateway = "atalaya-gateway"
	n, err := p.SandboxNetwork(context.Background(), agent)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range n.Env {
		env[e.Name] = e.Value
	}
	if got := env[network.GatewayURLEnvVar]; got != "http://10.43.9.9:8080" {
		t.Errorf("%s = %q", network.GatewayURLEnvVar, got)
	}
	for _, name := range network.NoProxyEnvVars {
		if !strings.Contains(env[name], "10.43.9.9") {
			t.Errorf("%s = %q: calls to the gateway would go through the egress proxy", name, env[name])
		}
	}

	missing := provider(service("atalaya-egress-proxy", "10.43.7.7"))
	missing.Config.Gateway = "atalaya-gateway"
	if _, err := missing.SandboxNetwork(context.Background(), agent); err == nil {
		t.Fatal("rendered a network although the gateway has no Service")
	}
}

// The list the conformance suite checks is the list the mirror's package writes.
func TestPackageMirrorVariablesAreTheMirrorsOwn(t *testing.T) {
	var names []string
	for _, e := range pkgmirror.SandboxEnv("http://10.43.8.8:8080") {
		names = append(names, e.Name)
	}
	if strings.Join(names, " ") != strings.Join(network.PackageMirrorEnvVars, " ") {
		t.Errorf("pkgmirror.SandboxEnv sets %v and network.PackageMirrorEnvVars lists %v", names, network.PackageMirrorEnvVars)
	}
}
