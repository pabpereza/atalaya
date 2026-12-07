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

// Command operator reconciles the Atalaya API into the cluster.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/controller"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/network/cilium"
	"github.com/pabpereza/atalaya/internal/network/standard"
	"github.com/pabpereza/atalaya/internal/provider/agentsandbox"
)

func main() {
	var metricsAddr, probeAddr, networkProvider, gatewayKind, platformNamespace string
	var leaderElect, enableAblation bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "metrics address (0 disables it)")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "health probe address")
	flag.BoolVar(&leaderElect, "leader-elect", false, "enable leader election")
	flag.StringVar(&networkProvider, "network-provider", standard.Name, "network provider that closes the sandboxes' network: \"standard\" (any CNI that enforces NetworkPolicy, with the egress proxy) or \"cilium\" (filtering on the node; needs Cilium as the CNI and the RBAC of config/network-cilium)")
	flag.StringVar(&gatewayKind, "gateway", agentgateway.Name, "gateway that carries the calls to tools and models: \"agentgateway\", or \"none\" to run without one")
	flag.StringVar(&platformNamespace, "platform-namespace", envOr("POD_NAMESPACE", "atalaya-system"), "namespace of the egress proxy and the gateways")
	flag.BoolVar(&enableAblation, "enable-ablation", false, "EXPERIMENTAL and dangerous: honour the per-agent ablation annotations of the layered evaluation (internal/ablation, objective O7), which can turn single protection layers off. Off by default; never set in a real installation")
	var telemetryCollector string
	flag.StringVar(&telemetryCollector, "telemetry-collector", os.Getenv("ATALAYA_TELEMETRY_COLLECTOR"), "OTLP/HTTP collector (host:port) the sandboxes' spans are sent to through the gateway; empty: sandboxes export no telemetry")
	var maxConcurrentReconciles int
	flag.IntVar(&maxConcurrentReconciles, "max-concurrent-reconciles", defaultMaxConcurrentReconciles, "workers of each controller: how many objects of one kind are reconciled at the same time (never the same object twice). 1 reconciles them one after another")
	var runtimeClasses string
	flag.StringVar(&runtimeClasses, "runtime-classes", "", "RuntimeClass of each isolation level of the API, as level=class pairs: \"container=,userspace-kernel=gvisor,microvm=kata\" (the default). An empty class is the cluster's default runtime and only \"container\" may have one; a level that is not listed keeps its default")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	runtimeClassMap, err := agentsandbox.ParseRuntimeClasses(runtimeClasses)
	if err != nil {
		setupLog.Error(err, "reading --runtime-classes")
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme, agentsandbox.AddToScheme} {
		if err := add(scheme); err != nil {
			setupLog.Error(err, "building scheme")
			os.Exit(1)
		}
	}

	controllers, err := controllerConfig(maxConcurrentReconciles)
	if err != nil {
		setupLog.Error(err, "reading --max-concurrent-reconciles")
		os.Exit(1)
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Controller:             controllers,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "operator.atalaya.dev",
	})
	if err != nil {
		setupLog.Error(err, "creating manager")
		os.Exit(1)
	}

	// The gateway: connectors and model providers are served through it, and
	// the sandboxes are told where it is.
	var gw gateway.Gateway
	// The way from the BFF to the agent of each session.
	var sessionRoutes gateway.SessionGateway
	netConfig := standard.DefaultConfig(platformNamespace)
	switch gatewayKind {
	case agentgateway.Name:
		gwConfig := agentgateway.DefaultConfig(platformNamespace)
		gw = &agentgateway.Gateway{Client: mgr.GetClient(), Config: gwConfig}
		netConfig.Gateway, netConfig.GatewayPorts = gwConfig.GatewayName, []int32{gwConfig.Port}
		sessionRoutes = &agentgateway.Sessions{
			Gateway: &agentgateway.Gateway{Client: mgr.GetClient(), Config: gwConfig},
			Caller:  agentgateway.BFFSubject(platformNamespace),
		}
	case "none":
	default:
		setupLog.Error(fmt.Errorf("unknown gateway %q", gatewayKind), "choosing gateway")
		os.Exit(1)
	}

	var net network.NetworkProvider
	switch networkProvider {
	case standard.Name:
		// Uncached reader: the operator only needs to get one Service by name.
		net = &standard.Provider{Reader: mgr.GetAPIReader(), Config: netConfig}
	case cilium.Name:
		// Filtering on the node, with Cilium's own policies.
		if err := cilium.Available(mgr.GetRESTMapper()); err != nil {
			setupLog.Error(err, "choosing network provider")
			os.Exit(1)
		}
		ciliumConfig := cilium.DefaultConfig(platformNamespace)
		ciliumConfig.Gateway, ciliumConfig.GatewayPorts = netConfig.Gateway, netConfig.GatewayPorts
		net = &cilium.Provider{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Scheme: scheme, Config: ciliumConfig}
	default:
		setupLog.Error(fmt.Errorf("unknown network provider %q", networkProvider), "choosing network provider")
		os.Exit(1)
	}

	// Uncached reader for the pod of a sandbox whose agent does not listen
	// yet: one Get by name, and no cache of every pod in the cluster.
	sandboxes := &agentsandbox.Provider{Client: mgr.GetClient(), Scheme: scheme, RuntimeClasses: runtimeClassMap, Reader: mgr.GetAPIReader()}
	if enableAblation {
		setupLog.Info("EXPERIMENTAL ablation is ENABLED: agents may turn protection layers off through annotations (internal/ablation). This must never be a production installation")
	}
	if err := (&controller.AgentReconciler{Client: mgr.GetClient(), Provider: sandboxes, Network: net, Ablation: enableAblation}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up agent controller")
		os.Exit(1)
	}
	if err := (&controller.AgentSessionReconciler{Client: mgr.GetClient(), Provider: sandboxes, Routes: sessionRoutes}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up session controller")
		os.Exit(1)
	}
	if err := (&controller.AgentScheduleReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up schedule controller")
		os.Exit(1)
	}
	if err := (&controller.AgentPolicyReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up agent policy controller")
		os.Exit(1)
	}
	if err := (&controller.PolicyBindingReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up policy binding controller")
		os.Exit(1)
	}
	if err := (&controller.ClusterEgressPolicyReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up cluster egress policy controller")
		os.Exit(1)
	}
	if err := (&controller.ConnectorGrantReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up grant controller")
		os.Exit(1)
	}
	if err := (&controller.ToolApprovalReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "setting up approval controller")
		os.Exit(1)
	}
	if gw != nil {
		if err := (&controller.ConnectorReconciler{Client: mgr.GetClient(), Gateway: gw}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "setting up connector controller")
			os.Exit(1)
		}
		if err := (&controller.ModelProviderReconciler{Client: mgr.GetClient(), Gateway: gw}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "setting up model provider controller")
			os.Exit(1)
		}
		issuer, err := clusterIssuer(mgr.GetConfig())
		if err != nil {
			setupLog.Error(err, "preparing to read the cluster's signing keys")
			os.Exit(1)
		}
		if err := mgr.Add(&controller.GatewayPlatform{
			Gateway: gw, Issuer: issuer, Audience: agentsandbox.GatewayAudience, Log: ctrl.Log.WithName("gateway"),
		}); err != nil {
			setupLog.Error(err, "setting up the gateway")
			os.Exit(1)
		}
	}
	if sessionRoutes != nil {
		if err := mgr.Add(&controller.SessionRoutes{
			Reader: mgr.GetClient(), Routes: sessionRoutes, Collector: telemetryCollector, Log: ctrl.Log.WithName("session-routes"),
		}); err != nil {
			setupLog.Error(err, "setting up the session routes")
			os.Exit(1)
		}
	}
	_ = mgr.AddHealthzCheck("healthz", healthz.Ping)
	_ = mgr.AddReadyzCheck("readyz", healthz.Ping)

	setupLog.Info("starting operator", "networkProvider", net.Name(), "gateway", gatewayKind, "platformNamespace", platformNamespace,
		"maxConcurrentReconciles", maxConcurrentReconciles, "runtimeClasses", fmt.Sprint(runtimeClassMap))
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "running manager")
		os.Exit(1)
	}
}

