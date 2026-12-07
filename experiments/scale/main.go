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

// Command scale is the load generator of the scalability experiment (O8):
// it creates agents and sessions whose pods run on simulated (KWOK) nodes
// and measures how the control plane copes. See README.md for what the
// figures mean and what they do not; run.sh prepares the cluster.
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

type config struct {
	sessions, agents, warm int
	rate                   float64
	namespace, isolation   string
	platformNS, out        string
	timeout, settle        time.Duration
	meta                   string
}

// component is a process whose metrics endpoint is scraped.
type component struct {
	Name, Namespace, Selector, Port string
}

// The platform's own processes with a Prometheus endpoint.
func components(platformNS string) []component {
	return []component{
		{"operator", platformNS, "app.kubernetes.io/name=atalaya-operator", "9090"},
		{"pdp", platformNS, "app.kubernetes.io/name=atalaya-pdp", "9090"},
		{"egress-proxy", platformNS, "app.kubernetes.io/name=atalaya-egress-proxy", "9090"},
	}
}

// Namespaces whose pods' CPU and memory are sampled from the metrics API
// (the kubelet's figures): the platform, the sandbox runtime and KWOK.
var sampledNamespaces = []string{"agent-sandbox-system", "agentgateway-system", "kube-system"}

// timeline records when each object was created and when it became ready.
type timeline struct {
	mu      sync.Mutex
	created map[string]time.Time
	ready   map[string]time.Time
}

func newTimeline() *timeline {
	return &timeline{created: map[string]time.Time{}, ready: map[string]time.Time{}}
}

func (t *timeline) markCreated(name string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.created[name] = at
}

func (t *timeline) markReady(name string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, done := t.ready[name]; !done {
		t.ready[name] = at
	}
}

func (t *timeline) readyCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.ready)
}

// latencies returns, in seconds and sorted, creation-to-ready of the objects
// that got there, and writes one CSV line per object.
func (t *timeline) latencies(path string) ([]float64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	names := make([]string, 0, len(t.created))
	for name := range t.created {
		names = append(names, name)
	}
	sort.Strings(names)
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"name", "created_at", "ready_at", "latency_ms"})
	var out []float64
	for _, name := range names {
		created := t.created[name]
		row := []string{name, created.UTC().Format(time.RFC3339Nano), "", ""}
		if ready, ok := t.ready[name]; ok {
			latency := ready.Sub(created)
			if latency < 0 {
				latency = 0
			}
			row[2], row[3] = ready.UTC().Format(time.RFC3339Nano), strconv.FormatFloat(float64(latency.Microseconds())/1000, 'f', 3, 64)
			out = append(out, latency.Seconds())
		}
		_ = w.Write(row)
	}
	w.Flush()
	sort.Float64s(out)
	return out, w.Error()
}

type latencySummary struct {
	Requested int     `json:"requested"`
	Ready     int     `json:"ready"`
	Mean      float64 `json:"mean_s"`
	P50       float64 `json:"p50_s"`
	P95       float64 `json:"p95_s"`
	P99       float64 `json:"p99_s"`
	Max       float64 `json:"max_s"`
	// Wall is from the first creation to the last object becoming ready.
	Wall float64 `json:"wall_s"`
	// Throughput is ready objects per second of Wall.
	Throughput float64 `json:"throughput_per_s"`
}

func summarize(requested int, sorted []float64, wall time.Duration) latencySummary {
	s := latencySummary{Requested: requested, Ready: len(sorted), Wall: wall.Seconds()}
	if len(sorted) == 0 {
		return s
	}
	total := 0.0
	for _, v := range sorted {
		total += v
	}
	s.Mean, s.P50, s.P95, s.P99, s.Max = total/float64(len(sorted)), percentile(sorted, 0.50), percentile(sorted, 0.95), percentile(sorted, 0.99), sorted[len(sorted)-1]
	if wall > 0 {
		s.Throughput = float64(len(sorted)) / wall.Seconds()
	}
	return s
}

// processUsage is what a process used during a phase, from its own metrics.
type processUsage struct {
	CPUSeconds float64 `json:"cpu_seconds"`
	// CPUCores is CPUSeconds over the length of the phase.
	CPUCores      float64 `json:"cpu_cores_avg"`
	RSSBytesStart float64 `json:"rss_bytes_start"`
	RSSBytesEnd   float64 `json:"rss_bytes_end"`
	HeapBytesEnd  float64 `json:"go_heap_inuse_bytes_end"`
	Goroutines    float64 `json:"goroutines_end"`
}

