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

// Command bff is the backend of the consoles.
//
// It serves, over TLS on one port:
//
//	/apis/console.atalaya.dev/v1alpha1/...  the API of docs/bff-api.md as an aggregated API of the
//	                                        cluster: the Headlamp plugin reaches it through the
//	                                        API server, which authenticates the user
//	/api/v1/...                             the same API for the standalone web console, which
//	                                        sends the user's Kubernetes token
//	/k8s/...                                the Kubernetes API, passed through with that token
//	/, /assets/...                          the web console itself
//
// Every request is authorized as the user who makes it (SubjectAccessReview
// on agentsessions). The BFF is also the A2A client of every session: it
// carries the users' messages to the agents through the gateway, keeps the
// conversations in PostgreSQL and reports the state of each task to the
// operator, which is the only writer of a session's status.
package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/bff"
	"github.com/pabpereza/atalaya/internal/conversation"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	namespace := envOr("POD_NAMESPACE", "atalaya-system")
	listen := flag.String("listen", ":8443", "address of the HTTPS listener (API, web console and Kubernetes pass-through)")
	metricsAddr := flag.String("metrics-bind-address", ":9090", "address of the metrics and health endpoints (plain HTTP)")
	certFile := flag.String("tls-cert-file", "", "serving certificate; empty: a self-signed one, whose CA is published in the APIService")
	keyFile := flag.String("tls-key-file", "", "key of the serving certificate")
	apiService := flag.String("apiservice", "v1alpha1."+bff.APIGroup, "APIService to publish the CA of a self-signed certificate in; empty: none")
	serviceName := flag.String("service-name", "atalaya-bff", "name of the BFF's Service, for the self-signed certificate")
	staticDir := flag.String("static-dir", filepath.Join(envOr("KO_DATA_PATH", "/var/run/ko"), "console"), "directory with the built web console")
	gatewayURL := flag.String("gateway-url", envOr("ATALAYA_GATEWAY_URL", "http://atalaya-gateway."+namespace+".svc:8080"), "address of the platform's gateway, where the session routes are")
	gatewayToken := flag.String("gateway-token-file", "/var/run/atalaya/gateway/token", "file with the BFF's token for the gateway (projected, with the gateways' audience)")
	auditMode := flag.String("audit", audit.ModePostgres, "\"postgres\": audit trail and conversations in the database named by "+audit.DSNEnvVar+"; \"log\": audit trail on stdout and conversations in memory (development)")
	prometheusURL := flag.String("prometheus-url", os.Getenv("PROMETHEUS_URL"), "Prometheus, for the predefined queries")
	lokiURL := flag.String("loki-url", os.Getenv("LOKI_URL"), "Loki, for the predefined queries")
	var network networkOptions
	flag.StringVar(&network.Source, "network-source", envOr("ATALAYA_NETWORK_SOURCE", bff.NetworkSourceProxy), "where the Network view's data comes from: \"proxy\" (the egress proxy's log and metrics: the standard network provider) or \"hubble\" (the flows of Hubble Relay: the Cilium network provider)")
	flag.StringVar(&network.HubbleRelay, "hubble-relay", envOr("ATALAYA_HUBBLE_RELAY", "hubble-relay.kube-system.svc:80"), "address of Hubble Relay (gRPC), with --network-source=hubble")
	flag.StringVar(&network.HubbleCAFile, "hubble-ca-file", "", "CA that signed Hubble Relay's certificate; empty: cleartext")
	flag.StringVar(&network.HubbleServerName, "hubble-server-name", "", "name to check in Hubble Relay's certificate, when it is not the address's")
	flag.StringVar(&network.DNSNamespace, "cluster-dns-namespace", "kube-system", "namespace of the cluster DNS: what a sandbox may send there is not reported as egress")
	flag.StringVar(&network.GeoDatabase, "geo-database", os.Getenv("ATALAYA_GEO_DATABASE"), "path of a geolocation database in MaxMind DB format with city records (docs/bff-api.md); empty: destinations carry no location and the map is not drawn")
	flag.StringVar(&network.GeoOrigin, "geo-origin", os.Getenv("ATALAYA_GEO_ORIGIN"), "where the cluster's connections leave from, for the map: \"<latitude>,<longitude>[,<label>]\"; empty: none")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler()))
	fatal := func(msg string, err error) {
		log.Error(msg, "error", err.Error())
		os.Exit(1)
	}
	ctx := ctrl.SetupSignalHandler()

	shutdownTelemetry, err := telemetry.Setup(ctx, telemetry.Options{Service: "atalaya-bff"})
	if err != nil {
		log.Warn("tracing is off", "error", err.Error())
		shutdownTelemetry = func(context.Context) error { return nil }
	}

	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		fatal("building scheme", err)
	}
	cfg := ctrl.GetConfigOrDie()
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		fatal("creating client", err)
	}
	writer, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fatal("creating client", err)
	}
	informers, err := cache.New(cfg, cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		fatal("creating cache", err)
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	// The audit trail and the conversations.
	trail, db, err := audit.Open(ctx, *auditMode, "bff", os.Stderr, registry)
	if err != nil {
		log.Error("audit trail not available: messages and cancellations will be refused until it is", "error", err.Error())
	}
	hub := &bff.Hub{}
	var store conversation.Store
	var reader bff.Trail
	if db != nil {
		pg := &conversation.Postgres{Pool: db.Pool()}
		store, reader = pg, db
		// The database announces every new entry; the streams are told.
		go audit.Listen(ctx, db.Pool(), conversation.NotifyChannel, nil, func(id int64) {
			if key, ok, err := pg.Session(ctx, id); err == nil && ok {
				hub.NotifyConversation(key)
			}
		})
		go audit.Listen(ctx, db.Pool(), audit.NotifyChannel, hub.NotifyAudit, func(int64) { hub.NotifyAudit() })
	} else {
		memory := &conversation.Memory{}
		memory.Changed = func(id int64) {
			if key, ok, _ := memory.Session(ctx, id); ok {
				hub.NotifyConversation(key)
			}
		}
		store = memory
		log.Warn("conversations are kept in memory: they are lost when this process stops")
	}

	// The A2A client of the sessions.
	base := strings.TrimRight(*gatewayURL, "/")
	streams := &http.Client{} // no timeout: a task's stream lasts as long as the task
	sessions := &bff.Sessions{
		Reader: informers,
		Report: func(ctx context.Context, namespace, name string, annotations map[string]string) error {
			patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": annotations}})
			obj := &atalayav1.AgentSession{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
			return writer.Patch(ctx, obj, client.RawPatch(types.MergePatchType, patch))
		},
		Store: store,
		Agent: func(namespace, name string) *a2a.Client {
			return &a2a.Client{
				URL:  base + gateway.SessionPath(namespace, name) + "/",
				HTTP: streams,
				Prepare: func(ctx context.Context, r *http.Request) error {
					token, err := os.ReadFile(*gatewayToken)
					if err != nil {
						return fmt.Errorf("the BFF has no token for the gateway: %w", err)
					}
					r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
					telemetry.Inject(ctx, r.Header)
					return nil
				},
			}
		},
		Audit: trail,
		Log:   log,
	}

	sessionInformer, err := informers.GetInformer(ctx, &atalayav1.AgentSession{})
	if err != nil {
		fatal("watching sessions", err)
	}
	_, _ = sessionInformer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { sessions.ObserveSession(o.(*atalayav1.AgentSession)) },
		UpdateFunc: func(_, o any) { sessions.ObserveSession(o.(*atalayav1.AgentSession)) },
		DeleteFunc: func(o any) {
			if t, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
				o = t.Obj
			}
			if s, ok := o.(*atalayav1.AgentSession); ok {
				sessions.ForgetSession(s)
			}
		},
	})
	approvalInformer, err := informers.GetInformer(ctx, &atalayav1.ToolApproval{})
	if err != nil {
		fatal("watching approvals", err)
	}
	_, _ = approvalInformer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { sessions.ObserveApproval(o.(*atalayav1.ToolApproval)) },
		UpdateFunc: func(_, o any) { sessions.ObserveApproval(o.(*atalayav1.ToolApproval)) },
	})
	go sessions.Run(ctx)
	go func() {
		if err := informers.Start(ctx); err != nil {
			fatal("running cache", err)
		}
	}()
	var ready atomic.Bool
	go func() {
		if informers.WaitForCacheSync(ctx) {
			ready.Store(true)
			log.Info("caches in sync")
		}
	}()

	// Who is asking: the API server's front proxy, or the user's token.
	var frontProxy atomic.Pointer[bff.FrontProxy]
	loadFrontProxy := func() {
		cm, err := clientset.CoreV1().ConfigMaps("kube-system").Get(ctx, "extension-apiserver-authentication", metav1.GetOptions{})
		if err != nil {
			log.Warn("reading the front proxy settings: requests through the API server are refused until they are known", "error", err.Error())
			return
		}
		fp, err := bff.ParseFrontProxy(cm.Data)
		if err != nil {
			log.Warn("front proxy settings", "error", err.Error())
			return
		}
		frontProxy.Store(fp)
	}
	loadFrontProxy()
	go func() {
		for {
			select {
			case <-time.After(time.Minute): // follows a rotation of the front proxy CA
				loadFrontProxy()
			case <-ctx.Done():
				return
			}
		}
	}()

	// The Kubernetes API for the web console: the user's token and nothing of the BFF's.
	apiServer, err := url.Parse(cfg.Host)
	if err != nil {
		fatal("address of the API server", err)
	}
	anonymous := &rest.Config{Host: cfg.Host, TLSClientConfig: rest.TLSClientConfig{CAFile: cfg.CAFile, CAData: cfg.CAData, ServerName: cfg.ServerName}}
	passThrough, err := rest.TransportFor(anonymous)
	if err != nil {
		fatal("transport to the API server", err)
	}

	// The Network view: the egress proxy's record, or Hubble's flows.
	network.PlatformNamespace = namespace
	registry.MustRegister(&bff.SessionCollector{Reader: informers})
	networkSource, places, err := setupNetwork(ctx, network, &bff.SessionResolver{Reader: informers}, registry, log)
	if err != nil {
		fatal("network view", err)
	}

	server := &bff.Server{
		Auth:      &bff.KubeAuthenticator{FrontProxy: frontProxy.Load, Client: clientset},
		Authz:     &bff.KubeAuthorizer{Client: clientset, Group: bff.PermissionGroup, Resource: bff.PermissionResource},
		Reader:    informers,
		Sessions:  sessions,
		Store:     store,
		Trail:     reader,
		Backends:  &bff.Backends{Prometheus: *prometheusURL, Loki: *lokiURL, HTTP: &http.Client{Timeout: 20 * time.Second}, Network: networkSource, Geo: places},
		Hub:       hub,
		KubeProxy: bff.KubeProxy("/k8s/", apiServer, passThrough),
		Static:    bff.StaticHandler(*staticDir),
		Metrics:   bff.NewMetrics(registry),
		Log:       log,
	}

	// The serving certificate.
	var certificate func() (*tls.Certificate, error)
	if *certFile != "" && *keyFile != "" {
		certificate = func() (*tls.Certificate, error) { // read on every handshake: follows a renewal
			c, err := tls.LoadX509KeyPair(*certFile, *keyFile)
			return &c, err
		}
		if _, err := certificate(); err != nil {
			fatal("serving certificate", err)
		}
	} else {
		names := []string{*serviceName + "." + namespace + ".svc", *serviceName + "." + namespace + ".svc.cluster.local", *serviceName + "." + namespace, *serviceName, "localhost", "127.0.0.1"}
		selfSigned, ca, err := bff.SelfSigned(names, 365*24*time.Hour)
		if err != nil {
			fatal("creating a serving certificate", err)
		}
		certificate = func() (*tls.Certificate, error) { return &selfSigned, nil }
		log.Info("serving with a self-signed certificate", "names", strings.Join(names, ","))
		if *apiService != "" {
			go publishCA(ctx, log, cfg, *apiService, ca)
		}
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
	// No write timeout: event streams and watches stay open.
	httpServer := &http.Server{Addr: *listen, Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		TLSConfig: bff.ServerTLS(certificate), ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug)}

	errs := make(chan error, 2)
	go func() { errs <- adminServer.ListenAndServe() }()
	go func() { errs <- httpServer.ListenAndServeTLS("", "") }()
	log.Info("bff listening", "listen", *listen, "metrics", *metricsAddr, "gateway", base, "audit", *auditMode)

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			fatal("serving", err)
		}
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(stop)
	_ = adminServer.Shutdown(stop)
	_ = shutdownTelemetry(stop)
	if db != nil {
		db.Close()
	}
}

// publishCA tells the API server which CA signed the BFF's certificate, in
// the APIService that points at it, and keeps it so.
func publishCA(ctx context.Context, log *slog.Logger, cfg *rest.Config, name string, ca []byte) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Error("publishing the CA", "error", err.Error())
		return
	}
	resource := dyn.Resource(schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"})
	want := base64.StdEncoding.EncodeToString(ca)
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"caBundle": want}})
	published := false
	for {
		obj, err := resource.Get(ctx, name, metav1.GetOptions{})
		switch {
		case err != nil:
			log.Warn("reading the APIService", "apiservice", name, "error", err.Error())
		default:
			spec, _ := obj.Object["spec"].(map[string]any)
			if current, _ := spec["caBundle"].(string); current != want {
				if _, err := resource.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "atalaya-bff"}); err != nil {
					log.Warn("publishing the CA in the APIService", "apiservice", name, "error", err.Error())
				} else if !published {
					log.Info("CA published in the APIService", "apiservice", name)
					published = true
				}
			}
		}
		select {
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
			return
		}
	}
}
