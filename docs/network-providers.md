# Network providers

How the operator closes the network of the sandboxes. The Atalaya kinds are the same with both providers: the `egress` rules of `AgentPolicy` (applied to agents by `PolicyBinding`) and `ClusterEgressPolicy` (`docs/api.md`). The provider is chosen at installation with the operator's flag `--network-provider`.

| | `standard` (default) | `cilium` |
|---|---|---|
| Needs | Any CNI that enforces NetworkPolicy | Cilium as the CNI (checked with 1.20.4) |
| Where a connection is decided | In the egress proxy (`cmd/egress-proxy`) | On the node (eBPF), from Cilium policies |
| What the operator generates per agent | A NetworkPolicy in the sandbox template: gateways and egress proxy only | The same NetworkPolicy with the gateways only, plus a `CiliumNetworkPolicy` with the agent's hosts (`toFQDNs`) and DNS rules |
| Platform ceiling (`ClusterEgressPolicy`) | Applied by the proxy to every request | One `CiliumClusterwideNetworkPolicy` with deny rules (ranges and ports); denied hosts are left out of each agent's policy |
| DNS in the sandbox | None (the proxy resolves) | Only the names of the agent's policies, through the cluster DNS |
| Record | The proxy's audit log: one line per request with session, agent, rule and reason | Hubble: every flow and DNS query with verdict, pod and labels |
| Code | `internal/network/standard`, `internal/egress` | `internal/network/cilium` (the only package that knows Cilium's API; its objects are handled as unstructured, without Cilium's Go module) |

## Installing and switching

```bash
kubectl apply --server-side -k config/default            # standard provider
kubectl apply --server-side -k config/network-cilium     # Cilium provider: config/default + RBAC + the flag

hack/network-provider.sh status                          # on a running platform: the operator's flag, its RBAC and the BFF's network source
hack/network-provider.sh cilium
hack/network-provider.sh standard                        # also removes every generated Cilium policy
```

The Cilium provider needs more RBAC than the standard one (`config/network-cilium/rbac.yaml`): reading the agent policies and their bindings and writing `CiliumNetworkPolicy` and `CiliumClusterwideNetworkPolicy`. It is kept apart so that an operator running with the standard provider does not hold it. The operator refuses to start with `--network-provider=cilium` on a cluster that does not serve those kinds.

**Going back to the standard provider must remove the generated Cilium policies** (label `atalaya.dev/network-provider=cilium`). The standard provider does not know them, and left behind they would keep each agent's hosts open for direct connections, past the proxy. `hack/network-provider.sh standard` does it, and the egress battery checks that none is left.

A switch rewrites every agent's sandbox template. Warm sandboxes are replaced; the sandbox of a running session keeps the environment it started with (the proxy variables, or their absence). Switch when no session is running.

## The standard provider on other CNIs

The standard provider only asks the cluster to enforce the Kubernetes NetworkPolicy API, so the same egress battery (`experiments/attacks/egress`, 75 checks with this provider) has to pass whatever the CNI. Run on 11/11/2026:

| Cluster | CNI and NetworkPolicy enforcement | runc (`ISOLATION=container`) | gVisor (`userspace-kernel`) |
|---------|-----------------------------------|------------------------------|-----------------------------|
| Lab: k3s v1.36.6+k3s1 | Cilium 1.20.4, replacing kube-proxy, `socketLB.hostNamespaceOnly=true` | pass (earlier runs) | pass, 75/75 |
| Temporary VM: k3s v1.36.6+k3s1 with its defaults | flannel (vxlan), kube-proxy and k3s' own network policy controller (kube-router v2.11.1-k3s1) | pass, 75/75 | pass, 75/75 |
| Temporary VM: kind v0.33.0, node `kindest/node:v1.37.0` | kindnet (`kindnetd:v20260820-69b56db7`), kube-proxy | pass, 75/75 | not run: kind's node has no `runsc` |

In the two temporary clusters only what the battery needs was installed: agent-sandbox v1.0.10, the CRDs, the RBAC, the admission policies, the operator (`--gateway=none`) and the egress proxy (`--audit=log`: no PostgreSQL there), from the same images as the lab. What is not shown there: the gateway, the decision service and the audit trail (they do not depend on the CNI), and gVisor on kindnet. With these CNIs a direct attempt that the NetworkPolicy drops is not recorded anywhere (no Hubble): the battery says so, and it is the documented limit of this provider.

To repeat it (a 2 CPU, 4 GiB Lima VM is enough; stop the lab VM first if the machine is short of memory, and mind that both VMs forward the API server to the host):

