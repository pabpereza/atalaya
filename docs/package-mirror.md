# Package mirror

How an agent installs packages without the public registries being opened to it (briefing 8.3, "supply chain"). The mirror is `cmd/package-mirror` (`internal/pkgmirror`); its deployment is `config/package-mirror`.

An `AgentPolicy` that allows `registry.npmjs.org` or `pypi.org` lets an agent install *anything* published there, including the release that was hijacked this morning, and gives it two more hosts to exfiltrate through (a registry accepts uploads). The mirror is the alternative: the registries stay closed, and packages come through a service of the platform that knows who is asking, applies a list and records every download.

```
 sandbox (npm, pip, uv…)                      platform namespace                    internet
 NPM_CONFIG_REGISTRY=http://<mirror>/npm/ ──► package mirror ──────────────────► registry.npmjs.org
 PIP_INDEX_URL=http://<mirror>/pypi/simple/   · session by the pod's address      pypi.org
                                              · deny-list / allow-list            files.pythonhosted.org
                                              · audit trail (fails closed)
```

## What it does

| | |
|---|---|
| Ecosystems | npm (`/npm/`: npm, pnpm, yarn, bun) and PyPI (`/pypi/simple/` and `/pypi/files/`: pip, uv; JSON and HTML indexes, PEP 691 and 503) |
| Who is served | Only the sandbox of an **active session**, identified by the address of the pod, like the egress proxy does. A warm sandbox nobody has claimed, or any other pod, gets `403` |
| Decision | Per package and version, against the lists (below). A denied file is refused with `403` and the reason; it is never fetched |
| Index rewriting | The index of a package is served with its files pointing at the mirror, and **without the versions that are denied**, so a resolver picks another one instead of failing later. When npm's `latest` pointed at a denied version it moves to the newest stable version left |
| Record | Every decision: one line of the mirror's log and, with `--audit=postgres`, one record of the audit trail (`package.download` for a file, `package.index` for an index or a file's metadata) with the session, the agent, the rule and the package. Nothing is sampled |
| Fail closed | A download that cannot be recorded is refused (`503`, `audit-unavailable`), as with the decision service and the egress proxy. Before its watches are in sync it refuses everything |
| What reaches the registry | The path that was checked and the `Accept` header. No credentials, cookies or addresses of the sandbox. Redirects are not followed; only `GET` and `HEAD` are served (no publishing, no login, no search) |
| What does not change | The bytes of the files: the hashes of the index (`integrity`, `sha256`) still cover them, so the package manager verifies what it got |

It is **not a cache** (every download goes to the registry) and it **does not scan** packages: it applies a list. An allowed version is not a vetted version.

## The lists

`config/package-mirror/packages.yaml`, in the ConfigMap `atalaya-package-mirror`; the mirror reloads it when it changes, and keeps the previous lists if the new file cannot be used.

```yaml
npm:
  deny:
  - name: event-stream
    versions: ["3.3.6"]          # exact versions; none, or "*": every version
    reason: "pulled in the flatmap-stream backdoor (November 2018)"
  - name: flatmap-stream
  allow: []                       # with entries, ONLY these may be installed
pypi:
  deny:
  - name: python3-dateutil        # compared as PEP 503 says: python3_dateutil, Python3.Dateutil…
```

- A denial wins over the allow-list. An allow-list in one ecosystem does not close the other.
- A file whose name does not say its version is refused when some rule about the package depends on the version (`unknown-version`).
- The file shipped is **an example**: a handful of well-known malicious releases, so that there is something to refuse and something for the attack battery to try. A real installation generates it from a maintained source (the OpenSSF *malicious-packages* dataset, in OSV format) and updates it; that job is not part of this repository.

| `reason` | Meaning | Status |
|----------|---------|--------|
| `allowed` | Served | 200 |
| `package-denied` | On the deny-list | 403 |
| `package-not-allowed` | An allow-list is in force and does not name it | 403 |
| `unknown-version` | See above | 403 |
| `not-claimed`, `session-not-active`, `caller-unknown` | Not the sandbox of an active session | 403 |
| `bad-request` | Not something a package manager asks the mirror for | 404 |
| `audit-unavailable`, `not-ready` | Could not be recorded; not in sync yet | 503 |
| `upstream-unavailable` | The registry did not answer, or answered an error (`404` is passed on) | 502 / 404 |

Refusals carry the reason in the header `X-Atalaya-Mirror-Reason` and in the body. Metrics: `atalaya_package_mirror_decisions_total{namespace, agent, ecosystem, kind, decision, reason}`, `atalaya_package_mirror_bytes_total{ecosystem}` and `atalaya_package_mirror_upstream_duration_seconds`.

## How a sandbox reaches it

