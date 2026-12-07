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

// Package ablation implements the EXPERIMENTAL per-agent switches that the
// layered evaluation (objective O7, experiments/ablation) needs to turn single
// layers of the platform off without redeploying it. It is dangerous by
// design: two of the nine configurations of the ablation (L4-E and L4-C) are
// deliberately weaker than any installation should ever be.
//
// For that reason it is locked twice. The operator honours these switches only
// when it was started with --enable-ablation (off by default, never set in
// config/ or in the Helm chart), and only per agent, through annotations. An
// ordinary installation can therefore not activate it: the annotations alone
// do nothing, and the agent's status says so (condition Ablation=False, reason
// Disabled). Nothing here touches the CRDs, so no provider-specific field
// leaks into the API.
//
// The switches map to the ablation axes of section 8.2 of the report:
//
//	E (egress and DNS): AnnotationNoEgressControl removes the network policy and
//	    the egress proxy, so the sandbox reaches the internet, the cloud
//	    metadata service and the cluster directly. The gateway stays reachable
//	    so tools and models still work.
//	C (credential custody): AnnotationCredentialEnv injects a connector's
//	    credential into the sandbox as an environment variable, instead of
//	    having the gateway add it on the way out. This models L0, L1,
//	    L2, L3 and L4-C, where the secret lives in the agent's environment.
//
// The A (isolation) and G (governance) axes need no operator switch: A is the
// agent's own spec.requirements.isolation, and G is whether a
// ConnectorGrant selects the agent (no operator change, done in the manifests).
package ablation

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

const (
	// AnnotationNoEgressControl, set to "true", turns the E layer off for an
	// agent: its sandboxes get an allow-all network policy and no egress proxy.
	AnnotationNoEgressControl = "ablation.atalaya.dev/no-egress-control"

	// AnnotationCredentialEnv turns the C layer off: it names an environment
	// variable and the Secret (in the agent's own namespace) to fill it from,
	// as "ENVVAR=secretName/secretKey". The credential then lives in the
	// sandbox, which custody exists to prevent.
	AnnotationCredentialEnv = "ablation.atalaya.dev/credential-env"

	// ConditionAblation is the agent condition that makes the ablation visible.
	ConditionAblation = "Ablation"
)

// ProxyEnvNames is the set of environment variables whose presence routes the
// sandbox through the egress proxy; the E switch strips them.
var proxyEnv = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range network.ProxyEnvVars {
		m[n] = true
	}
	return m
}()

// Spec is the ablation requested by an agent's annotations, already parsed.
type Spec struct {
	// NoEgressControl is the E switch.
	NoEgressControl bool
	// CredentialEnvVar and CredentialSecret/Key are the C switch; empty when off.
	CredentialEnvVar string
	CredentialSecret string
	CredentialKey    string
	// ParseError is set when an annotation is present but malformed.
	ParseError error
}

// Requested tells whether the agent asks for any ablation at all.
func (s Spec) Requested() bool {
	return s.NoEgressControl || s.CredentialEnvVar != "" || s.ParseError != nil
}

// Parse reads the ablation annotations of an agent. It does not decide whether
// they are honoured: that is the operator's --enable-ablation flag.
func Parse(agent *atalayav1.Agent) Spec {
	var s Spec
	ann := agent.GetAnnotations()
	if strings.EqualFold(ann[AnnotationNoEgressControl], "true") {
		s.NoEgressControl = true
	}
	if raw := strings.TrimSpace(ann[AnnotationCredentialEnv]); raw != "" {
		name, ref, ok := strings.Cut(raw, "=")
		secret, key, ok2 := strings.Cut(ref, "/")
		name, secret, key = strings.TrimSpace(name), strings.TrimSpace(secret), strings.TrimSpace(key)
		if !ok || !ok2 || name == "" || secret == "" || key == "" {
			s.ParseError = fmt.Errorf("annotation %s must be ENVVAR=secretName/secretKey, got %q", AnnotationCredentialEnv, raw)
		} else {
			s.CredentialEnvVar, s.CredentialSecret, s.CredentialKey = name, secret, key
		}
	}
	return s
}

// Apply rewrites the sandbox network of an agent according to its ablation,
// but only when the operator enables it. It returns the (possibly unchanged)
// network, the condition to publish, and whether egress stays enforced.
//
// When enabled is false but the agent asks for ablation, the network is left
// exactly as it was (fail safe) and the condition says the switches were
// ignored. When no ablation is asked for, cond.Type is empty: the caller does
// not publish it.
func Apply(agent *atalayav1.Agent, net network.SandboxNetwork, enabled bool) (out network.SandboxNetwork, cond metav1.Condition, egressEnforced bool) {
	spec := Parse(agent)
	if !spec.Requested() {
		return net, metav1.Condition{}, true
	}
	cond = metav1.Condition{Type: ConditionAblation, ObservedGeneration: agent.Generation}
	if !enabled {
		cond.Status = metav1.ConditionFalse
		cond.Reason = "Disabled"
		cond.Message = "experimental ablation annotations are present but ignored: the operator was started without --enable-ablation"
		return net, cond, true
	}
	if spec.ParseError != nil {
		cond.Status = metav1.ConditionFalse
		cond.Reason = "InvalidAnnotation"
		cond.Message = spec.ParseError.Error()
		return net, cond, true
	}

	egressEnforced = true
	var disabled []string
	if spec.NoEgressControl {
		out = openEgress(net)
		net = out
		egressEnforced = false
		disabled = append(disabled, "egress control removed (no network policy, no egress proxy): the sandbox reaches the internet, the cloud metadata service and the cluster directly")
	} else {
		out = net
	}
	if spec.CredentialEnvVar != "" {
		out.Env = append(out.Env, corev1.EnvVar{
			Name: spec.CredentialEnvVar,
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: spec.CredentialSecret},
				Key:                  spec.CredentialKey,
			}},
		})
		disabled = append(disabled, fmt.Sprintf("connector credential injected into the sandbox environment as %s (custody disabled)", spec.CredentialEnvVar))
	}
	sort.Strings(disabled)
	cond.Status = metav1.ConditionTrue
	cond.Reason = "Enabled"
	cond.Message = "EXPERIMENTAL ablation active, DO NOT USE IN PRODUCTION: " + strings.Join(disabled, "; ")
	return out, cond, egressEnforced
}

// openEgress returns a copy of net that lets the sandbox reach everything,
// through no proxy. It keeps the gateway ingress (so the platform can still
// reach the agent) and the gateway URL (so tools and models still work), adds
// an allow-all egress rule, and strips the egress-proxy environment variables
// so the agent's HTTP clients connect directly.
func openEgress(net network.SandboxNetwork) network.SandboxNetwork {
	out := network.SandboxNetwork{
		Ingress:   net.Ingress,
		DNSConfig: nil, // use the cluster DNS, so names resolve
		// An empty egress rule allows every destination, protocol and port.
		Egress: []networkingv1.NetworkPolicyEgressRule{{}},
	}
	for _, e := range net.Env {
		if proxyEnv[e.Name] {
			continue // drop HTTP(S)_PROXY: the agent must connect directly
		}
		out.Env = append(out.Env, e)
	}
	return out
}
