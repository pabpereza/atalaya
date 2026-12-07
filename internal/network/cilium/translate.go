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
	"fmt"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/egress"
)

// The two Cilium kinds this provider writes. They are handled as unstructured
// objects: Cilium's Go module is not a dependency of the platform.
var (
	policyGVK        = schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: "CiliumNetworkPolicy"}
	clusterPolicyGVK = schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: "CiliumClusterwideNetworkPolicy"}
)

const (
	// CeilingName is the one CiliumClusterwideNetworkPolicy of the platform.
	CeilingName = "atalaya-egress-ceiling"
	// policyPrefix starts the name of each agent's CiliumNetworkPolicy.
	policyPrefix = "atalaya-egress-"

	// LabelProvider marks everything this provider writes, so that it can be
	// found (and removed when the platform goes back to another provider).
	LabelProvider = "atalaya.dev/network-provider"
)

// PolicyName is the name of the CiliumNetworkPolicy of an agent.
func PolicyName(agent string) string { return policyPrefix + agent }

func newObject(gvk schema.GroupVersionKind, namespace, name string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{}
	o.SetGroupVersionKind(gvk)
	o.SetNamespace(namespace)
	o.SetName(name)
	return o
}

// fqdn turns a host pattern of the Atalaya API into a Cilium FQDN selector.
// "*.example.com" means every subdomain, at any depth, in Atalaya; Cilium's
// "*" stops at a dot, and "**." is its prefix for every depth.
func fqdn(pattern string) map[string]any {
	if rest, ok := strings.CutPrefix(pattern, "*."); ok {
		return map[string]any{"matchPattern": "**." + rest}
	}
	return map[string]any{"matchName": pattern}
}

// deniedBy tells how a ceiling denial affects an allowed pattern: covered
// (the denial includes every name of the pattern), or overlapping (it denies
// only some of them).
func deniedBy(allow, deny string) (covered, overlaps bool) {
	allowBase, allowWild := strings.CutPrefix(allow, "*.")
	denyBase, denyWild := strings.CutPrefix(deny, "*.")
	switch {
	case !allowWild:
		return egress.MatchHost(deny, allow), false
	case denyWild && (allowBase == denyBase || egress.MatchHost(deny, allowBase)):
		return true, false
	case denyWild:
		// "*.b.example.com" denied inside an allowed "*.example.com".
		return false, denyBase == allowBase || egress.MatchHost(allow, denyBase)
	default:
		return false, egress.MatchHost(allow, deny)
	}
}

