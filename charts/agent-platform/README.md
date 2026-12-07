# Atalaya Helm chart

Installs the platform: the CRDs, the operator, the decision service, the egress proxy, the SSH and HTTP connectors, the credential sync, the console backend (BFF), RBAC (the components' and the three roles for people) and the admission policies. Optionally, the package mirror.

```bash
helm install atalaya charts/agent-platform --namespace atalaya-system --create-namespace
kubectl label namespace atalaya-system pod-security.kubernetes.io/enforce=restricted

helm install atalaya charts/agent-platform -n atalaya-system --create-namespace \
  --set network.provider=cilium            # the Cilium network provider (needs Cilium as the CNI)
```

Not installed by the chart, and needed (as with `config/default`): agent-sandbox, a gateway (agentgateway, `deploy/lab/agentgateway.sh`), OpenBao for the credentials, and PostgreSQL with the Secret that holds its DSN. **Until that Secret exists every tool call and connection is denied**: the platform fails closed on its audit trail. The chart creates no Secret and its values hold none.

## The chart is generated from `config/`

`config/` (Kustomize) is the source. The templates, `crds/` and `files/` of this chart are **written by `hack/chartgen`** from those manifests; do not edit them. Written by hand: `Chart.yaml`, `values.yaml`, `templates/_helpers.tpl`, `templates/NOTES.txt` and this page.

```bash
make chart          # regenerate after changing anything under config/
make test-chart     # up to date? lints? renders what Kustomize renders?
```

What keeps the two from drifting, all in `go test ./hack/chartgen` (part of `make test` and of CI):

| Check | What it catches |
|-------|-----------------|
| The chart in the repository is what `config/` generates | A manifest changed and `make chart` was not run |
| `helm template` with the default values equals `kubectl kustomize config/default`, object by object and field by field | Anything the generator got wrong |
| `network.provider=cilium` equals `config/network-cilium`; `packageMirror.enabled=false` takes away exactly `config/package-mirror`; `audit.connectors=log` takes away exactly what `config/components/connectors-audit-postgres` adds | A value that does not mean what its Kustomize counterpart means |
| A substitution or an insertion that no longer finds its place, a new directory in `config/default`, a new connector manifest, a kustomization with patches | The chart silently losing a value or a component: the generator fails instead |
| `helm lint --strict`; no `Secret` rendered; no secret-looking default in `values.yaml` | |

A new flag or a new object in an existing manifest needs nothing: it reaches the chart as it is on the next `make chart`. A new *setting that installations should be able to change* needs a rule in `hack/chartgen/main.go` and a value here.

## Values

| Value | Default | |
|-------|---------|---|
| `image.registry`, `image.tag`, `image.pullPolicy` | `atalaya.local`, `dev`, `IfNotPresent` | Images are `<registry>/<component>:<tag>`. The defaults are the lab's (`make lab-load`); a published release sets its own |
| `network.provider` | `standard` | `standard` or `cilium` (`docs/network-providers.md`). `cilium` adds the operator's RBAC on Cilium's policies and makes the console's Network view read Hubble |
| `network.hubble.relay` | `""` | Hubble Relay's address; empty: `hubble-relay.kube-system.svc:80` |
| `isolation.runtimeClasses` | `{}` | RuntimeClass per isolation level. See below |
| `secretStore.openbao.address`, `.audience` | `http://openbao.openbao.svc:8200`, `openbao` | Where the credentials live. The components log in with their ServiceAccount |
| `audit.mode` | `postgres` | `postgres` or `log`, for the decision service, the egress proxy, the BFF and the package mirror |
| `audit.connectors` | `postgres` | The same for the SSH and HTTP connectors (`log`: their output only) |
| `audit.dsnSecret.name`, `.key` | `atalaya-audit-db`, `dsn` | The Secret with the database's DSN, created outside the chart |
| `telemetry.configMap` | `atalaya-telemetry` | Optional ConfigMap with the collector's, Prometheus' and Loki's addresses |
| `admission.enabled` | `true` | The ValidatingAdmissionPolicies. Part of the security model |
| `egressProxy.enabled`, `secretSync.enabled`, `connectors.ssh.enabled`, `connectors.http.enabled`, `bff.enabled` | `true` | Optional components |
| `bff.geo.origin`, `bff.geo.database.volume`, `.file` | empty | The map of the Network view (`docs/bff-api.md`, "Location of destinations"). The chart ships no database |
| `packageMirror.enabled`, `.lists` | `true`, `""` | The package mirror and its lists (`docs/package-mirror.md`) |
| `operator.extraArgs`, `bff.extraArgs` | `[]` | More arguments |
| `createNamespace` | `false` | Render the namespace as an object, with its Pod Security label (for `helm template` pipelines) |

### Isolation levels

The API names isolation levels (`container`, `userspace-kernel`, `microvm`) and the operator maps each to a RuntimeClass. Its built-in mapping is no RuntimeClass, `gvisor` and `kata` (`agentsandbox.DefaultRuntimeClasses`). `isolation.runtimeClasses` changes it for clusters that name their RuntimeClasses differently: it renders the operator's flag `--runtime-classes=container=,userspace-kernel=gvisor,…`. A level that is not listed keeps its built-in class, an empty class is the cluster's default runtime and is accepted for `container` only (an empty class for `userspace-kernel` or `microvm` would run those agents on the default runtime without notice), and an unknown level, an invalid name or a stronger level without a class makes the operator refuse to start.

## CRDs

In `crds/`, which Helm installs before everything else and **never upgrades or deletes**. To upgrade them:

```bash
kubectl apply --server-side -f charts/agent-platform/crds/
```

## Upgrading and removing

`helm upgrade` restarts what changed. `helm uninstall` removes the platform's components and leaves the CRDs and every object of theirs (agents, sessions, grants); deleting the CRDs deletes those objects, and with them their sandboxes.

---

Atalaya is developed as the Trabajo Fin de Estudios of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de La Rioja). Author: Pablo Pérez. Apache License 2.0.
