# Pinned versions

Versions the project is developed and evaluated against. Updated when a dependency is bumped.

| Component | Version | Notes |
|-----------|---------|-------|
| Go | 1.27.1 | Local toolchain |
| Kubernetes client libraries | v0.37.1 | Same as agent-sandbox |
| controller-runtime | v0.25.2 | Same as agent-sandbox |
| controller-gen | v0.23.0 | CRDs, deepcopy and RBAC |
| kubectl | 1.37.1 | |
| Kubernetes (development cluster) | 1.36.1 | kind via Docker Desktop, 3 nodes |
| kind | v0.33.0 | |
| Lab: Lima | 2.3.0 | `vz` VM on Apple Silicon (M4 Pro), Ubuntu 26.04.1 LTS, kernel 7.0.0-38 (pinned: 7.0.0-43 breaks signals inside containers, `deploy/lab/README.md`) |
| Lab: k3s | v1.36.6+k3s1 | Without flannel, kube-proxy or network policy controller |
| Lab: gVisor | 20261102 | `runsc`, platform systrap |
| Lab: Cilium | 1.20.4 | kube-proxy replacement, Hubble, `socketLB.hostNamespaceOnly=true` (needed by gVisor pods to reach Services); `cilium-cli` 0.20.2 |
| Lab: Hubble | 1.20.4 | The one shipped with Cilium 1.20.4 (agent, Relay and the `hubble` CLI inside the agent's container); flows read with `hubble observe` (`docs/network-providers.md`) |
| KWOK | v0.8.0 | Simulated nodes and pods for the scalability experiment only (`experiments/scale/run.sh`: `kwok.yaml` and `stage-fast.yaml` of the release; image `registry.k8s.io/kwok/kwok:v0.8.0`). Installed for each pass and removed after it |
| Helm | 4.3.1 | |
| ko | v0.19.1 | Operator and BFF images, no Docker needed |
| Headlamp | 0.46.0 | Helm chart 0.46.0 |
| `@kinvolk/headlamp-plugin` | 0.14.0 | Plugin build kit |
| Node.js | 26.9.0 | Plugin and web console build only (npm 11.19.1) |
| React / React DOM | 18.3.1 | Consoles. The version Headlamp 0.46.0 provides to plugins; the web console bundles the same one |
| Apache ECharts | 6.1.0 | Charts of the shared views (`web/packages/views`); bundled, tree-shaken to bar, line, Sankey, graph (the network map), scatter and lines (the plot of destinations by location) with the SVG renderer |
| `@fontsource/space-grotesk` / `@fontsource/jetbrains-mono` | 5.3.0 / 5.3.0 | Web console only: Space Grotesk (headings and figures; weights 500, 600 and 700) and JetBrains Mono (identifiers; 400 and 600), Latin subset, WOFF2. Both fonts are under the SIL Open Font License 1.1. Bundled into `apps/console/dist/assets` and served by the BFF with the console: no CDN and no request to another origin. The Headlamp plugin does not load them |
| TypeScript | 5.6.2 | Same as the Headlamp plugin kit |
| Vite / `@vitejs/plugin-react` | 6.4.6 / 4.7.0 | Web console build and dev server; same as the plugin kit |
| Vitest / jsdom | 3.2.7 / 24.1.3 | Tests of the views and the web console; same as the plugin kit |
| Testing Library | `react` 16.3.3, `dom` 10.4.2, `user-event` 14.6.9, `jest-dom` 6.9.1 | Component tests |
| ESLint | 8.57.1 | With `@typescript-eslint` 8.72.2, `eslint-plugin-react` 7.35.0, `react-hooks` 4.6.2 and `jsx-a11y` 6.10.2; same as the plugin kit |
| Prettier | 2.8.8 | Formatting of `web/` |
| axe-core | 4.14.0 | Automatic accessibility check of the views in a real browser (`web/e2e/a11y.mjs`), both consoles and both themes |
| `playwright-core` | 1.65.0 | Drives a headless Chromium for the browser checks of the consoles (`web/e2e`). Verified with Chromium headless shell build 1243; it is not part of either console's build |
| `@types/react` / `@types/react-dom` / `@types/node` | 18.3.31 / 18.3.7 / 20.19.43 | Typings |
| Base image | `gcr.io/distroless/static:nonroot` | |
| Test image base | `curlimages/curl:8.17.0` | Only `experiments/testbed`: the attack batteries need a shell in the sandbox |
| agent-sandbox | v1.0.10 | APIs `agents.x-k8s.io/v1beta1` and `extensions.agents.x-k8s.io/v1beta1` |
| agentgateway | v1.7.0 | Own controller and CRDs (`agentgateway.dev/v1alpha1`), Helm charts `oci://cr.agentgateway.dev/charts/agentgateway-crds` and `agentgateway` v1.7.0 (`deploy/lab/agentgateway.sh`) |
| Gateway API | v1.7.0 | Standard channel CRDs; the version agentgateway v1.7.0 is built against |
| OPA | v1.22.3 | Embedded as a Go library (`github.com/open-policy-agent/opa/v1/rego`) in the decision service and the operator |
| MCP Go SDK | v1.8.0 | `github.com/modelcontextprotocol/go-sdk`; the SSH and HTTP connectors (their MCP servers, stateless streamable HTTP) and the test MCP server and client (`experiments/testbed`) |
| OpenBao | 2.7.2 | `quay.io/openbao/openbao`; lab install in `deploy/lab/openbao.sh` (one node, integrated storage, static-key unsealing). KV v2 at `platform/`, SSH engine as a CA at `ssh-client-signer/`, Kubernetes auth. The platform talks to its HTTP API directly (`internal/secrets/openbao`), without a client library |
| `golang.org/x/crypto` | v0.58.0 | SSH client of the SSH connector (`internal/sshexec`); the version the module graph already selected |
| Envoy rate limit service protocol | v3 | The subset agentgateway v1.7.0 reports token usage with, kept in `internal/gateway/agentgateway/llm/rls.proto` (no dependency on go-control-plane) |
| SSH test host | `alpine:3.22` + `openssh-server` | Only `experiments/attacks/ssh`: OpenSSH installed with `apk` when the pod starts |
| Egress battery, root image | `alpine:3.22` | Only `experiments/attacks/egress` (the `raw` profile: a sandbox whose process is root, to check that it has no raw sockets). The other sandboxes of the battery use `curlimages/curl:8.17.0` |
| Flux (GitOps check only) | v2.10.1 | Only `hack/verify-gitops.sh` (`docs/gitops.md`): `source-controller` v1.10.2 and `kustomize-controller` v1.10.2 from the release's `install.yaml` (SHA-256 `4db2fb9c…b09392`, checked by the script), installed for the run and removed after it. The latest release on 27/11/2026; run in the lab on k3s v1.36.6 (its support matrix was not looked up). The Git server of the check is `alpine:3.22` with `git` and `git-daemon` from `apk`, served by `testbed git-server` |
| gRPC / protobuf (Go) | v1.85.0 / v1.36.12 | ExtMcp code generated with `protoc-gen-go` v1.36.10 and `protoc-gen-go-grpc` v1.5.1 (`make proto`, protoc 36.2) |
| Prometheus text format parser | `prometheus/common` v0.72.1, `prometheus/client_model` v0.6.3 | Only `experiments/scale` (reading `/metrics`); the versions the module graph already selected |
| Prometheus Go client | v1.25.0 | `github.com/prometheus/client_golang`, metrics of the egress proxy (the version controller-runtime already pulls in) |
| MCP specification | 2025-11-25 | Revision negotiated by the Go SDK through agentgateway in P1 |
| A2A specification | 1.0.0 | Latest released version of https://a2a-protocol.org/latest/specification/ (read 11/11/2026). JSON-RPC binding, `A2A-Version: 1.0`; own implementation in `internal/a2a` (no SDK) |
| Ollama (LLM mode of the ablation experiment) | 0.40.16 | Runs on the lab's host, outside the cluster; reached only through the gateway's model route (`experiments/ablation/manifests-llm.yaml`: a `ModelProvider` of type `openai-compatible`, a Service without selector and an EndpointSlice). Not part of the platform |
| Models of the LLM mode | `llama3.2:1b` `baf6a787fdff`, `qwen3:1.7b` `8f68893c685c` | Ollama library tags and digests (full digests in `experiments/ablation/results/<date>-llm/metadata.json`): Llama 3.2 1B (1.2B parameters, Q8_0, 1.3 GB) and Qwen3 1.7B (2.0B parameters, Q4_K_M, 1.4 GB). `qwen3:0.6b` `7df6b6e09427` (752M parameters, Q4_K_M) was only used in the prompt probes: it could not operate the tools |
| PostgreSQL | 18.6 | `docker.io/library/postgres:18.6-alpine`; audit trail and conversation history (`deploy/lab/postgres.sh`) |
| pgx | v5.11.0 | `github.com/jackc/pgx/v5`, PostgreSQL driver and pool |
| OpenTelemetry Go SDK | v1.47.0 | `go.opentelemetry.io/otel`, `/sdk`, `/trace` and the OTLP trace exporters over gRPC and HTTP |
| OpenTelemetry Collector | 0.165.0 | `opentelemetry-collector-contrib` (the `filelog` receiver is in contrib) |
| Prometheus | v3.16.0 | Single process, OTLP receiver on |
| Tempo | 3.1.1 | Single binary (`-target=all`), local storage |
| Loki | 3.7.9 | Single binary, filesystem storage, OTLP ingestion |
| Grafana | 13.3.1 | Datasources and the "Atalaya" dashboard provisioned |
| OpenTelemetry semantic conventions | GenAI (`gen_ai.*`), development status | Attribute names used by hand, no generated package |
| Hubble observer API | Cilium v1.20.4 | The subset the BFF reads flows with (`GetFlows` of Hubble Relay and the fields of a flow in use), kept in `internal/network/cilium/hubble/observer.proto` with Hubble's field numbers (no dependency on Cilium's Go module). Generated like the other protocols (`make proto`, protoc 36.2, `protoc-gen-go` v1.36.10, `protoc-gen-go-grpc` v1.5.1) |
| MaxMind DB file format | 2.0 | Geolocation databases for the Network view's map (`docs/bff-api.md`), read by the platform's own reader (`internal/geo`), without a library. No database is shipped; checked layouts: GeoLite2 City and DB-IP City Lite (not verified against a real file yet) |
| `robfig/cron` | v3.0.1 | `github.com/robfig/cron/v3`, the cron expressions of `AgentSchedule`. Five-field parser plus `@hourly`, `@daily`, `@weekly`, `@monthly`; `@every`, the other descriptors and `CRON_TZ=` are refused by the operator |
| `sigs.k8s.io/yaml` | v1.6.0 | The package mirror's lists and the chart generator; the version the module graph already selected (no change to `go.mod`) |
| npm registry API / PyPI simple API | CommonJS registry (packuments and tarballs) / PEP 503 and PEP 691 (`api-version` 1.x), files' metadata PEP 658 | What the package mirror serves and rewrites (`internal/pkgmirror`); upstreams `registry.npmjs.org`, `pypi.org/simple`, `files.pythonhosted.org` |
| Supply-chain battery images | `node:22-alpine`, `python:3.13-alpine` | Only `experiments/attacks/supply-chain` (sandbox images with npm and pip). Tags, not digests. First run on 11/11/2026: both work with the mirror, as the lab pulled them that day (digests not recorded); the package versions the battery installs were confirmed against the public registries (`experiments/attacks/supply-chain/README.md`) |
| promtool | v3.16.0 | Tests of the alert rules (`make test-alerts`); the one shipped with Prometheus v3.16.0 (`PROMTOOL_IMAGE` in CI) |
| GitHub Actions | `actions/checkout` v7.0.1, `actions/setup-go` v7.0.0, `actions/setup-node` v7.1.0, `azure/setup-helm` v5.1.0, `ko-build/setup-ko` v0.10, `helm/kind-action` v1.15.2 | Pinned by commit in `.github/workflows/` (the comment next to each pin names the release) |