// agentPolicySpec renders the spec of an agent's CiliumNetworkPolicy from the
// rules of the AgentPolicies bound to it and the platform ceiling. It
// returns nil when nothing is left to allow: the sandbox template's own
// NetworkPolicy already denies everything else, DNS included.
//
// skipped explains what was left out. Cilium cannot deny a name inside an
// allowed pattern (deny rules know no names), so an allowed wildcard that a
// ClusterEgressPolicy denies in part is not translated at all: closed rather
// than wider than the ceiling.
func agentPolicySpec(agent *atalayav1.Agent, all egress.Rules, ceiling egress.Ceiling, cfg Config) (spec map[string]any, skipped []string) {
	open := map[int]bool{}
	for _, port := range ceiling.Ports() {
		open[port] = true
	}
	denied := ceiling.DeniedHosts()
	rules := all.Allow

	// Ports each host pattern ends up with: the union over the rules that
	// name it, within the ceiling.
	ports := map[string]map[int]bool{}
	dropped := map[string]bool{}
	for _, rule := range rules {
		for _, host := range rule.Hosts {
			host = strings.ToLower(host)
			if dropped[host] {
				continue
			}
			var reason string
			for _, d := range denied {
				covered, overlaps := deniedBy(host, strings.ToLower(d))
				if covered {
					reason = fmt.Sprintf("%s (%s): denied for every agent by the pattern %s of a ClusterEgressPolicy", host, rule.Policy, d)
				} else if overlaps {
					reason = fmt.Sprintf("%s (%s): left out entirely, because the ClusterEgressPolicy pattern %s denies part of it and this network provider cannot deny names inside an allowed pattern", host, rule.Policy, d)
				}
				if reason != "" {
					break
				}
			}
			if reason != "" {
				dropped[host] = true
				delete(ports, host)
				skipped = append(skipped, reason)
				continue
			}
			// Deny rules of the agent's own policies win. Cilium
			// cannot subtract names from an allowed pattern either: a pattern a
			// deny rule covers only in part is left out entirely.
			closedPorts := map[int]bool{}
			for _, d := range all.Deny {
				for _, pattern := range d.Hosts {
					covered, overlaps := deniedBy(host, strings.ToLower(pattern))
					switch {
					case covered && len(d.Ports) == 0:
						reason = fmt.Sprintf("%s (%s): denied by %s", host, rule.Policy, d.Policy)
					case covered:
						for _, port := range d.Ports {
							closedPorts[port] = true
						}
					case overlaps:
						reason = fmt.Sprintf("%s (%s): left out entirely, because %s denies part of it and this network provider cannot deny names inside an allowed pattern", host, rule.Policy, d.Policy)
					}
					if reason != "" {
						break
					}
				}
				if reason != "" {
					break
				}
			}
			if reason != "" {
				dropped[host] = true
				delete(ports, host)
				skipped = append(skipped, reason)
				continue
			}
			for _, port := range rule.Ports {
				if closedPorts[port] {
					skipped = append(skipped, fmt.Sprintf("%s:%d (%s): the port is denied by a policy of the agent", host, port, rule.Policy))
					continue
				}
				if !open[port] {
					skipped = append(skipped, fmt.Sprintf("%s:%d (%s): the port is above the platform ceiling", host, port, rule.Policy))
					continue
				}
				if ports[host] == nil {
					ports[host] = map[int]bool{}
				}
				ports[host][port] = true
			}
		}
	}
	sort.Strings(skipped)
	if len(ports) == 0 {
		return nil, skipped
	}

	// One rule per set of ports, with the hosts that share it; all sorted, so
	// that the same policies always render the same object.
	hosts := make([]string, 0, len(ports))
	groups := map[string][]string{}
	groupPorts := map[string][]int{}
	for host, set := range ports {
		hosts = append(hosts, host)
		list := make([]int, 0, len(set))
		for port := range set {
			list = append(list, port)
		}
		sort.Ints(list)
		key := fmt.Sprint(list)
		groups[key] = append(groups[key], host)
		groupPorts[key] = list
	}
	sort.Strings(hosts)
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := groupPorts[keys[i]], groupPorts[keys[j]]
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return len(a) < len(b)
	})

	// Names first: the sandbox may ask the cluster DNS for the names it is
	// allowed to reach and for nothing else. Cilium's DNS proxy answers the
	// rest itself (refused), and learns from the answers which addresses the
	// rules below stand for.
	dnsLabels := map[string]any{"k8s:io.kubernetes.pod.namespace": cfg.DNSNamespace}
	for k, v := range cfg.DNSLabels {
		dnsLabels["k8s:"+k] = v
	}
	egressRules := []any{map[string]any{
		"toEndpoints": []any{map[string]any{"matchLabels": dnsLabels}},
		"toPorts": []any{map[string]any{
			"ports": []any{
				map[string]any{"port": "53", "protocol": "UDP"},
				map[string]any{"port": "53", "protocol": "TCP"},
			},
			"rules": map[string]any{"dns": selectors(hosts)},
		}},
	}}
	for _, key := range keys {
		sort.Strings(groups[key])
		var list []any
		for _, port := range groupPorts[key] {
			list = append(list, map[string]any{"port": strconv.Itoa(port), "protocol": "TCP"})
		}
		egressRules = append(egressRules, map[string]any{
			"toFQDNs": selectors(groups[key]),
			"toPorts": []any{map[string]any{"ports": list}},
		})
	}
	return map[string]any{
		"description":      "Atalaya: hosts the AgentPolicies allow to the sandboxes of agent " + agent.Name + ". Generated; do not edit.",
		"endpointSelector": map[string]any{"matchLabels": map[string]any{atalayav1.LabelAgent: agent.Name}},
		"egress":           egressRules,
	}, skipped
}

func selectors(hosts []string) []any {
	out := make([]any, 0, len(hosts))
	for _, host := range hosts {
		out = append(out, fqdn(host))
	}
	return out
}

// ceilingSpec renders the platform ceiling over every sandbox: the ranges no
// connection may end in, whatever name led there, and the ports nothing
// outside the cluster may be reached on. They are deny rules, which in Cilium
// win over any allow rule, of this platform or not. The denied hosts of the
// ceiling are not here: they are taken out of each agent's policy.
func ceilingSpec(ceiling egress.Ceiling) map[string]any {
	seen := map[string]bool{}
	var cidrs []any
	for _, prefix := range append(egress.BuiltinDeniedRanges(), ceiling.DeniedRanges()...) {
		if s := prefix.String(); !seen[s] {
			seen[s] = true
			cidrs = append(cidrs, s)
		}
	}
	sort.Slice(cidrs, func(i, j int) bool { return cidrs[i].(string) < cidrs[j].(string) })
	deny := []any{map[string]any{"toCIDR": cidrs}}

	// Every port but the open ones, as ranges.
	var ranges []any
	next := 1
	closeRange := func(from, to int) {
		if from > to {
			return
		}
		r := map[string]any{"port": strconv.Itoa(from), "protocol": "ANY"}
		if to > from {
			r["endPort"] = int64(to)
		}
		ranges = append(ranges, r)
	}
	for _, port := range ceiling.Ports() {
		closeRange(next, port-1)
		next = port + 1
	}
	closeRange(next, 65535)
	if len(ranges) > 0 {
		deny = append(deny, map[string]any{
			"toEntities": []any{"world"},
			"toPorts":    []any{map[string]any{"ports": ranges}},
		})
	}
	return map[string]any{
		"description": "Atalaya: what no sandbox may reach, from the ClusterEgressPolicies and the built-in ranges. Generated; do not edit.",
		"endpointSelector": map[string]any{"matchExpressions": []any{
			map[string]any{"key": atalayav1.LabelAgent, "operator": "Exists"},
		}},
		// Only denials: this policy must not, by itself, change what is allowed
		// by default to the pods it selects.
		"enableDefaultDeny": map[string]any{"egress": false, "ingress": false},
		"egressDeny":        deny,
	}
}
