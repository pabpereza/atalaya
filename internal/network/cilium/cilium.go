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

// Package cilium is the NetworkProvider for clusters whose CNI is Cilium.
// It is the only package that knows Cilium's API.
//
// What an agent may reach is filtered on the node, not in a proxy:
//
//   - The sandbox template keeps a standard NetworkPolicy, as with the
//     standard provider, that opens only the platform's gateways. It is what
//     keeps a sandbox closed if this provider's own objects are missing.
//   - Each agent that some AgentPolicy bound to it allows anything gets a CiliumNetworkPolicy
//     with the hosts and ports of those policies (toFQDNs), and DNS rules that
//     let its sandboxes resolve exactly those names through the cluster DNS.
//     Cilium adds what its policies allow to what the NetworkPolicy allows.
//   - One CiliumClusterwideNetworkPolicy carries the platform ceiling as deny
//     rules: the ranges that are never a destination and the closed ports.
//
// The egress proxy is not used: sandboxes get no proxy variables and cannot
// reach it. Unlike with the standard provider they do have DNS,
// restricted to the allowed names. Hubble records every flow and DNS query of
// a sandbox with its verdict, including the direct attempts that the standard
// provider drops without a trace.
//
// The policy belongs to the agent, not to the session: it selects every
// sandbox of the agent, also those of its warm pool and of paused sessions.
// See docs/network-providers.md for what that changes.
package cilium

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/egress"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/pkgmirror"
)

// Name of the provider.
const Name = "cilium"

// Config locates what the sandboxes may reach inside the cluster.
type Config struct {
	// PlatformNamespace is where the gateways run.
	PlatformNamespace string
	// Gateway is the Service of the platform's gateway in that namespace, on
	// the first of GatewayPorts. Empty: the platform runs without a gateway.
	Gateway string
	// GatewayPorts are the ports of the gateway pods the sandboxes may call.
	GatewayPorts []int32
	// DNSNamespace and DNSLabels select the pods of the cluster DNS, the only
	// name servers the sandboxes may ask.
	DNSNamespace string
	DNSLabels    map[string]string
	// PackageMirrorService is the Service of the package mirror in the
	// platform namespace, on PackageMirrorPort. The mirror is optional: while
	// the Service does not exist the sandboxes get nothing of it. Empty: the
	// mirror is never used.
	PackageMirrorService string
	PackageMirrorPort    int32
}

// DefaultConfig is the layout of config/default on a cluster whose DNS is
// CoreDNS with its usual labels.
func DefaultConfig(platformNamespace string) Config {
	return Config{
		PlatformNamespace: platformNamespace,
		GatewayPorts:      []int32{8080},
		DNSNamespace:      metav1.NamespaceSystem,
		DNSLabels:         map[string]string{"k8s-app": "kube-dns"},

		PackageMirrorService: network.PackageMirrorService,
		PackageMirrorPort:    network.PackageMirrorPort,
	}
}

// Provider translates the egress policies into Cilium policies.
type Provider struct {
	// Client reads the Atalaya policies and writes the Cilium ones.
	Client client.Client
	// Reader reads Services; an uncached reader is enough.
	Reader client.Reader
	Scheme *runtime.Scheme
	Config Config
}

var (
	_ network.NetworkProvider  = (*Provider)(nil)
	_ network.PolicyTranslator = (*Provider)(nil)
)

func (p *Provider) Name() string { return Name }

// TranslatesEgressPolicies: a change to a policy changes the agents' objects.
func (p *Provider) TranslatesEgressPolicies() bool { return true }

// AgentObjects: the operator watches the policies it generates, so that one
// that is edited or deleted by hand is put back.
func (p *Provider) AgentObjects() []client.Object {
	return []client.Object{newObject(policyGVK, "", "")}
}

// Available tells whether the cluster serves the Cilium kinds this provider
// writes. The operator refuses to start with this provider otherwise.
func Available(mapper meta.RESTMapper) error {
	for _, gvk := range []schema.GroupVersionKind{policyGVK, clusterPolicyGVK} {
		if _, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
			return fmt.Errorf("the cluster does not serve %s (is Cilium its CNI?): %w", gvk, err)
		}
	}
	return nil
}

