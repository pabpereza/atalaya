# The API as infrastructure as code (GitOps)

Atalaya's objects are plain Kubernetes resources, so they can be kept in Git and applied by a GitOps tool. `hack/verify-gitops.sh` (`make verify-gitops`) checks it on a running platform, with `kubectl` and with **Flux**. It is the check of objective O1: the example manifests apply, applying them twice changes nothing, and the validation (OpenAPI and CEL rules) refuses invalid manifests.

```bash
export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
make lab-load TEST_IMAGES=testbed COMPONENTS= AGENT_IMAGES=   # the Git server uses the testbed image
make verify-gitops               # about ten minutes; removes everything it installed
KEEP=1 hack/verify-gitops.sh     # leave it all in place to look around
hack/verify-gitops.sh cleanup    # remove what a KEEP=1 or interrupted run left
```

## What it sets up

| Piece | What | Why this way |
|-------|------|--------------|
| Flux v2.10.1 | `source-controller` v1.10.2 and `kustomize-controller` v1.10.2 only, from the release's `install.yaml` (checked against a SHA-256 kept in the script) with the other controllers and their CRDs taken out. Namespace `flux-system` | The namespace is the one Flux's manifests are written for. The script refuses to run where Flux, or that namespace, already exists: it removes what it installs |
| Git repository | A pod in `atalaya-gitops-git`: Alpine with `git`, served over HTTP by `testbed git-server` (git's own `http-backend`; read only, no credentials) | Nothing depends on a Git hosting service or on a secret. Commits are made inside the pod |
| The examples | `examples/manifests`, with three changes: the `RuntimeClass` is left out (not an Atalaya kind, and pruning it would take gVisor from the cluster); `team-sre` becomes `atalaya-gitops-demo`; the `AgentSession` gets a name instead of `generateName` | The lab already has a `team-sre`, and a declarative tool cannot apply `generateName`. The script refuses to run if any object of the examples already exists: a tool that prunes deletes what it manages |

While it runs, the examples are live: their `ClusterEgressPolicy` applies to every sandbox of the cluster and their grants select agents by label. Run it when no session depends on the cluster.

## What it checks

| Step | Check |
|------|-------|
| `kubectl`, first apply | Every example is accepted and created; the operator provisions the `Agent` (`Ready`) |
| `kubectl`, second apply | Nothing is created; `generation` and `resourceVersion` of every object are the same; `kubectl diff` finds nothing. `kubectl` itself says `unchanged` for every object but the `AgentPolicy` with egress rules, for which it says `configured`: see below |
| `kubectl`, invalid manifests | A value outside an enum (OpenAPI) and a `Budget` without limits (CEL rule) are refused, with the reason |
| Flux, first reconciliation | `GitRepository` and `Kustomization` are `Ready`; the commit is the one applied; every object exists and carries the Kustomization's label; the `Agent` is `Ready` |
| Flux, second reconciliation | No `generation` changed, no `resourceVersion` changed, and kustomize-controller's last write to each object is still the first one. Its own log is read too, when it has a per-object report |
| A change in Git | The new value is in the cluster, the Kustomization applied the new commit, and only that object got a new `generation` |
| Prune | Removing the `AgentSession` and the `ToolApproval` from Git removes them from the cluster, and with the session what the operator had generated for it |
| Invalid commit | A commit with an invalid object, a valid new object and a change to an existing one: the Kustomization is not `Ready` and names the object and the reason; the last applied commit does not move; **neither the new object nor the change is applied**. Twice: an OpenAPI violation and a CEL one. Reverting the commit brings it back to `Ready` |
| Removal | Deleting the Kustomization removes every object of the examples; then Flux, its CRDs and the Git server go, and the script checks that nothing is left |

A `resourceVersion` also moves when the platform writes a status (a session's phase, a budget's usage). The script waits for the objects to settle before comparing, and if one still moves it looks at who wrote it: only a write by the tool that applied counts as a failure; a write by the platform is listed as `INFO`.

## What the first runs showed (27/11/2026, lab: k3s v1.36.6, Flux v2.10.1)

- Every check passes. Flux v2.10.1 worked on Kubernetes 1.36 as installed here (two controllers only).
- **`kubectl apply` twice says `configured` for the example `AgentPolicy` `sre-egress`**, although nothing is written (same `resourceVersion`, and `kubectl diff` is empty). A rule without `ports` gets `ports: [443]` from the CRD's default; client-side apply compares its manifest with the live object, sees the list differ and sends it again; the API server applies the default again and finds no change. The word is kubectl's, not a change in the cluster. Writing the default in the manifest, or `kubectl apply --server-side`, avoids the message. Flux applies server-side and reports the object `unchanged`.
- The `Connector`s and the `ModelProvider` of the examples that name a secret are `Ready=False` (`Rejected`, `Invalid`): their secrets and hosts do not exist in the lab. The `Agent`, the grants and the `Budget` are `Ready`.

## Limits

- **Flux only.** The acceptance criterion of O1 asks for a GitOps tool without naming one; Flux was the one tried. Argo CD exercises the same properties (server-side apply, drift, pruning, validation before applying), but it has not been tried.
- The examples point at services, secrets and an agent image that do not exist. `Connector`s and `ModelProvider`s report whatever the gateway says about them (listed as `INFO`), and the example session stays `Pending`. The check is about the API objects, not about a working agent.
- Flux v2.10.1 was chosen as the latest release on 27/11/2026. Its support matrix was not looked up; it ran on the lab's Kubernetes (v1.36.6).
- The cluster must pull `ghcr.io/fluxcd/*` and `alpine:3.22`, reach Alpine's package mirror (the Git pod installs `git` and `git-daemon` when it starts) and the workstation must reach `github.com` for Flux's manifest.
