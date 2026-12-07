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

// Command secret-sync copies the credentials of mcp connectors and model
// providers from OpenBao into Secrets of the platform namespace, which is the
// only place the gateway can take them from (see internal/secretsync for the
// trade-off). It is the only platform component that writes Secrets, and it
// writes nowhere else.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/secrets/openbao"
	"github.com/pabpereza/atalaya/internal/secretsync"
)

func main() {
	var bao openbao.Config
	flag.StringVar(&bao.Address, "openbao-address", "http://openbao.openbao.svc:8200", "base URL of OpenBao")
	flag.StringVar(&bao.Role, "openbao-role", "atalaya-secret-sync", "Kubernetes auth role of this component in OpenBao")
	flag.StringVar(&bao.AuthMount, "openbao-auth-mount", "kubernetes", "mount of the Kubernetes auth method in OpenBao")
	flag.StringVar(&bao.TokenFile, "openbao-token-file", "/var/run/secrets/openbao/token", "ServiceAccount token to log in to OpenBao with")
	namespace := flag.String("platform-namespace", os.Getenv("POD_NAMESPACE"), "namespace of the gateway, where the copies are written")
	interval := flag.Duration("interval", 30*time.Second, "how often every credential is read again (rotations arrive within this time)")
	metricsAddr := flag.String("metrics-bind-address", ":9090", "address of the metrics and health endpoints")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	fatal := func(msg string, err error) {
		log.Error(msg, "error", err.Error())
		os.Exit(1)
	}
	if *namespace == "" {
		log.Error("--platform-namespace (or POD_NAMESPACE) is required")
		os.Exit(1)
	}
	store, err := openbao.New(bao)
	if err != nil {
		fatal("configuring OpenBao", err)
	}

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme} {
		if err := add(scheme); err != nil {
			fatal("building scheme", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg := ctrl.GetConfigOrDie()
	informers, err := cache.New(cfg, cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		fatal("creating cache", err)
	}
	writer, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fatal("creating client", err)
	}

	// A change to a connector or a provider is synced at once; the timer
	// catches what changed in OpenBao.
	changed := make(chan struct{}, 1)
	trigger := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	for _, obj := range []client.Object{&atalayav1.Connector{}, &atalayav1.ModelProvider{}} {
		informer, err := informers.GetInformer(ctx, obj)
		if err != nil {
			fatal("watching the cluster", err)
		}
		if _, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc: func(any) { trigger() }, UpdateFunc: func(any, any) { trigger() }, DeleteFunc: func(any) { trigger() },
		}); err != nil {
			fatal("watching the cluster", err)
		}
	}
	go func() {
		if err := informers.Start(ctx); err != nil {
			fatal("running cache", err)
		}
	}()

	registry := prometheus.NewRegistry()
	passes := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "atalaya_secret_sync_passes_total", Help: "Sync passes, by outcome.",
	}, []string{"outcome"})
	failing := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "atalaya_secret_sync_failing_credentials", Help: "Credentials that could not be synced in the last pass.",
	})
	registry.MustRegister(passes, failing)
	var ready atomic.Bool
	admin := http.NewServeMux()
	admin.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	admin.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	admin.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "not in sync", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	go func() {
		if err := (&http.Server{Addr: *metricsAddr, Handler: admin, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe(); err != nil {
			fatal("serving metrics", err)
		}
	}()

	if !informers.WaitForCacheSync(ctx) {
		return
	}
	ready.Store(true)
	syncer := &secretsync.Syncer{Reader: informers, Client: writer, Namespace: *namespace, Store: store, Log: log}
	log.Info("secret-sync running", "namespace", *namespace, "interval", interval.String(), "openbao", bao.Address)
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		failed, err := syncer.Sync(ctx)
		switch {
		case err != nil:
			passes.WithLabelValues("error").Inc()
			log.Error("sync pass failed", "error", err.Error())
		case failed > 0:
			passes.WithLabelValues("partial").Inc()
		default:
			passes.WithLabelValues("ok").Inc()
		}
		failing.Set(float64(failed))
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-changed:
			// Several events of one change arrive together: let them settle.
			time.Sleep(200 * time.Millisecond)
		}
	}
}
