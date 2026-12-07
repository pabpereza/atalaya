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

package egress

import (
	"net/netip"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func egressPolicy(name string, rules ...atalayav1.EgressRule) atalayav1.AgentPolicy {
	return atalayav1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name},
		Spec:       atalayav1.AgentPolicySpec{Egress: &atalayav1.PolicyEgress{Allow: rules}},
	}
}

func binding(name string, selector *metav1.LabelSelector, agents []string, policies ...string) atalayav1.PolicyBinding {
	b := atalayav1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name},
		Spec:       atalayav1.PolicyBindingSpec{AgentSelector: selector, Agents: agents},
	}
	for _, p := range policies {
		b.Spec.Policies = append(b.Spec.Policies, atalayav1.PolicyRef{Name: p})
	}
	return b
}

// everyone binds the policies to every agent of the namespace.
func everyone(policies ...atalayav1.AgentPolicy) Rules {
	names := make([]string, 0, len(policies))
	for _, p := range policies {
		names = append(names, p.Name)
	}
	return AgentRules(policies, []atalayav1.PolicyBinding{binding("all", &metav1.LabelSelector{}, nil, names...)}, map[string]string{atalayav1.LabelAgentName: "sre-agent"})
}

func rule(ports []atalayav1.Port, hosts ...atalayav1.HostPattern) atalayav1.EgressRule {
	return atalayav1.EgressRule{Hosts: hosts, Ports: ports}
}

func ceilingPolicy(name string, spec atalayav1.ClusterEgressPolicySpec) atalayav1.ClusterEgressPolicy {
	return atalayav1.ClusterEgressPolicy{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
}

func addrs(ips ...string) []netip.Addr {
	var out []netip.Addr
	for _, ip := range ips {
		out = append(out, netip.MustParseAddr(ip))
	}
	return out
}

func TestNormalizeHostRefusesAnythingButNames(t *testing.T) {
	for host, want := range map[string]string{
		"example.com":      "",
		"Example.COM.":     "",
		"xn--bcher-kva.de": "",
		"1.1.1.1":          ReasonIPLiteral,
		"10.96.0.1":        ReasonIPLiteral,
		"::1":              ReasonIPLiteral,
		"[2001:db8::1]":    ReasonIPLiteral,
		"::ffff:10.0.0.1":  ReasonIPLiteral,
		"fe80::1%eth0":     ReasonIPLiteral,
		"2130706433":       ReasonInvalidHost, // 127.0.0.1 as a decimal
		"0x7f.0.0.1":       ReasonInvalidHost,
		"0177.0.0.1":       ReasonInvalidHost,
		"127.1":            ReasonInvalidHost,
		"localhost":        ReasonInvalidHost,
		"kubernetes":       ReasonInvalidHost,
		"":                 ReasonInvalidHost,
		"exa mple.com":     ReasonInvalidHost,
		"example.com:443":  ReasonInvalidHost,
		"example.com/path": ReasonInvalidHost,
		"user@example.com": ReasonInvalidHost,
		"*.example.com":    ReasonInvalidHost,
		"-bad.example.com": ReasonInvalidHost,
		"exämple.com":      ReasonInvalidHost,
		"example.com\x00":  ReasonInvalidHost,
	} {
		got, d := NormalizeHost(host)
		if want == "" {
			if !d.Allowed || got == "" {
				t.Errorf("%q refused: %s", host, d.Message)
			}
			continue
		}
		if d.Allowed || d.Reason != want {
			t.Errorf("%q: allowed=%v reason=%q, want %q", host, d.Allowed, d.Reason, want)
		}
	}
	if got, _ := NormalizeHost("Example.COM."); got != "example.com" {
		t.Errorf("normalized to %q", got)
	}
}

func TestMatchHost(t *testing.T) {
	for _, c := range []struct {
		pattern, host string
		want          bool
	}{
		{"example.com", "example.com", true},
		{"example.com", "www.example.com", false},
		{"example.com", "example.com.evil.net", false},
		{"example.com", "notexample.com", false},
		{"*.example.com", "www.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "evilexample.com", false},
		{"*.example.com", "www.example.com.evil.net", false},
		{"*.Example.com", "www.example.com", true},
		{"*", "anything.com", false},
		{"*.", "anything.com", false},
	} {
		if got := MatchHost(c.pattern, c.host); got != c.want {
			t.Errorf("MatchHost(%q, %q) = %v, want %v", c.pattern, c.host, got, c.want)
		}
	}
}

func TestAgentRulesFollowTheBindings(t *testing.T) {
	policies := []atalayav1.AgentPolicy{
		egressPolicy("everyone", rule(nil, "example.com")),
		egressPolicy("responders", rule([]atalayav1.Port{443, 8443}, "*.wikipedia.org")),
		egressPolicy("others", rule(nil, "github.com")),
		egressPolicy("broken", rule(nil, "evil.example")),
		egressPolicy("by-name", rule(nil, "docs.example.org")),
		egressPolicy("unbound", rule(nil, "unbound.example.org")),
	}
	bindings := []atalayav1.PolicyBinding{
		binding("all", &metav1.LabelSelector{}, nil, "everyone"),
		binding("responders", &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}, nil, "responders", "missing"),
		binding("others", &metav1.LabelSelector{MatchLabels: map[string]string{"role": "other"}}, nil, "others"),
		binding("broken", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "role", Operator: "Bogus"}}}, nil, "broken"),
		binding("named", nil, []string{"sre-agent"}, "by-name"),
	}
	responder := map[string]string{"role": "responder", atalayav1.LabelAgentName: "sre-agent"}
	got := map[string][]int{}
	for _, r := range AgentRules(policies, bindings, responder).Allow {
		for _, h := range r.Hosts {
			got[h] = r.Ports
		}
	}
	if len(got) != 3 || got["example.com"] == nil || got["*.wikipedia.org"] == nil || got["docs.example.org"] == nil {
		t.Fatalf("rules for a responder: %v", got)
	}
	if p := got["example.com"]; len(p) != 1 || p[0] != 443 {
		t.Errorf("a rule without ports must mean 443, got %v", p)
	}
	if len(AgentRules(policies, nil, responder).Allow) != 0 {
		t.Error("a policy without a binding must apply to nobody")
	}
	if rules := AgentRules(policies, bindings, map[string]string{atalayav1.LabelAgentName: "other-agent"}); len(rules.Allow) != 1 {
		t.Errorf("an agent without labels only gets the bindings that select everyone, got %v", rules)
	}
	// A label that names another agent does not count: only the effective label does.
	if rules := AgentRules(policies, bindings, map[string]string{"x": "y"}); len(rules.Allow) != 1 {
		t.Errorf("binding by name matched an agent without its name: %v", rules)
	}
}

