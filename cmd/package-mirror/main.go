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

// Command package-mirror is the platform's package mirror (internal/pkgmirror):
// where the agents install npm and PyPI packages from, so that no
// AgentPolicy has to open the public registries.
//
// A sandbox reaches it like the other services of the platform, by address
// (the operator sets the registry variables of npm, pip and uv to it). The
// mirror identifies the session by the address of the pod, checks the
// package and its version against its lists (--config), forwards the
// download to the public registry and records it in the audit trail. A
// download that cannot be recorded is refused.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/url"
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
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/pkgmirror"
	"github.com/pabpereza/atalaya/internal/provider/agentsandbox"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// lists holds the policy in force and follows its file: a ConfigMap that
// changes reaches the mounted file without a restart.
type lists struct {
	path    string
	current atomic.Pointer[pkgmirror.Policy]
	stamp   time.Time
	size    int64
}

// load reads the file if it changed. A file that cannot be used leaves the
// lists as they were: a typo must not open what was closed.
func (l *lists) load() (changed bool, err error) {
	info, err := os.Stat(l.path)
	if err != nil {
		return false, err
	}
	if info.ModTime().Equal(l.stamp) && info.Size() == l.size && l.current.Load() != nil {
		return false, nil
	}
	policy, err := pkgmirror.Load(l.path)
	if err != nil {
		return false, err
	}
	l.current.Store(policy)
	l.stamp, l.size = info.ModTime(), info.Size()
	return true, nil
}

func parseURL(name, value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return nil, errors.New("--" + name + " must be an http(s) URL without credentials")
	}
	return u, nil
}

func main() {
	listen := flag.String("listen", ":8080", "address the mirror listens on (plain HTTP: sandboxes reach it by address, inside the cluster)")
	metricsAddr := flag.String("metrics-bind-address", ":9090", "address of the metrics and health endpoints")
	config := flag.String("config", "", "file with the deny-list and the allow-list (YAML; config/package-mirror/packages.yaml). Empty: every package is allowed, and still recorded")
	auditMode := flag.String("audit", audit.ModeLog, "where decisions are kept: \"log\" (the mirror's log only) or \"postgres\" (also the database named by "+audit.DSNEnvVar+"; downloads that cannot be recorded are refused)")
	npmRegistry := flag.String("npm-registry", pkgmirror.DefaultNPMRegistry, "the npm registry the mirror forwards to")
	pypiIndex := flag.String("pypi-index", pkgmirror.DefaultPyPIIndex, "the Python package index (its \"simple\" API) the mirror forwards to")
	pypiFiles := flag.String("pypi-files", pkgmirror.DefaultPyPIFiles, "the host that index serves its files from")
	publicURL := flag.String("public-url", "", "address the sandboxes reach the mirror at, written into the indexes; empty: the address each request came to")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	fatal := func(msg string, err error) {
		log.Error(msg, "error", err.Error())
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	upstreams := map[string]*url.URL{}
	for name, value := range map[string]string{"npm-registry": *npmRegistry, "pypi-index": *pypiIndex, "pypi-files": *pypiFiles} {
		u, err := parseURL(name, value)
		if err != nil {
			fatal("upstream registries", err)
		}
		upstreams[name] = u
	}

	// The lists. A file that is named and cannot be used stops the process:
	// starting without the deny-list would be starting open.
	policy := &lists{path: *config}
	if *config != "" {
		if _, err := policy.load(); err != nil {
			fatal("loading the package lists", err)
		}
		go func() {
			for {
				select {
				case <-time.After(15 * time.Second):
				case <-ctx.Done():
					return
				}
				switch changed, err := policy.load(); {
				case err != nil:
					log.Error("the package lists could not be reloaded: the previous ones stay in force", "error", err.Error())
				case changed:
					log.Info("package lists reloaded", "config", *config)
				}
			}
		}()
	} else {
		log.Warn("no package lists (--config): every package is allowed")
	}

	// Who is calling: the same watch on pods, claims and sessions the egress proxy has.
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme, agentsandbox.AddToScheme} {
		if err := add(scheme); err != nil {
			fatal("building scheme", err)
		}
	}
	informers, err := cache.New(ctrl.GetConfigOrDie(), cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		fatal("creating cache", err)
	}
	if err := identity.IndexPods(ctx, informers); err != nil {
		fatal("indexing pods", err)
	}
	watched := append([]client.Object{&corev1.Pod{}, &atalayav1.Agent{}, &atalayav1.AgentSession{}}, agentsandbox.ClaimObjects()...)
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

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	// The audit trail. No copy on stdout: the mirror's
	// own decision line is that copy.
	var trail audit.Sink
	if *auditMode != audit.ModeLog {
		sink, _, err := audit.Open(ctx, *auditMode, "package-mirror", io.Discard, registry)
		if err != nil {
			log.Error("audit trail not available: downloads will be refused until it is", "error", err.Error())
		} else {
			log.Info("audit trail", "mode", *auditMode)
		}
		trail = sink
	}
	if _, err := telemetry.Setup(ctx, telemetry.Options{Service: "atalaya-package-mirror"}); err != nil {
		log.Warn("tracing is off", "error", err.Error())
	}

	server := &pkgmirror.Server{
		Ready:       ready.Load,
		Identify:    (&identity.Resolver{Reader: informers, SessionOfPod: agentsandbox.SessionOfPod}).ByIP,
		Policy:      policy.current.Load,
		Audit:       trail,
		NPMRegistry: upstreams["npm-registry"], PyPIIndex: upstreams["pypi-index"], PyPIFiles: upstreams["pypi-files"],
		PublicURL: *publicURL,
		HTTP:      pkgmirror.DefaultClient(),
		Log:       log,
		Metrics:   pkgmirror.NewMetrics(registry),
		Tracer:    telemetry.Tracer("package-mirror"),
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
	// No write timeout: a large wheel on a slow link takes what it takes.
	mirrorServer := &http.Server{Addr: *listen, Handler: server, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	errs := make(chan error, 2)
	go func() { errs <- adminServer.ListenAndServe() }()
	go func() { errs <- mirrorServer.ListenAndServe() }()
	log.Info("package mirror listening", "listen", *listen, "metrics", *metricsAddr, "npm", *npmRegistry, "pypi", *pypiIndex, "audit", *auditMode)

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			fatal("serving", err)
		}
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = mirrorServer.Shutdown(shutdown)
	_ = adminServer.Shutdown(shutdown)
}
