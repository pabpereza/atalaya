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

// Package egress is the egress proxy of the standard network provider:
// the decision logic, which is pure and has no I/O, and the HTTP
// proxy around it.
package egress

import (
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Reasons of a decision. They are stable: logs, metrics and tests use them.
const (
	ReasonAllowed        = "allowed"
	ReasonNotReady       = "proxy-not-ready"
	ReasonBadRequest     = "bad-request"
	ReasonIPLiteral      = "ip-literal"
	ReasonInvalidHost    = "invalid-host"
	ReasonCeilingPort    = "port-above-ceiling"
	ReasonCeilingHost    = "host-denied-by-ceiling"
	ReasonHostNotAllowed = "host-not-allowed"
	ReasonHostDenied     = "host-denied-by-policy"
	ReasonPortNotAllowed = "port-not-allowed"
	ReasonResolveFailed  = "resolve-failed"
	ReasonDeniedAddress  = "resolves-to-denied-address"
	ReasonPolicyError    = "policy-unavailable"
)

// Rule identifiers that do not come from an object.
const (
	RuleBuiltinRanges  = "builtin/denied-ranges"
	RuleBuiltinCluster = "builtin/cluster-addresses"
	RuleBuiltinPorts   = "builtin/default-ports"
	RuleBuiltinInput   = "builtin/destination-syntax"
	RuleDefaultDeny    = "builtin/default-deny"
)

// Decision is the outcome of a check.
type Decision struct {
	Allowed bool
	// Reason is one of the Reason constants.
	Reason string
	// Rule is the policy that decided: "AgentPolicy/<namespace>/<name>",
	// "ClusterEgressPolicy/<name>" or a builtin rule.
	Rule string
	// Message explains the decision to a person.
	Message string
}

func deny(reason, rule, format string, args ...any) Decision {
	return Decision{Reason: reason, Rule: rule, Message: fmt.Sprintf(format, args...)}
}

// Rule is one allow rule that applies to the caller.
type Rule struct {
	// Policy is the identifier of the AgentPolicy the rule comes from.
	Policy string
	Hosts  []string
	Ports  []int
}

// DenyRule is one deny rule of an AgentPolicy bound to the caller. It wins
// over every allow rule.
type DenyRule struct {
	Policy string
	Hosts  []string
	// Ports denied; empty means every port.
	Ports []int
}

// Rules are the allow and deny rules of the AgentPolicies bound to an agent.
type Rules struct {
	Allow []Rule
	Deny  []DenyRule
}

// DefaultPort is the port of an EgressRule that names none.
const DefaultPort = 443

// DefaultCeilingPorts are the ports open when no ClusterEgressPolicy sets allowedPorts.
var DefaultCeilingPorts = []int{80, 443}

// AgentRules collects the egress rules of the AgentPolicies that the
// PolicyBindings of the agent's namespace bind to it. policies and bindings
// must be those of that namespace; agentLabels come from
// atalayav1.EffectiveAgentLabels. A binding with a selector that cannot be
// parsed binds nothing, which can only close things.
func AgentRules(policies []atalayav1.AgentPolicy, bindings []atalayav1.PolicyBinding, agentLabels map[string]string) Rules {
	var out Rules
	for _, p := range atalayav1.PoliciesOf(policies, bindings, agentLabels) {
		if p.Spec.Egress == nil {
			continue
		}
		id := atalayav1.AgentPolicyID(p.Namespace, p.Name)
		for _, r := range p.Spec.Egress.Allow {
			rule := Rule{Policy: id}
			for _, h := range r.Hosts {
				rule.Hosts = append(rule.Hosts, string(h))
			}
			for _, port := range r.Ports {
				rule.Ports = append(rule.Ports, int(port))
			}
			if len(rule.Ports) == 0 {
				rule.Ports = []int{DefaultPort}
			}
			out.Allow = append(out.Allow, rule)
		}
		for _, r := range p.Spec.Egress.Deny {
			rule := DenyRule{Policy: id}
			for _, h := range r.Hosts {
				rule.Hosts = append(rule.Hosts, string(h))
			}
			for _, port := range r.Ports {
				rule.Ports = append(rule.Ports, int(port))
			}
			out.Deny = append(out.Deny, rule)
		}
	}
	return out
}

// Covers tells whether the deny rule applies to a port.
func (d DenyRule) Covers(port int) bool {
	if len(d.Ports) == 0 {
		return true
	}
	for _, p := range d.Ports {
		if p == port {
			return true
		}
	}
	return false
}

type hostDenial struct{ pattern, policy string }
type cidrDenial struct {
	prefix netip.Prefix
	policy string
}

// Ceiling is what the ClusterEgressPolicies add up to.
type Ceiling struct {
	hosts []hostDenial
	cidrs []cidrDenial
	ports map[int]bool
	// portsRule is the policy (or builtin) that defines the ports.
	portsRule string
}

// BuildCeiling merges the ClusterEgressPolicies: denials add up, and a port
// must be allowed by every policy that lists ports.
func BuildCeiling(policies []atalayav1.ClusterEgressPolicy) Ceiling {
	sorted := append([]atalayav1.ClusterEgressPolicy(nil), policies...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	c := Ceiling{portsRule: RuleBuiltinPorts}
	for _, p := range sorted {
		if p.DeletionTimestamp != nil {
			continue
		}
		id := "ClusterEgressPolicy/" + p.Name
		for _, h := range p.Spec.Deny.Hosts {
			c.hosts = append(c.hosts, hostDenial{string(h), id})
		}
		for _, raw := range p.Spec.Deny.CIDRs {
			if prefix, err := netip.ParsePrefix(string(raw)); err == nil {
				c.cidrs = append(c.cidrs, cidrDenial{prefix.Masked(), id})
			}
		}
		if len(p.Spec.AllowedPorts) == 0 {
			continue
		}
		listed := map[int]bool{}
		for _, port := range p.Spec.AllowedPorts {
			listed[int(port)] = true
		}
		if c.ports == nil {
			c.ports, c.portsRule = listed, id
			continue
		}
		for port := range c.ports {
			if !listed[port] {
				delete(c.ports, port)
				c.portsRule = id
			}
		}
	}
	if c.ports == nil {
		c.ports = map[int]bool{}
		for _, port := range DefaultCeilingPorts {
			c.ports[port] = true
		}
	}
	return c
}

var hostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeHost lower-cases a destination host and refuses anything that is
// not a fully qualified DNS name: IP literals in any spelling (dotted,
// decimal, hexadecimal, IPv6), single-label names and odd characters.
func NormalizeHost(host string) (string, Decision) {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return "", deny(ReasonIPLiteral, RuleBuiltinInput, "IP addresses are not allowed as a destination (%s)", host)
	}
	if len(h) > 253 || !hostname.MatchString(h) {
		return "", deny(ReasonInvalidHost, RuleBuiltinInput, "%q is not a fully qualified host name", host)
	}
	return h, Decision{Allowed: true}
}

// MatchHost tells whether a normalized host matches a pattern: an exact name,
// or "*.example.com" for any subdomain of example.com (not example.com itself).
func MatchHost(pattern, host string) bool {
	pattern = strings.ToLower(pattern)
	if suffix, ok := strings.CutPrefix(pattern, "*"); ok {
		return strings.HasPrefix(suffix, ".") && len(host) > len(suffix) && strings.HasSuffix(host, suffix)
	}
	return host == pattern
}

// CheckDestination decides on the name and the port, before any resolution.
// host must come from NormalizeHost.
func CheckDestination(host string, port int, rules Rules, ceiling Ceiling) Decision {
	if !ceiling.ports[port] {
		return deny(ReasonCeilingPort, ceiling.portsRule, "port %d is not open to agents on this platform", port)
	}
	for _, d := range ceiling.hosts {
		if MatchHost(d.pattern, host) {
			return deny(ReasonCeilingHost, d.policy, "%s is denied for every agent", host)
		}
	}
	// A deny rule of any bound policy wins over every allow rule.
	for _, d := range rules.Deny {
		if !d.Covers(port) {
			continue
		}
		for _, pattern := range d.Hosts {
			if MatchHost(pattern, host) {
				return deny(ReasonHostDenied, d.Policy, "%s is denied by a policy of the agent", host)
			}
		}
	}
	hostRule := ""
	for _, r := range rules.Allow {
		matched := false
		for _, pattern := range r.Hosts {
			if MatchHost(pattern, host) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		for _, p := range r.Ports {
			if p == port {
				return Decision{Allowed: true, Reason: ReasonAllowed, Rule: r.Policy, Message: "allowed"}
			}
		}
		if hostRule == "" {
			hostRule = r.Policy
		}
	}
	if hostRule != "" {
		return deny(ReasonPortNotAllowed, hostRule, "%s is allowed, but not on port %d", host, port)
	}
	return deny(ReasonHostNotAllowed, RuleDefaultDeny, "%s is not allowed by the agent's policies", host)
}

// builtinDenied can never be a destination, whatever the policies say:
// "this network", private, carrier-grade NAT, loopback, link-local (cloud
// metadata lives there), benchmarking, multicast, reserved, and the IPv6
// equivalents including NAT64 (which can wrap an IPv4 address of the above).
var builtinDenied = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "fc00::/7", "fe80::/10", "ff00::/8",
)

func mustPrefixes(cidrs ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// CheckAddresses decides on what the name resolved to. Every address must be
// acceptable: a name with one public and one internal address is refused, so
// that which one gets dialed is never a matter of luck. isCluster reports
// addresses that belong to the cluster (pods, nodes, services); it may be nil.
func CheckAddresses(host string, addrs []netip.Addr, ceiling Ceiling, isCluster func(netip.Addr) bool) Decision {
	if len(addrs) == 0 {
		return deny(ReasonResolveFailed, RuleBuiltinInput, "%s does not resolve", host)
	}
	for _, raw := range addrs {
		a := raw.Unmap().WithZone("")
		if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() {
			return deny(ReasonDeniedAddress, RuleBuiltinRanges, "%s resolves to %s, which is not a public address", host, a)
		}
		for _, p := range builtinDenied {
			if p.Contains(a) {
				return deny(ReasonDeniedAddress, RuleBuiltinRanges, "%s resolves to %s, inside the denied range %s", host, a, p)
			}
		}
		for _, d := range ceiling.cidrs {
			if d.prefix.Contains(a) {
				return deny(ReasonDeniedAddress, d.policy, "%s resolves to %s, inside the denied range %s", host, a, d.prefix)
			}
		}
		if isCluster != nil && isCluster(a) {
			return deny(ReasonDeniedAddress, RuleBuiltinCluster, "%s resolves to %s, an address of this cluster", host, a)
		}
	}
	return Decision{Allowed: true, Reason: ReasonAllowed}
}

// DeniedHosts are the host patterns no AgentPolicy can allow. Together with
// DeniedRanges and Ports it lets a network provider that filters in the
// cluster network enforce the same ceiling as the proxy.
func (c Ceiling) DeniedHosts() []string {
	out := make([]string, 0, len(c.hosts))
	for _, d := range c.hosts {
		out = append(out, d.pattern)
	}
	sort.Strings(out)
	return out
}

// DeniedRanges are the ranges the ClusterEgressPolicies deny, without the
// built-in ones (BuiltinDeniedRanges).
func (c Ceiling) DeniedRanges() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.cidrs))
	for _, d := range c.cidrs {
		out = append(out, d.prefix)
	}
	return out
}

// Ports are the only ports an AgentPolicy can open, in increasing order.
func (c Ceiling) Ports() []int {
	out := make([]int, 0, len(c.ports))
	for port := range c.ports {
		out = append(out, port)
	}
	sort.Ints(out)
	return out
}

// BuiltinDeniedRanges are the ranges that can never be a destination.
func BuiltinDeniedRanges() []netip.Prefix {
	return append([]netip.Prefix(nil), builtinDenied...)
}
