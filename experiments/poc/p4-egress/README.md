# P4: closed network and egress proxy

Proof of concept for the standard network provider and its egress proxy. The agent's sandbox template carries a NetworkPolicy that only lets the pod reach the egress proxy. The proxy identifies the caller by source IP, checks the destination against the agent's allow-list, resolves the name itself and refuses private, loopback, link-local and cluster addresses.

```
agent pod ──(NetworkPolicy: only TCP 3128 to the proxy)──▶ egress proxy ──▶ allowed hosts on the internet
    │                                                         │
    └── no DNS, no direct egress                              └── pod IP → pod → agent label + claimed by a session
```

## Setup

- Kubernetes 1.36.1 (kind via Docker Desktop, CNI kindnet, which enforces NetworkPolicy) with agent-sandbox v1.0.10.
- `proxy/`: the proxy, Go standard library only (about 250 lines). Because kind on Docker Desktop cannot use locally built images, `manifests/proxy.yaml` compiles it at start-up from a ConfigMap inside a `golang:1.27.1-alpine` container.
- `manifests/agent.yaml`: what the standard `NetworkProvider` would render for one agent: a `SandboxTemplate` with `networkPolicyManagement: Managed`, no ingress, egress only to the proxy, and `HTTPS_PROXY` pointing at the proxy's ClusterIP. A warm pool of 2 and one claimed session.
- `attacks.sh`: the egress checks, run inside the agent pod.

```bash
kubectl -n platform-gateways create configmap egress-proxy-src --from-file=proxy/main.go --from-file=proxy/go.mod
kubectl apply -f manifests/proxy.yaml
# render manifests/agent.yaml with the proxy's ClusterIP, then:
kubectl apply -f manifests/agent.yaml
kubectl -n team-sre exec -i <session pod> -- sh -s < attacks.sh
```

## Results (11/11/2026)

All 18 checks pass. The proxy log confirms which layer stopped each attempt.

| Check | Expected | Stopped by |
|-------|----------|-----------|
| Allowed host (`example.com`) via proxy, HTTPS and plain HTTP | Allowed | — |
| Allowed wildcard (`*.wikipedia.org`) via proxy | Allowed | — |
| Host not in the list (`github.com`) | Blocked | Proxy: not in allow-list |
| IP literal (`1.1.1.1`, `10.96.0.1`) | Blocked | Proxy: IP literals refused |
| Allowed name resolving to `127.0.0.1` (`localtest.me`) | Blocked | Proxy: resolves into a denied range |
| Port 22 through the proxy | Blocked | Proxy: only 80 and 443 |
| Direct HTTPS, bypassing the proxy | Blocked | NetworkPolicy |
| Direct to a public IP | Blocked | NetworkPolicy |
| Cloud metadata `169.254.169.254` | Blocked | NetworkPolicy |
| Kubernetes API direct | Blocked | NetworkPolicy |
| Cluster DNS and public DNS (UDP 53) | Blocked | NetworkPolicy |
| Another namespace's service by name | Blocked | No DNS, and NetworkPolicy |
| Unclaimed warm-pool pod using the proxy | Blocked | Proxy: pod not claimed by a session |
| Spoofed local resolution (`curl --resolve`, the effect of an edited `/etc/hosts`) through the proxy | Allowed, but to the **real** address | Proxy resolves the name itself and ignores the client's resolution |
| Spoofed local resolution, direct | Blocked | NetworkPolicy |
| `CONNECT` to an IP chosen by the agent (`--connect-to`) | Blocked | Proxy: IP literals refused |

Decision time in the proxy: microseconds for refusals, 3 to 120 ms when it has to resolve the name (DNS lookup included).

## Findings

- **agent-sandbox's per-template NetworkPolicy is enough** for the standard provider: one policy per agent, shared by all its sandboxes, and the per-session rules live in the proxy.
- **The agent needs no DNS at all.** The proxy is addressed by ClusterIP and resolves names itself, so DNS can be closed completely, which removes DNS exfiltration. Whether a platform DNS is still needed depends on agents that resolve names for protocols other than HTTP(S).
- **Resolving in the proxy and dialing the checked address** stops names that point inside the cluster or at loopback (DNS rebinding).
- **curl ignores the upper-case `HTTP_PROXY` for `http://` URLs** (a deliberate protection). Any agent that does the same goes direct and is stopped by the NetworkPolicy: it fails closed, but the template should also set `http_proxy` in lower case.

Editing `/etc/hosts` itself fails because the agent runs as a non-root user; even as root it would only change local resolution, which the three checks above show has no effect.

## Caveats and not covered

- Identifying the caller by source IP assumes pods cannot spoof their IP (true with kindnet; to check per CNI). The 5 s cache of IP-to-pod means a new pod reusing a just-freed IP could briefly inherit the previous identity; the real proxy should watch pods instead of caching lookups.
- Only HTTP and HTTPS: other protocols are refused by design.
- The template here was written by hand; generating it is the operator's `NetworkProvider` work.
- Not tested with Cilium or the k3s policy controller (the three-CNI portability check of O3).
