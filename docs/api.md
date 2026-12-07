# Atalaya API (`agents.tfg.dev/v1alpha1`)

Summary of the custom resources, generated from the Go types in `api/v1alpha1`. The CRDs in `config/crd/` are the source of truth for every field and validation rule; this page is the contract other components build on. Valid examples of every kind are in `examples/manifests/` and are checked by `go test ./api/...`.

| Kind | Scope | Short name | What it is | Who writes `spec` | Who writes `status` |
|------|-------|-----------|------------|-------------------|---------------------|
| `Agent` | Namespace | | Definition of an agent | Team | Operator |
| `AgentSession` | Namespace | `as` | One working session, in its own sandbox | Team, consoles | Operator |
| `AgentSchedule` | Namespace | | Runs an agent on a schedule, one session per run | Team | Operator |
| `AgentPolicy` | Namespace | `apol` | Reusable rules: hosts the agents may and may not reach, tool calls refused or held for a person. Names no agents | Team | Operator |
| `PolicyBinding` | Namespace | `pb` | Applies `AgentPolicy` objects to agents of its namespace | Team | Operator |
| `Budget` | Namespace | | Token and cost limits per period | Team | Operator / LLM gateway integration |
| `ToolApproval` | Namespace | `ta` | A tool call waiting for a person | Decision service (create), approver (`spec.decision`) | Operator |
| `ModelProvider` | Cluster | | Where models are served, their price and key | Platform admin | Operator |
| `Connector` | Cluster | | An external service: MCP server, SSH hosts or HTTP API | Platform admin | Operator |
| `ConnectorGrant` | Cluster | | Which agents may use which tools of a connector | Platform admin | Operator |
| `ClusterEgressPolicy` | Cluster | | Ceiling over the egress rules of every `AgentPolicy` | Platform admin | Operator |

Conventions that hold for every kind:

- **Nothing provider-specific.** No field names a sandbox runtime, a CNI or a gateway (checked by `TestCRDsAreProviderNeutral`).
- **Secrets only by reference.** Credentials appear as a `secretRef`; values never do.
- **Selectors select `Agent` objects by their labels** (`agentSelector`, a standard label selector), never pods. A missing `agentSelector` means every agent in scope, except in a `PolicyBinding`, where it selects nobody (`agentSelector: {}` selects every agent of the namespace).
- **Every agent carries `agents.tfg.dev/agent: <its name>`** for the purpose of selectors (ConnectorGrant, PolicyBinding, Budget), so a policy can name one agent: `agentSelector: { matchLabels: { agents.tfg.dev/agent: sre-agent } }` (a `PolicyBinding` can also list it in `agents`, which matches the same label). The label is synthetic: it is computed from `metadata.name` by every component that matches agents (the decision service, the egress proxy, the operator's statuses and the Cilium provider) through `EffectiveAgentLabels` in `api/v1alpha1`, it is not written to the object, and it **overrides** any value a user puts on that key. Labelling agent `b` with `agents.tfg.dev/agent: a` does not make `b` pass for `a` (checked by `experiments/attacks/schedule`).
- **Status** carries `observedGeneration` and standard `conditions`. Condition types in use: `Ready`, `Accepted`, `EgressEnforced`.
- **Durations** are Go durations (`5m`, `30m`); **money and prices** are decimal quantities written as strings (`"5"`, `"2.75"`), in euros.

## Shared types

```yaml
secretRef:
  store: openbao            # openbao (default) | kubernetes (a Secret in the platform namespace)
  path: platform/connectors/github-api   # required
  key: token                # optional
```

- **`store: openbao`**: `path` is `<mount>/<path of the secret>` in a KV v2 engine (`platform/connectors/github-api` is the secret `connectors/github-api` of the engine mounted at `platform/`) and `key` the key in it; without `key`, the key `value` is read. For the SSH certificate authority, `path` is its signing endpoint, `<mount>/sign/<role>`. Each platform component logs in to OpenBao with a token of its own ServiceAccount and holds a role that reads only what it needs.
- **`store: kubernetes`**: `path` is the name of a Secret in the platform namespace and `key`, required, the key in it. Only for mcp connectors and model providers.
- **Host pattern**: a fully qualified DNS name (`api.example.com`) or `*.example.com` for every subdomain (not `example.com` itself). Lower case. IP addresses and single-label names are rejected.
- **Port**: 1 to 65535. **CIDR**: validated with CEL `isCIDR`.

Labels the operator sets on what it generates (constants in `api/v1alpha1/common_types.go`):

| Label | On | Value |
|-------|----|-------|
| `atalaya.dev/agent` | Generated objects of an agent and its sandbox pods | Agent name |
| `atalaya.dev/session` | Generated objects of a session | Session name |
| `atalaya.dev/component` | Platform pods the sandboxes may reach | `egress-proxy`, `gateway` |

## Agent

```yaml
spec:
  image: ghcr.io/org/agent:1          # required
  command: [...]                      # optional entrypoint override
  adapter: a2a-native                 # only value for now (default)
  model: { provider: local, name: qwen2.5-3b }   # optional; a ModelProvider and one of its models
  requirements:
    isolation: userspace-kernel       # container | userspace-kernel (default) | microvm
  resources: { ... }                  # core/v1 ResourceRequirements of the agent container
  warmPool: { replicas: 2 }           # 0 to 50 sandboxes kept ready; 0 = cold starts
status:
  observedGeneration: 1
  readySandboxes: 2
  effectivePermissions:               # the ConnectorGrants that select the agent and its AgentPolicies
  - connector: dynatrace-prod
    tools: [query_metrics, create_maintenance_window]   # tool names, "*", or "METHOD path" for http rules
    approvalRequired: [create_maintenance_window]
    denied: [delete_problem]          # refused by a deny rule without conditions, whatever the grants allow
    grants: [sre-dynatrace]
  policies: [sre-egress, sre-guardrails]   # the AgentPolicies bound to the agent (PolicyBinding)
  conditions: [Ready, EgressEnforced]
```

- `EgressEnforced=True` means the network provider's policy is part of the agent's sandbox template: its sandboxes can only reach the platform. Which provider is in use is in the condition's message (`network provider: standard` or `cilium`); what each one generates and how they differ is in `docs/network-providers.md`.
- `effectivePermissions` is computed by the operator from every `ConnectorGrant` that selects the agent and every `AgentPolicy` bound to it, with the same rules the decision service enforces (see "How the rules combine" below). A tool is in `approvalRequired` if **any** rule that covers it (of a grant or of a bound policy) requires approval, and in `denied`, and out of `tools`, if a deny rule without conditions covers it. Conditions on arguments are not shown. A policy never adds a connector to the list: only grants do.
- `policies` lists the `AgentPolicy` objects bound to the agent by some `PolicyBinding` of its namespace.
- The sandbox gets `ATALAYA_GATEWAY_URL` (an address: with the standard network provider sandboxes have no DNS, and with the Cilium one only for the hosts their `AgentPolicy` objects allow). Connectors are at `$ATALAYA_GATEWAY_URL/connectors/<connector>/mcp` and model providers at `$ATALAYA_GATEWAY_URL/models/<provider>/v1`; the token in `/var/run/atalaya/token` is the bearer token for both.
- `requirements.isolation` names a level, never a runtime: the operator maps each level to a RuntimeClass of the cluster (none, `gvisor` and `kata` by default; its flag `--runtime-classes=container=,userspace-kernel=gvisor,microvm=kata`, the chart's `isolation.runtimeClasses`, changes the mapping for clusters that name theirs differently).
- When the package mirror is installed the sandbox also gets the registry variables of npm, pip, yarn, bun and uv, pointing at the mirror by address (`docs/package-mirror.md`).

## AgentSession

```yaml
spec:
  agent: sre-agent                    # required, same namespace, immutable
  input: "..."                        # first message
  limits: { maxDuration: 30m }        # default 30m
  cancelRequested: true               # ends the session; once true it cannot go back
status:
  phase: Working                      # Pending | Working | AwaitingInput | AwaitingApproval | Paused | Completed | Failed | Cancelled
  sandbox: sre-agent-x7k2p            # sandbox (and pod) running the session
  startedAt: ...
  completedAt: ...
  pendingApprovals:                   # mirror of the undecided ToolApprovals, oldest first
  - { name: ..., connector: ..., tool: ..., expiresAt: ... }
  conditions: [Ready, Routed]
```

A session can act (egress, tools) only while its phase is `Working`, `AwaitingInput` or `AwaitingApproval`. A `Working` session with pending approvals is `AwaitingApproval`, and goes back to `Working` when none is left.

**Phases and the A2A task.** One session is one A2A task of its agent. Only the operator writes `status`; the rules are in `internal/session` and are applied in this order:

| # | When | Phase |
|---|------|-------|
| 1 | The session is already `Completed`, `Failed` or `Cancelled` | Unchanged: these are final |
| 2 | `spec.cancelRequested` is true | `Cancelled` |
| 3 | The task is `completed` / `failed` or `rejected` / `canceled` | `Completed` / `Failed` / `Cancelled` |
| 4 | The session has lasted `limits.maxDuration` | `Completed` (reason `MaxDurationReached`) |
| 5 | The sandbox is not ready | `Pending` |
| 6 | The task is `input-required` (or `auth-required`) | `AwaitingInput`; `Completed` (reason `ScheduledRunCompleted`) for a run of an `AgentSchedule` with no call waiting for approval |
| 7 | A tool call of the session waits for approval (the task itself stays `working`) | `AwaitingApproval` |
| 8 | Otherwise | `Working` |

The state of the task reaches the operator in annotations of the session, written by the BFF, which is the A2A client of every session: `a2a.atalaya.dev/task-state` (`submitted`, `working`, `input-required`, `auth-required`, `completed`, `failed`, `rejected`, `canceled`), `a2a.atalaya.dev/task-id` and `a2a.atalaya.dev/task-message`. An admission policy (`config/admission/session_report.yaml`) lets only the BFF write them, and lets the BFF change nothing else of a session.

- **Cancelling** is declarative: `kubectl patch agentsession NAME --type merge -p '{"spec":{"cancelRequested":true}}'`. The operator moves the session to `Cancelled` and frees its sandbox. Whoever may update the session may cancel it.
- **`Routed=True`** means the gateway serves the way to the session's agent, at `/sessions/<namespace>/<name>`: only the BFF may call it, and its token is removed before the request reaches the agent. A session takes messages once it is routed. The route goes away with the session.
- `spec.input`, if set, is sent to the agent as the first message as soon as the session is routed.

## AgentSchedule

```yaml
spec:
  agent: sre-agent                    # required, an Agent of the same namespace
  input: "..."                        # required, the user's prompt: spec.input of every session
  schedule: "0 8 * * 1-5"             # five-field cron, or @hourly | @daily | @weekly | @monthly
  timeZone: Europe/Madrid             # IANA name; UTC if empty
  suspend: false                      # true: no new runs (the active ones go on)
  concurrencyPolicy: Forbid           # Forbid (default) | Allow | Replace
  limits: { maxDuration: 15m }        # copied to every session
  historyLimit: 5                     # finished sessions kept, 0-100 (default 5)
status:
  lastScheduleTime: ...               # the last time a run was due (started, skipped or missed)
  nextScheduleTime: ...               # empty while suspended or not valid
  lastSession: morning-report-29935140
  active: [morning-report-29935140]   # sessions of the schedule not finished yet
  conditions: [Ready]
```

Recurring runs of an agent. The system prompt, the model and the connectors are the `Agent`'s own: the schedule only adds the user's prompt and when to send it. The name of an `AgentSchedule` is at most 63 characters.

- **Each run is an `AgentSession`** named `<schedule>-<minute>` (the minute the run was due, in Unix minutes; long names are shortened with a hash), with a controller `ownerReference` to the schedule and the label `agents.tfg.dev/schedule: <schedule>`. Two reconciles of the same run find the session made; deleting the schedule deletes its sessions. Only the operator may set that label or that kind of `ownerReference` on a session (admission policy `atalaya-session-origin`), and the audit trail records the schedule (`agentschedule/<namespace>/<name>`) as the sender of the run's first message.
- **Runs are single-turn.** Nobody answers a scheduled run: once the agent replies and its task waits for input, the operator ends the session as `Completed` (reason `ScheduledRunCompleted`). A run held for an approval waits for it, with its expiry, like any other session.
- **Validation.** `@every` is refused by the API server (one minute is the finest granularity). The operator checks the rest: an expression that is not five fields or one of the four descriptors, a time zone inside the expression (`CRON_TZ=`), an unknown time zone or an agent that does not exist in the schedule's namespace give `Ready=False` (reasons `InvalidSchedule`, `InvalidTimeZone`, `AgentNotFound`) and no runs. There are no references to agents of other namespaces.
- **Concurrency.** `Forbid` skips a run while a session of the schedule is active (the skipped run is recorded, not started later); `Allow` starts it anyway; `Replace` sets `spec.cancelRequested` on the active sessions and starts the new one.
- **Missed runs are not recovered.** A run starts if it is due no longer ago than its own period and never more than 5 minutes, so a reconcile that comes late or an operator that restarts still starts it. Runs missed while the operator was down for longer are not started: the last one is recorded in `lastScheduleTime` and mentioned in the `Ready` message.
- **History.** Finished sessions of the schedule beyond `historyLimit` are deleted, oldest first. Sessions the schedule did not create are never touched, whatever their labels.
- **Security.** A schedule grants nothing: its sessions go through the same grants, agent policies, budgets and approvals as a person's. Who may create schedules is Kubernetes RBAC (`atalaya-session-operator` includes them).

## Agents: what runs in the sandbox

An agent with the `a2a-native` adapter serves **A2A 1.0** (JSON-RPC binding, with `SendStreamingMessage`, `GetTask`, `CancelTask` and `SubscribeToTask`) on port **8080**, at `/`. It reaches the platform, and nothing else, at `$ATALAYA_GATEWAY_URL` with the token in `/var/run/atalaya/token`:

| Path under the gateway | What |
|------------------------|------|
| `/connectors/<connector>/mcp` | The tools of a connector (MCP, streamable HTTP) |
| `/models/<provider>/v1` | A model provider (OpenAI-style API) |
| `/telemetry/v1/traces` | OTLP over HTTP: the sandbox's own spans, when the platform has a collector (`--telemetry-collector` of the operator) |

The session's name and namespace reach the agent as W3C baggage (`session.id`, `k8s.namespace.name`) with each message, next to the trace context (`traceparent`). An agent may tell about its tool calls in the metadata of its A2A status updates (`atalaya.dev/event: tool`, `internal/a2a/extension.go`): that is what the consoles show as tool calls; the platform's own record of them is the audit trail.

**Capabilities.** The agent container runs without `CAP_NET_RAW`, whatever its image and its user: no raw sockets, so a sandbox cannot forge ARP, neighbour discovery or source addresses under its network policy. Nothing else is dropped: an image that runs as root keeps the other default capabilities of a container inside its sandbox.

**Warm sandboxes follow the agent.** When the `Agent` changes (its image, its command, its network environment) the warm sandboxes nobody has claimed are replaced by ones made from the new template (the warm pool's update strategy is `Recreate`). A sandbox a session already holds is never touched: the session ends with what it started with.

**A sandbox is ready when its agent listens.** The operator gives the agent container a TCP readiness probe on port 8080 (every second, nothing is sent), so a pod, its sandbox and its session are ready only once the agent accepts connections: a session is `Working`, and its `spec.input` is sent, when somebody is there to take it. Before, a cold sandbox counted as ready as soon as its container started, a moment before the agent listened. The same holds for the warm pool: `status.readySandboxes` counts sandboxes whose agent already listens.

An agent that **never listens** on 8080 (a container that only sleeps, to attach to) is not what the adapter expects, but it still runs: once its container has been running for 30 seconds without accepting connections the session becomes `Working` anyway, with the warning in the message of its `Ready` condition (`the agent does not accept connections on port 8080 after 30s: the session runs but cannot be talked to`). Its pod stays not ready in Kubernetes, its warm sandboxes are never counted in `readySandboxes`, and agent-sandbox replaces a warm sandbox that has not become ready after five minutes. The test agents of the attack batteries listen on the port for that reason.

`cmd/reference-agent` (image `atalaya.local/reference-agent:dev`) is such an agent, for the evaluation: see `docs/reference-agent.md`.

## AgentPolicy

```yaml
spec:
  description: "Documentation sites; no production windows"   # optional, up to 1024 characters
  egress:
    allow:                            # up to 64 rules
    - hosts: ["docs.nginx.com", "*.wikipedia.org"]        # 1 to 64 host patterns
      ports: [443]                    # 1 to 16 ports; default [443]
    deny:                             # up to 64 rules; win over any allow
    - hosts: ["donate.wikipedia.org"] # ports: up to 16; omitted = every port
  tools:                              # restricts tool calls; never gives access to a connector
    deny:                             # up to 32 rules
    - name: no-production-windows     # unique across deny and requireApproval
      connector: dynatrace-prod       # required; "*" = every connector
      tools: [create_maintenance_window]   # exact names, "*" = every tool...
      when:                           # ...optionally with conditions on the arguments (as in ConnectorGrant)
      - { argument: environment, operator: In, values: [production] }
    - name: no-deletes
      connector: github-api
      methods: [DELETE]               # ...or, for http connectors, methods and paths
      paths: ["/repos/**"]
    requireApproval:                  # up to 32 rules, same shape as deny
    - name: ssh-needs-a-person
      connector: ssh-staging
      tools: [exec]
    approvalTimeout: 5m               # default; for the calls this policy holds
status: { observedGeneration, boundAgents, conditions: [Accepted] }
```

A reusable set of rules about what agents may and may not do. It names no agents: a `PolicyBinding` applies it. Several policies may apply to one agent, and one policy to many agents.

- **`egress`** replaces the former `EgressPolicy`. An agent's allow-list is the **union** of the `allow` rules of every policy bound to it; a host that a `deny` rule of any of those policies covers (on that port, or on every port when the rule lists none) is refused whatever allows it. With no policy, the agent has no way out.
- **`tools`** only restricts: a `deny` rule refuses the calls it matches, and a `requireApproval` rule holds them for a person, whatever the grants say. Access to a connector, and to each of its tools, still comes only from a `ConnectorGrant`: a policy with `requireApproval` on a tool no grant allows does not make it callable. A rule names tools (with optional `when`) or methods and paths, not both; `when` only goes with tools.
- **Status** (written by the operator): `boundAgents` is the number of agents the policy reaches through every binding that names it (column `AGENTS` of `kubectl get agentpolicies`). `Accepted=True` (reason `Accepted`) lists the ports the cluster ceiling closes, if any. `Accepted=False` with reason `InvalidRule` if a tool rule cannot be compiled (for example an invalid regular expression in `when`): then **every** tool call of the agents it is bound to is denied with the reason `policy-invalid`, since a rule written to restrict must not open by mistake.
- Changes apply **without restarts**: the egress proxy reads the policies, the bindings, the ceiling and the agents' labels from its watch cache on every connection; the decision service recompiles its data when any of them changes; and the Cilium provider rewrites its network policies.

## PolicyBinding

```yaml
spec:
  policies:                           # 1 to 32 AgentPolicies of the same namespace
  - name: sre-egress
  - name: sre-guardrails
  agents: [sre-agent]                 # by name (up to 256), and/or:
  agentSelector:                      # labels of the Agents of the namespace; {} = every agent
    matchLabels: { role: responder }
status: { observedGeneration, matchedAgents, conditions: [Ready] }
```

- A binding applies its policies to the agents of its namespace that it names in `agents` **or** that match `agentSelector`; at least one of the two is required. There are no references across namespaces.
- `agents` matches the agent's name through the synthetic label `agents.tfg.dev/agent` (see the conventions above): an agent of another name that carries that label by hand is not bound.
- An agent may be bound through several bindings, and a policy may appear in several; what applies to the agent is the set of distinct policies, combined as described below. The bindings themselves are not recorded in audit events: the agent's `status.policies` says which policies it has.
- **Status**: `matchedAgents` counts the agents the binding applies to. `Ready=True` (reason `Bound`); `Ready=False` with `PolicyNotFound` when a policy it names does not exist yet (that reference adds nothing until it does) or `InvalidSelector` (the selector selects nobody).
- **Who may bind.** Binding is a separate permission from writing policies: RBAC on `policybindings` decides it. `atalaya-session-operator` includes both in its namespace; a role without `policybindings` cannot attach a policy to an agent (checked by `experiments/attacks/policies`).

## How the rules combine

For one connection or one tool call of an agent, everything that applies to it is considered together:

1. **Ceiling**: the `ClusterEgressPolicy` objects and the built-in denials (egress only).
2. **Any deny wins**: if a `deny` rule of any bound `AgentPolicy`, or of any `ConnectorGrant` that selects the agent for that connector, matches, the request is refused, even if another rule allows it explicitly. Egress reason `host-denied-by-policy`; tool reason `denied-by-rule`.
3. **Otherwise allow** if an allow rule matches: a host in the `egress.allow` of a bound policy, or a tool rule of a grant. Two allow rules never conflict: they add up. A tool call that is allowed **needs approval if any matching rule asks for it**: a grant rule with `requireApproval: true`, or a `requireApproval` rule of a bound policy. A rule without approval does not skip one that asks (before, approval was needed only if every matching rule asked for it).
4. **Otherwise deny** (default deny): `host-not-allowed`, `no-grant`, `tool-not-allowed` or `arguments-not-allowed`.

The rule recorded as `policy.id` is the one that decided: `AgentPolicy/<namespace>/<name>` for egress; `<grant>/<rule>` or `AgentPolicy/<namespace>/<name>/<rule>` for tools. A call held by a policy creates a `ToolApproval` whose `spec.rule.grant` is `AgentPolicy/<namespace>/<name>`, and waits for the policy's `approvalTimeout`.

## ClusterEgressPolicy

```yaml
spec:
  deny:
    cidrs: ["100.64.0.0/10"]          # no connection may end here, whatever name led to it
    hosts: ["*.internal.example.com"] # no AgentPolicy can allow these
  allowedPorts: [443, 80]             # the only ports an AgentPolicy can open
status: { observedGeneration, conditions: [Accepted] }
```

- Several policies add up: denials are a union, and a port must be listed by **every** policy that sets `allowedPorts`. If none sets it, the ceiling is 80 and 443.
- The operator sets `Accepted=True` (the fields are checked by the API server) with the ports open in the whole cluster in its message.
- Always denied, with or without policies: IP literals as destination, loopback, link-local (cloud metadata), private and other non-public ranges, and any address that belongs to the cluster (pods, nodes, services).

## Budget

```yaml
spec:
  agentSelector: { ... }              # optional
  scope: PerAgent                     # PerAgent (default): each agent gets the limits | Shared: one pot
  period: Monthly                     # Daily | Weekly | Monthly (default), UTC
  limits:                             # at least one
    tokens: 200000                    # input + output
    costEUR: "5"
  alertThresholds: [80, 100]          # percentages
  onExceeded: Deny                    # Deny (default): model calls refused | Pause: sessions paused too
status:
  periodStart: ...
  usage: [{ agent: sre-agent, tokens: 1234, costEUR: "0.02", exceeded: false }]
  conditions: [Ready]
```

- A budget applies to the model calls of the agents of its namespace that it selects. Several budgets may select one agent: each call is charged to all of them, and the agent is stopped as soon as one is exhausted.
- **Accounts.** `PerAgent`: one line of `usage` per agent that has used something, each against the full limits. `Shared`: one line without `agent` for all of them. Usage is the tokens each provider reports for each answer (input plus output) and their cost at the `priceEURPerMTokens` of the `ModelProvider`; a model without a price costs nothing, but its tokens count.
- **Periods** start at 00:00 UTC: every day, every Monday, or the first of the month. `periodStart` says which period `usage` belongs to; a new period starts from zero.
- **`exceeded`** is true once a limit is reached (usage equal to the limit or above). The check comes before a call and the charge after it, so the call that crosses a limit is still answered, and the next one is refused with `429` and the reason `budget-exceeded`, until the period ends or the limits are raised. With `onExceeded: Pause` the operator also sets the agent's sessions to `Paused` (condition `Ready=False`, reason `BudgetExceeded`): they keep their sandbox and cannot act (no tools, no models, no egress) until the account allows it again.
- `alertThresholds` are logged by the decision service when an account crosses them, and `atalaya_budget_usage_ratio` (below) is there to alert on.
- `status` is written by the decision service, which keeps the accounts; `costEUR` is a plain decimal number of euros. `Ready=True` (reason `Enforced`) once it has taken the budget into account.

## ModelProvider

```yaml
spec:
  type: anthropic                     # openai-compatible | openai | anthropic
  url: https://...                    # required for openai-compatible
  auth: { secretRef: { ... } }        # optional (local models need none)
  models:                             # 1 to 64, unique names
  - name: claude-sonnet-5-5
    priceEURPerMTokens: { input: "2.75", output: "13.75" }   # optional; without it the model counts as free
status: { observedGeneration, conditions: [Ready] }
```

- The gateway holds the key and serves the provider only to the agents that name it in `spec.model.provider`; an agent calls it with its sandbox token where the API key would go.
- Before each call reaches the provider, the decision service checks that the caller is an active session (a warm sandbox nobody has claimed, or one of a session that is paused or over, holds a valid token and is refused), that its agent declares the provider, that the model the request asks for is one of `spec.models` (exact name), and that no `Budget` of the agent is exhausted. Refusals come back as `403` (`429` for a budget) with `{"error": {"message": "denied by Atalaya (<reason>): ...", "code": "<reason>"}}`.
- The key may be kept in OpenBao (the default store) or in a Secret of the platform namespace.
- `Ready` reasons: as for `Connector`, below.

## Connector

`spec.type` (`mcp`, `ssh` or `http`) is immutable and exactly the block of the same name must be set (CEL).

```yaml
spec:
  type: mcp
  description: "..."
  mcp:
    url: https://mcp.example/mcp
    auth:                             # optional; see "credential injection"
      type: header
      name: Api-Token
      secretRef: { ... }
```

```yaml
spec:
  type: ssh                           # offered to the agent as the MCP tool "exec"
  ssh:
    hosts: ["web-01.staging"]         # 1 to 64
    port: 22                          # default
    user: agent
    auth:
      secretRef: { ... }              # the SSH CA (signing role) in the secret store
      principal: agent-readonly
      ttl: 5m                         # default; lifetime of each certificate
    knownHosts: ["web-01.staging ssh-ed25519 AAAA..."]   # required: host keys in known_hosts format
    env: { PAGER: cat }               # fixed environment of every execution
    commands:                         # allow-list; no shell, no TTY
    - binary: systemctl
      args: ["status", "{unit}"]      # fixed argv; "{name}" is a parameter
      params: { unit: "[a-z0-9@._-]+\\.service" }   # RE2, anchored by the connector
    - binary: journalctl
      allowedFlags:                   # flags allowed one by one; positional arguments refused
      - { flag: "-u", value: "[a-z0-9@._-]+" }      # value: regex for the flag's value
      - { flag: "--no-pager" }                      # no value: the flag takes none
    - binary: df                      # neither args nor allowedFlags: runs without arguments
```

`args` and `allowedFlags` are mutually exclusive; `params` needs `args`.

The agent gets one MCP tool, `exec`, with the arguments `host` (one of `hosts`, exactly as written), `command` (one of the binaries, exactly as written) and `args` (a list of strings: the argument vector after the binary). A call runs only if `args` fits one of the entries of the binary:

- with `args`: the same number of elements, each equal to its literal or, for a `{parameter}`, fully matching its expression;
- with `allowedFlags`: every element is a listed flag; a flag with a `value` takes the next element as its value (or, for `--long` flags, `--flag=value`), which must fully match; anything else, positional arguments and `--` included, is refused;
- with neither: no arguments.

Whatever the expressions say, an argument with a control character (newlines included) is refused, and so is a parameter or a flag's value (given as its own element) that is empty or starts with `-`. The answer is `{"exitCode", "stdout", "stderr", "truncated", "timedOut"}`; a command that fails is still an answer, not an error.

How it runs: the SSH connector generates a key for each execution and has the certificate authority named by `auth.secretRef` sign it for `auth.principal`, for `auth.ttl` (10s to 1h) and with no extensions (so no terminal and no forwarding can even be asked for); it connects only to a host whose key is in `knownHosts` (every host needs one); it sends one `exec` request, without a terminal, whose command line is `exec env NAME='value'... 'binary' 'arg'...`, every element single-quoted. The account's shell (which must be a POSIX shell) can therefore only rebuild the same argument vector and is replaced by the binary, looked up in `PATH`: never a builtin, a function or an alias. The environment always carries `PAGER=cat`, `SYSTEMD_PAGER=cat`, `GIT_PAGER=cat`, `MANPAGER=cat`, `LESSSECURE=1` and `TERM=dumb`, with `env` applied on top. Executions end after 30 seconds and return at most 64 KiB of each of stdout and stderr (settings of the connector's deployment).

What makes the connector read-only is what `auth.principal` may do on the hosts, together with this list; the hosts must trust the certificate authority (`TrustedUserCAKeys`) and map the principal to the account (`AuthorizedPrincipalsFile`).

```yaml
spec:
  type: http
  http:
    baseURL: https://api.github.com   # requests cannot leave it
    auth: { type: bearer, secretRef: { ... } }
    operations:                       # optional: named calls offered as tools
    - { name: get_issue, method: GET, path: "/repos/{owner}/{repo}/issues/{number}" }
```

The agent gets one MCP tool per operation, with the arguments `path` (an object with the operation's path parameters; each fills exactly one segment), `query` (an object of strings, numbers, booleans or lists of them), `headers` (only `Accept`, `Accept-Language`, `Content-Type`, `If-Match`, `If-None-Match`, `If-Modified-Since`, `If-Unmodified-Since` and `Prefer`) and `body` (any JSON value, sent as JSON; or a string with its own `Content-Type`); and the tool `http_request`, with `method` and `path` (under the base URL, starting with `/`) instead of the path parameters. Unknown arguments are refused.

- **The host is never the agent's choice.** Requests go to the scheme, host and port of `baseURL`, under its path. Redirects are not followed: the agent gets the `3xx` and its `Location` as the answer.
- **Paths must be canonical**, so that the path a grant is matched against is, byte for byte, the path the API receives: no `.` or `..` segments, no empty segments, no backslashes, no query or fragment, no percent-encoded `/`, `\`, `.` or `%`, no control characters, encoded or not. A path that would need normalising is refused, never rewritten. Path parameters may not contain `/`, `\` or `%`, nor be empty, `.` or `..`; everything else in them is percent-encoded.
- **The credential** is read from OpenBao for each request (`store: openbao` only) and added by the connector. The parameter of a `query` credential cannot be set by the agent. Whatever the API answers, the credential is blanked out of it before the agent gets it.
- The answer is `{"status", "headers", "body", "truncated"}` (a few response headers; at most 256 KiB of body; `bodyEncoding: base64` if the body is not text). Any status is an answer, not an error.

**Credential injection** (`mcp.auth`, `http.auth`): `type` is `bearer` (default, `Authorization: Bearer`), `basic` (`Authorization: Basic`; the secret holds `user:password`), `header` or `query`; `name` is required for, and only valid with, `header` and `query`. The gateway adds the credential; the agent never sees it.

`status: { observedGeneration, conditions: [Ready] }`

`Ready` says whether the gateway serves the connector. Reasons: `Programmed` (true); `Pending` (written, the gateway has not accepted it yet); `Rejected` (the gateway refuses it, with its message: for example the Secret does not exist); `NotSupported` (valid, but not served yet); `Invalid`; `GatewayError`.

Served today:

- `type: mcp` over streamable HTTP, with every kind of injection. The gateway takes the credential from a Secret of the platform namespace: the one named by a `store: kubernetes` reference or, for `store: openbao` and for `basic` (which must be encoded first), a copy that the `secret-sync` component keeps in the Secret `credential-connector-<name>` (`credential-model-<name>` for model providers), owned by the connector. The copy follows OpenBao within 30 seconds and is removed when the secret is; until it exists the connector is `Rejected`.
- `type: ssh` and `type: http`, through the platform's own MCP servers (the SSH and HTTP connectors) behind the gateway. They read OpenBao themselves for each call and no copy of their credentials is kept in the cluster; `store: kubernetes` is `NotSupported` for `http` and `Invalid` for `ssh`.
- A connector that cannot be served as written (an ssh host without a key in `knownHosts`, a parameter without an expression, an operation whose path is not canonical...) is `Invalid`, with the reason.

Only tools are offered to agents: every MCP method goes through the decision service, and anything that is not a tool call, a tool listing or session housekeeping (resources, prompts, completions) is denied. The tool list an agent gets holds only the tools some rule of its grants covers (by name, by `*` or, for http connectors, by a method and path the operation can have; `http_request` if any rule by method and path applies), whatever the rule says about arguments or approval. It hides, it does not enforce: every call is decided on its own.

## ConnectorGrant

```yaml
spec:
  connector: dynatrace-prod           # required, immutable
  subjects:                           # 1 to 32; an agent matching ANY subject gets the grant (OR)
  - namespaceSelector: { matchLabels: { team: sre } }      # labels of the agent's namespace
    agentSelector: { matchLabels: { role: responder } }    # labels of the Agent; both must match (AND)
  - agentSelector: { matchLabels: { app: incident-responder } }   # any namespace
  tools:                              # rules for MCP tools ("exec" for ssh, operation names and "http_request" for http)
  - name: read                        # rule name, unique in the grant across tools and http
    tools: [query_metrics, get_problems]   # exact names; "*" = every tool
  - name: short-maintenance-window
    tools: [create_maintenance_window]
    when:                             # all conditions must hold
    - { argument: durationMinutes, operator: LessOrEqual, values: ["60"] }
    - { argument: environment, operator: In, values: [staging, production] }
    requireApproval: true             # the call waits for a ToolApproval
  http:                               # rules by method and path, for http connectors
  - name: read-org-repos
    methods: [GET]                    # GET | HEAD | POST | PUT | PATCH | DELETE
    paths: ["/repos/my-org/**"]       # "*" = one segment, trailing "/**" = everything below
    requireApproval: false
  deny:                               # up to 32; refuse what they match, whatever any rule allows
  - name: no-vault-repository         # unique across tools, http and deny
    methods: [GET, POST]              # as in AgentPolicy, without connector (it is this grant's)
    paths: ["/repos/my-org/vault/**"]
  approvalTimeout: 5m                 # default
status: { observedGeneration, matchedAgents, conditions: [Ready] }
```

- A subject needs at least one of the two selectors. At least one rule is required in `tools` or `http`.
- `when[].argument` is the argument name; dots reach into nested objects. Operators: `In`, `NotIn`, `Matches`, `NotMatches` (RE2, full match), `HasPrefix`, `LessOrEqual`, `GreaterOrEqual` (numeric, exactly one value), `Exists`, `DoesNotExist` (no values). Values are strings.
- **http connectors**: a call stands for one request, and a rule in `http` matches it if it lists its method and one of its `paths` matches its path under the base URL (as text: paths are canonical, see `Connector`). A rule in `tools` matches it by the name of the operation, with `when` on its arguments (`path.<parameter>`, `query.<name>`...), whatever the path. Both kinds count alike in the evaluation below.
- **ssh connectors**: rules name the tool `exec`; `when` can restrict `host` and `command` (`args` is a list, which conditions do not reach into). The connector's own allow-list applies on top.
- **Evaluation**: default deny. For one call, the rules of all the grants that select the agent, and those of the `AgentPolicy` objects bound to it, are considered: a matching `deny` rule (of any of those grants or policies) refuses the call (`denied-by-rule`); otherwise the call is allowed if any grant rule matches, and needs approval if **any** matching rule asks for it. See "How the rules combine" above.
- **`deny`** rules have the shape of the `tools` rules of an `AgentPolicy` (tools with optional `when`, or methods and paths) and apply to the grant's own connector. They only count for the agents the grant selects. A deny rule that cannot be compiled leaves the **whole grant** out (`Ready=False`, `InvalidRule`), so that it never lets through what it was meant to stop.
- A rule is identified as `<grant>/<rule>` (`AgentPolicy/<namespace>/<name>/<rule>` for a rule of a policy): this is the `policy.id` in audit events and the `spec.rule` of a `ToolApproval`. When several matching rules require approval, a grant rule asks before a policy rule, and among them the first by that identifier, with the `approvalTimeout` of its grant or policy.
- Arguments compare strictly: `LessOrEqual`/`GreaterOrEqual` need a JSON number (`"30"` is not one); `In`, `Matches` and the like compare strings as they are and numbers and booleans by their JSON text; lists, objects and `null` never equal a value. Regular expressions are anchored by the platform.
- `status.conditions[Ready]`: `Enforced` (true), `ConnectorNotFound` or `InvalidRule` (an allow rule that cannot be compiled is left out, so it never matches, and the rest of the grant still applies; a deny rule that cannot be compiled leaves the whole grant out). `matchedAgents` counts the agents the subjects select.
- The resulting permissions of each agent are shown in `Agent.status.effectivePermissions`, not here.

## ToolApproval

```yaml
spec:
  session: sre-agent-x7k2p            # all of these are required and immutable
  agent: sre-agent
  connector: dynatrace-prod
  tool: create_maintenance_window
  arguments: '{"durationMinutes":30}' # the call's arguments as a JSON object in a string
  rule: { grant: sre-dynatrace, name: short-maintenance-window }   # grant: "AgentPolicy/<ns>/<name>" for a policy's rule
  expiresAt: "2026-12-01T10:15:00Z"   # rejected by default after this
  decision: Approved                  # Approved | Rejected; unset = pending; cannot change once set
  comment: "ok for staging"           # optional; frozen with the decision
status:
  phase: Pending                      # Pending | Approved | Rejected | Expired
  decidedAt: ...
  conditions: [...]
```

- The decision service creates the object (named `<session>-<random>`, owned by the session) and watches it; a person approves by setting `spec.decision` (for example `kubectl patch toolapproval NAME --type merge -p '{"spec":{"decision":"Approved"}}'`). Who may do so is Kubernetes RBAC on `toolapprovals` (`update`/`patch`), separate from `create`.
- `arguments` is a string so that the API server can keep it immutable: what is approved is exactly what runs.
- The operator writes `status.phase`. Once `Approved`, `Rejected` or `Expired` it is final: a decision set after the expiry changes nothing.
- If the agent or the gateway stops waiting, the decision service deletes the request, so that nobody approves a call that will not run. Only the object the decision service created for a call can approve it.

## Egress proxy contract

For consumers of the proxy's output (observability, consoles, attack batteries).

**Log**: one JSON object per line on stdout. Every request produces a line with `"event":"decision"`; allowed connections produce a second line with `"event":"closed"` when they end.

| Field | Meaning |
|-------|---------|
| `event` | `decision`, `closed` or `upstream-error` |
| `decision` | `allow` or `deny` |
| `reason` | Stable code, see below |
| `policy.id` | `AgentPolicy/<namespace>/<name>`, `ClusterEgressPolicy/<name>` or `builtin/...` |
| `session.id`, `agent.id` | Names of the `AgentSession` and the `Agent` (empty if the caller could not be identified that far) |
| `k8s.namespace.name`, `k8s.pod.name` | The calling pod |
| `source.address`, `destination.host`, `destination.port`, `http.request.method` | The request |
| `destination.address` | The address the host was resolved to and that is dialed first; only once the destination has been allowed (a refused host is never resolved). What the Network view's map places |
| `duration_ms` | Decision time, name resolution included (`decision`), or connection lifetime (`closed`) |
| `bytes_sent`, `bytes_received` | Only on `closed` |
| `message` | Explanation for a person |

Reasons: `allowed`; caller: `caller-unknown`, `not-an-agent`, `not-claimed`, `session-not-active`, `agent-not-found`; destination: `bad-request`, `ip-literal`, `invalid-host`, `port-above-ceiling`, `host-denied-by-ceiling`, `host-denied-by-policy` (a `deny` rule of a bound `AgentPolicy`), `host-not-allowed`, `port-not-allowed`, `resolve-failed`, `resolves-to-denied-address`; availability: `proxy-not-ready`, `policy-unavailable`.

**Metrics** (port 9090, `/metrics`; not reachable from sandboxes):

| Metric | Labels |
|--------|--------|
| `atalaya_egress_decisions_total` | `namespace`, `agent`, `decision`, `reason` |
| `atalaya_egress_decision_duration_seconds` (histogram) | `decision` |
| `atalaya_egress_open_connections` | |
| `atalaya_egress_bytes_total` | `namespace`, `agent`, `direction` (`sent`, `received`) |
| `atalaya_egress_upstream_errors_total` | |

**To the agent**: a denied request gets `403` (or `400`/`503`) with the header `X-Atalaya-Egress-Reason: <reason>`.

## Decision service contract

For consumers of the decision service's output (observability, consoles, attack batteries). It decides every MCP call the gateway receives for a connector.

**Audit log**: one JSON object per line on stdout (everything else it logs goes to stderr). Every call produces a line with `"event":"decision"`, written before the gateway gets the answer; a call that waits for a person produces a line with `"event":"approval-requested"` first.

| Field | Meaning |
|-------|---------|
| `event` | `decision`, `approval-requested` or, when a model call ends, `usage` |
| `decision` | `allow`, `deny` or, for `approval-requested`, `pending` |
| `reason` | Stable code, see below |
| `policy.id` | `<grant>/<rule>`, `AgentPolicy/<namespace>/<name>/<rule>`, `builtin/default-deny` or `builtin/connector-access` (calls that are not tool calls); for model calls, `builtin/model-access` or `budget/<namespace>/<name>` |
| `session.id`, `agent.id` | Names of the `AgentSession` and the `Agent` (empty if the caller could not be identified that far) |
| `k8s.namespace.name`, `k8s.pod.name` | The pod the caller's token was issued to |
| `connector.id`, `mcp.method.name`, `gen_ai.tool.name` | The call |
| `tool.arguments.sha256` | Hash of the arguments as one compact JSON object; `tool.arguments` holds them only with `--audit-arguments` |
| `approval.id`, `approval.wait_ms` | The `ToolApproval` behind the decision and how long the call was held |
| `credential.ref` | On `allow`: the credential the call will use (`<store>:<path>#<key>`), never its value: the one the gateway adds, the SSH certificate authority, or the credential of the HTTP API |
| `http.request.method`, `url.path` | For http connectors: the request the call stands for (the path under the base URL) |
| `gen_ai.provider.name`, `gen_ai.request.model` | For model calls (`mcp.method.name` is `model/call`): the `ModelProvider` and the model asked for |
| `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `cost.eur` | On `usage`: what the call used, as the provider counted it, and its cost |
| `duration_ms`, `identity_ms`, `evaluation_ms` | Time to decide (without the wait for a person), and its two parts |
| `time`, `message` | Timestamp and explanation for a person |

Reasons: `allowed`, `approved`; caller (as for the egress proxy): `caller-unknown`, `not-an-agent`, `not-claimed`, `session-not-active`, `agent-not-found`; policy: `connector-unknown`, `no-grant`, `tool-not-allowed`, `arguments-not-allowed`, `denied-by-rule` (a `deny` rule of a grant or of a bound `AgentPolicy`), `policy-invalid` (a bound `AgentPolicy` has a tool rule that cannot be compiled: every call is denied), `method-not-allowed`, `bad-request`; model calls: `provider-unknown`, `provider-not-declared`, `model-not-allowed`, `budget-exceeded`; approvals: `approval-required` (only on `approval-requested`), `approval-rejected`, `approval-expired`, `approval-cancelled`, `approval-unavailable`; availability: `pdp-not-ready`, `policy-unavailable`, `audit-unavailable`.

**Metrics** (port 9090, `/metrics`; not reachable from sandboxes):

| Metric | Labels |
|--------|--------|
| `atalaya_pdp_decisions_total` | `namespace`, `agent`, `connector`, `decision`, `reason` |
| `atalaya_pdp_decision_duration_seconds` (histogram) | `decision` |
| `atalaya_pdp_evaluation_duration_seconds` (histogram) | |
| `atalaya_pdp_identity_duration_seconds` (histogram) | |
| `atalaya_pdp_approval_wait_seconds` (histogram) | `outcome` (`approved`, `rejected`, `expired`, `cancelled`) |
| `atalaya_pdp_pending_approvals` | |
| `atalaya_llm_decisions_total` | `namespace`, `agent`, `provider`, `decision`, `reason` |
| `atalaya_llm_tokens_total` | `namespace`, `agent`, `provider`, `model`, `direction` (`input`, `output`) |
| `atalaya_llm_cost_eur_total` | `namespace`, `agent`, `provider`, `model` |
| `atalaya_budget_usage_ratio` (gauge: usage over limit) | `namespace`, `budget`, `agent` (empty for a shared budget), `limit` (`tokens`, `costEUR`) |

**To the agent**: a denied tool call comes back as a tool result with `isError: true` and the text `denied by Atalaya (<reason>): <message>`; a denied session (for example `no-grant`) as a JSON-RPC error with the same text. Requests without a valid token for the gateways get `401` from the gateway, and model calls from an agent that does not declare the provider get `403`.

## Platform connectors contract

For consumers of the output of the SSH and HTTP connectors. A call reaches them only after the gateway has verified the token and the decision service has allowed it; they then apply the connector's own rules, add the credential and run it.

**Audit log**: one JSON object per line on stdout, with `"event":"execution"`, for every call that reaches the connector, written before the agent gets the answer (if it cannot be written, the answer is withheld). A call that is about to run gets one more record **before** anything happens, `"event":"execution-started"` (`reason: started`; in the database, action `connector.execute.start`): what is about to run or be sent, for whom, and with which credential. If that record cannot be written nothing runs: no certificate is asked for, no connection is made, no request is sent. So the trail knows of every execution, even if the record of how it ended is lost (the database going down in between), and in that case the answer is withheld. It carries the common fields of the decision service's log (`time`, `decision`, `reason`, `policy.id`, `session.id`, `agent.id`, `k8s.namespace.name`, `k8s.pod.name`, `connector.id`, `gen_ai.tool.name`, `credential.ref`, `duration_ms`, `message`) and:

| Field | Meaning |
|-------|---------|
| `ssh.host`, `ssh.user`, `process.command_args` | SSH: where, as whom, and the argument vector asked for |
| `process.exit.code`, `timed_out` | SSH: how the command ended (`-1` if it was stopped) |
| `ssh.certificate.serial`, `.key_id`, `.principal`, `.valid_before`, `.issuance_ms` | SSH: the certificate used. The key ID (`atalaya:<connector>:<namespace>/<session>`) is also in the host's own log |
| `http.request.method`, `server.address`, `url.path`, `http.response.status_code` | HTTP: what was sent, and the status of the answer |
| `output.bytes`, `output.sha256`, `output.truncated`, `stderr.bytes` | Size and SHA-256 of what came back (stdout, or the response body), and whether the agent got all of it |

`decision` is `allow` with the reason `executed` when the command ran or the request was sent, whatever its outcome, and `deny` otherwise. Reasons of the SSH connector: `host-not-allowed`, `command-not-allowed`, `arguments-not-allowed`, `host-key-mismatch`; of the HTTP connector: `operation-unknown`, `path-not-canonical`, `header-not-allowed`; of both: `bad-request`, `caller-unknown` (the call did not come through the decision service), `connector-invalid`, `credential-unavailable`, `upstream-error`, `audit-unavailable`.

Who the call is from (`session.id` and the rest) is what the decision service resolved from the token: the gateway puts it in the headers `X-Atalaya-Namespace`, `-Pod`, `-Agent`, `-Session` and `-Policy-Id` of the call, replacing anything the agent sent under those names (on calls to remote MCP servers it removes them: those are told nothing about the caller). The connectors only accept connections from the gateway.

**Metrics** (port 9090, `/metrics`): `atalaya_connector_calls_total` (`type`, `connector`, `tool`, `outcome`: `executed`, `refused`), `atalaya_connector_call_duration_seconds` (histogram; `type`, `outcome`) and, for SSH, `atalaya_ssh_certificate_issuance_seconds` (histogram).

**To the agent**: a refusal comes back as a tool result with `isError: true` and the text `refused by the Atalaya <ssh|http> connector (<reason>): <message>`.

## Audit trail

With `--audit=postgres` (the default of `config/`) the decision service, the egress proxy and the BFF write every record to PostgreSQL before what it records takes effect, through `internal/audit`. The DSN comes from the Secret `atalaya-audit-db` (`ATALAYA_AUDIT_DSN`); in the lab, `deploy/lab/postgres.sh` creates the database and the Secret.

- **Append-only.** The components connect as the role `atalaya_app`, which may only `INSERT` and `SELECT` on `audit_events`; and triggers refuse any `UPDATE`, `DELETE` or `TRUNCATE`, whoever runs it (`internal/audit/schema.sql`; checked by `make test-postgres`).
- **Fail closed.** If a record cannot be written: the decision service denies the call (`audit-unavailable`); the egress proxy refuses a connection that policy allows (`503`, `X-Atalaya-Egress-Reason: audit-unavailable`) and still returns its denials, which stay in its log; the BFF refuses the message or the cancellation (`503`). A component told to use the database and given no DSN starts and refuses everything that needs a record.
- **What is recorded** (`action`): `tool.call`, `connector.access`, `approval.request`, `approval.approve` / `reject` / `expire` / `cancel`, `credential.use` (one record per allowed call that used a credential, next to the call's own), model calls and their usage, `connector.execute` (decision service and connectors); `egress.connect` (egress proxy, one per request); `message.send`, `session.cancel` (BFF: who, when and a hash of the text, never the text). Changes to the objects themselves are in the API server's audit log.
- **Who approved.** A `MutatingAdmissionPolicy` (`config/admission/approval_decider.yaml`) writes the name of whoever sets `spec.decision` of a `ToolApproval` in its annotation `atalaya.dev/decided-by`; the decision service copies it to the `approval.*` record.
- Every record carries the trace of the request that caused it (`trace_id`). The process's output keeps a copy of each record as a JSON line (the contracts above), which is what the telemetry pipeline collects; the copy is not the trail.
- The consoles read the trail through the BFF (`docs/bff-api.md`): the audit view and the decisions.

The SSH and HTTP connectors write `connector.execute` to the database too, as `config/default` installs them (the component `config/components/connectors-audit-postgres`; the chart's `audit.connectors=postgres`, its default), failing closed like the rest: a call whose record cannot be written is refused before it runs (`connector.execute.start` is written first), and its answer is withheld if the record of its outcome cannot be written afterwards. Left to themselves (`--audit=log`, the chart's `audit.connectors=log`) they write it to their output only. The database's NetworkPolicy has to admit them (`deploy/lab/postgres/postgres.yaml`); `hack/verify-connector-audit.sh` checks it on a running platform. The package mirror records `package.download` and `package.index` (`docs/package-mirror.md`). Every component that writes to the database counts the records it could not write in `atalaya_audit_write_failures_total{source}`, next to `atalaya_audit_write_duration_seconds{source}`.

## Alerts and platform metrics

`deploy/lab/observability/alerts.yaml` holds the platform's Prometheus alert rules; `deploy/lab/observability.sh` loads them, `make test-alerts` tests them with `promtool` and `make verify-alerts` checks them on the lab's Prometheus. They read only metrics the platform publishes:

| Alert | Fires when | Metric |
|-------|-----------|--------|
| `AtalayaToolDenialSpike` | An agent has more than 20 tool calls denied in 5 minutes | `atalaya_pdp_decisions_total` |
| `AtalayaEgressDenialSpike` | An agent has more than 20 connections refused in 5 minutes | `atalaya_egress_decisions_total` (standard provider) or `atalaya_network_flows_total` (Cilium provider, from the BFF) |
| `AtalayaApprovalPendingTooLong` | A tool call has waited more than 10 minutes for a person | `atalaya_approval_wait_seconds` (BFF) |
| `AtalayaBudgetNearLimit`, `AtalayaBudgetExhausted` | A budget is at 80 % of a limit, or at it | `atalaya_budget_usage_ratio` |
| `AtalayaAuditWriteFailing`, `AtalayaAuditUnavailableDenials`, `AtalayaAuditWriteSlow` | Audit records cannot be written, decisions are being denied for it, or writes take more than 0.5 s (p95) | `atalaya_audit_write_failures_total`, the `audit-unavailable` reason of the decision counters, `atalaya_audit_write_duration_seconds` |
| `AtalayaDecisionServiceDown`, `AtalayaEgressProxyDown`, `AtalayaOperatorDown`, `AtalayaConsoleBackendDown` | No instance of the component answers its scrape | `up{job="atalaya"}` |
| `AtalayaOperatorReconcileErrors` | A controller fails more than 5 reconciliations in 10 minutes, for 5 minutes | `controller_runtime_reconcile_errors_total` |
| `AtalayaSandboxNotReady` | A session has waited more than 2 minutes for its sandbox | `atalaya_session_sandbox_wait_seconds` (BFF) |
| `AtalayaSecretSyncFailing` | Credentials cannot be copied from the secret store for 5 minutes | `atalaya_secret_sync_failing_credentials` |
| `AtalayaNetworkSourceDisconnected`, `AtalayaNetworkFlowsLost` | Cilium provider: the BFF is not receiving Hubble's flows, or Hubble dropped some | `atalaya_network_source_connected`, `atalaya_network_flows_lost_total` |

The BFF publishes the state of the sessions for these: `atalaya_sessions{namespace, agent, phase}`, `atalaya_session_sandbox_wait_seconds{namespace, agent}` (the oldest `Pending` session of the agent) and `atalaya_approval_wait_seconds{namespace, agent}` (its oldest undecided `ToolApproval`). There is no Alertmanager in the lab: what fires is shown by Prometheus and by the "Alerts" panels of the Grafana dashboard, which has a row each for security, network, usage and platform health.

## Telemetry

OpenTelemetry traces, on a path of their own (telemetry may be lost, the audit trail may not). With `OTEL_EXPORTER_OTLP_ENDPOINT` set (the ConfigMap `atalaya-telemetry`, written by `deploy/lab/observability.sh`), **one trace** follows a message of a user:

| Span | Service | Attributes |
|------|---------|------------|
| `session.message`, `a2a SendStreamingMessage` | `atalaya-bff` | `session.id`, `k8s.namespace.name`, `enduser.id` |
| `invoke_agent ...`, `execute_tool <tool>`, `chat <model>` | the agent (`atalaya-reference-agent`) | GenAI conventions: `gen_ai.operation.name`, `gen_ai.tool.name`, `gen_ai.request.model`, `gen_ai.usage.*`; `session.id` |
| `agentgateway.dev.ext_mcp.ExtMcp/CheckRequest` | `atalaya-pdp` | `decision`, `decision.reason`, `policy.id`, `gen_ai.tool.name`, `connector.id`, `approval.id`, `session.id`, `agent.id` |
| `egress CONNECT <host>:<port>` | `atalaya-egress-proxy` | `decision`, `network.verdict`, `policy.id`, `server.address`, `server.port`, `session.id`, `agent.id` |

The context travels as W3C `traceparent`: from the BFF to the agent through the gateway's session route; from the agent to the decision service through the gateway, which hands the header to the decision service with each MCP call; and from the agent to the egress proxy on the request itself (on the `CONNECT` for HTTPS), where the proxy reads it and never forwards it. The agent's part is the agent's to do: with an agent that sends no trace context, the spans of the decision service and the proxy are still there, each with `session.id`, and are found by it. Metrics are scraped by Prometheus; the JSON logs go to Loki.

## Network providers

The `egress` rules of `AgentPolicy` and `ClusterEgressPolicy` mean the same with both network providers (`--network-provider=standard|cilium`), with the differences listed in `docs/network-providers.md`. The ones a policy author should know: with the Cilium provider an agent's rules apply to all its sandboxes, also the warm ones nobody has claimed and those of paused sessions; an allowed wildcard that a `ClusterEgressPolicy` or a `deny` rule of a bound `AgentPolicy` denies in part is left out entirely; and any TCP protocol can be used on the allowed ports, not only HTTP(S).

## kubectl plugin

`kubectl agents` (`cmd/kubectl-agents`; `make plugin` builds `bin/kubectl-agents`, which must be in the `PATH`) is a thin client of this API, with the user's own kubeconfig and credentials:

| Command | What it does |
|---------|--------------|
| `kubectl agents sessions list [-A]` | Lists `AgentSession`s with their phase, sandbox and pending approvals |
| `kubectl agents sessions create --agent A [--name N] [--input TEXT] [--max-duration 30m] [--wait]` | Creates an `AgentSession` |
| `kubectl agents sessions cancel S` | Sets `spec.cancelRequested: true` |
| `kubectl agents approvals list [-A] [--all] [--session S]` | Lists pending `ToolApproval`s (all of them with `--all`) |
| `kubectl agents approvals approve\|reject NAME [--comment TEXT]` | Sets `spec.decision` (and `spec.comment`) |
| `kubectl agents chat S [MESSAGE]` | Shows the conversation of a session, sends a message and follows what happens; lines typed while it follows are sent too. Served by the BFF through the API server (`docs/bff-api.md`): `sessions/events`, `sessions/messages` and the `sessionevents` watch |
| `kubectl agents permissions AGENT` | Shows `status.effectivePermissions` |

Common flags: `-n`, `-A`, `--kubeconfig`, `--context`, `--as`, `--as-group`. It holds no permissions of its own: Kubernetes RBAC decides what each command may do.

## People

Predefined ClusterRoles (`config/rbac/user_roles.yaml`): `atalaya-platform-admin`, `atalaya-session-operator` (agents, sessions, schedules, agent policies, policy bindings and budgets of a namespace, and deciding approvals) and `atalaya-viewer`. They also grant the consoles' API (`console.atalaya.dev`, the BFF as an aggregated API: `docs/bff-api.md`), read-only for the viewer. None grants `serviceaccounts/token`, `pods/exec`, Secrets or any status. Whatever RBAC says, an admission policy (`config/admission`) lets only the kubelet issue tokens with the gateways' audience.

Grants select agents by the labels of the `Agent` object, so whoever sets those labels hands out the grant. Another admission policy (`atalaya-agent-labels`) therefore requires, to create an `Agent` with labels or to change the labels of one, `update` on the virtual subresource `agents/labels`, which only `atalaya-platform-admin` includes: a session operator creates and edits its agents, but cannot label them.