func TestDenyWinsOverAllow(t *testing.T) {
	web := egressPolicy("web", rule(nil, "*.github.com", "api.example.com"))
	strict := atalayav1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "strict"},
		Spec: atalayav1.AgentPolicySpec{Egress: &atalayav1.PolicyEgress{
			Allow: []atalayav1.EgressRule{rule(nil, "gist.github.com")},
			Deny: []atalayav1.EgressDenyRule{
				{Hosts: []atalayav1.HostPattern{"gist.github.com"}},
				{Hosts: []atalayav1.HostPattern{"api.example.com"}, Ports: []atalayav1.Port{80}},
			},
		}},
	}
	rules := everyone(web, strict)
	ceiling := BuildCeiling(nil)
	for _, c := range []struct {
		host   string
		port   int
		reason string
		rule   string
	}{
		// Explicitly allowed by both policies, denied by one: denied.
		{"gist.github.com", 443, ReasonHostDenied, "AgentPolicy/team-sre/strict"},
		{"api.github.com", 443, ReasonAllowed, "AgentPolicy/team-sre/web"},
		{"api.example.com", 443, ReasonAllowed, "AgentPolicy/team-sre/web"},
		// A deny with ports only closes those ports.
		{"api.example.com", 80, ReasonHostDenied, "AgentPolicy/team-sre/strict"},
	} {
		d := CheckDestination(c.host, c.port, rules, ceiling)
		if d.Reason != c.reason || d.Rule != c.rule || d.Allowed != (c.reason == ReasonAllowed) {
			t.Errorf("%s:%d -> allowed=%v reason=%q rule=%q, want reason=%q rule=%q", c.host, c.port, d.Allowed, d.Reason, d.Rule, c.reason, c.rule)
		}
	}
}