type controllerStats struct {
	Reconciles float64      `json:"reconciles"`
	Errors     float64      `json:"errors"`
	Duration   distribution `json:"reconcile_duration"`
	// QueueWait is how long requests waited in the work queue.
	QueueWait distribution `json:"queue_wait"`
}

type apiServerStats struct {
	// Requests per verb during the phase, and the total.
	Requests map[string]float64 `json:"requests_by_verb"`
	Total    float64            `json:"requests_total"`
	// PerSecond is Total over the length of the phase.
	PerSecond float64 `json:"requests_per_s"`
	// Latency per verb, without long-running requests (WATCH, CONNECT).
	Latency map[string]distribution `json:"latency_by_verb"`
	// Errors are the requests answered 5xx or 429.
	Errors float64 `json:"errors_5xx_429"`
}

type phaseStats struct {
	Seconds     float64                    `json:"seconds"`
	Latency     latencySummary             `json:"latency"`
	Controllers map[string]controllerStats `json:"operator_controllers"`
	Processes   map[string]processUsage    `json:"processes"`
	APIServer   apiServerStats             `json:"api_server"`
}

type scrape struct {
	at        time.Time
	processes map[string]snapshot
	apiServer snapshot
}

type harness struct {
	cfg     config
	client  client.Client
	cs      kubernetes.Interface
	pods    map[string]string // component -> pod name
	samples *csv.Writer
	// peaks are the highest values the sampler saw, by metric.
	peakMu sync.Mutex
	peaks  map[string]float64
}

func (h *harness) scrape(ctx context.Context) scrape {
	s := scrape{at: time.Now(), processes: map[string]snapshot{}}
	for _, c := range components(h.cfg.platformNS) {
		pod, ok := h.pods[c.Name]
		if !ok {
			continue
		}
		snap, err := scrapePod(ctx, h.cs, c.Namespace, pod, c.Port)
		if err != nil {
			log.Printf("warning: %v", err)
			continue
		}
		s.processes[c.Name] = snap
	}
	api, err := scrapeAPIServer(ctx, h.cs)
	if err != nil {
		log.Printf("warning: %v", err)
	}
	s.apiServer = api
	return s
}

func (h *harness) peak(metric string, value float64) {
	h.peakMu.Lock()
	defer h.peakMu.Unlock()
	if value > h.peaks[metric] {
		h.peaks[metric] = value
	}
	_ = h.samples.Write([]string{time.Now().UTC().Format(time.RFC3339Nano), metric, strconv.FormatFloat(value, 'f', -1, 64)})
}

