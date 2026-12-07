# P2: session identity from the pod's projected token

Proof of concept for the agent's identity and the decision service. The agent pod only holds a projected ServiceAccount token with the gateways' audience. agentgateway validates it and passes its claims to the policy decision point (PDP), which resolves the session:

```
token claims (pod name + UID) ──▶ Pod (UID must match, running) ──▶ SandboxClaim (pod annotation + claim-UID label) ──▶ session label
```

Any break in the chain denies the call.

## Setup

- Kubernetes 1.36.1 (kind via Docker Desktop, 3 nodes) with agent-sandbox v1.0.10 (`sandbox-with-extensions.yaml`).
- `manifests/agent.yaml`: what the operator would generate for one `Agent`: ServiceAccount without API token, `SandboxTemplate` with a projected token (`audience: atalaya-gateway`, 10 min), `SandboxWarmPool`.
- `manifests/session.yaml`: what the operator would generate for one `AgentSession`: a `SandboxClaim` labelled `atalaya.dev/session: s1`.
- agentgateway v1.7.0 on the host with `jwtAuth` in **strict** mode against the cluster's JWKS, and CEL metadata (`jwt["kubernetes.io"]...`) sent to the PDP.
- `cmd/pdp`: resolves the session with client-go; `cmd/client`: calls one tool with a token. The upstream is P1's MCP server.

```bash
kubectl apply -f manifests/agent.yaml && kubectl apply -f manifests/session.yaml
kubectl get --raw /openid/v1/jwks > jwks.local.json
go build -o bin/ ./cmd/... && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/client-linux ./cmd/client
../p1-extmcp/bin/mcpserver -allow-any-host & bin/pdp & agentgateway -f agentgateway.yaml &
kubectl -n team-sre cp bin/client-linux <pod>:/tmp/client
kubectl -n team-sre exec <pod> -- /tmp/client -url http://host.docker.internal:3000/mcp -token-file /var/run/atalaya/token
```

## Results (11/11/2026)

| Test | Who | Result |
|------|-----|--------|
| T1 | Claimed pod with its projected token | **Allowed**, session `s1` resolved in 3 to 7 ms (direct API reads, no cache) |
| T2 | No token | **401** at the gateway |
| T3 | Kubernetes API token (default audience) | **401** at the gateway: `InvalidAudience` |
| T4 | Token with the right audience minted for another ServiceAccount (`kubectl create token --audience`), not bound to a pod | Passes the gateway, **denied by the PDP**: no pod identity |
| T4b | Token minted by hand and bound to the claimed pod (`kubectl create token --bound-object-kind Pod ...`) | **Allowed**: indistinguishable from the pod's own token (see findings) |
| T5 | Forged token (valid claims, wrong signature) | **401** at the gateway: `InvalidSignature` |
| T6 | Unclaimed warm-pool pod with its own valid token | **Denied by the PDP**: pod not claimed by any session |
| T7 | Token copied from a session that was then deleted | Passes the gateway (still within `exp`), **denied by the PDP**: pod no longer exists |

## Findings

- **The token carries what we need:** `kubernetes.io.pod.name` and `.uid`, namespace and ServiceAccount, and agentgateway exposes them to CEL. The claimed pod is linked to its claim by the annotation `agents.x-k8s.io/claim-name` and the label `agents.x-k8s.io/claim-uid`.
- **`jwtAuth` defaults to `mode: optional`, which lets requests without a token through.** It must be `strict`. The PDP also denies when there is no identity, as a second barrier.
- **The gateway validates tokens offline**, so a token stays valid until `exp` after its pod is gone. The PDP's pod UID check closes that gap (T7); keep `expirationSeconds` short.
- **Whoever can create `serviceaccounts/token` for the agent's ServiceAccount can impersonate a running session** (T4b). That permission must not be granted to teams in agent namespaces; it goes into the RBAC design and the attack suite.
- Warm-pool pods already hold valid tokens before being claimed; the PDP rejects them (T6).
- agentgateway forwards the client's `Host` header to the MCP upstream; the Go SDK rejects non-localhost hosts by default (DNS rebinding protection), so the test upstream runs with `-allow-any-host`.

## Not covered

- agentgateway **inside** the cluster fetching the JWKS remotely (`jwks.url`). The JWKS was copied to a file here; in the cluster, `/openid/v1/jwks` must be readable by the gateway (for example through the `system:service-account-issuer-discovery` role), and key rotation must be handled.
- Caching pods and claims in the PDP (informers) instead of reading them on every call.
