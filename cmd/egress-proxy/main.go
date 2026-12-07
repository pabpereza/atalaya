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

// Command egress-proxy is the only way out of the sandboxes with the standard
// network provider: an HTTP proxy with CONNECT.
//
// For every request it identifies the calling pod by its source address,
// follows it to the session that claimed it, applies the AgentPolicies that
// PolicyBindings bind to the session's agent (deny rules first)
// under the ceiling of the ClusterEgressPolicies,
// resolves the name itself, refuses internal addresses and logs the decision.
// Everything it knows comes from watches on the API server, so it holds no
// state and a change in the cluster takes effect on the next connection.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/egress"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/provider/agentsandbox"
)

// clusterAddressIndex indexes pods and services by every address they hold,
// node addresses included, so that the proxy never connects into the cluster.
const clusterAddressIndex = "atalaya.clusterAddress"

// policies reads the policies from the cache.
type policies struct{ reader client.Reader }

func (p policies) For(ctx context.Context, caller identity.Caller) (egress.Rules, egress.Ceiling, error) {
	var namespaced atalayav1.AgentPolicyList
	if err := p.reader.List(ctx, &namespaced, client.InNamespace(caller.Namespace)); err != nil {
		return egress.Rules{}, egress.Ceiling{}, err
	}
	var bindings atalayav1.PolicyBindingList
	if err := p.reader.List(ctx, &bindings, client.InNamespace(caller.Namespace)); err != nil {
		return egress.Rules{}, egress.Ceiling{}, err
	}
	var cluster atalayav1.ClusterEgressPolicyList
	if err := p.reader.List(ctx, &cluster); err != nil {
		return egress.Rules{}, egress.Ceiling{}, err
	}
	return egress.AgentRules(namespaced.Items, bindings.Items, caller.AgentLabels), egress.BuildCeiling(cluster.Items), nil
}

func main() {
	listen := flag.String("listen", ":3128", "address the proxy listens on")
	metricsAddr := flag.String("metrics-bind-address", ":9090", "address of the metrics and health endpoints")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	fatal := func(msg string, err error) {
		log.Error(msg, "error", err.Error())
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme, agentsandbox.AddToScheme} {
		if err := add(scheme); err != nil {
			fatal("building scheme", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	informers, err := cache.New(ctrl.GetConfigOrDie(), cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		fatal("creating cache", err)
	}
	if err := identity.IndexPods(ctx, informers); err != nil {
		fatal("indexing pods", err)
	}
	if err := informers.IndexField(ctx, &corev1.Pod{}, clusterAddressIndex, func(o client.Object) []string {
		pod := o.(*corev1.Pod)
		var out []string
		for _, ip := range pod.Status.PodIPs {
			out = append(out, ip.IP)
		}
		for _, ip := range pod.Status.HostIPs {
			out = append(out, ip.IP)
		}
		if pod.Status.HostIP != "" {
			out = append(out, pod.Status.HostIP)
		}
		return out
	}); err != nil {
		fatal("indexing pod addresses", err)
	}
	if err := informers.IndexField(ctx, &corev1.Service{}, clusterAddressIndex, func(o client.Object) []string {
		svc := o.(*corev1.Service)
		return append(append([]string(nil), svc.Spec.ClusterIPs...), svc.Spec.ExternalIPs...)
	}); err != nil {
		fatal("indexing service addresses", err)
	}
	// Start every watch now: the proxy is not ready, and denies everything,
	// until all of them are in sync.
	watched := append([]client.Object{
		&corev1.Pod{}, &corev1.Service{}, &atalayav1.Agent{}, &atalayav1.AgentSession{},
		&atalayav1.AgentPolicy{}, &atalayav1.PolicyBinding{}, &atalayav1.ClusterEgressPolicy{},
	}, agentsandbox.ClaimObjects()...)
	for _, obj := range watched {
		if _, err := informers.GetInformer(ctx, obj); err != nil {
			fatal("watching the cluster", err)
		}
	}
	var ready atomic.Bool
	go func() {
		if err := informers.Start(ctx); err != nil {
			fatal("running cache", err)
		}
	}()
	go func() {
		if informers.WaitForCacheSync(ctx) {
			ready.Store(true)
			log.Info("caches in sync: serving")
		}
	}()

	apiServer, _ := netip.ParseAddr(os.Getenv("KUBERNETES_SERVICE_HOST"))
	isCluster := func(a netip.Addr) bool {
		if apiServer.IsValid() && a == apiServer.Unmap() {
			return true
		}
		match := client.MatchingFields{clusterAddressIndex: a.String()}
		var pods corev1.PodList
		var services corev1.ServiceList
		// An index that cannot be read counts as a match: fail closed.
		if err := informers.List(context.Background(), &pods, match, client.Limit(1)); err != nil || len(pods.Items) > 0 {
			return true
		}
		if err := informers.List(context.Background(), &services, match, client.Limit(1)); err != nil || len(services.Items) > 0 {
			return true
		}
		return false
	}

	resolver := &net.Resolver{PreferGo: true}
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	proxy := &egress.Proxy{
		Ready:    ready.Load,
		Identify: (&identity.Resolver{Reader: informers, SessionOfPod: agentsandbox.SessionOfPod}).ByIP,
		Policies: policies{informers},
		Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			// The trailing dot makes the name absolute: the search domains
			// of the proxy's own pod must not turn it into a cluster name.
			return resolver.LookupNetIP(ctx, "ip", host+".")
		},
		IsCluster: isCluster,
		Log:       log,
		Metrics:   egress.NewMetrics(registry),
		// See audit.go: the audit trail and the trace of each request.
		Audit:  auditTrail(ctx, log, registry),
		Tracer: tracer(ctx, log),
	}

	admin := http.NewServeMux()
	admin.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	admin.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	admin.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "caches not in sync", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	adminServer := &http.Server{Addr: *metricsAddr, Handler: admin, ReadHeaderTimeout: 5 * time.Second}
	proxyServer := &http.Server{Addr: *listen, Handler: proxy, ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 2)
	go func() { errs <- adminServer.ListenAndServe() }()
	go func() { errs <- proxyServer.ListenAndServe() }()
	log.Info("egress proxy listening", "listen", *listen, "metrics", *metricsAddr)

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			fatal("serving", err)
		}
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = proxyServer.Shutdown(shutdown)
	_ = adminServer.Shutdown(shutdown)
}