// sample follows, while the load runs, what only makes sense as a series:
// the depth of the operator's work queues and the memory of each process.
func (h *harness) sample(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for n := 0; ; n++ {
		for _, c := range components(h.cfg.platformNS) {
			pod, ok := h.pods[c.Name]
			if !ok {
				continue
			}
			snap, err := scrapePod(ctx, h.cs, c.Namespace, pod, c.Port)
			if err != nil {
				continue
			}
			h.peak(c.Name+"/rss_bytes", snap.value("process_resident_memory_bytes", nil))
			h.peak(c.Name+"/cpu_seconds_total", snap.value("process_cpu_seconds_total", nil))
			if c.Name != "operator" {
				continue
			}
			for _, controller := range snap.controllers() {
				h.peak("operator/workqueue_depth/"+controller, snap.value("workqueue_depth", map[string]string{"name": controller}))
				h.peak("operator/active_workers/"+controller, snap.value("controller_runtime_active_workers", map[string]string{"controller": controller}))
			}
		}
		// The kubelet's view of the other processes, at its own (coarser) pace.
		if n%5 == 0 {
			h.samplePods(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (h *harness) samplePods(ctx context.Context) {
	for _, namespace := range append([]string{h.cfg.platformNS}, sampledNamespaces...) {
		raw, err := h.cs.Discovery().RESTClient().Get().AbsPath("/apis/metrics.k8s.io/v1beta1/namespaces/" + namespace + "/pods").DoRaw(ctx)
		if err != nil {
			continue
		}
		var list struct {
			Items []struct {
				Metadata   struct{ Name string }
				Containers []struct {
					Usage struct{ CPU, Memory string }
				}
			}
		}
		if json.Unmarshal(raw, &list) != nil {
			continue
		}
		for _, pod := range list.Items {
			var cpu, memory float64
			for _, c := range pod.Containers {
				cpu += quantity(c.Usage.CPU)
				memory += quantity(c.Usage.Memory)
			}
			// Pods are named after their workload: drop the generated suffixes.
			h.peak("pod/"+namespace+"/"+workload(pod.Metadata.Name)+"/cpu_cores", cpu)
			h.peak("pod/"+namespace+"/"+workload(pod.Metadata.Name)+"/memory_bytes", memory)
		}
	}
}

// phase turns two scrapes into the figures of what happened in between.
func phase(before, after scrape, latency latencySummary) phaseStats {
	seconds := after.at.Sub(before.at).Seconds()
	p := phaseStats{Seconds: seconds, Latency: latency, Controllers: map[string]controllerStats{}, Processes: map[string]processUsage{}}
	for name, end := range after.processes {
		start, ok := before.processes[name]
		if !ok {
			continue
		}
		u := processUsage{
			CPUSeconds:    end.value("process_cpu_seconds_total", nil) - start.value("process_cpu_seconds_total", nil),
			RSSBytesStart: start.value("process_resident_memory_bytes", nil),
			RSSBytesEnd:   end.value("process_resident_memory_bytes", nil),
			HeapBytesEnd:  end.value("go_memstats_heap_inuse_bytes", nil),
			Goroutines:    end.value("go_goroutines", nil),
		}
		if seconds > 0 {
			u.CPUCores = u.CPUSeconds / seconds
		}
		p.Processes[name] = u
		if name != "operator" {
			continue
		}
		for _, controller := range end.controllers() {
			c := map[string]string{"controller": controller}
			stats := controllerStats{
				Reconciles: end.value("controller_runtime_reconcile_total", c) - start.value("controller_runtime_reconcile_total", c),
				Errors:     end.value("controller_runtime_reconcile_errors_total", c) - start.value("controller_runtime_reconcile_errors_total", c),
				Duration:   end.histogram("controller_runtime_reconcile_time_seconds", c).minus(start.histogram("controller_runtime_reconcile_time_seconds", c)).distribution(),
				QueueWait: end.histogram("workqueue_queue_duration_seconds", map[string]string{"name": controller}).
					minus(start.histogram("workqueue_queue_duration_seconds", map[string]string{"name": controller})).distribution(),
			}
			if stats.Reconciles > 0 {
				p.Controllers[controller] = stats
			}
		}
	}
	if before.apiServer != nil && after.apiServer != nil {
		api := apiServerStats{Requests: map[string]float64{}, Latency: map[string]distribution{}}
		start := before.apiServer.byLabel("apiserver_request_total", "verb", nil)
		for verb, n := range after.apiServer.byLabel("apiserver_request_total", "verb", nil) {
			if d := n - start[verb]; d > 0 {
				api.Requests[verb] = d
				api.Total += d
			}
		}
		for _, verb := range verbOrder(api.Requests) {
			if verb == "WATCH" || verb == "CONNECT" {
				continue
			}
			v := map[string]string{"verb": verb}
			d := after.apiServer.histogram("apiserver_request_duration_seconds", v).minus(before.apiServer.histogram("apiserver_request_duration_seconds", v)).distribution()
			if d.Count > 0 {
				api.Latency[verb] = d
			}
		}
		for code, n := range after.apiServer.byLabel("apiserver_request_total", "code", nil) {
			if strings.HasPrefix(code, "5") || code == "429" {
				api.Errors += n - before.apiServer.byLabel("apiserver_request_total", "code", nil)[code]
			}
		}
		if seconds > 0 {
			api.PerSecond = api.Total / seconds
		}
		p.APIServer = api
	}
	return p
}

func quantity(s string) float64 {
	units := []struct {
		suffix string
		factor float64
	}{{"Ki", 1024}, {"Mi", 1024 * 1024}, {"Gi", 1024 * 1024 * 1024}, {"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}}
	for _, u := range units {
		if rest, ok := strings.CutSuffix(s, u.suffix); ok {
			v, _ := strconv.ParseFloat(rest, 64)
			return v * u.factor
		}
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// workload strips what a Deployment, DaemonSet or StatefulSet adds to the
// names of its pods: an ordinal, or a five-character suffix after, for
// Deployments, the hash of the ReplicaSet.
func workload(pod string) string {
	parts := strings.Split(pod, "-")
	if len(parts) < 2 {
		return pod
	}
	last := parts[len(parts)-1]
	switch {
	case isNumber(last):
		parts = parts[:len(parts)-1]
	case len(last) == 5:
		parts = parts[:len(parts)-1]
		if hash := parts[len(parts)-1]; len(parts) > 1 && len(hash) >= 8 && len(hash) <= 10 && strings.ContainsAny(hash, "0123456789") {
			parts = parts[:len(parts)-1]
		}
	}
	return strings.Join(parts, "-")
}

func isNumber(s string) bool { _, err := strconv.Atoi(s); return err == nil }

func main() {
	var cfg config
	flag.IntVar(&cfg.sessions, "n", 100, "sessions to create")
	flag.IntVar(&cfg.agents, "agents", 0, "agents to create (default: one per session)")
	flag.IntVar(&cfg.warm, "warm", 0, "warm sandboxes per agent (0: every session starts cold)")
	flag.Float64Var(&cfg.rate, "rate", 20, "objects created per second (open loop: the pace does not wait for the platform)")
	flag.StringVar(&cfg.namespace, "namespace", "atalaya-scale", "namespace of the simulated agents and sessions (must exist)")
	flag.StringVar(&cfg.isolation, "isolation", "microvm", "isolation level whose RuntimeClass schedules onto the simulated nodes")
	flag.StringVar(&cfg.platformNS, "platform-namespace", "atalaya-system", "namespace of the platform")
	flag.StringVar(&cfg.out, "out", "", "directory for the results (required)")
	flag.DurationVar(&cfg.timeout, "timeout", 0, "how long to wait for each phase (default: 5m plus one second per object)")
	flag.DurationVar(&cfg.settle, "settle", 20*time.Second, "pause after each phase, so that trailing reconciles are counted")
	flag.StringVar(&cfg.meta, "meta", "", "JSON object with the environment, copied into the results")
	flag.Parse()
	if cfg.out == "" || cfg.sessions < 1 || cfg.rate <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	if cfg.agents <= 0 {
		cfg.agents = cfg.sessions
	}
	if cfg.timeout == 0 {
		cfg.timeout = 5*time.Minute + time.Duration(cfg.sessions)*time.Second
	}
	if err := run(cfg); err != nil {
		log.Fatalf("scale: %v", err)
	}
}

func run(cfg config) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		return err
	}
	// Well above the pace of the load: the client must not be what is measured.
	restConfig.QPS, restConfig.Burst = 500, 1000
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, atalayav1.AddToScheme} {
		if err := add(scheme); err != nil {
			return err
		}
	}
	c, err := client.New(restConfig, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	cs, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	samplesFile, err := os.Create(filepath.Join(cfg.out, "samples.csv"))
	if err != nil {
		return err
	}
	defer samplesFile.Close()
	h := &harness{cfg: cfg, client: c, cs: cs, pods: map[string]string{}, samples: csv.NewWriter(samplesFile), peaks: map[string]float64{}}
	_ = h.samples.Write([]string{"time", "metric", "value"})
	defer h.samples.Flush()

	for _, comp := range components(cfg.platformNS) {
		pods, err := cs.CoreV1().Pods(comp.Namespace).List(ctx, metav1.ListOptions{LabelSelector: comp.Selector, FieldSelector: "status.phase=Running"})
		if err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			log.Printf("warning: no running pod of %s: it is not measured", comp.Name)
			continue
		}
		h.pods[comp.Name] = pods.Items[0].Name
	}
	if _, ok := h.pods["operator"]; !ok {
		return errors.New("the operator is not running")
	}
	// The operator serves its controllers' metrics once it leads (a pod that
	// has just started is still waiting for the leader lease).
	for deadline := time.Now().Add(2 * time.Minute); ; {
		snap, err := scrapePod(ctx, cs, cfg.platformNS, h.pods["operator"], "9090")
		if err == nil && snap["controller_runtime_reconcile_total"] != nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the operator's controller metrics cannot be read (is it running with --metrics-bind-address=:9090, and leading?): %v", err)
		}
		sleep(ctx, 2*time.Second)
	}

	// Watches of the harness itself: when each agent and session got ready,
	// as a client sees it.
	agents, sessions := newTimeline(), newTimeline()
	informers, err := cache.New(restConfig, cache.Options{Scheme: scheme, DefaultNamespaces: map[string]cache.Config{cfg.namespace: {}}})
	if err != nil {
		return err
	}
	watch := func(obj client.Object, ready func(o any) (string, bool), t *timeline) error {
		informer, err := informers.GetInformer(ctx, obj)
		if err != nil {
			return err
		}
		check := func(o any) {
			if name, ok := ready(o); ok {
				t.markReady(name, time.Now())
			}
		}
		_, err = informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{AddFunc: check, UpdateFunc: func(_, o any) { check(o) }})
		return err
	}
	if err := watch(&atalayav1.Agent{}, func(o any) (string, bool) {
		a := o.(*atalayav1.Agent)
		return a.Name, apimeta.IsStatusConditionTrue(a.Status.Conditions, atalayav1.ConditionReady)
	}, agents); err != nil {
		return err
	}
	if err := watch(&atalayav1.AgentSession{}, func(o any) (string, bool) {
		s := o.(*atalayav1.AgentSession)
		return s.Name, s.Status.Phase == atalayav1.SessionWorking
	}, sessions); err != nil {
		return err
	}
	go func() { _ = informers.Start(ctx) }()
	if !informers.WaitForCacheSync(ctx) {
		return errors.New("the harness could not start its watches")
	}

	sampling, stopSampling := context.WithCancel(ctx)
	defer stopSampling()
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() { defer sampler.Done(); h.sample(sampling) }()

	// --- phase 1: the agents ---------------------------------------------------------
	log.Printf("creating %d agents (isolation %s, warm pool %d) at %.0f/s", cfg.agents, cfg.isolation, cfg.warm, cfg.rate)
	s0 := h.scrape(ctx)
	agentName := func(i int) string { return fmt.Sprintf("scale-%05d", i) }
	startAgents := time.Now()
	if err := paced(ctx, cfg.agents, cfg.rate, func(i int) error {
		agent := &atalayav1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: cfg.namespace, Name: agentName(i)},
			Spec: atalayav1.AgentSpec{
				// Never pulled: the pods are simulated.
				Image:        "atalaya.invalid/simulated-agent:0",
				Requirements: atalayav1.AgentRequirements{Isolation: atalayav1.IsolationLevel(cfg.isolation)},
				WarmPool:     atalayav1.WarmPool{Replicas: int32(cfg.warm)},
			},
		}
		agents.markCreated(agent.Name, time.Now())
		return c.Create(ctx, agent)
	}); err != nil {
		return fmt.Errorf("creating agents: %w", err)
	}
	lastAgent := waitFor(ctx, agents, cfg.agents, cfg.timeout, "agents ready")
	if cfg.warm > 0 {
		h.waitForWarmPools(ctx, cfg.agents*cfg.warm)
	}
	sleep(ctx, cfg.settle)
	s1 := h.scrape(ctx)
	agentLatencies, err := agents.latencies(filepath.Join(cfg.out, "agents.csv"))
	if err != nil {
		return err
	}

	// --- phase 2: the sessions -------------------------------------------------------
	log.Printf("creating %d sessions at %.0f/s", cfg.sessions, cfg.rate)
	startSessions := time.Now()
	if err := paced(ctx, cfg.sessions, cfg.rate, func(i int) error {
		session := &atalayav1.AgentSession{
			ObjectMeta: metav1.ObjectMeta{Namespace: cfg.namespace, Name: fmt.Sprintf("scale-%05d", i)},
			// No input: nothing talks to the simulated sandbox.
			Spec: atalayav1.AgentSessionSpec{Agent: agentName(i % cfg.agents), Limits: atalayav1.SessionLimits{MaxDuration: &metav1.Duration{Duration: 12 * time.Hour}}},
		}
		sessions.markCreated(session.Name, time.Now())
		return c.Create(ctx, session)
	}); err != nil {
		return fmt.Errorf("creating sessions: %w", err)
	}
	lastSession := waitFor(ctx, sessions, cfg.sessions, cfg.timeout, "sessions working")
	sleep(ctx, cfg.settle)
	s2 := h.scrape(ctx)
	sessionLatencies, err := sessions.latencies(filepath.Join(cfg.out, "sessions.csv"))
	if err != nil {
		return err
	}
	stopSampling()
	sampler.Wait()

	routed, err := h.routedSessions(ctx)
	if err != nil {
		log.Printf("warning: %v", err)
	}
	result := map[string]any{
		"parameters": map[string]any{
			"sessions": cfg.sessions, "agents": cfg.agents, "warm_per_agent": cfg.warm, "rate_per_s": cfg.rate,
			"isolation": cfg.isolation, "settle_s": cfg.settle.Seconds(), "timeout_s": cfg.timeout.Seconds(),
		},
		"started_at": startAgents.UTC().Format(time.RFC3339),
		"agents":     phase(s0, s1, summarize(cfg.agents, agentLatencies, lastAgent.Sub(startAgents))),
		"sessions":   phase(s1, s2, summarize(cfg.sessions, sessionLatencies, lastSession.Sub(startSessions))),
		// Sessions whose route through the gateway was programmed too, at the
		// end of the run (it comes after Working and is not part of the latency).
		"sessions_routed_at_end": routed,
		"peaks":                  h.peaks,
	}
	if cfg.meta != "" {
		var meta any
		if err := json.Unmarshal([]byte(cfg.meta), &meta); err != nil {
			return fmt.Errorf("-meta is not JSON: %w", err)
		}
		result["environment"] = meta
	}
	raw, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cfg.out, "summary.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	s := result["sessions"].(phaseStats)
	log.Printf("sessions: %d/%d working; creation to Working p50 %.3fs p95 %.3fs p99 %.3fs max %.3fs; results in %s",
		s.Latency.Ready, s.Latency.Requested, s.Latency.P50, s.Latency.P95, s.Latency.P99, s.Latency.Max, cfg.out)
	if s.Latency.Ready < s.Latency.Requested {
		return fmt.Errorf("%d of %d sessions did not reach Working within %s", s.Latency.Requested-s.Latency.Ready, s.Latency.Requested, cfg.timeout)
	}
	return nil
}

// paced calls create n times at the given rate, without waiting for one
// call to return before the next is due (open loop), and reports the first error.
func paced(ctx context.Context, n int, rate float64, create func(i int) error) error {
	interval := time.Duration(float64(time.Second) / rate)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	start := time.Now()
	for i := 0; i < n; i++ {
		if wait := time.Until(start.Add(time.Duration(i) * interval)); wait > 0 {
			sleep(ctx, wait)
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := create(i); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return first
}

// waitFor waits until n objects are ready and returns when the last one was.
func waitFor(ctx context.Context, t *timeline, n int, timeout time.Duration, what string) time.Time {
	deadline := time.Now().Add(timeout)
	reported := time.Now()
	for t.readyCount() < n && time.Now().Before(deadline) && ctx.Err() == nil {
		if time.Since(reported) > 10*time.Second {
			log.Printf("%s: %d/%d", what, t.readyCount(), n)
			reported = time.Now()
		}
		sleep(ctx, 100*time.Millisecond)
	}
	log.Printf("%s: %d/%d", what, t.readyCount(), n)
	t.mu.Lock()
	defer t.mu.Unlock()
	var last time.Time
	for _, at := range t.ready {
		if at.After(last) {
			last = at
		}
	}
	if last.IsZero() {
		last = time.Now()
	}
	return last
}

// waitForWarmPools waits (within reason) until the agents report their warm
// sandboxes, so that the session phase starts from full pools.
func (h *harness) waitForWarmPools(ctx context.Context, want int) {
	deadline := time.Now().Add(h.cfg.timeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		var list atalayav1.AgentList
		if err := h.client.List(ctx, &list, client.InNamespace(h.cfg.namespace)); err == nil {
			ready := 0
			for _, a := range list.Items {
				ready += int(a.Status.ReadySandboxes)
			}
			if ready >= want {
				log.Printf("warm sandboxes ready: %d/%d", ready, want)
				return
			}
		}
		sleep(ctx, 2*time.Second)
	}
	log.Printf("warning: the warm pools did not fill in time")
}

func (h *harness) routedSessions(ctx context.Context) (int, error) {
	var list atalayav1.AgentSessionList
	if err := h.client.List(ctx, &list, client.InNamespace(h.cfg.namespace)); err != nil {
		return 0, err
	}
	n := 0
	for _, s := range list.Items {
		if apimeta.IsStatusConditionTrue(s.Status.Conditions, atalayav1.ConditionRouted) {
			n++
		}
	}
	return n, nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
