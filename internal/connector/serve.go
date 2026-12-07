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

package connector

import (
	"context"
	"errors"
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
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/secrets/openbao"
)

// Flags are the command-line options every connector process shares.
type Flags struct {
	Listen, MetricsAddr string
	OpenBao             openbao.Config
	// Audit says where the audit trail is kept: audit.ModeLog or audit.ModePostgres.
	Audit string
}

// Register adds the shared flags; role is the default OpenBao role.
func (f *Flags) Register(fs *flag.FlagSet, role string) {
	fs.StringVar(&f.Listen, "listen", ":8080", "address of the MCP endpoint the gateway calls")
	fs.StringVar(&f.MetricsAddr, "metrics-bind-address", ":9090", "address of the metrics and health endpoints")
	fs.StringVar(&f.OpenBao.Address, "openbao-address", "http://openbao.openbao.svc:8200", "base URL of OpenBao")
	fs.StringVar(&f.OpenBao.Role, "openbao-role", role, "Kubernetes auth role of this component in OpenBao")
	fs.StringVar(&f.OpenBao.AuthMount, "openbao-auth-mount", "kubernetes", "mount of the Kubernetes auth method in OpenBao")
	fs.StringVar(&f.OpenBao.TokenFile, "openbao-token-file", "/var/run/secrets/openbao/token", "ServiceAccount token to log in to OpenBao with (audience of OpenBao)")
	fs.StringVar(&f.Audit, "audit", audit.ModeLog, "where the audit trail is kept: \"log\" (the process's output only) or \"postgres\" (the database named by "+audit.DSNEnvVar+", with a copy in the output)")
}

// AuditTrail opens the audit trail of a connector process: the
// database if configured, and always stdout, one JSON object per line. With
// "postgres", a call whose record cannot be written to the database is
// refused or its answer withheld: the connector fails closed on its trail.
func (f Flags) AuditTrail(source string, log *slog.Logger, reg prometheus.Registerer) audit.Sink {
	sink, _, err := audit.Open(context.Background(), f.Audit, source, os.Stdout, reg)
	if err != nil {
		log.Error("audit trail not available: calls will be refused until it is", "error", err.Error())
	} else {
		log.Info("audit trail", "mode", f.Audit)
	}
	return sink
}

// Serve runs a connector process until it is told to stop: a watch on the
// Connector objects, the MCP endpoint and the metrics and health endpoints.
// build makes the backend once the logger and the metrics registry exist.
func Serve(f Flags, build func(log *slog.Logger, reg prometheus.Registerer) (Backend, error)) int {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	fail := func(msg string, err error) int {
		log.Error(msg, "error", err.Error())
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		return fail("building scheme", err)
	}
	informers, err := cache.New(ctrl.GetConfigOrDie(), cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		return fail("creating cache", err)
	}
	if _, err := informers.GetInformer(ctx, &atalayav1.Connector{}); err != nil {
		return fail("watching connectors", err)
	}
	var ready atomic.Bool
	go func() {
		if err := informers.Start(ctx); err != nil {
			log.Error("running cache", "error", err.Error())
			stop()
		}
	}()
	go func() {
		if informers.WaitForCacheSync(ctx) {
			ready.Store(true)
			log.Info("connectors in sync: serving")
		}
	}()

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	backend, err := build(log, registry)
	if err != nil {
		return fail("starting the connector", err)
	}
	server := &Server{
		Get: func(ctx context.Context, name string) (*atalayav1.Connector, error) {
			if !ready.Load() {
				return nil, errors.New("not in sync yet")
			}
			var c atalayav1.Connector
			return &c, informers.Get(ctx, client.ObjectKey{Name: name}, &c)
		},
		Backend: backend, Metrics: NewMetrics(registry), Log: log,
	}

	admin := http.NewServeMux()
	admin.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	admin.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	admin.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "connectors not in sync", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	adminServer := &http.Server{Addr: f.MetricsAddr, Handler: admin, ReadHeaderTimeout: 5 * time.Second}
	mcpServer := &http.Server{Addr: f.Listen, Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 2)
	go func() { errs <- adminServer.ListenAndServe() }()
	go func() { errs <- mcpServer.ListenAndServe() }()
	log.Info("connector listening", "type", string(backend.Type()), "listen", f.Listen, "metrics", f.MetricsAddr)
	code := 0
	select {
	case err := <-errs:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			code = fail("serving", err)
		}
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = mcpServer.Shutdown(shutdown)
	_ = adminServer.Shutdown(shutdown)
	return code
}
