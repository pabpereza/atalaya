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

// Command pdp is the policy decision point for tool calls.
//
// The gateway sends it every MCP call through ExtMcp (gRPC) with the claims
// of the caller's verified token. For each call it identifies the session
// behind the token, evaluates the ConnectorGrants with an embedded OPA, holds
// the call while a person approves it and writes the audit record
// before it answers.
//
// It also stands in front of the models: before a call reaches a provider
// the gateway asks it (HTTP) whether the session is active, the model is one
// the provider lists and no Budget of the agent is exhausted; when the call
// ends the gateway reports the tokens it used (gRPC), which are charged to
// the budgets, whose accounts this service keeps in their status.
//
// Everything it knows comes from watches on the API server: it holds no
// state of its own (usage not yet written to a Budget, for a couple of
// seconds, aside), and a changed grant applies to the next call. Until its
// caches are in sync it denies everything.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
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
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/approval"
	"github.com/pabpereza/atalaya/internal/budget"
	"github.com/pabpereza/atalaya/internal/decision"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway/extmcp"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway/llm"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/policy"
	"github.com/pabpereza/atalaya/internal/provider/agentsandbox"
)

func main() {
	listen := flag.String("listen", ":9001", "address of the ExtMcp gRPC service (cleartext HTTP/2)")
	metricsAddr := flag.String("metrics-bind-address", ":9090", "address of the metrics and health endpoints")
	maxApprovalWait := flag.Duration("max-approval-wait", 25*time.Minute, "longest a call is held for approval, whatever the grant says; keep it below the gateway's timeout for this service")
	auditArguments := flag.Bool("audit-arguments", false, "write the arguments of every call to the audit log, not only their hash")
	modelListen := flag.String("model-listen", ":9002", "address of the HTTP service that authorizes model calls for the gateway")
	budgetFlush := flag.Duration("budget-flush-interval", 2*time.Second, "how often the usage of model calls is written to the status of the Budgets")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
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

	cfg := ctrl.GetConfigOrDie()
	informers, err := cache.New(cfg, cache.Options{Scheme: scheme, DefaultTransform: cache.TransformStripManagedFields()})
	if err != nil {
		fatal("creating cache", err)
	}
	writer, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fatal("creating client", err)
	}

	engine := &policy.Engine{}
	approvals := &approval.Manager{Client: writer, Reader: informers}

	// Start every watch now: nothing is allowed until all of them are in sync.
	watched := append([]client.Object{
		&corev1.Pod{}, &corev1.Namespace{}, &atalayav1.Agent{}, &atalayav1.AgentSession{},
		&atalayav1.Connector{}, &atalayav1.ConnectorGrant{}, &atalayav1.ToolApproval{},
		&atalayav1.AgentPolicy{}, &atalayav1.PolicyBinding{},
		&atalayav1.ModelProvider{}, &atalayav1.Budget{},
	}, agentsandbox.ClaimObjects()...)
	for _, obj := range watched {
		if _, err := informers.GetInformer(ctx, obj); err != nil {
			fatal("watching the cluster", err)
		}
	}

	// Any change to a grant, an AgentPolicy or a PolicyBinding recompiles the
	// policy. Events are coalesced: one pending reload is enough,
	// whatever happened meanwhile.
	reload := make(chan struct{}, 1)
	trigger := func() {
		select {
		case reload <- struct{}{}:
		default:
		}
	}
	for _, obj := range []client.Object{&atalayav1.ConnectorGrant{}, &atalayav1.AgentPolicy{}, &atalayav1.PolicyBinding{}} {
		source, _ := informers.GetInformer(ctx, obj)
		if _, err := source.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { trigger() },
			UpdateFunc: func(any, any) { trigger() },
			DeleteFunc: func(any) { trigger() },
		}); err != nil {
			fatal("watching grants and policies", err)
		}
	}
	approvalEvents, _ := informers.GetInformer(ctx, &atalayav1.ToolApproval{})
	if _, err := approvalEvents.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if ta, ok := obj.(*atalayav1.ToolApproval); ok {
				approvals.Observe(ta)
			}
		},
		UpdateFunc: func(_, obj any) {
			if ta, ok := obj.(*atalayav1.ToolApproval); ok {
				approvals.Observe(ta)
			}
		},
		DeleteFunc: func(obj any) {
			if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
				obj = tombstone.Obj
			}
			if ta, ok := obj.(*atalayav1.ToolApproval); ok {
				approvals.Forget(ta)
			}
		},
	}); err != nil {
		fatal("watching approvals", err)
	}

	loadPolicy := func() error {
		var list atalayav1.ConnectorGrantList
		if err := informers.List(ctx, &list); err != nil {
			return err
		}
		var policies atalayav1.AgentPolicyList
		if err := informers.List(ctx, &policies); err != nil {
			return err
		}
		var bindings atalayav1.PolicyBindingList
		if err := informers.List(ctx, &bindings); err != nil {
			return err
		}
		started := time.Now()
		problems, err := engine.LoadAll(ctx, policy.Sources{Grants: list.Items, Policies: policies.Items, Bindings: bindings.Items})
		if err != nil {
			return err
		}
		for _, p := range problems {
			log.Warn("rule that cannot be read: a grant rule never matches, a policy closes its agents", "grant", p.Grant, "rule", p.Rule, "problem", p.Message)
		}
		log.Info("policy loaded", "grants", len(list.Items), "policies", len(policies.Items), "bindings", len(bindings.Items),
			"problems", len(problems), "compile_ms", time.Since(started).Milliseconds())
		return nil
	}

	var ready atomic.Bool
	go func() {
		if err := informers.Start(ctx); err != nil {
			fatal("running cache", err)
		}
	}()
	go func() {
		if !informers.WaitForCacheSync(ctx) {
			return
		}
		for {
			// A policy that does not load keeps the previous one, or none
			// at all at start-up: either way nothing new is allowed.
			if err := loadPolicy(); err != nil {
				log.Error("loading policy: keeping the previous one", "error", err.Error())
				select {
				case <-time.After(5 * time.Second):
					trigger()
				case <-ctx.Done():
					return
				}
			} else if !ready.Swap(true) {
				log.Info("caches in sync and policy loaded: serving")
			}
			select {
			case <-reload:
			case <-ctx.Done():
				return
			}
		}
	}()

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "atalaya_pdp_pending_approvals", Help: "Calls held right now, waiting for a person.",
	}, func() float64 { return float64(approvals.Pending()) }))

	resolver := &identity.Resolver{Reader: informers, SessionOfPod: agentsandbox.SessionOfPod}
	service := &decision.Service{
		Ready:    ready.Load,
		Identify: resolver.ByToken,
		Connector: func(ctx context.Context, name string) (*atalayav1.Connector, error) {
			var c atalayav1.Connector
			return &c, informers.Get(ctx, client.ObjectKey{Name: name}, &c)
		},
		NamespaceLabels: func(ctx context.Context, name string) (map[string]string, error) {
			var ns corev1.Namespace
			if err := informers.Get(ctx, client.ObjectKey{Name: name}, &ns); err != nil {
				return nil, err
			}
			return ns.Labels, nil
		},
		Policy:    engine,
		Approvals: approvals,
		// The audit trail: see audit.go. With -audit=postgres a call whose
		// record cannot be written to the database is denied.
		Audit:           newAuditTrail(ctx, log, registry, informers),
		MaxApprovalWait: *maxApprovalWait,
		AuditArguments:  *auditArguments,
		Metrics:         decision.NewMetrics(registry),
		Log:             log,
	}

	// Model calls: who may call which model, the budgets and what each call used.
	ledger := &budget.Ledger{Reader: informers, Writer: writer, Log: log, Ratio: budget.NewRatio(registry)}
	service.Budgets = ledger
	service.ModelMetrics = decision.NewModelMetrics(registry)
	service.Provider = func(ctx context.Context, name string) (*atalayav1.ModelProvider, error) {
		var p atalayav1.ModelProvider
		return &p, informers.Get(ctx, client.ObjectKey{Name: name}, &p)
	}
	service.AgentModel = func(ctx context.Context, namespace, name string) (*atalayav1.ModelRef, error) {
		var a atalayav1.Agent
		if err := informers.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &a); err != nil {
			return nil, err
		}
		return a.Spec.Model, nil
	}
	service.AgentOfPod = func(ctx context.Context, namespace, name, uid string) identity.Caller {
		caller := identity.Caller{Namespace: namespace, Pod: name}
		var pod corev1.Pod
		if err := informers.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &pod); err != nil || string(pod.UID) != uid {
			return caller
		}
		caller.Agent = pod.Labels[atalayav1.LabelAgent]
		var a atalayav1.Agent
		if err := informers.Get(ctx, client.ObjectKey{Namespace: namespace, Name: caller.Agent}, &a); err == nil {
			caller.AgentLabels = atalayav1.EffectiveAgentLabels(&a)
		}
		return caller
	}
	ledgerDone := make(chan struct{})
	go func() {
		defer close(ledgerDone)
		if informers.WaitForCacheSync(ctx) {
			ledger.Run(ctx, *budgetFlush) // writes what is pending once more when ctx ends
		}
	}()
	modelMux := http.NewServeMux()
	modelMux.Handle(llm.AuthorizePath, &llm.Authorizer{Decide: service.DecideModel})
	modelServer := &http.Server{Addr: *modelListen, Handler: modelMux, ReadHeaderTimeout: 5 * time.Second}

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

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		fatal("listening", err)
	}
	// Held calls keep a stream open and silent for minutes: keepalives tell a
	// dead gateway from a patient one.
	grpcServer := grpc.NewServer(
		tracing(),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
	)
	extmcp.RegisterExtMcpServer(grpcServer, &extmcp.Server{Decide: service.Decide, FilterTools: service.FilterTools})
	llm.RegisterRateLimitServiceServer(grpcServer, &llm.UsageServer{Record: service.RecordUsage})

	errs := make(chan error, 3)
	go func() { errs <- modelServer.ListenAndServe() }()
	go func() { errs <- adminServer.ListenAndServe() }()
	go func() { errs <- grpcServer.Serve(lis) }()
	log.Info("decision service listening", "listen", *listen, "metrics", *metricsAddr, "max_approval_wait", maxApprovalWait.String())

	select {
	case err := <-errs:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("serving", err)
		}
	case <-ctx.Done():
	}
	// Decisions in flight get a moment to finish. Held calls are then cut,
	// which the gateway takes as a denial, and their requests are withdrawn.
	done := make(chan struct{})
	go func() { grpcServer.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		grpcServer.Stop()
		for deadline := time.Now().Add(5 * time.Second); approvals.Pending() > 0 && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = modelServer.Shutdown(shutdown)
	stop() // the usage not yet written to the Budgets is written now
	select {
	case <-ledgerDone:
	case <-shutdown.Done():
	}
	_ = adminServer.Shutdown(shutdown)
}
