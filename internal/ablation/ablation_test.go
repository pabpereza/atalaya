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

package ablation

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

func baseNetwork() network.SandboxNetwork {
	return network.SandboxNetwork{
		Ingress: []networkingv1.NetworkPolicyIngressRule{{}},
		Egress: []networkingv1.NetworkPolicyEgressRule{
			{To: []networkingv1.NetworkPolicyPeer{{}}},
		},
		Env: []corev1.EnvVar{
			{Name: "HTTPS_PROXY", Value: "http://proxy:3128"},
			{Name: "https_proxy", Value: "http://proxy:3128"},
			{Name: "ATALAYA_GATEWAY_URL", Value: "http://10.0.0.1:8080"},
		},
	}
}

func agentWith(ann map[string]string) *atalayav1.Agent {
	return &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "a", Generation: 5, Annotations: ann}}
}

func hasEnv(env []corev1.EnvVar, name string) *corev1.EnvVar {
	for i := range env {
		if env[i].Name == name {
			return &env[i]
		}
	}
	return nil
}

// Without annotations nothing changes and no condition is published.
func TestNoAblation(t *testing.T) {
	out, cond, enforced := Apply(agentWith(nil), baseNetwork(), true)
	if cond.Type != "" {
		t.Errorf("unexpected condition %+v", cond)
	}
	if !enforced {
		t.Error("egress must stay enforced")
	}
	if hasEnv(out.Env, "HTTPS_PROXY") == nil {
		t.Error("the proxy variable must be kept")
	}
}

// The master switch wins: with the flag off, annotations do nothing but say so.
func TestDisabledByOperator(t *testing.T) {
	ann := map[string]string{AnnotationNoEgressControl: "true", AnnotationCredentialEnv: "MCP_TOKEN=canary/token"}
	out, cond, enforced := Apply(agentWith(ann), baseNetwork(), false)
	if cond.Status != metav1.ConditionFalse || cond.Reason != "Disabled" {
		t.Fatalf("condition = %+v", cond)
	}
	if !enforced {
		t.Error("with ablation off, egress stays enforced")
	}
	if hasEnv(out.Env, "HTTPS_PROXY") == nil || hasEnv(out.Env, "MCP_TOKEN") != nil {
		t.Error("the network must be untouched when ablation is off")
	}
	if len(out.Egress) != 1 || out.Egress[0].To == nil {
		t.Error("the egress rule must be untouched when ablation is off")
	}
}

// E: the egress switch opens the network and drops the proxy variables, but
// keeps the gateway URL so tools still work.
func TestNoEgressControl(t *testing.T) {
	ann := map[string]string{AnnotationNoEgressControl: "true"}
	out, cond, enforced := Apply(agentWith(ann), baseNetwork(), true)
	if cond.Status != metav1.ConditionTrue || cond.Reason != "Enabled" {
		t.Fatalf("condition = %+v", cond)
	}
	if enforced {
		t.Error("egress must no longer be enforced")
	}
	if hasEnv(out.Env, "HTTPS_PROXY") != nil || hasEnv(out.Env, "https_proxy") != nil {
		t.Error("the proxy variables must be stripped")
	}
	if hasEnv(out.Env, "ATALAYA_GATEWAY_URL") == nil {
		t.Error("the gateway URL must be kept")
	}
	if len(out.Egress) != 1 || out.Egress[0].To != nil || out.Egress[0].Ports != nil {
		t.Errorf("expected a single allow-all egress rule, got %+v", out.Egress)
	}
	if len(out.Ingress) == 0 {
		t.Error("the gateway ingress must be kept")
	}
}

// C: the credential switch injects a Secret reference into the environment.
func TestCredentialEnv(t *testing.T) {
	ann := map[string]string{AnnotationCredentialEnv: "MCP_TOKEN=canary-secret/token"}
	out, cond, enforced := Apply(agentWith(ann), baseNetwork(), true)
	if cond.Status != metav1.ConditionTrue {
		t.Fatalf("condition = %+v", cond)
	}
	if !enforced {
		t.Error("the credential switch alone must not change egress")
	}
	e := hasEnv(out.Env, "MCP_TOKEN")
	if e == nil || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
		t.Fatalf("the credential env var was not injected: %+v", out.Env)
	}
	if e.ValueFrom.SecretKeyRef.Name != "canary-secret" || e.ValueFrom.SecretKeyRef.Key != "token" {
		t.Errorf("wrong secret reference: %+v", e.ValueFrom.SecretKeyRef)
	}
}

// A malformed annotation is reported, not silently ignored, and nothing changes.
func TestInvalidCredentialAnnotation(t *testing.T) {
	for _, raw := range []string{"no-equals", "ENV=badref", "=secret/key", "ENV=/key", "ENV=secret/"} {
		ann := map[string]string{AnnotationCredentialEnv: raw}
		out, cond, enforced := Apply(agentWith(ann), baseNetwork(), true)
		if cond.Status != metav1.ConditionFalse || cond.Reason != "InvalidAnnotation" {
			t.Errorf("%q: condition = %+v", raw, cond)
		}
		if !enforced || hasEnv(out.Env, "ENV") != nil {
			t.Errorf("%q: the network must be untouched on a bad annotation", raw)
		}
	}
}