func TestCheckDestination(t *testing.T) {
	rules := everyone(
		egressPolicy("a", rule(nil, "example.com", "*.wikipedia.org")),
		egressPolicy("b", rule([]atalayav1.Port{80, 443, 8443}, "plain.example.org")),
		egressPolicy("c", rule(nil, "secret.internal.example.com", "plain.example.org")),
	)
	ceiling := BuildCeiling([]atalayav1.ClusterEgressPolicy{
		ceilingPolicy("ceiling", atalayav1.ClusterEgressPolicySpec{Deny: atalayav1.EgressDeny{Hosts: []atalayav1.HostPattern{"*.internal.example.com"}}}),
	})
	for _, c := range []struct {
		host   string
		port   int
		reason string
		rule   string
	}{
		{"example.com", 443, ReasonAllowed, "AgentPolicy/team-sre/a"},
		{"es.wikipedia.org", 443, ReasonAllowed, "AgentPolicy/team-sre/a"},
		{"plain.example.org", 80, ReasonAllowed, "AgentPolicy/team-sre/b"},
		{"example.com", 80, ReasonPortNotAllowed, "AgentPolicy/team-sre/a"},
		{"wikipedia.org", 443, ReasonHostNotAllowed, RuleDefaultDeny},
		{"github.com", 443, ReasonHostNotAllowed, RuleDefaultDeny},
		{"example.com.evil.net", 443, ReasonHostNotAllowed, RuleDefaultDeny},
		{"example.com", 22, ReasonCeilingPort, RuleBuiltinPorts},
		{"plain.example.org", 8443, ReasonCeilingPort, RuleBuiltinPorts},
		{"secret.internal.example.com", 443, ReasonCeilingHost, "ClusterEgressPolicy/ceiling"},
	} {
		d := CheckDestination(c.host, c.port, rules, ceiling)
		if d.Reason != c.reason || d.Rule != c.rule || d.Allowed != (c.reason == ReasonAllowed) {
			t.Errorf("%s:%d -> allowed=%v reason=%q rule=%q, want reason=%q rule=%q", c.host, c.port, d.Allowed, d.Reason, d.Rule, c.reason, c.rule)
		}
	}
	// No policies at all: nothing is reachable.
	if d := CheckDestination("example.com", 443, Rules{}, BuildCeiling(nil)); d.Allowed {
		t.Error("allowed without any policy")
	}
}

func TestCeilingPortsAreAnIntersection(t *testing.T) {
	open := func(c Ceiling, port int) bool {
		return CheckDestination("example.com", port, Rules{Allow: []Rule{{Policy: "p", Hosts: []string{"example.com"}, Ports: []int{port}}}}, c).Allowed
	}
	none := BuildCeiling(nil)
	if !open(none, 80) || !open(none, 443) || open(none, 8443) {
		t.Error("without ClusterEgressPolicies the ceiling must be 80 and 443")
	}
	wide := ceilingPolicy("a", atalayav1.ClusterEgressPolicySpec{AllowedPorts: []atalayav1.Port{443, 8443, 22}})
	narrow := ceilingPolicy("b", atalayav1.ClusterEgressPolicySpec{AllowedPorts: []atalayav1.Port{443}})
	denyOnly := ceilingPolicy("c", atalayav1.ClusterEgressPolicySpec{Deny: atalayav1.EgressDeny{CIDRs: []atalayav1.CIDR{"203.0.113.0/24"}}})
	one := BuildCeiling([]atalayav1.ClusterEgressPolicy{wide, denyOnly})
	if !open(one, 8443) || open(one, 80) {
		t.Error("a policy that lists ports replaces the default ceiling")
	}
	both := BuildCeiling([]atalayav1.ClusterEgressPolicy{wide, narrow, denyOnly})
	if !open(both, 443) || open(both, 8443) || open(both, 22) {
		t.Error("a port must be allowed by every policy that lists ports")
	}
	if d := CheckDestination("example.com", 8443, Rules{Allow: []Rule{{Policy: "p", Hosts: []string{"example.com"}, Ports: []int{8443}}}}, both); d.Rule != "ClusterEgressPolicy/b" {
		t.Errorf("the denial should name the policy that closed the port, got %q", d.Rule)
	}
}