```bash
# 1. k3s with its default network: deploy/lab/lima.yaml with fewer resources and, in INSTALL_K3S_EXEC,
#    "server --write-kubeconfig-mode 644 --disable=traefik,servicelb,metrics-server" (flannel, kube-proxy and
#    the network policy controller stay on). Then, with that cluster's kubeconfig:
kubectl apply -f - <<<'{"apiVersion":"node.k8s.io/v1","kind":"RuntimeClass","metadata":{"name":"gvisor"},"handler":"runsc"}'
kubectl apply --server-side -f https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.10/sandbox-with-extensions.yaml
for c in operator egress-proxy testbed; do                      # images built by `make image`
  limactl copy bin/$c-image.tar <vm>:/tmp/ && limactl shell <vm> sudo k3s ctr images import /tmp/$c-image.tar
done
for d in crd rbac admission manager egress-proxy; do kubectl kustomize config/$d; echo ---; done |
  perl -pe 's/- --audit=postgres/- --audit=log/; s/^(\s+)- --network-provider=standard$/$&\n$1- --gateway=none/' > minimal.yaml
kubectl apply --server-side -f minimal.yaml; kubectl apply --server-side -f minimal.yaml   # twice: the namespace is not the first object
ISOLATION=container make attacks-egress && make attacks-egress

# 2. kindnet, in the same VM: stop k3s (systemctl stop k3s; k3s-killall.sh), install docker.io and kind,
#    `kind create cluster`, `kind load image-archive` the three images, and the same manifests.
ISOLATION=container make attacks-egress
```

## What the Cilium provider generates

For an agent `sre-agent` bound (by a `PolicyBinding`) to an `AgentPolicy` that allows `docs.nginx.com` and `*.wikipedia.org` on 443:

```yaml
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: atalaya-egress-sre-agent          # owned by the Agent: deleted with it
  labels: { atalaya.dev/agent: sre-agent, atalaya.dev/network-provider: cilium }
spec:
  endpointSelector: { matchLabels: { atalaya.dev/agent: sre-agent } }
  egress:
  - toEndpoints: [{ matchLabels: { "k8s:io.kubernetes.pod.namespace": kube-system, "k8s:k8s-app": kube-dns } }]
    toPorts:
    - ports: [{ port: "53", protocol: UDP }, { port: "53", protocol: TCP }]
      rules: { dns: [{ matchPattern: "**.wikipedia.org" }, { matchName: docs.nginx.com }] }
  - toFQDNs: [{ matchPattern: "**.wikipedia.org" }, { matchName: docs.nginx.com }]
    toPorts: [{ ports: [{ port: "443", protocol: TCP }] }]
---
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata:
  name: atalaya-egress-ceiling            # one for the platform
spec:
  endpointSelector: { matchExpressions: [{ key: atalaya.dev/agent, operator: Exists }] }
  enableDefaultDeny: { egress: false, ingress: false }
  egressDeny:
  - toCIDR: [10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, ...]     # built-in ranges + deny.cidrs
  - toEntities: [world]
    toPorts: [{ ports: [{ port: "1", endPort: 79 }, { port: "81", endPort: 442 }, { port: "444", endPort: 65535 }] }]
```

