# Scalability experiment (O8)

How the control plane of Atalaya behaves with 100, 1,000 and 5,000 sessions whose sandboxes are **simulated** with [KWOK](https://kwok.sigs.k8s.io/) on the lab cluster.

```bash
export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
make scale N=100                                   # one pass; results in experiments/scale/results/<time>-n100/
N=1000 AGENTS=100 WARM=2 RATE=50 experiments/scale/run.sh    # 1,000 sessions over 100 agents with warm pools
make scale-report                                  # tables of every pass: experiments/scale/results/README.md
```

| File | What it is |
|------|-----------|
| `run.sh` | Installs KWOK v0.8.0, adds the simulated nodes and their RuntimeClass, runs the load, removes everything (KWOK included) |
| `main.go`, `metrics.go` | The load generator and the measurements (`go run ./experiments/scale -h`) |
| `aggregate.py` | Tables from the results (standard library only) |
| `results/<time>-n<N>/` | `summary.json` (every figure, the parameters and the environment), `sessions.csv` and `agents.csv` (one line per object), `samples.csv` (queue depths, memory and CPU over time) |

## How a pass works

1. KWOK is installed and `ceil(pods / 200) + 1` simulated nodes are added, tainted so that nothing real lands on them. The RuntimeClass `kata`, which the isolation level `microvm` maps to and the lab does not have, is defined for the pass with a `scheduling` that sends its pods to those nodes. Nothing in the CRDs or the operator knows about the experiment.
2. **Agents phase**: `AGENTS` `Agent` objects (default: one per session) are created at `RATE` per second. For each, the operator writes a ServiceAccount, a sandbox template and a warm pool, and agent-sandbox the template's NetworkPolicy.
3. **Sessions phase**: `N` `AgentSession` objects are created at `RATE` per second, spread over the agents. For each, the operator creates a claim; agent-sandbox creates the sandbox and its pod (or hands over a warm one); the scheduler places the pod on a simulated node; KWOK reports it running; the operator sets the session to `Working` and then programs its route in the gateway.
4. Everything created is deleted, and the pass checks that nothing is left.

The load is **open loop**: objects are created at the given pace whether or not the platform keeps up, and the generator's own client is limited far above that pace (500 requests per second).

## What is measured

| Figure | Source | Meaning |
|--------|--------|---------|
| Session latency (p50, p95, p99, max) | The generator's own clock: from just before the `create` call to the watch event that shows `status.phase: Working` | End-to-end time of the control plane as a client sees it: API server, Atalaya operator, agent-sandbox controller, scheduler and KWOK |
| Agent latency | Same, until the condition `Ready` | Time for the operator to provision an agent |
| Reconcile duration and count, per controller | `controller_runtime_reconcile_time_seconds` and `_total` of the operator, difference between the start and the end of the phase | The Atalaya operator **alone**: how long each reconcile takes, whatever the other controllers do |
| Queue wait and depth, per controller | `workqueue_queue_duration_seconds` (difference) and `workqueue_depth` (sampled every 2 s, maximum) | Whether the operator keeps up: time a request waits for a worker |
| CPU and memory of the operator, the decision service and the egress proxy | Their own `process_cpu_seconds_total`, `process_resident_memory_bytes` and Go heap; RSS also sampled every 2 s | Resources the load costs each process. The decision service and the proxy do no work for simulated sessions, but they watch them: this is the cost of their caches |
| CPU and memory of every other pod of the platform, agent-sandbox, the gateway, Cilium and KWOK | The metrics API (kubelet), sampled every 10 s, maximum | Context: who else is busy |
| API server requests by verb and their latency | `apiserver_request_total` and `apiserver_request_duration_seconds`, difference per phase | Load on the API server from **every** client during the phase (the operator, agent-sandbox, the scheduler, KWOK, the generator and the background of the cluster), not only Atalaya |

Quantiles taken from Prometheus histograms (reconciles, queue wait, API server) are estimated from bucket counts, as `histogram_quantile` does: their resolution is that of the buckets. Session and agent latencies are exact samples.

## What is NOT measured

- **Nothing runs.** KWOK only writes pod status: there is no image pull, no container or gVisor start, no agent process and no network. The latency is that of the control plane; the time until a real sandbox is ready is measured elsewhere (cold and warm starts, section 8.5 of the plan), and adds to it.
- **No data-plane load.** Simulated sessions make no tool calls, no model calls and no connections: the decision service, the gateway's request path and the egress proxy are idle. Their decision latency under load is not part of this experiment.
- **The gateway does receive configuration**: the operator programs one route per session, so its controller is loaded by the experiment, but whether it serves that many routes well is not checked beyond the `Routed` condition (`sessions_routed_at_end`).
- **One node, shared.** The API server, etcd (k3s' embedded datastore), every controller and the observability stack share the 6 CPUs and 10 GiB of the lab VM, and the generator runs on the same machine. Absolute figures are those of this lab; the shape of the growth from 100 to 5,000 is what transfers.
- **Leader election and restarts** are not exercised: one operator replica, already leading.
- **A quiet machine is assumed, and recorded.** The lab VM shares a laptop: when the host is busy or short of memory the whole cluster slows down (API server latencies several times higher, and stalls of seconds). Each pass stores the host's load average at its start (`environment.host` in `summary.json`, shown in the report); compare passes taken under similar load only.

## Workers and events (11/11/2026)

The first pass with 100 sessions showed two things in the operator, both changed since:

- **One worker per controller.** A burst of sessions waited in the `agentsession` queue for longer than it took to serve them. The operator now runs `--max-concurrent-reconciles` workers per controller (4 by default). controller-runtime never reconciles one object in two workers, and the reconcilers keep no state between objects, so this changes when an object is reconciled, not what is written.
- **Every event of an agent reconciled every `ConnectorGrant` and every `ModelProvider`**, and each grant then evaluated every agent: quadratic in the number of agents. The watches are now narrowed to the events that can change the status those controllers write (`internal/controller/fanout.go`, with tests that reconcile everything as before and check that nothing left out would have changed): an agent that a grant selects appearing, going or being relabelled; an agent starting or stopping to name a provider. The policy engine compiled for the grants is also kept between agents instead of being compiled for each.

The passes labelled "Before", "Narrowed events only" and "After" in `results/README.md` measure it. With more workers the session controller meets more update conflicts (it reads its own previous write from a cache that has not caught up, and retries): they are counted as reconcile errors and are harmless, but they are reconciles that do nothing.

## What has been run (11/11/2026)

| Sessions | Status | What it showed |
|----------|--------|----------------|
| 100 | Run, several passes (before and after the change of workers and events, below) | The platform keeps up with 20 sessions per second: a session is `Working` in about a third of a second (p50 338 to 382 ms, p99 517 to 558 ms on a moderately busy host) |
| 1,000 | Run once, complete (1,000 of 1,000 `Working`, all routed, nothing left behind) | **The lab does not keep up with 20 sessions per second for 50 seconds**: p50 18.5 s, p95 38.6 s, p99 39.4 s; 11.7 sessions per second served. The `agentsession` queue reached 638 requests (wait p50 7.9 s); the operator used 0.19 cores, so it was waiting for the API server (writes at p50 14 to 21 ms, five times the idle figure, with the VM's six CPUs busy), not computing. Agents were not affected (p50 17 ms). The k3s server grew from 1.6 to 3.9 GiB and did not give the memory back after the cleanup |
| 5,000 | **Not run** | It does not fit in the lab's VM: 1,000 agents and 1,000 sessions took about 2.2 GiB of the 10 GiB (5.5 GiB available before the pass, 3.2 GiB after), so 5,000 would need more memory than the VM has, and the host was short of memory that day (it had stalled the VM twice). No figure for 5,000 exists, and none should be read from the growth above. It needs a larger VM (or a cluster with its control plane apart) |

The 1,000 pass is one sample, taken with the host busy (load 12 on 14 CPUs): take it as "saturated on this lab", not as the platform's limit.

## Does agent-sandbox work with KWOK pods?

Yes, checked with the first pass (agent-sandbox v1.0.10, KWOK v0.8.0): the claim of a session whose pod is on a simulated node becomes `Ready` as soon as KWOK reports the pod running and ready, and the session reaches `Working` (100 of 100 in the smoke pass, all of them routed). agent-sandbox only looks at the pod's status, which is exactly what KWOK writes. So the experiment runs the **real** operator and the **real** agent-sandbox controller, and no simulation mode or fake provider is needed in the operator.

That is also why the session latency is not the operator's alone. To separate them, read the operator's own reconcile durations and queue waits next to it: they do not include agent-sandbox, the scheduler or KWOK.

## Parameters

| Variable | Default | |
|----------|---------|-|
| `N` | 100 | Sessions |
| `AGENTS` | `N` | Agents; sessions are spread over them in turn |
| `WARM` | 0 | Warm sandboxes per agent. 0: every session creates its sandbox (cold) |
| `RATE` | 20 | Objects created per second, in both phases |
| `LABEL` | | A note kept with the results and shown in the report (what the pass is for) |
| `KEEP=1` | | Leave everything in place after the pass |
| `KEEP_KWOK=1` | | Remove the simulated objects and nodes but keep KWOK installed (between passes) |

The generator stops waiting after 5 minutes plus one second per object in each phase, and the pass fails if any session did not reach `Working`.

## Requirements and side effects

- The platform deployed (`make lab-load deploy`) with the operator's metrics endpoint (`--metrics-bind-address=:9090`, in `config/manager`). If the running operator lacks the flag, `run.sh` adds it, which restarts the operator once.
- The cluster must reach `github.com` and `registry.k8s.io` (KWOK's manifests and image).
- While a pass runs, the cluster has extra nodes: DaemonSets that tolerate every taint (Cilium's) get simulated pods on them, which KWOK reports as running. They disappear with the nodes.
- A pass refuses to start if the namespace `atalaya-scale` exists, or if a RuntimeClass `kata` exists that is not its own.
- Each simulated node gets a pod range from the cluster (a `/24`): at most 200 simulated pods per node, and about 250 nodes with the lab's `/16`.
