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

// Package standard is the NetworkProvider for any CNI that enforces the
// Kubernetes NetworkPolicy API. The sandboxes of an agent
// share one fixed policy: they can only reach the egress proxy and the
// gateways in the platform namespace. There is no DNS rule: the proxy is
// addressed by its ClusterIP and resolves names itself. What each session
// may reach is decided in the proxy, not in the cluster network.
package standard

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/pkgmirror"
)

// Name of the provider.
const Name = "standard"

// Config locates the platform components the sandboxes may reach.
type Config struct {
	// PlatformNamespace is where the egress proxy and the gateways run.
	PlatformNamespace string
	// ProxyService is the Service of the egress proxy in that namespace.
	ProxyService string
	// ProxyPort is the port of the proxy, on the Service and on its pods.
	ProxyPort int32
	// GatewayPorts are the ports of the gateway pods the sandboxes may call.
	GatewayPorts []int32
	// Gateway is the Service of the platform's gateway in that namespace, on
	// the first of GatewayPorts. Sandboxes get its address, and are not
	// created while it has none. Empty: the platform runs without a gateway.
	Gateway string
	// GatewayServices are Services in the platform namespace that the agent
	// calls directly; their ClusterIPs are added to NO_PROXY when they exist.
	GatewayServices []string
	// NoProxy are extra NO_PROXY entries.
	NoProxy []string
	// PackageMirrorService is the Service of the package mirror in the
	// platform namespace, on PackageMirrorPort. The mirror is optional: while
	// the Service does not exist the sandboxes get nothing of it. Empty: the
	// mirror is never used.
	PackageMirrorService string
	PackageMirrorPort    int32
}

// DefaultConfig is the layout of config/default.
func DefaultConfig(platformNamespace string) Config {
	return Config{
		PlatformNamespace: platformNamespace,
		ProxyService:      "atalaya-egress-proxy",
		ProxyPort:         3128,
		GatewayPorts:      []int32{8080},

		PackageMirrorService: network.PackageMirrorService,
		PackageMirrorPort:    network.PackageMirrorPort,
	}
}

// Provider renders the fixed network of the sandboxes.
type Provider struct {
	// Reader reads Services; an uncached reader is enough.
	Reader client.Reader
	Config Config
}

var _ network.NetworkProvider = (*Provider)(nil)

// The operator reads the proxy, gateway and package mirror Services, and only in the platform namespace.
// +kubebuilder:rbac:groups="",namespace=atalaya-system,resources=services,verbs=get

func (p *Provider) Name() string { return Name }

// EnsureAgent has nothing to create: the policy travels in the sandbox template.
func (p *Provider) EnsureAgent(context.Context, *atalayav1.Agent) error { return nil }

func (p *Provider) AgentObjects() []client.Object { return nil }

func (p *Provider) clusterIP(ctx context.Context, service string) (netip.Addr, error) {
	var svc corev1.Service
	if err := p.Reader.Get(ctx, types.NamespacedName{Namespace: p.Config.PlatformNamespace, Name: service}, &svc); err != nil {
		return netip.Addr{}, err
	}
	ip, err := netip.ParseAddr(svc.Spec.ClusterIP)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("service %s/%s has no ClusterIP", p.Config.PlatformNamespace, service)
	}
	return ip, nil
}

// SandboxNetwork fails while the egress proxy has no address: without it the
// agent would have no way out and, worse, no proxy variables.
func (p *Provider) SandboxNetwork(ctx context.Context, _ *atalayav1.Agent) (network.SandboxNetwork, error) {
	proxyIP, err := p.clusterIP(ctx, p.Config.ProxyService)
	if err != nil {
		return network.SandboxNetwork{}, fmt.Errorf("egress proxy: %w", err)
	}
	proxyURL := "http://" + net.JoinHostPort(proxyIP.String(), strconv.Itoa(int(p.Config.ProxyPort)))

	noProxy := []string{"localhost", "127.0.0.1", "::1", ".svc", ".cluster.local"}
	var gatewayURL string
	if p.Config.Gateway != "" {
		if len(p.Config.GatewayPorts) == 0 {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: no gateway port configured", p.Config.Gateway)
		}
		ip, err := p.clusterIP(ctx, p.Config.Gateway)
		if err != nil {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: %w", p.Config.Gateway, err)
		}
		// The gateway is called directly, not through the egress proxy.
		noProxy = append(noProxy, ip.String())
		gatewayURL = "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(int(p.Config.GatewayPorts[0])))
	}
	for _, name := range p.Config.GatewayServices {
		ip, err := p.clusterIP(ctx, name)
		if apierrors.IsNotFound(err) {
			continue // the gateway is not installed (yet)
		}
		if err != nil {
			return network.SandboxNetwork{}, fmt.Errorf("gateway %s: %w", name, err)
		}
		noProxy = append(noProxy, ip.String())
	}
	// The package mirror, when it is installed, is called directly as well.
	mirrorURL, err := network.PackageMirrorURL(ctx, p.Reader, p.Config.PlatformNamespace, p.Config.PackageMirrorService, p.Config.PackageMirrorPort)
	if err != nil {
		return network.SandboxNetwork{}, err
	}
	if mirrorURL != nil {
		noProxy = append(noProxy, mirrorURL.Hostname())
	}
	noProxy = append(noProxy, p.Config.NoProxy...)

	var env []corev1.EnvVar
	for _, name := range network.ProxyEnvVars {
		env = append(env, corev1.EnvVar{Name: name, Value: proxyURL})
	}
	for _, name := range network.NoProxyEnvVars {
		env = append(env, corev1.EnvVar{Name: name, Value: strings.Join(noProxy, ",")})
	}

	if gatewayURL != "" {
		env = append(env, corev1.EnvVar{Name: network.GatewayURLEnvVar, Value: gatewayURL})
	}

	gateways := p.component(atalayav1.ComponentGateway)
	egress := []networkingv1.NetworkPolicyEgressRule{
		{To: p.component(atalayav1.ComponentEgressProxy), Ports: tcpPorts(p.Config.ProxyPort)},
		{To: gateways, Ports: tcpPorts(p.Config.GatewayPorts...)},
	}
	if mirrorURL != nil {
		env = append(env, pkgmirror.SandboxEnv(mirrorURL.String())...)
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{
			To: p.component(atalayav1.ComponentPackageMirror), Ports: tcpPorts(p.Config.PackageMirrorPort),
		})
	}
	return network.SandboxNetwork{
		// Only the gateways may open connections to the agent (A2A).
		Ingress: []networkingv1.NetworkPolicyIngressRule{{From: gateways}},
		Egress:  egress,
		Env:     env,
	}, nil
}

// component selects the pods of one platform component in the platform namespace.
func (p *Provider) component(name string) []networkingv1.NetworkPolicyPeer {
	return []networkingv1.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: p.Config.PlatformNamespace}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{atalayav1.LabelComponent: name}},
	}}
}

func tcpPorts(ports ...int32) []networkingv1.NetworkPolicyPort {
	var out []networkingv1.NetworkPolicyPort
	for _, port := range ports {
		out = append(out, networkingv1.NetworkPolicyPort{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(port))})
	}
	return out
}
