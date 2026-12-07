# Lab cluster on macOS

A single-node k3s cluster in a [Lima](https://lima-vm.io/) VM on Apple Silicon, with everything the evaluation needs: gVisor as a RuntimeClass, Cilium as the CNI (network policies, FQDN rules and Hubble) and agent-sandbox.

| Component | Version | Notes |
|-----------|---------|-------|
| Lima | 2.3.0 | `vz` VM: 6 CPUs, 10 GiB RAM, 40 GiB disk, nested virtualization on |
| Ubuntu | LTS image from Lima | arm64 |
| k3s | v1.36.6+k3s1 | Without flannel, kube-proxy, its network policy controller, Traefik or ServiceLB |
| gVisor | release 20261102 | `runsc` registered in k3s' containerd; RuntimeClass `gvisor` |
| Cilium | 1.20.4 | Installed with `cilium-cli`, replacing kube-proxy, Hubble enabled, `socketLB.hostNamespaceOnly=true` |
| agent-sandbox | v1.0.10 | With extensions |
| Gateway API | v1.7.0 | Standard channel CRDs (`agentgateway.sh`) |
| agentgateway | v1.7.0 | Its own controller and CRDs, from its Helm charts (`agentgateway.sh`) |
| OpenBao | 2.7.2 | One node with integrated storage; KV v2, SSH certificate authority and Kubernetes auth (`openbao.sh`) |

## Usage

```bash
brew install lima helm cilium-cli
deploy/lab/up.sh                                  # create or start the VM and install the add-ons
export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
deploy/lab/agentgateway.sh                        # Gateway API and agentgateway (controller and CRDs)
deploy/lab/openbao.sh                             # OpenBao: credentials and the SSH certificate authority
deploy/lab/postgres.sh                            # PostgreSQL: audit trail and conversations (before Atalaya)
deploy/lab/observability.sh                       # optional: OTel Collector, Prometheus, Tempo, Loki, Grafana
make console                                      # optional: build the web console into the BFF's image
make lab-load deploy                              # from the repository root: Atalaya itself, package mirror included
make e2e-session                                  # a whole session, checked end to end (experiments/e2e)
kubectl apply -f deploy/lab/check-gvisor.yaml     # a pod under gVisor prints its kernel
kubectl logs check-gvisor
limactl stop atalaya-lab                          # free the memory when not in use
limactl delete atalaya-lab                        # start over
```

`up.sh`, `agentgateway.sh` and `openbao.sh` are idempotent: running them again only starts the VM and checks or upgrades the add-ons.

## agentgateway

`agentgateway.sh` installs the Gateway API CRDs, agentgateway's CRDs and its controller (namespace `agentgateway-system`, GatewayClass `agentgateway`), with the Istio integration and the model catalog API switched off. It creates no Gateway. The Atalaya operator does the rest, in the platform namespace (`atalaya-system`):

- the `Gateway` `atalaya-gateway` (HTTP, port 8080, routes from its own namespace only), its `AgentgatewayParameters` (a ClusterIP Service, and pods that pass the `restricted` pod security level) and the label the sandboxes' NetworkPolicy selects (`atalaya.dev/component: gateway`);
- token verification in `Strict` mode against the cluster's signing keys, with the audience `atalaya-gateway`. The operator reads the keys from the API server (`/openid/v1/jwks`) and hands them to the gateway inline, again every five minutes, so the gateway never calls the API server and a key rotation reaches it within that time;
- a 30 minute timeout for the gateway's calls to the decision service, which is what lets a call wait for a person;
- one backend and one route per `Connector` and per `ModelProvider`.

Note: agentgateway's controller can read every Secret of the cluster (its chart's ClusterRole). The credentials of connectors and model providers are Secrets of the platform namespace.

## OpenBao

`openbao.sh` installs OpenBao 2.7.2 in the namespace `openbao` and configures it. Running it again changes nothing, or brings the configuration back.

| What | Where | Used by |
|------|-------|---------|
| KV v2 engine | `platform/` | Credentials of connectors (`platform/connectors/<name>`) and model providers (`platform/models/<name>`) |
| SSH engine, as a certificate authority | `ssh-client-signer/` | Role `agent-readonly`: user certificates for the principal `agent-readonly`, 5 minutes by default and 10 at most, no extensions (no terminal, no forwarding). The CA key is generated inside OpenBao and never leaves it |
| Kubernetes auth | `auth/kubernetes` | A role per platform component, bound to its ServiceAccount in `atalaya-system` and to tokens with the audience `openbao` |

| Component | Its policy in OpenBao |
|-----------|-----------------------|
| `atalaya-secret-sync` | read `platform/data/*`: it copies the credentials of mcp connectors and model providers into Secrets of the platform namespace, the only place the gateway can take them from |
| `atalaya-http-connector` | read `platform/data/connectors/*` |
| `atalaya-ssh-connector` | sign with `ssh-client-signer/sign/*`; it can read no secret |

```bash
deploy/lab/bao.sh kv put platform/connectors/github-api value=ghp_...     # write a credential
deploy/lab/bao.sh read -field=public_key ssh-client-signer/config/ca     # for TrustedUserCAKeys on the hosts
```

A NetworkPolicy lets only the platform components labelled `atalaya.dev/secret-store-client: "true"` reach OpenBao; sandboxes cannot.

**This is a lab installation.** What changes in production:

| Lab | Production |
|-----|------------|
| One node, integrated storage on one volume | Three or five raft peers, with snapshots |
| Plain HTTP inside the cluster | TLS on the listener, and the platform components verifying it |
| Unsealed by itself with a static key kept in a Secret (`openbao-unseal`) | Auto-unseal with a KMS or an HSM |
| The root token is kept in a Secret (`openbao-init`), for `bao.sh` and the attack batteries | Root token revoked after the initial configuration; administrators log in with their own identity |
| Configured by a shell script | Configuration as code, applied by a pipeline; audit devices enabled |
| Roles accept any token of the component's ServiceAccount with the audience `openbao` | The same, plus short token TTLs tuned to the workload and alerting on denied logins |

