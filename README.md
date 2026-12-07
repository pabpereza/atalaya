# Atalaya

**Secure and observable-by-design AI agent platform for Kubernetes.**

*Atalaya* is Spanish for *watchtower*: it keeps watch over everything your AI agents send out.

A Kubernetes-native governance layer on top of [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) for running AI agents in production. The agent is free inside its sandbox; everything that leaves it (models, tools, network and DNS) goes through the platform, which authorizes and records it.

- **Per-tool and per-argument permissions** for MCP, SSH and API connectors, with human approval for critical actions.
- **Credential custody:** secrets are injected at the gateway and never enter the sandbox.
- **Network closed by default**, independent of the cluster CNI.
- **Observability and auditing** of every session, from a Headlamp plugin or a standalone web console.
- **Layered evaluation:** an automated attack suite that measures how much each protection contributes.

![Solution architecture](docs/arquitectura/arquitectura-solucion.svg)

More detail in [docs/arquitectura](docs/arquitectura/).

## Layout

```
.
├── api/v1alpha1/          Go types for the CRDs (Agent, AgentSession, Connector...)
├── cmd/
│   ├── operator/          Operator: reconciles the CRDs into agent-sandbox, the network, agentgateway and OPA
│   ├── egress-proxy/      Egress proxy: the sandboxes' only way out, with per-session host allow-lists
│   ├── pdp/               Decision service: every tool call is identified, judged against the grants and the agent's policies, held for approval and audited; model calls too, against the budgets
│   ├── ssh-connector/     SSH as a tool: allow-listed commands, without a shell or a terminal, with certificates that last minutes
│   ├── http-connector/    REST APIs as tools: permissions by method and path, the credential added on the way out
│   ├── secret-sync/       Copies credentials from OpenBao to where the gateway reads them
│   ├── package-mirror/    Package mirror: npm and PyPI through the platform, with a deny-list and every download recorded
│   ├── bff/               Console backend: sessions, observability queries and audit
│   └── kubectl-agents/    kubectl plugin for sessions
├── internal/              Shared packages (provider, network, gateway, policy, decision, approval, audit, identity...)
├── config/                Generated CRDs and RBAC, roles for people, admission policy and deployments
├── charts/agent-platform/ Helm chart, generated from config/ (make chart)
├── headlamp-plugin/       Console: Headlamp plugin
├── deploy/                Development (kind) and lab (k3s) environments
├── examples/              Example manifests
├── experiments/           Attack batteries, their test services (testbed) and scalability experiments
└── docs/                  API reference (api.md) and diagrams (arquitectura/)
```

## Development

Requirements: Go, kubectl, [ko](https://ko.build), controller-gen and, for the lab, [Lima](https://lima-vm.io/). No Docker needed.

```bash
deploy/lab/up.sh                          # lab VM: k3s, gVisor, Cilium, agent-sandbox (see deploy/lab)
export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
deploy/lab/agentgateway.sh                # agentgateway with its own controller and CRDs
deploy/lab/openbao.sh                     # OpenBao: credentials and the SSH certificate authority
make test                                 # vet, unit tests, generated code and manifests
make lab-load deploy                      # build the images, import them into the lab, deploy the platform
kubectl apply -f experiments/poc/p3-operator/agents.yaml
make attacks                              # attack batteries (egress, tools, ssh, http, llm, schedule, policies) against what the platform generates
make attacks-supply-chain                 # the package mirror's battery (installs real packages through the mirror)
make plugin                               # kubectl plugin: bin/kubectl-agents ("kubectl agents sessions list", ... once in the PATH)
NETWORK_PROVIDER=cilium make attacks-egress   # the egress battery with the Cilium network provider (docs/network-providers.md)
make scale N=100                          # scalability experiment with simulated sandboxes (experiments/scale)
```

The API is summarized in [docs/api.md](docs/api.md). The two network providers (standard and Cilium) are compared in [docs/network-providers.md](docs/network-providers.md).
The package mirror is described in [docs/package-mirror.md](docs/package-mirror.md), and the Helm chart in [charts/agent-platform](charts/agent-platform/README.md):

```bash
helm install atalaya charts/agent-platform --namespace atalaya-system --create-namespace   # the same objects as config/default
make chart test-chart                     # regenerate the chart after changing config/, and check it against Kustomize
make test-alerts                          # the Prometheus alert rules (deploy/lab/observability/alerts.yaml), with promtool
PROMTOOL_IN_CLUSTER=1 make test-alerts    # the same without promtool installed: in a short-lived pod of the lab
make verify-audit-fail-closed             # stops PostgreSQL for a minute: everything is refused, and recovers
```

## Status

Work in progress. Developed as the Trabajo Fin de Estudios (bachelor's thesis) of the Grado en Ingeniería Informática at [UNIR](https://www.unir.net/) (Universidad Internacional de La Rioja). Author: Pablo Pérez.

## License

[Apache 2.0](LICENSE).
