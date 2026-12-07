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

package cilium

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/egress"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/network/conformance"
)

func newProvider(t *testing.T, objs ...client.Object) *Provider {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	// Every AgentPolicy of a test is bound by a PolicyBinding of the same name,
	// to the agents its testSelector names (everyone without one).
	for _, o := range objs {
		if ap, ok := o.(*atalayav1.AgentPolicy); ok {
			objs = append(objs, bindingFor(ap))
		}
	}
	objs = append(objs, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "atalaya-system", Name: "atalaya-gateway"},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.43.9.9"},
	})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	cfg := DefaultConfig("atalaya-system")
	cfg.Gateway = "atalaya-gateway"
	return &Provider{Client: c, Reader: c, Scheme: scheme, Config: cfg}
}

// testSelector carries, on a test AgentPolicy, the labels its binding selects.
var testSelector = map[*atalayav1.AgentPolicy]map[string]string{}

func egressPolicy(namespace, name string, selector map[string]string, rules ...atalayav1.EgressRule) *atalayav1.AgentPolicy {
	p := &atalayav1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       atalayav1.AgentPolicySpec{Egress: &atalayav1.PolicyEgress{Allow: rules}},
	}
	testSelector[p] = selector
	return p
}

func bindingFor(p *atalayav1.AgentPolicy) *atalayav1.PolicyBinding {
	return &atalayav1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: p.Name},
		Spec: atalayav1.PolicyBindingSpec{
			Policies:      []atalayav1.PolicyRef{{Name: p.Name}},
			AgentSelector: &metav1.LabelSelector{MatchLabels: testSelector[p]},
		},
	}
}

func rule(ports []atalayav1.Port, hosts ...atalayav1.HostPattern) atalayav1.EgressRule {
	return atalayav1.EgressRule{Hosts: hosts, Ports: ports}
}

func ceilingPolicy(name string, spec atalayav1.ClusterEgressPolicySpec) *atalayav1.ClusterEgressPolicy {
	return &atalayav1.ClusterEgressPolicy{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
}

func getPolicy(t *testing.T, p *Provider, namespace, agent string) (*unstructured.Unstructured, bool) {
	t.Helper()
	o := newObject(policyGVK, namespace, PolicyName(agent))
	err := p.Client.Get(context.Background(), client.ObjectKeyFromObject(o), o)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return o, true
}

// asJSON makes a rendered spec easy to assert on.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) network.NetworkProvider {
		// With a policy in place, so that EnsureAgent writes both kinds.
		return newProvider(t, egressPolicy("team-a", "web", nil, rule(nil, "example.com")))
	})
}