// SandboxNetwork is the portable part: a NetworkPolicy that opens only the
// gateways. The hosts of the AgentPolicies are opened by EnsureAgent.
func (p *Provider) SandboxNetwork(ctx context.Context, _ *atalayav1.Agent) (network.SandboxNetwork, error) {
	n := network.SandboxNetwork{
		// Only the gateways may open connections to the agent (A2A).
		Ingress: []networkingv1.NetworkPolicyIngressRule{{From: p.gateways()}},
		// Names with a dot are asked as they are, never completed with the
		// cluster's search domains first: the DNS rules only know the names
		// of the policies, and a refused completion would make some resolvers
		// give up before trying the name itself.
		DNSConfig: &corev1.PodDNSConfig{Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr.To("1")}}},
	}
	if len(p.Config.GatewayPorts) > 0 {
		rule := networkingv1.NetworkPolicyEgressRule{To: p.gateways()}
		for _, port := range p.Config.GatewayPorts {
			rule.Ports = append(rule.Ports, networkingv1.NetworkPolicyPort{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(port))})
		}
		n.Egress = []networkingv1.NetworkPolicyEgressRule{rule}
	}
	if p.Config.Gateway != "" {
		if len(p.Config.GatewayPorts) == 0 {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: no gateway port configured", p.Config.Gateway)
		}
		var svc corev1.Service
		key := types.NamespacedName{Namespace: p.Config.PlatformNamespace, Name: p.Config.Gateway}
		if err := p.Reader.Get(ctx, key, &svc); err != nil {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: %w", p.Config.Gateway, err)
		}
		ip, err := netip.ParseAddr(svc.Spec.ClusterIP)
		if err != nil {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: service %s has no ClusterIP", p.Config.Gateway, key)
		}
		n.Env = []corev1.EnvVar{{
			Name:  network.GatewayURLEnvVar,
			Value: "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(int(p.Config.GatewayPorts[0]))),
		}}
	}
	// The package mirror, when it is installed, is one more service of the
	// platform: it is opened in the template's NetworkPolicy, like the
	// gateways, and not in the agent's CiliumNetworkPolicy.
	mirrorURL, err := network.PackageMirrorURL(ctx, p.Reader, p.Config.PlatformNamespace, p.Config.PackageMirrorService, p.Config.PackageMirrorPort)
	if err != nil {
		return network.SandboxNetwork{}, err
	}
	if mirrorURL != nil {
		n.Env = append(n.Env, pkgmirror.SandboxEnv(mirrorURL.String())...)
		n.Egress = append(n.Egress, networkingv1.NetworkPolicyEgressRule{
			To:    p.component(atalayav1.ComponentPackageMirror),
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(p.Config.PackageMirrorPort))}},
		})
	}
	return n, nil
}

// EnsureAgent writes the platform ceiling and the agent's policy, or removes
// the agent's policy when no AgentPolicy leaves it anything to reach.
func (p *Provider) EnsureAgent(ctx context.Context, agent *atalayav1.Agent) error {
	var cluster atalayav1.ClusterEgressPolicyList
	if err := p.Client.List(ctx, &cluster); err != nil {
		return fmt.Errorf("listing ClusterEgressPolicies: %w", err)
	}
	var policies atalayav1.AgentPolicyList
	if err := p.Client.List(ctx, &policies, client.InNamespace(agent.Namespace)); err != nil {
		return fmt.Errorf("listing AgentPolicies: %w", err)
	}
	var bindings atalayav1.PolicyBindingList
	if err := p.Client.List(ctx, &bindings, client.InNamespace(agent.Namespace)); err != nil {
		return fmt.Errorf("listing PolicyBindings: %w", err)
	}
	ceiling := egress.BuildCeiling(cluster.Items)

	// The ceiling first: an agent's hosts are never open without it.
	ceilingObject := newObject(clusterPolicyGVK, "", CeilingName)
	if err := p.apply(ctx, ceilingObject, ceilingSpec(ceiling), nil); err != nil {
		return fmt.Errorf("egress ceiling: %w", err)
	}

	spec, skipped := agentPolicySpec(agent, egress.AgentRules(policies.Items, bindings.Items, atalayav1.EffectiveAgentLabels(agent)), ceiling, p.Config)
	for _, s := range skipped {
		log.FromContext(ctx).Info("egress rule not translated", "detail", s)
	}
	policy := newObject(policyGVK, agent.Namespace, PolicyName(agent.Name))
	if spec == nil {
		if err := p.Client.Delete(ctx, policy); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("removing the agent's policy: %w", err)
		}
		return nil
	}
	if err := p.apply(ctx, policy, spec, agent); err != nil {
		return fmt.Errorf("agent policy: %w", err)
	}
	return nil
}

// apply creates the object or brings it back to the wanted spec, labels and
// owner. It writes only when something differs.
func (p *Provider) apply(ctx context.Context, obj *unstructured.Unstructured, spec map[string]any, owner *atalayav1.Agent) error {
	labels := map[string]string{LabelProvider: Name}
	if owner != nil {
		labels[atalayav1.LabelAgent] = owner.Name
	}
	set := func(o *unstructured.Unstructured) error {
		merged := o.GetLabels()
		if merged == nil {
			merged = map[string]string{}
		}
		for k, v := range labels {
			merged[k] = v
		}
		o.SetLabels(merged)
		o.Object["spec"] = runtime.DeepCopyJSON(spec)
		if owner != nil {
			return controllerutil.SetControllerReference(owner, o, p.Scheme)
		}
		return nil
	}

	existing := newObject(obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName())
	err := p.Client.Get(ctx, client.ObjectKeyFromObject(obj), existing)
	if apierrors.IsNotFound(err) {
		if err := set(obj); err != nil {
			return err
		}
		err := p.Client.Create(ctx, obj)
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		// Another agent's reconcile created it in between (the ceiling is one
		// object for all of them): bring that one to the wanted state.
		if err := p.Client.Get(ctx, client.ObjectKeyFromObject(obj), existing); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	wanted := existing.DeepCopy()
	if err := set(wanted); err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(existing.Object["spec"], wanted.Object["spec"]) &&
		equality.Semantic.DeepEqual(existing.GetLabels(), wanted.GetLabels()) &&
		equality.Semantic.DeepEqual(existing.GetOwnerReferences(), wanted.GetOwnerReferences()) {
		return nil
	}
	return p.Client.Update(ctx, wanted)
}

// gateways selects the gateway pods of the platform namespace.
func (p *Provider) gateways() []networkingv1.NetworkPolicyPeer {
	return p.component(atalayav1.ComponentGateway)
}

// component selects the pods of one platform component in the platform namespace.
func (p *Provider) component(name string) []networkingv1.NetworkPolicyPeer {
	return []networkingv1.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: p.Config.PlatformNamespace}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{atalayav1.LabelComponent: name}},
	}}
}