Like the other services of the platform: **by address**, directly, on a port its NetworkPolicy opens. Sandboxes have no DNS with the standard network provider, so the operator writes the mirror's ClusterIP into the registry variables of the package managers, as it does with the proxy and the gateway:

| Variable | Value | For |
|----------|-------|-----|
| `NPM_CONFIG_REGISTRY`, `npm_config_registry`, `BUN_CONFIG_REGISTRY` | `http://<ip>:8080/npm/` | npm, pnpm, bun |
| `YARN_NPM_REGISTRY_SERVER`, `YARN_UNSAFE_HTTP_WHITELIST` | `http://<ip>:8080/npm`, `<ip>` | Yarn 2+ |
| `PIP_INDEX_URL`, `PIP_TRUSTED_HOST`, `PIP_DISABLE_PIP_VERSION_CHECK` | `http://<ip>:8080/pypi/simple/`, `<ip>:8080`, `1` | pip |
| `UV_DEFAULT_INDEX`, `UV_INDEX_URL`, `UV_INSECURE_HOST` | the same index and host | uv |
| `NO_PROXY`, `no_proxy` | the mirror's `<ip>` added | so that the mirror is not asked for through the egress proxy |

`pkgmirror.SandboxEnv(base)` returns exactly these. None is a secret, and none is the control: an agent that overrides them, or names another registry in a `.npmrc`, a lockfile or a command line, is stopped by the network (the registries are not in its `AgentPolicy`), not by the variables.

The mirror speaks plain HTTP inside the cluster, like the gateway and the egress proxy. What protects the traffic is the NetworkPolicy of both ends; what protects the files is their hash in the index.

**NetworkPolicy.** Two rules, both generated or shipped by the platform:

- *Sandbox, egress* (generated by the network provider in the agent's template): to pods labelled `atalaya.dev/component: package-mirror` in the platform namespace, TCP 8080. With both providers: the Cilium provider keeps the template's NetworkPolicy for the platform's own services, and the mirror is one of them.
- *Mirror, ingress* (`config/package-mirror`): TCP 8080 only from pods with the label `atalaya.dev/agent`, in any namespace. The mirror's own egress stays open: it has to reach the registries, the API server and the audit database, whose NetworkPolicy admits it (`deploy/lab/postgres/postgres.yaml`).

## Installing it

The mirror is part of `config/default` (and of the chart, `packageMirror.enabled`, on by default), and its image is one of the `COMPONENTS` of the `Makefile`: `make lab-load deploy` builds, imports and deploys it with the rest. It stays **optional**: both network providers (`internal/network/standard`, `internal/network/cilium`) look for the Service `atalaya-package-mirror` in the platform namespace each time they render an agent's network, and

- **if it exists**, add `pkgmirror.SandboxEnv("http://<ClusterIP>:8080")` to the sandbox's environment, the egress rule to the component `package-mirror` (TCP 8080) to the template's NetworkPolicy and, with the standard provider, the mirror's address to `NO_PROXY`;
- **if it does not**, add nothing: the sandboxes have no registry variables and no way to the mirror. A Service without a ClusterIP is an error, and the agent gets no sandboxes.

The conformance suite of `NetworkProvider` checks, with and without the mirror, that the variables are all there or none is, that they are addresses, and that the rule goes with them. With the Cilium provider the `CiliumNetworkPolicy` does not change: the template's NetworkPolicy carries what goes to the platform.

The operator does not watch the Service: installing or removing the mirror on a running platform reaches an agent's template at its next reconciliation (`make deploy` restarts the operator, which reconciles every agent). A change of the template replaces the warm sandboxes; running sessions keep the environment they started with.

```bash
deploy/lab/postgres.sh                                   # the database's NetworkPolicy admits the mirror
make lab-load deploy                                     # the mirror with the rest of the platform
make attacks-supply-chain                                # experiments/attacks/supply-chain (needs npm and PyPI reachable from the mirror)
```

## Limits

- **A list, not an analysis.** A malicious release that nobody has reported yet is served. The allow-list is the strict mode; the deny-list is only as good as its source.
- **Install scripts run.** A package that is allowed runs its `postinstall` inside the sandbox, with the sandbox's network and without any secret to steal: the other layers bound what it can do.
- **No cache**: a registry that is down stops installs, and every install is as slow as the registry. The index of a package is read whole to be rewritten (up to 96 MB; the mirror's memory limit allows for a few at a time).
- **npm and PyPI only.** Other ecosystems (Go modules, Maven, crates, apt/apk) are not served: an agent that needs them needs their hosts in an `AgentPolicy` bound to it, without this control.
- **Git and URL dependencies** do not go through the mirror; they work only if their host is allowed.
- One more component in the trusted base, with a way out to the registries. It holds no credentials.