// The same checks with the package mirror installed: with this provider too
// it is opened by the template's NetworkPolicy, and there is no NO_PROXY to
// add it to.
func TestConformanceWithPackageMirror(t *testing.T) {
	mirror := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "atalaya-system", Name: network.PackageMirrorService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.43.8.8"},
	}
	conformance.Run(t, func(t *testing.T) network.NetworkProvider {
		return newProvider(t, mirror.DeepCopy(), egressPolicy("team-a", "web", nil, rule(nil, "example.com")))
	})

	p := newProvider(t, mirror.DeepCopy())
	n, err := p.SandboxNetwork(context.Background(), conformance.Agent("team-a", "agent-a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Egress) != 2 || n.Egress[1].To[0].PodSelector.MatchLabels[atalayav1.LabelComponent] != atalayav1.ComponentPackageMirror ||
		n.Egress[1].Ports[0].Port.IntValue() != 8080 {
		t.Errorf("egress rules = %s, want the gateways and the package mirror on 8080", asJSON(t, n.Egress))
	}
	env := map[string]string{}
	for _, e := range n.Env {
		env[e.Name] = e.Value
	}
	if env["NPM_CONFIG_REGISTRY"] != "http://10.43.8.8:8080/npm/" || env["PIP_INDEX_URL"] != "http://10.43.8.8:8080/pypi/simple/" {
		t.Errorf("registry variables: npm %q, pip %q", env["NPM_CONFIG_REGISTRY"], env["PIP_INDEX_URL"])
	}
	for _, name := range append(append([]string(nil), network.ProxyEnvVars...), network.NoProxyEnvVars...) {
		if _, set := env[name]; set {
			t.Errorf("%s is set: this provider has no egress proxy", name)
		}
	}
	// The agent's CiliumNetworkPolicy does not change with the mirror.
	if err := p.EnsureAgent(context.Background(), conformance.Agent("team-a", "agent-a")); err != nil {
		t.Fatal(err)
	}
	if _, found := getPolicy(t, p, "team-a", "agent-a"); found {
		t.Error("an agent without egress rules got a CiliumNetworkPolicy because of the mirror")
	}
}

// The portable NetworkPolicy opens the gateways and nothing else: no egress
// proxy and, unlike what the CiliumNetworkPolicy adds, no DNS.
func TestSandboxNetworkOpensOnlyTheGateways(t *testing.T) {
	n, err := newProvider(t).SandboxNetwork(context.Background(), conformance.Agent("team-a", "agent-a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Egress) != 1 || len(n.Egress[0].To) != 1 {
		t.Fatalf("egress = %+v, want one rule towards the gateways", n.Egress)
	}
	peer := n.Egress[0].To[0]
	if peer.NamespaceSelector.MatchLabels[corev1.LabelMetadataName] != "atalaya-system" || peer.PodSelector.MatchLabels[atalayav1.LabelComponent] != atalayav1.ComponentGateway {
		t.Errorf("egress peer = %+v", peer)
	}
	if len(n.Env) != 1 || n.Env[0].Name != network.GatewayURLEnvVar || n.Env[0].Value != "http://10.43.9.9:8080" {
		t.Errorf("env = %+v, want only the gateway address", n.Env)
	}
	if n.DNSConfig == nil || len(n.DNSConfig.Options) != 1 || n.DNSConfig.Options[0].Name != "ndots" || *n.DNSConfig.Options[0].Value != "1" {
		t.Errorf("DNSConfig = %+v, want ndots:1", n.DNSConfig)
	}
}

// Without the gateway's address the agent gets no sandboxes: fail closed.
func TestFailsClosedWithoutGateway(t *testing.T) {
	p := newProvider(t)
	p.Config.Gateway = "missing"
	if _, err := p.SandboxNetwork(context.Background(), conformance.Agent("team-a", "agent-a")); err == nil {
		t.Fatal("rendered a network although the gateway has no Service")
	}
}

func TestAgentPolicyTranslation(t *testing.T) {
	agent := conformance.Agent("team-a", "agent-a")
	p := newProvider(t,
		egressPolicy("team-a", "web", map[string]string{"role": "test"},
			rule([]atalayav1.Port{443, 80}, "example.com"),
			rule(nil, "*.wikipedia.org", "docs.nginx.com"),
		),
		egressPolicy("team-a", "more", nil, rule([]atalayav1.Port{80}, "docs.nginx.com")),
		egressPolicy("team-a", "others", map[string]string{"role": "other"}, rule(nil, "not-for-this-agent.example")),
		egressPolicy("team-b", "elsewhere", nil, rule(nil, "other-namespace.example")),
	)
	if err := p.EnsureAgent(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	policy, ok := getPolicy(t, p, "team-a", "agent-a")
	if !ok {
		t.Fatal("no CiliumNetworkPolicy for the agent")
	}
	if got := policy.GetLabels(); got[atalayav1.LabelAgent] != "agent-a" || got[LabelProvider] != Name {
		t.Errorf("labels = %v", got)
	}
	owners := policy.GetOwnerReferences()
	if len(owners) != 1 || owners[0].Kind != "Agent" || owners[0].Name != "agent-a" || owners[0].Controller == nil || !*owners[0].Controller {
		t.Errorf("owner references = %+v: deleting the agent would leave its policy behind", owners)
	}

	spec := policy.Object["spec"].(map[string]any)
	if got := asJSON(t, spec["endpointSelector"]); got != `{"matchLabels":{"atalaya.dev/agent":"agent-a"}}` {
		t.Errorf("endpointSelector = %s", got)
	}
	rules := spec["egress"].([]any)
	want := []string{
		// DNS: only the allowed names, only towards the cluster DNS.
		`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],` +
			`"toPorts":[{"ports":[{"port":"53","protocol":"UDP"},{"port":"53","protocol":"TCP"}],` +
			`"rules":{"dns":[{"matchPattern":"**.wikipedia.org"},{"matchName":"docs.nginx.com"},{"matchName":"example.com"}]}}]}`,
		// Hosts grouped by the ports they share; ports of several policies add up.
		`{"toFQDNs":[{"matchName":"docs.nginx.com"},{"matchName":"example.com"}],"toPorts":[{"ports":[{"port":"80","protocol":"TCP"},{"port":"443","protocol":"TCP"}]}]}`,
		`{"toFQDNs":[{"matchPattern":"**.wikipedia.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`,
	}
	if len(rules) != len(want) {
		t.Fatalf("egress = %s", asJSON(t, rules))
	}
	for i := range want {
		if got := asJSON(t, rules[i]); got != want[i] {
			t.Errorf("egress rule %d:\n got %s\nwant %s", i, got, want[i])
		}
	}
	if all := asJSON(t, spec); strings.Contains(all, "not-for-this-agent") || strings.Contains(all, "other-namespace") {
		t.Errorf("the policy carries hosts of policies that do not select the agent: %s", all)
	}
	for _, key := range []string{"ingress", "egressDeny", "ingressDeny"} {
		if _, has := spec[key]; has {
			t.Errorf("unexpected %s in the agent's policy", key)
		}
	}
}

// An agent no AgentPolicy is bound to has no CiliumNetworkPolicy: only the
// template's NetworkPolicy applies, which has no DNS and no way out. And the
// policy goes away when the last rule does.
func TestAgentWithoutRulesHasNoPolicy(t *testing.T) {
	ctx := context.Background()
	agent := conformance.Agent("team-a", "agent-a")
	web := egressPolicy("team-a", "web", nil, rule(nil, "example.com"))
	p := newProvider(t, web, egressPolicy("team-a", "others", map[string]string{"role": "other"}, rule(nil, "example.org")))

	unselected := conformance.Agent("team-c", "agent-c")
	if err := p.EnsureAgent(ctx, unselected); err != nil {
		t.Fatal(err)
	}
	if _, ok := getPolicy(t, p, "team-c", "agent-c"); ok {
		t.Fatal("an agent without egress rules got a CiliumNetworkPolicy")
	}

	if err := p.EnsureAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if _, ok := getPolicy(t, p, "team-a", "agent-a"); !ok {
		t.Fatal("no policy for the selected agent")
	}
	if err := p.Client.Delete(ctx, web); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if _, ok := getPolicy(t, p, "team-a", "agent-a"); ok {
		t.Fatal("the policy outlived the last AgentPolicy bound to the agent")
	}
}

func TestCeilingIsAppliedToAgentPolicies(t *testing.T) {
	agent := conformance.Agent("team-a", "agent-a")
	web := egressPolicy("team-a", "web", nil,
		rule([]atalayav1.Port{443, 8443, 22}, "example.com"),
		rule(nil, "example.org", "www.internal.example.com", "*.internal.example.com", "*.example.net", "*.sub.blocked.example", "fine.example"),
		rule([]atalayav1.Port{22}, "only-closed-ports.example"),
	)
	rules := egress.AgentRules([]atalayav1.AgentPolicy{*web}, []atalayav1.PolicyBinding{*bindingFor(web)}, atalayav1.EffectiveAgentLabels(agent))
	ceiling := egress.BuildCeiling([]atalayav1.ClusterEgressPolicy{*ceilingPolicy("ceiling", atalayav1.ClusterEgressPolicySpec{
		Deny: atalayav1.EgressDeny{Hosts: []atalayav1.HostPattern{"example.org", "*.internal.example.com", "secret.example.net", "*.blocked.example"}},
	})})
	spec, skipped := agentPolicySpec(agent, rules, ceiling, DefaultConfig("atalaya-system"))
	got := asJSON(t, spec["egress"])
	for _, name := range []string{"example.org", "internal.example.com", "example.net", "blocked.example", "only-closed-ports"} {
		if strings.Contains(got, name) {
			t.Errorf("%s is denied by the ceiling (or has no open port) but is in the policy: %s", name, got)
		}
	}
	for _, port := range []string{`"8443"`, `"22"`} {
		if strings.Contains(got, port) {
			t.Errorf("port %s is above the ceiling but is in the policy: %s", port, got)
		}
	}
	wantRules := `{"toFQDNs":[{"matchName":"example.com"},{"matchName":"fine.example"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`
	if !strings.Contains(got, wantRules) {
		t.Errorf("egress = %s\nwant it to contain %s", got, wantRules)
	}
	// Every omission is explained.
	if len(skipped) != 8 {
		t.Errorf("skipped = %d entries, want 8:\n%s", len(skipped), strings.Join(skipped, "\n"))
	}
	var partial bool
	for _, s := range skipped {
		if strings.HasPrefix(s, "*.example.net") && strings.Contains(s, "left out entirely") {
			partial = true
		}
	}
	if !partial {
		t.Errorf("an allowed wildcard that the ceiling denies in part must be reported as left out:\n%s", strings.Join(skipped, "\n"))
	}
}

func TestDeniedBy(t *testing.T) {
	for _, c := range []struct {
		allow, deny       string
		covered, overlaps bool
	}{
		{"a.example.com", "a.example.com", true, false},
		{"a.example.com", "b.example.com", false, false},
		{"a.example.com", "*.example.com", true, false},
		{"example.com", "*.example.com", false, false},
		{"*.example.com", "*.example.com", true, false},
		{"*.sub.example.com", "*.example.com", true, false},
		{"*.example.com", "*.sub.example.com", false, true},
		{"*.example.com", "a.example.com", false, true},
		{"*.example.com", "example.com", false, false},
		{"*.example.com", "*.example.org", false, false},
	} {
		covered, overlaps := deniedBy(c.allow, c.deny)
		if covered != c.covered || overlaps != c.overlaps {
			t.Errorf("deniedBy(%q, %q) = %v, %v; want %v, %v", c.allow, c.deny, covered, overlaps, c.covered, c.overlaps)
		}
	}
}

func TestCeilingPolicy(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t,
		ceilingPolicy("a", atalayav1.ClusterEgressPolicySpec{
			Deny:         atalayav1.EgressDeny{CIDRs: []atalayav1.CIDR{"203.0.113.0/24"}},
			AllowedPorts: []atalayav1.Port{443, 80, 8443},
		}),
		ceilingPolicy("b", atalayav1.ClusterEgressPolicySpec{AllowedPorts: []atalayav1.Port{443, 80}}),
	)
	if err := p.EnsureAgent(ctx, conformance.Agent("team-a", "agent-a")); err != nil {
		t.Fatal(err)
	}
	ceiling := newObject(clusterPolicyGVK, "", CeilingName)
	if err := p.Client.Get(ctx, client.ObjectKeyFromObject(ceiling), ceiling); err != nil {
		t.Fatalf("the ceiling exists even for an agent without rules: %v", err)
	}
	spec := ceiling.Object["spec"].(map[string]any)
	if got := asJSON(t, spec["endpointSelector"]); got != `{"matchExpressions":[{"key":"atalaya.dev/agent","operator":"Exists"}]}` {
		t.Errorf("endpointSelector = %s: the ceiling must cover every sandbox", got)
	}
	if _, has := spec["egress"]; has {
		t.Error("the ceiling allows something: it must only deny")
	}
	if got := asJSON(t, spec["enableDefaultDeny"]); got != `{"egress":false,"ingress":false}` {
		t.Errorf("enableDefaultDeny = %s", got)
	}
	deny := asJSON(t, spec["egressDeny"])
	for _, cidr := range []string{"203.0.113.0/24", "169.254.0.0/16", "10.0.0.0/8", "127.0.0.0/8", "192.168.0.0/16", "fc00::/7"} {
		if !strings.Contains(deny, `"`+cidr+`"`) {
			t.Errorf("%s is not denied: %s", cidr, deny)
		}
	}
	// A port must be listed by every policy that lists ports: 8443 is closed.
	wantPorts := `{"toEntities":["world"],"toPorts":[{"ports":[` +
		`{"endPort":79,"port":"1","protocol":"ANY"},{"endPort":442,"port":"81","protocol":"ANY"},{"endPort":65535,"port":"444","protocol":"ANY"}]}]}`
	if !strings.Contains(deny, wantPorts) {
		t.Errorf("egressDeny = %s\nwant it to contain %s", deny, wantPorts)
	}
}

// Adjacent open ports leave no empty range, and a lone closed port is a
// range of one.
func TestCeilingPortRanges(t *testing.T) {
	ceiling := egress.BuildCeiling([]atalayav1.ClusterEgressPolicy{*ceilingPolicy("a", atalayav1.ClusterEgressPolicySpec{
		AllowedPorts: []atalayav1.Port{1, 2, 4, 65535},
	})})
	got := asJSON(t, ceilingSpec(ceiling)["egressDeny"].([]any)[1])
	want := `{"toEntities":["world"],"toPorts":[{"ports":[{"port":"3","protocol":"ANY"},{"endPort":65534,"port":"5","protocol":"ANY"}]}]}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A second reconcile writes nothing, and a policy edited by hand is put back.
func TestEnsureAgentWritesOnlyChanges(t *testing.T) {
	ctx := context.Background()
	agent := conformance.Agent("team-a", "agent-a")
	p := newProvider(t, egressPolicy("team-a", "web", nil, rule(nil, "example.com")))
	if err := p.EnsureAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	first, _ := getPolicy(t, p, "team-a", "agent-a")
	if err := p.EnsureAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	second, _ := getPolicy(t, p, "team-a", "agent-a")
	if first.GetResourceVersion() != second.GetResourceVersion() {
		t.Error("an unchanged policy was written again: the operator would reconcile for ever")
	}

	tampered := second.DeepCopy()
	tampered.Object["spec"].(map[string]any)["egress"] = []any{map[string]any{"toEntities": []any{"world"}}}
	if err := p.Client.Update(ctx, tampered); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureAgent(ctx, agent); err != nil {
		t.Fatal(err)
	}
	restored, _ := getPolicy(t, p, "team-a", "agent-a")
	if !reflect.DeepEqual(restored.Object["spec"], first.Object["spec"]) {
		t.Errorf("the policy was not brought back: %s", asJSON(t, restored.Object["spec"]))
	}
}

// Deny rules of the agent's policies win. A denial inside an
// allowed wildcard cannot be expressed, so the wildcard is left out: closed.
func TestAgentDenyRulesAreTranslated(t *testing.T) {
	agent := conformance.Agent("team-a", "agent-a")
	rules := egress.Rules{
		Allow: []egress.Rule{{Policy: "AgentPolicy/team-a/web", Hosts: []string{"*.github.com", "api.example.com", "docs.example.com"}, Ports: []int{443, 80}}},
		Deny: []egress.DenyRule{
			{Policy: "AgentPolicy/team-a/strict", Hosts: []string{"gist.github.com"}},
			{Policy: "AgentPolicy/team-a/strict", Hosts: []string{"docs.example.com"}},
			{Policy: "AgentPolicy/team-a/strict", Hosts: []string{"api.example.com"}, Ports: []int{80}},
		},
	}
	spec, skipped := agentPolicySpec(agent, rules, egress.BuildCeiling(nil), DefaultConfig("atalaya-system"))
	got := asJSON(t, spec["egress"])
	for _, name := range []string{"github.com", "docs.example.com"} {
		if strings.Contains(got, name) {
			t.Errorf("%s is denied (in whole or in part) but is in the policy: %s", name, got)
		}
	}
	want := `{"toFQDNs":[{"matchName":"api.example.com"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`
	if !strings.Contains(got, want) {
		t.Errorf("api.example.com must stay open on 443 only:\n%s", got)
	}
	if len(skipped) != 3 {
		t.Errorf("skipped: %v", skipped)
	}
}