- **Hosts.** `*.example.com` in Atalaya means every subdomain at any depth; it becomes Cilium's `**.example.com` (Cilium's single `*` stops at a dot). Hosts are grouped by the set of ports they end up with; ports of several policies add up, as in the proxy.
- **DNS.** The sandbox may ask the cluster DNS, and only it, for exactly the names of its policies. Cilium's DNS proxy answers everything else itself (`REFUSED`), and learns from the answers which addresses the `toFQDNs` rules stand for: an address that no allowed name resolved to is never open, so local resolution tricks (`/etc/hosts`, `--resolve`) lead nowhere. Sandboxes get `ndots:1`, so a name with a dot is asked as it is: with the cluster's default search list the first question would be `name.<namespace>.svc.cluster.local`, which is refused, and some resolvers (musl) stop there.
- **Ceiling.** Deny rules win over any allow rule in Cilium, of this platform or not. The ranges apply to what is outside the cluster (a CIDR rule does not match the cluster's own pods, which is why denying `10.0.0.0/8` does not cut the gateways); the cluster's own addresses are closed by default, as nothing allows them. The ports are closed towards `world` only, so the cluster DNS and the gateways are not affected.
- **Deny rules of the agent's policies.** A host that an `egress.deny` rule of a bound `AgentPolicy` covers on every port is not translated (so its name is `REFUSED`); one it covers on some ports keeps only the others. As with the ceiling, Cilium cannot deny a name inside an allowed pattern: an allowed wildcard that a deny rule covers only in part is left out entirely, and the operator logs it.
- **An agent that no `AgentPolicy` is bound to has no `CiliumNetworkPolicy`**: only the template's NetworkPolicy applies, without DNS and without a way out.
- **The template's NetworkPolicy stays** (gateways only). Cilium adds what its own policies allow to it. If the Cilium objects are missing or deleted, the sandbox is closed, not open; the operator watches the policies it generates and puts back one that is edited or removed.

## The egress proxy and DNS with the Cilium provider

Decision of this implementation (the design only settled it for the standard provider):

- **The egress proxy is not used.** Sandboxes get no proxy variables and their NetworkPolicy does not open the proxy; they connect directly and the node filters. The proxy's Deployment stays (it is part of `config/default`) but nothing reaches it. Mixing both, with the proxy for HTTP and Cilium for the rest, was discarded: two ways out with different rules, and no way to compare the providers.
- **The sandbox has DNS, restricted to the allowed names.** Without the proxy somebody has to resolve, and Cilium's FQDN rules only work on names the sandbox itself resolved through its DNS proxy.
- **Traffic to the gateways is the same** with both providers: by address (`ATALAYA_GATEWAY_URL`), allowed by the template's NetworkPolicy, never through DNS.
- Agents need no change: without proxy variables their HTTP clients connect directly. An agent that hard-codes the proxy would not work with this provider.

## Differences that matter

Found and checked with the egress battery (`experiments/attacks/egress`, both providers).

| Case | `standard` | `cilium` |
|------|-----------|----------|
| Host not in the policy | Proxy answers `403`, logged with session and rule | DNS answers `REFUSED`; no connection; DNS query logged as dropped |
| IP literal as destination | `403` (`ip-literal`) | Dropped on the node, logged |
| Allowed name that resolves to a private or cluster address | `403` (`resolves-to-denied-address`) | Dropped by the ceiling (ranges) or by default (cluster addresses); a name that resolves to `127.0.0.1` reaches only the sandbox itself |
| Name with several addresses, one of them internal | Refused as a whole | The public addresses work, the internal one is dropped |
| Host denied by a `deny` rule of a bound `AgentPolicy` | `403` (`host-denied-by-policy`), names the policy | Not translated, so `REFUSED`. An allowed wildcard that the deny rule covers in part is left out entirely |
| Host denied by a `ClusterEgressPolicy` | `403` (`host-denied-by-ceiling`), names the policy | Not translated, so `REFUSED`. **An allowed wildcard that the ceiling denies in part is left out entirely** (Cilium cannot deny a name inside an allowed pattern); the operator logs it |
| Port above the ceiling | `403` (`port-above-ceiling`) | Not translated, and denied by the ceiling policy |
| Direct connections (not through the proxy) | Dropped by the NetworkPolicy, **not logged** unless the CNI logs flows | Dropped and logged by Hubble |
| Protocols | HTTP and HTTPS (`CONNECT`) only | Any TCP protocol on the allowed ports |
| **Warm sandbox nobody has claimed** | Refused (`not-claimed`) | **Allowed**: the policy belongs to the agent |
| **Session that is paused** (budget) or not active | Refused (`session-not-active`) | **Allowed** while its sandbox exists |
| DNS exfiltration, domain not allowed | Impossible: the sandbox has no DNS | Refused by the DNS proxy, each query logged |
| DNS exfiltration, domain allowed by wildcard | Only through the proxy's own resolution of a requested name; logged in full | The query is forwarded: data can reach that domain's name servers. No limit on length or rate; each query logged |
| Who the record names | Session, agent, pod, rule, reason | Pod and its labels (agent); the session is the one whose `status.sandbox` is the pod; no rule or reason, but the policy that dropped or allowed the flow |
| The console's Network view | From the proxy's log and counter | From Hubble's flows, read by the BFF: same queries, plus direct attempts and DNS queries; history in memory since the BFF started; no byte counts |
| Change of an `AgentPolicy` or a `PolicyBinding` | Next request (the proxy reads them) | Next reconcile of the agent, then Cilium's propagation |

**Per agent, not per session.** With the standard provider the proxy checks the session behind every request. A Cilium policy selects pods by label, and the only labels the platform controls on a sandbox are those of its template, shared by all the agent's sandboxes. Gating by session would need a label on the pod of each active session. It was tried in the lab: Cilium 1.20.4 took 19 to 31 seconds to apply a policy after a label of a running pod changed (the pod gets a new security identity), which would leave every new session without egress for that long, and a paused one with egress for as long. So the policy is per agent, and what a session may do while paused is enforced where it still is with both providers: tools and models, in the decision service.

## Hubble

With the Cilium provider Hubble is the record of the network: every flow and every DNS query of a sandbox, with its verdict, the pod, its labels (`atalaya.dev/agent`) and, for allowed connections, the name the address was resolved from. Nothing is sampled, but Hubble keeps a **ring buffer** per node (4,095 flows by default, about a minute of this lab's traffic): for an audit trail the flows have to be exported as they happen.

```bash
# Flows of an agent's sandboxes, live (from a node's agent; needs no extra tooling):
kubectl -n kube-system exec ds/cilium -c cilium-agent -- \
  hubble observe --follow --namespace team-sre --label atalaya.dev/agent=sre-agent -o jsonpb
# What was dropped, and the DNS queries:
... hubble observe --namespace team-sre --verdict DROPPED
... hubble observe --namespace team-sre --protocol dns
# Whole cluster, through Hubble Relay (gRPC; Service kube-system/hubble-relay, port 80):
kubectl -n kube-system port-forward svc/hubble-relay 4245:80 & hubble observe --server localhost:4245 ...
```

Fields of a flow (`-o jsonpb`) that the Network view and the evaluation use: `verdict` (`FORWARDED`, `DROPPED`), `source.namespace`, `source.pod_name`, `source.labels`, `IP.destination`, `l4.TCP.destination_port`, `destination_names`, `l7.dns.query` and `l7.dns.rcode` for DNS, `drop_reason_desc`, and `time`. The session is the `AgentSession` whose `status.sandbox` is `source.pod_name`.

The lab's Cilium already runs Hubble and Hubble Relay (`deploy/lab/up.sh`); nothing else has to be exposed to read flows.

**The console's Network view reads Hubble with this provider.** The BFF follows the flows of the sandboxes from Hubble Relay (`--network-source=hubble`, set by `config/network-cilium` and by the chart; `--hubble-relay`, default `hubble-relay.kube-system.svc:80`) and answers the same `network.*` queries it answers from the egress proxy's log with the standard provider (`docs/bff-api.md`, "Predefined queries"): the connections the sandboxes opened, **the direct attempts the node dropped** and **their DNS queries**, with the session each pod runs. It talks to Relay with a minimal copy of Hubble's protocol (`internal/network/cilium/hubble/observer.proto`: `GetFlows` and the fields in use), not with Cilium's Go module. What to know:

- **The history lives in the BFF's memory**, from when it started: Hubble's buffers hold about a minute, so the BFF counts flows as they arrive (per minute, for 7 days). Restarting the BFF empties the view. It feeds charts and alerts (`atalaya_network_flows_total`); it is not an audit trail.
- A flow Hubble drops from its buffer before the BFF reads it is lost; Hubble says how many (`atalaya_network_flows_lost_total`, alert `AtalayaNetworkFlowsLost`). A larger buffer (`hubble.eventBufferCapacity`) makes it rarer; it restarts the Cilium agent.
- Changing provider on a running platform changes the BFF's flag too: `hack/network-provider.sh` sets `--network-source=hubble` with `cilium` and removes it with `standard`, restarting the BFF when it changes (its in-memory flows are lost; the consoles reconnect).
- Hubble's own metrics (`hubble.metrics.enabled={dns,drop,flow}`) are not needed for this and are not enabled.

`hack/verify-network-view.sh` (`make verify-network-view`) checks the view on a running platform, with either provider.

On a cluster whose CNI is Cilium, Hubble also sees what the **standard** provider's NetworkPolicy drops. The egress battery reports it as extra information; on another CNI those attempts leave no record.

## Limits of the Cilium provider

- Per agent, not per session (above).
- No limits on DNS query length or rate (expected them from Cilium's DNS rules; they have none).
- A ceiling host that falls inside an allowed wildcard removes the whole wildcard for that agent.
- The cluster DNS is selected by the labels of CoreDNS (`k8s-app: kube-dns` in `kube-system`); other DNS deployments need the provider's configuration changed in `cmd/operator`.
- The `CiliumClusterwideNetworkPolicy` is one object for the platform, without an owner: it stays while the provider is in use and is removed by `hack/network-provider.sh standard`.
- Each agent reconcile reads the two Cilium objects from the API server (they are not cached).
- Hubble is a buffer, not a store (above): the Network view's history is what the BFF has counted since it started, and nothing of it is in the audit trail.