// clusterIssuer reads who signs the cluster's ServiceAccount tokens and with
// which keys, from the API server's OIDC discovery endpoints. The gateway
// verifies the sandboxes' tokens with them; it never calls the API server.
func clusterIssuer(cfg *rest.Config) (func(ctx context.Context) (issuer, jwks string, err error), error) {
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	raw := clientset.Discovery().RESTClient()
	return func(ctx context.Context) (string, string, error) {
		discovery, err := raw.Get().AbsPath("/.well-known/openid-configuration").DoRaw(ctx)
		if err != nil {
			return "", "", fmt.Errorf("reading the cluster's OIDC discovery document: %w", err)
		}
		var doc struct {
			Issuer string `json:"issuer"`
		}
		if err := json.Unmarshal(discovery, &doc); err != nil || doc.Issuer == "" {
			return "", "", fmt.Errorf("the cluster's OIDC discovery document names no issuer")
		}
		keys, err := raw.Get().AbsPath("/openid/v1/jwks").DoRaw(ctx)
		if err != nil {
			return "", "", fmt.Errorf("reading the cluster's signing keys: %w", err)
		}
		return doc.Issuer, string(keys), nil
	}, nil
}

// defaultMaxConcurrentReconciles is how many objects each controller
// reconciles at once. A reconcile is a handful of calls to the API server
// and waits for them most of its time, so a few workers per controller cost
// little; with one, a burst of sessions waits in the queue for longer than
// it takes to serve them (experiments/scale).
const defaultMaxConcurrentReconciles = 4

// controllerConfig is the configuration every controller of the manager
// starts with. controller-runtime never reconciles the same object in two
// workers at once, and the reconcilers keep no state between objects, so the
// number of workers changes how soon an object is reconciled and not what
// is written.
func controllerConfig(maxConcurrentReconciles int) (config.Controller, error) {
	if maxConcurrentReconciles < 1 {
		return config.Controller{}, fmt.Errorf("--max-concurrent-reconciles must be at least 1, got %d", maxConcurrentReconciles)
	}
	return config.Controller{MaxConcurrentReconciles: maxConcurrentReconciles}, nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