## PostgreSQL

`postgres.sh` runs one small PostgreSQL (StatefulSet `atalaya-postgres`, 1 Gi volume) in the platform namespace,
applies the schema (`internal/audit/schema.sql`, `internal/conversation/schema.sql`) with a Job, and leaves the DSN
of the application role in the Secret `atalaya-audit-db`. The passwords are generated by the script and exist only
in Secrets. The decision service, the egress proxy and the BFF write the audit trail there; **without it they
refuse what they cannot record**, so run it before `make deploy`. Idempotent. `make test-postgres` runs
the tests of the append-only trail against it, each in a database of its own. The SSH and HTTP connectors and the
package mirror write there too (`config/default`). `make verify-audit-fail-closed` stops the database for a minute
and checks that tool calls, egress and package downloads are refused meanwhile and work again by themselves.

## Observability

`observability.sh` installs, in `atalaya-observability`, one process each of the OTel Collector, Prometheus,
Tempo, Loki and Grafana (`observability/stack.yaml`), with ephemeral storage, and writes the ConfigMap
`atalaya-telemetry` that tells the platform where they are (restart the platform's deployments after the first
run). Idempotent: a changed configuration restarts only its component.
It also loads the platform's alert rules into
Prometheus (`observability/alerts.yaml`; `make test-alerts` tests them, or `PROMTOOL_IN_CLUSTER=1 make test-alerts`
where `promtool` is not installed; `make verify-alerts` checks them here) and the
"Atalaya" dashboard into Grafana (`observability/atalaya-dashboard.json`: alerts, security, network, usage and platform
health). There is no Alertmanager: firing alerts are shown by Prometheus (`/alerts`) and by the dashboard.

| Component | Role | Retention | Memory in use (lab, 2.5 h of tests) | Limit |
|-----------|------|-----------|-------------------------------------|-------|
| OTel Collector | OTLP in; tails the logs of `atalaya-system`; traces to Tempo, logs to Loki | — | 70 to 125 Mi | 160 Mi |
| Prometheus | Scrapes the platform's pods every 10 s | 7 d or 1 GB | ~65 Mi | 384 Mi |
| Tempo | Traces | default of the image | ~100 Mi | 384 Mi |
| Loki | Logs | 48 h | ~130 Mi | 384 Mi |
| Grafana | Datasources and the "Atalaya" dashboard | — | ~270 Mi | 400 Mi |

About 0.65 GiB in all, measured with `kubectl top` (PostgreSQL adds ~60 Mi). Grafana: `kubectl -n atalaya-observability port-forward
svc/grafana 3000:3000`, user `admin`, password in the Secret `grafana-admin`. The web console is served by the BFF:
`kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443` and open `https://localhost:8443` (self-signed
certificate) with a user's token.

## Notes

- Memory: the VM takes 10 GiB. With Docker Desktop's Kubernetes running as well, a 24 GiB Mac is near its limit; stop one of them when using the other.
- gVisor on arm64 uses the `systrap` platform, so it needs no nested virtualization. Nested virtualization is enabled only for Kata Containers later (Apple M3 or newer, macOS 15 or newer).
- Cilium runs with `socketLB.hostNamespaceOnly=true`. gVisor pods have their own network stack, so Cilium's socket-level load balancer never sees their connections; without this setting a gVisor pod cannot reach any ClusterIP (found with the egress battery: the sandboxes could not reach the egress proxy's Service, with or without a NetworkPolicy).
- The k3s API is forwarded by Lima to `127.0.0.1:6443` on the host.
- Hubble and Hubble Relay run with Cilium (`cilium hubble enable` in `up.sh`); flows are read from the Cilium agent or through the Service `kube-system/hubble-relay` (`docs/network-providers.md`). Hubble keeps its default buffer of 4,095 flows per node, about a minute of this lab's traffic.
- The operator runs with the standard network provider. `hack/network-provider.sh cilium|standard` switches it (and the BFF's network source: Hubble with Cilium) without redeploying anything else; `NETWORK_PROVIDER=cilium make attacks-egress` does it for one run of the egress battery and switches back.
- KWOK is not part of the lab: `make scale N=100` installs v0.8.0 for one pass of the scalability experiment and removes it (`experiments/scale`).
- The operator's flags worth knowing in the lab: `--max-concurrent-reconciles` (4 by default: workers per controller) and `--runtime-classes` (the RuntimeClass of each isolation level; the chart's `isolation.runtimeClasses`).
- The VM shares the Mac with everything else. When the host is short of memory or busy, the VM stalls for seconds (the node goes `NotReady`, leases are lost and the operator restarts): measurements taken then are not comparable, and `experiments/scale` records the host's load with each pass for that reason.
- **Kernel.** The lab runs Ubuntu's kernel 7.0.0-38. With 7.0.0-43 (which `unattended-upgrades` installed by itself on 11/11/2026 and a reboot of the VM activated) AppArmor labels every container process `cri-containerd.apparmor.d//&unconfined` and denies signals between the processes of one container: `kill` of a child fails with "Permission denied", and PostgreSQL, whose processes wake each other with signals, hangs at start, so the whole platform fails closed. The VM is pinned to 7.0.0-38 (`/etc/default/grub.d/99-atalaya-lab-kernel.cfg`, the kernel packages on hold) and its automatic upgrades are off; `lima.yaml` turns them off for a new lab. Before upgrading the kernel, check `kubectl run t --rm -it --image=busybox -- sh -c 'sleep 9 & kill $!'`.
