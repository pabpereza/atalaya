# P5: Headlamp plugin with a live view from the BFF

Proof of concept for the console as a Headlamp plugin with a BFF in the cluster. The code is not throwaway: it is the first version of the BFF (`cmd/bff`), the Headlamp plugin (`headlamp-plugin/`) and the lab install of Headlamp (`deploy/lab/headlamp/`).

```
browser ──▶ Headlamp (user's token) ──▶ API server ──services/proxy──▶ atalaya-bff ──SSE──▶ view "Agent sessions (live)"
                                                                             ▲
                                                                  watches AgentSessions
```

## Setup

- Lab cluster (`deploy/lab`), operator and BFF deployed with `make lab-load deploy`.
- Headlamp 0.46.0 from its Helm chart, with the plugin mounted from a ConfigMap (`deploy/lab/headlamp/values.yaml`). The chart's default `cluster-admin` binding for Headlamp's own ServiceAccount is disabled: users log in with their own token.
- A test user, `console-viewer` (`deploy/lab/headlamp/viewer.yaml`): read access to agents and sessions, `services/proxy` on the BFF only.
- Plugin built with `@kinvolk/headlamp-plugin` 0.14.0 (Node 26.9.0); bundle of 2.2 kB.

```bash
cd headlamp-plugin && npm ci && npm run build && cd ..
kubectl -n headlamp create configmap headlamp-plugin-atalaya \
  --from-file=main.js=headlamp-plugin/dist/main.js --from-file=package.json=headlamp-plugin/package.json
helm upgrade --install headlamp headlamp/headlamp --version 0.46.0 -n headlamp -f deploy/lab/headlamp/values.yaml
kubectl apply -f deploy/lab/headlamp/viewer.yaml
kubectl -n headlamp port-forward svc/headlamp 4466:80     # then log in with: kubectl -n headlamp create token console-viewer
```

## Results (11/11/2026)

| Check | Result |
|-------|--------|
| SSE through the API server's service proxy | Streams without buffering: an event arrives 56 ms after the change |
| Plugin loaded in Headlamp, login with the test user | Sidebar entry and view work; the stream connects with the user's session cookie (`EventSource` with credentials) |
| Live view | Sessions appear without reloading; a session's phases arrive in order: `Pending`, `Working` 15 ms later, `Completed` when `maxDuration` ends |

## Findings

- **The BFF does not know who the user is.** Through the service proxy it only receives `Accept`, `Accept-Encoding`, `User-Agent`, `X-Forwarded-For` and `X-Forwarded-Uri`. RBAC decides who can reach the BFF, not what each user sees through it. See the decision below.
- `getCluster()` is declared in the plugin typings but not provided at runtime by Headlamp 0.46; the plugin reads the cluster from the route instead.
- Headlamp lists CRDs to build its sidebar, so even a read-only console user needs `list` on `customresourcedefinitions`.
- The plugin template's `package-lock.json` had a stale integrity hash for `@kinvolk/headlamp-plugin` 0.14.0; npm refused to install it. The lock file was regenerated from the registry and `npm audit signatures` verified 1,262 packages. Install scripts (`esbuild`, `@swc/core`, `msw`) are not needed to build and stay blocked.
- After `rollout restart` of the operator, sessions created in the next ~15 s wait for the new leader (lease duration).

## Decision needed: user identity in the BFF

Options:

1. **Kubernetes objects are read by the plugin directly** through Headlamp, under the user's RBAC; the BFF only serves data that is not in Kubernetes (A2A messages, metrics, audit) and authorizes it per namespace with a `SubjectAccessReview` once it knows the user.
2. **The BFF as an aggregated API server**: the API server authenticates the user and forwards the identity to it. The standard way, but more work.