func TestCheckAddresses(t *testing.T) {
	ceiling := BuildCeiling([]atalayav1.ClusterEgressPolicy{
		ceilingPolicy("corp", atalayav1.ClusterEgressPolicySpec{Deny: atalayav1.EgressDeny{CIDRs: []atalayav1.CIDR{"203.0.113.0/24", "2001:db8:dead::/48", "not-a-cidr"}}}),
	})
	cluster := func(a netip.Addr) bool { return a == netip.MustParseAddr("198.51.100.7") }
	for _, c := range []struct {
		name string
		ips  []string
		rule string // empty: allowed
	}{
		{"public v4", []string{"93.184.216.34"}, ""},
		{"public v6", []string{"2606:2800:220:1:248:1893:25c8:1946"}, ""},
		{"public v4 and v6", []string{"93.184.216.34", "2606:2800:220:1::1"}, ""},
		{"loopback", []string{"127.0.0.1"}, RuleBuiltinRanges},
		{"loopback, not .1", []string{"127.8.8.8"}, RuleBuiltinRanges},
		{"loopback v6", []string{"::1"}, RuleBuiltinRanges},
		{"unspecified", []string{"0.0.0.0"}, RuleBuiltinRanges},
		{"this network", []string{"0.1.2.3"}, RuleBuiltinRanges},
		{"private 10/8 (service network)", []string{"10.96.0.1"}, RuleBuiltinRanges},
		{"private 172.16/12", []string{"172.20.1.1"}, RuleBuiltinRanges},
		{"private 192.168/16", []string{"192.168.5.15"}, RuleBuiltinRanges},
		{"cloud metadata", []string{"169.254.169.254"}, RuleBuiltinRanges},
		{"carrier-grade NAT", []string{"100.100.100.200"}, RuleBuiltinRanges},
		{"unique local v6", []string{"fd00::1"}, RuleBuiltinRanges},
		{"link-local v6", []string{"fe80::1"}, RuleBuiltinRanges},
		{"multicast", []string{"224.0.0.1"}, RuleBuiltinRanges},
		{"reserved", []string{"250.1.1.1"}, RuleBuiltinRanges},
		{"IPv4-mapped loopback", []string{"::ffff:127.0.0.1"}, RuleBuiltinRanges},
		{"IPv4-mapped private", []string{"::ffff:10.0.0.1"}, RuleBuiltinRanges},
		{"NAT64 of a private address", []string{"64:ff9b::a00:1"}, RuleBuiltinRanges},
		{"one public, one internal", []string{"93.184.216.34", "10.0.0.5"}, RuleBuiltinRanges},
		{"ceiling CIDR", []string{"203.0.113.9"}, "ClusterEgressPolicy/corp"},
		{"ceiling CIDR v6", []string{"2001:db8:dead::1"}, "ClusterEgressPolicy/corp"},
		{"cluster address in a public range", []string{"198.51.100.7"}, RuleBuiltinCluster},
	} {
		d := CheckAddresses("name.example", addrs(c.ips...), ceiling, cluster)
		if c.rule == "" {
			if !d.Allowed {
				t.Errorf("%s: refused (%s)", c.name, d.Message)
			}
			continue
		}
		if d.Allowed || d.Reason != ReasonDeniedAddress || d.Rule != c.rule {
			t.Errorf("%s: allowed=%v reason=%q rule=%q, want rule %q", c.name, d.Allowed, d.Reason, d.Rule, c.rule)
		}
	}
	if d := CheckAddresses("name.example", nil, ceiling, nil); d.Allowed || d.Reason != ReasonResolveFailed {
		t.Errorf("no addresses: %+v", d)
	}
	if d := CheckAddresses("name.example", []netip.Addr{{}}, ceiling, nil); d.Allowed {
		t.Error("an invalid address was accepted")
	}
}
