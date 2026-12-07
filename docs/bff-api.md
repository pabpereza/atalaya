# BFF API (console backend)

Contract between the consoles (the Headlamp plugin and the standalone web console) and the BFF (`cmd/bff`).
It is written from the consoles' side: this is what the shared views call. The typed client is in
`web/packages/views/src/bff/` (`types.ts` mirrors this page, `client.ts` is the HTTP client, `mock.ts` a simulated
implementation used for development and tests). **Status: everything on this page is implemented** (`cmd/bff`,
`internal/bff`) and checked end to end in the lab by `make e2e-session` (`experiments/e2e/`).

## What goes through the BFF and what does not

The rule: the consoles read Kubernetes objects themselves, with the user's own permissions, and the BFF serves only what is not in Kubernetes.

| Data | Source | How the consoles get it |
|------|--------|-------------------------|
| Agents, sessions, approvals, connectors, grants, policies, budgets | Kubernetes API | Directly: list, watch, create, patch and delete with the **user's own credentials**. Never through the BFF. |
| Conversation of a session (A2A messages, tool events), sending a message, cancelling | BFF | This page |
| Policy and egress decisions, network activity, usage | BFF, from predefined queries over Prometheus, Loki and Tempo (or Hubble) | This page |
| Audit trail | BFF, from the audit store | This page |

So the consoles work against a cluster with no BFF at all: Sessions, Approvals, Agents and Connectors are complete
with Kubernetes alone, and the rest degrade.

## How the consoles reach it

| Console | Kubernetes API | BFF |
|---------|----------------|-----|
| Headlamp plugin | Headlamp's backend: `/clusters/<cluster>/...`, with the session cookie Headlamp holds | The API server, which serves the BFF as an aggregated API: `/clusters/<cluster>/apis/console.atalaya.dev/v1alpha1/...` |
| Web console | `/k8s/...` on the console's own origin | `/api/v1/...` on the console's own origin |

Both send the same paths, parameters and bodies described below, after the base path (`/api/v1` or
`/apis/console.atalaya.dev/v1alpha1`). The only difference is how the two event streams are asked for through
the API server: see "Streams through the API server". The plugin's fetcher does the mapping
(`aggregatedPath` in `headlamp-plugin/src/host.ts`); the shared views and their client know only `/api/v1`.

### Identity and authorization

The BFF takes the identity of a user from exactly two places, and serves nothing to a request that has neither
(`401`):

- **Headlamp plugin: the API server's front proxy.** `v1alpha1.console.atalaya.dev` is an `APIService`
  (`config/bff/bff.yaml`): the API server authenticates the user, as for any other API of the cluster, and calls
  the BFF over TLS with its front-proxy client certificate and the user in the headers `X-Remote-User`,
  `X-Remote-Group` and `X-Remote-Extra-*`. The BFF believes those headers only on a connection whose client
  certificate is signed by the cluster's request-header CA and carries an allowed name (both read from the
  ConfigMap `kube-system/extension-apiserver-authentication`, re-read every minute). Sent by anybody else they
  are ignored. The user's token never reaches the BFF.
- **Web console: the user's own Kubernetes token**, `Authorization: Bearer ...` on every request, no cookies. The
  BFF checks it with a `TokenReview` (cached 30 s). This is the user's token reaching the BFF, which is
  accepted for the web console and avoided for the plugin.

Either way, **every request is then authorized as that user with a `SubjectAccessReview`** on
`agentsessions.agents.tfg.dev` (cached 10 s; open streams are checked again every minute):

| Request | Verb | Scope |
|---------|------|-------|
| Read a session's conversation (list and stream) | `get` | That `agentsession`, by name, in its namespace |
| Send a message, cancel | `update` | That `agentsession` |
| Queries, decisions, audit with `namespace=` | `list` | `agentsessions` in that namespace |
| Queries, decisions, audit without `namespace` | `list` | `agentsessions` in the whole cluster |

So whoever may read a session may read its conversation; whoever may change it may talk to its agent and cancel
it; whoever may list the sessions of a namespace may see what happened in it. Without `namespace` the question is
about the whole cluster and needs cluster-wide `list`: the BFF does not work out the set of namespaces a user may
read, so users with access to some namespaces only must name one (the consoles' namespace selector does). The
check comes before the object is looked up: a session the user may not read and one that does not exist both
answer `403`.

The BFF never acts with privileges of its own on behalf of a user. Its own permissions (`config/bff/bff.yaml`)
are: watching sessions and approvals; `TokenReview` and `SubjectAccessReview` (`system:auth-delegator`); reading
the front-proxy ConfigMap; and patching the annotations `a2a.atalaya.dev/*` of a session, with which it reports
the state of the session's A2A task to the operator. An admission policy (`config/admission/session_report.yaml`)
refuses any other change by the BFF to a session, and those annotations from anybody else.

### RBAC on the aggregated API (Headlamp plugin)

Through the API server, Kubernetes RBAC on the group `console.atalaya.dev` decides first who reaches the BFF at
all; then the BFF's own check above applies. The predefined roles (`config/rbac/user_roles.yaml`) and the lab's
test users (`deploy/lab/headlamp/viewer.yaml`) grant both.

| Resource (`console.atalaya.dev`) | Verb | Request |
|----------------------------------|------|---------|
| `sessions/events` | `get` | List a conversation |
| `sessionevents` | `watch` | Stream a conversation |
| `sessions/messages`, `sessions/cancel` | `create` | Send a message, cancel |
| `queries` | `get` | A predefined query |
| `decisions` | `list`, `watch` | List and stream decisions |
| `audit` | `list` | The audit trail |

### Streams through the API server

The API server ends any request that lasts longer than a minute unless it is a watch (or one of a few named
subresources). The two event streams are therefore also served in the shape of a watch, which is what the plugin
uses; the events and their format are the same:

| Stream | Web console | Through the API server |
|--------|-------------|------------------------|
| Conversation | `GET /api/v1/namespaces/{ns}/sessions/{name}/events/stream?after=` | `GET .../v1alpha1/namespaces/{ns}/sessionevents?watch=true&session={name}&after=` |
| Decisions | `GET /api/v1/decisions/stream?...` | `GET .../v1alpha1/decisions?watch=true&...` |

### Standalone web console: what the BFF must serve (production)

The web console is a static single-page application (`web/apps/console`, built with `npm run build` into
`web/apps/console/dist/`). `make console` builds it and copies it into the BFF's image (`cmd/bff/kodata/console`).
In production the BFF is its only origin, over TLS on one port (8443; Service port 443):

| Path | Behaviour |
|------|-----------|
| `/`, `/assets/*` | The static files of `dist/`. Routing uses the URL fragment (`/#/sessions/...`), so no fallback rule is needed. `index.html` with `Cache-Control: no-cache`; `/assets/*` are content-hashed and can be cached. |
| `/k8s/*` | Reverse proxy to the Kubernetes API server with the prefix removed. The BFF forwards the request's `Authorization` header **unchanged** and adds no credentials of its own: its ServiceAccount token must never be used for these requests. Without an `Authorization` header it answers `401`. It must stream (watches are long-lived chunked responses: no buffering, no response timeout) and pass `GET`, `POST`, `PATCH` and `DELETE` with their bodies and `Content-Type`. |
| `/api/v1/*` | The API of this page. |

Requirements for that proxy, because it handles user credentials:

- Never log the `Authorization` header or the token.
- TLS in front of the BFF; the token must not travel in clear. The BFF serves TLS itself: with the certificate
  given by `--tls-cert-file`/`--tls-key-file`, or else with one it signs at start with its own CA, which it
  publishes in the `APIService` (`spec.caBundle`) so that the API server trusts exactly that CA. Browsers warn about
  it, as about any private CA: give the BFF a certificate of your own for anything but a lab.
- Remove hop-by-hop headers and any header the API server or the BFF would trust as identity (`X-Remote-*`).
  `Impersonate-*` headers can pass: the API server authorizes impersonation against the user's own token.
- Send `Content-Security-Policy: default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:;
  connect-src 'self'; frame-ancestors 'none'; base-uri 'none'`, `X-Content-Type-Options: nosniff` and
  `Referrer-Policy: no-referrer` with the static files. The application loads nothing from other origins (no CDN);
  `'unsafe-inline'` styles are needed by the charts.
- No CORS headers: the API is same-origin only.

Sign-in is a pasted Kubernetes token. The console checks it with a `SelfSubjectReview`
(`POST /k8s/apis/authentication.k8s.io/v1/selfsubjectreviews`), keeps it in `sessionStorage` only (it dies with the
tab) and sends it on every request. A `401` from the API server signs the user out.

In development Vite serves the application and sends `/api/v1` and `/k8s` on to the BFF itself, reached with a
port-forward, so authentication and authorization are the real ones (`web/apps/console/vite.config.ts`):

```bash
kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443
cd web && ATALAYA_BFF_INSECURE=1 npm run dev        # or ATALAYA_BFF_CA=<the BFF's CA>; ATALAYA_BFF=<url> for another address
```

The proxy adds no credentials. (The BFF is not reachable by the API server's service proxy any more, where it
could not tell who was asking.)

## Conventions

- JSON, UTF-8. Times are RFC 3339 in UTC. Money is a decimal string in euros, as in the CRDs.
- Errors: a JSON body `{"message": "..."}` with the HTTP status.

  | Status | Meaning for the console |
  |--------|-------------------------|
  | `400` | Bad parameter. Shown as an error. |
  | `401`, `403` | Not allowed. The view explains that RBAC does not give access. |
  | `404`, `501` | Not served (yet), or the object does not exist. The view shows an empty state. |
  | `409` | The session is not in a phase that takes the request. Shown as an error. |
  | `502`, `503`, `504` | Not reachable. Same empty state. `503` is also the answer when the audit trail cannot be written: a message or a cancellation that cannot be recorded is not carried out. |

- **A refusal keeps the connection.** A request that is refused before its body is looked at (`401`, `403`, or a
  `403` of the Kubernetes API passed through `/k8s/`) has the rest of its body read first, up to 4 MiB and 5 seconds.
  Otherwise a body of more than 256 KiB ends in a TCP reset, which `kubectl port-forward` answers by ending the whole
  forwarding session. A larger body still closes the connection.

- **No query language crosses this API.** The browser names a predefined query and passes a few typed parameters;
  PromQL, LogQL and TraceQL live in the BFF. Unknown query names answer `404`; parameters are validated against a
  pattern before they are placed in a query (`namespace` and `agent` are DNS labels).
- Secrets never appear in any response: tool arguments are returned as the gateway recorded them, after the
  credential was injected elsewhere, and connector credentials are not part of this API.

## Server-Sent Events

Streams are `text/event-stream`, read by the consoles with `fetch` (not `EventSource`, so that the web console can
send the `Authorization` header). Requirements:

- `Cache-Control: no-cache` and `X-Accel-Buffering: no`; flush after every event.
- A comment line (`: keep-alive`) at least every 15 s.
- Every event has `event:`, `data:` (one JSON object) and, where resuming makes sense, `id:`.

## Sessions

The conversation of a session is kept in PostgreSQL, keyed by the session's UID: a session created
again under the same name starts clean. Entries are never rewritten. The stream of P5
(`GET /api/v1/sessions/stream`, the state of every session) is gone: the consoles watch Kubernetes directly.

Where the entries come from:

| Entry | Source |
|-------|--------|
| `message`, `role: user` | The BFF, when it accepts a message (or sends `spec.input`) |
| `message`, `role: agent` | The agent: the text of its A2A status updates and artifacts |
| `tool` with `started`, `succeeded`, `failed`, `denied` | The agent's own account of its tool calls (an A2A status update with the metadata `atalaya.dev/event: tool`; `internal/a2a/extension.go`). It is the agent's word; the platform's record of the same calls is the audit trail |
| `tool` with `awaiting-approval` | The platform: the `ToolApproval` the decision service created, with its rule as `policyId` |
| `status` | The platform: the `status.phase` of the `AgentSession` each time it changes |

### `GET /api/v1/namespaces/{namespace}/sessions/{name}/events`

The conversation so far, oldest first.

```json
{
  "items": [
    { "id": "17", "time": "2026-12-01T10:00:01Z", "type": "status", "phase": "Working" },
    { "id": "18", "time": "2026-12-01T10:00:02Z", "type": "message", "role": "user",
      "text": "Why is checkout latency high since 10:00?" },
    { "id": "19", "time": "2026-12-01T10:00:09Z", "type": "tool",
      "connector": "dynatrace-prod", "tool": "query_metrics",
      "arguments": "{\"metric\":\"service.response.time\"}",
      "status": "succeeded", "durationMs": 420, "policyId": "sre-dynatrace/read" },
    { "id": "20", "time": "2026-12-01T10:00:15Z", "type": "message", "role": "agent", "text": "..." },
    { "id": "21", "time": "2026-12-01T10:00:20Z", "type": "tool",
      "connector": "dynatrace-prod", "tool": "create_maintenance_window",
      "arguments": "{\"durationMinutes\":30}",
      "status": "awaiting-approval", "approval": "sre-agent-x7k2p-4f9c",
      "policyId": "sre-dynatrace/short-maintenance-window" }
  ]
}
```

| Field | Type | Notes |
|-------|------|-------|
| `id` | string | Unique and increasing within the session. Used to resume the stream. |
| `time` | string | When it happened. |
| `type` | `message` \| `tool` \| `status` | |
| `role`, `text` | | `message` only. `role` is `user` or `agent`. |
| `connector`, `tool`, `arguments` | | `tool` only. `arguments` is a JSON object in a string, as in `ToolApproval.spec.arguments`. |
| `status` | `started` \| `succeeded` \| `failed` \| `denied` \| `awaiting-approval` | `tool` only. A call that changes state is a **new event** with a new `id` (the console shows them in order), not a rewrite of the old one. |
| `approval` | string | `tool` only: name of the `ToolApproval` in the same namespace. The console shows that object, live from Kubernetes, right under the event, with its approve and reject buttons. |
| `durationMs`, `policyId`, `message` | | `tool` only, optional. `policyId` is `<grant>/<rule>`, or `AgentPolicy/<namespace>/<name>/<rule>` for a rule of a bound policy; `message` explains a failure or a denial. |
| `phase`, `message` | | `status` only: the session changed phase. |

### `GET /api/v1/namespaces/{namespace}/sessions/{name}/events/stream?after={id}`

SSE. One event per new conversation entry, in the same shape:

```
event: event
id: 22
data: {"id":"22","time":"...","type":"message","role":"agent","text":"..."}
```

`after` is the last `id` the console has; the stream starts after it (without it, from now). The console opens the
stream right after the list call. Measured in the lab (`make e2e-session`): an event reaches the console about
2 to 15 ms after its source timed it (p50) and 21 to 87 ms at p95, by either path, over six runs on 27/11/2026.

### `POST /api/v1/namespaces/{namespace}/sessions/{name}/messages`

Sends a message from the user to the agent (A2A `message/send` on the session's task).

```json
{ "text": "Roll it back" }
```

`202` with an empty body once the agent has taken the message; it then appears in the stream as a `message` event
with `role: "user"`. `409` if the session is in a phase that takes no input: `Completed`, `Failed`, `Cancelled`, and
also `Pending` (no sandbox yet), `AwaitingApproval` and `Working` with a task under way (the agent is not waiting
for a message). A session takes a message when it is `Working` and has no task yet (the message starts it; a
session created with `spec.input` gets that as its first message without anybody asking) and when it is
`AwaitingInput` (the message continues the same task). One session is one A2A task. `503` if the
message cannot be recorded in the audit trail, or the agent does not take it.

### `POST /api/v1/namespaces/{namespace}/sessions/{name}/cancel`

Cancels the session: the BFF asks the agent to stop its task (A2A `CancelTask`) and reports the task as
canceled; the operator then moves the `AgentSession` to `Cancelled` and frees its sandbox. Body `{}`. `202` when
accepted, `409` if it already ended. The session is cancelled even if the agent does not answer.

**Cancelling without the BFF.** A session is also cancelled declaratively, with plain Kubernetes:

```bash
kubectl patch agentsession NAME --type merge -p '{"spec":{"cancelRequested":true}}'
```

The operator moves it to `Cancelled` and frees its sandbox; once `true` the field cannot go back. Who may cancel
is whoever may update the session (Kubernetes RBAC), and the change is in the API server's audit log like any
other. The consoles can offer this when the BFF is not there, instead of deleting the session.

## Predefined queries

### `GET /api/v1/queries/{id}?namespace=&agent=&range=`

| Parameter | Values | Default |
|-----------|--------|---------|
| `namespace` | A namespace. Without it, every namespace the user may read. | all |
| `agent` | An agent name, to narrow the query. | all |
| `range` | `1h`, `6h`, `24h`, `7d` | `24h` |

The response shape depends on the query:

| `id` | Shape | Content |
|------|-------|---------|
| `security.decisions.timeseries` | `TimeSeries` | Decisions per interval, series `allow`, `deny`, `approval` (tool calls and egress together) |
| `security.denials.by-agent` | `Breakdown` | Denials per agent, key `<namespace>/<agent>` |
| `security.denials.by-rule` | `Breakdown` | Denials per `policy.id` (or `reason` when no rule matched) |
| `network.connections.timeseries` | `TimeSeries` | Connections per interval, series `allowed`, `denied` |
| `network.flows` | `NetworkFlows` | Connections per agent, destination and verdict (the network map and the Sankey) |
| `network.destinations` | `NetworkDestinations` | One row per destination host and port |
| `usage.tokens.timeseries` | `TimeSeries` | Tokens per interval, one series per agent |
| `usage.by-agent` | `UsageByAgent` | Tokens and cost per agent and model |

Where each comes from (the queries are fixed in `internal/bff/queries.go`; the only thing a parameter changes in
them is a label value checked to be a DNS label):

| `id` | Source |
|------|--------|
| `security.decisions.timeseries` | Prometheus: `atalaya_pdp_decisions_total` + `atalaya_egress_decisions_total` (`allow`, `deny`); Loki: the decision service's `approval-requested` lines (`approval`) |
| `security.denials.by-agent` | Prometheus: the same two counters with `decision="deny"` |
| `security.denials.by-rule` | Loki: `decision` lines of the decision service and the egress proxy with `decision=deny`, by `policy.id` (by `reason` for the built-in rules) |
| `network.connections.timeseries` | Standard network provider: Prometheus, `atalaya_egress_decisions_total`. Cilium provider: Hubble's flows (below) |
| `network.flows`, `network.destinations` | Standard provider: Loki, the egress proxy's `decision` lines (connections) and `closed` lines (bytes); `lastSeen` has the resolution of the range's step. Cilium provider: Hubble's flows |
| `usage.tokens.timeseries`, `usage.by-agent` | Prometheus: `atalaya_llm_tokens_total` and `atalaya_llm_cost_eur_total` of the decision service |

Without the observability stack the queries answer `502` and the views show their empty state.

**The `network.*` queries have two sources, one per network provider**, behind one interface
(`NetworkSource` in `internal/bff/network.go`) and with the same answers. The BFF's flag `--network-source` chooses:

| | `proxy` (default; standard provider) | `hubble` (Cilium provider) |
|---|---|---|
| Where the record is | The egress proxy's log (Loki) and counter (Prometheus) | Hubble Relay (`--hubble-relay`, gRPC): the BFF follows the flows whose source is a sandbox (`internal/network/cilium/hubble`) |
| What a "connection" is | A request the proxy decided on | A connection a sandbox opened (its first packet), or an attempt the node dropped, counted once however many times Hubble reports it (observation points, retransmissions) |
| Direct attempts, past the proxy | Not seen (the NetworkPolicy drops them without a record) | **Listed as denied**, by address, or by the Service or pod of the cluster they aimed at |
| DNS queries | None: the sandbox has no DNS | A query the DNS proxy **refused** counts as a denied attempt at that name. An answered one is counted by the connection that follows; in `network.destinations` each name asked has its own row on port `53` |
| Traffic to the platform itself (gateways, cluster DNS) | Not through the proxy | Left out when allowed; listed when dropped |
| `bytes`, `bytesSent`, `bytesReceived` | From the proxy's `closed` lines | Absent or `0`: a flow does not say |
| History | What Loki and Prometheus keep | **From when the BFF started, in memory**: Hubble only keeps about a minute, so the BFF counts the flows per minute as they arrive (bounded: 7 days, 2,000 destinations per minute). A restart of the BFF empties the Network view; it is not the audit trail |
| Session | In each line of the proxy | Hubble names the pod; the BFF resolves the session (`status.sandbox`) and writes it in the `flow` line it logs for each record (`session.id`, `agent.id`, `destination.*`, `decision`, `reason`) |

With `hubble` the BFF also publishes `atalaya_network_flows_total{namespace, agent, kind, decision}`,
`atalaya_network_flows_lost_total` and `atalaya_network_source_connected`. `config/network-cilium` and the chart
(`network.provider=cilium`) set the flag; `hack/verify-network-view.sh` checks the view on a running platform.

```jsonc
// TimeSeries: points are [unix milliseconds, value], oldest first; about 24 to 60 points per range.
{ "series": [ { "name": "allow", "points": [[1796119200000, 42], [1796122800000, 57]] },
              { "name": "deny",  "points": [[1796119200000, 3],  [1796122800000, 0]] } ] }

// Breakdown: largest first.
{ "items": [ { "key": "team-sre/incident-responder", "value": 41 } ] }

// NetworkFlows
{ "links": [ { "namespace": "team-sre", "agent": "sre-agent", "destination": "docs.nginx.com",
               "verdict": "allowed", "connections": 54, "bytes": 942000 } ] }

// NetworkDestinations. "origin" and "geo" only with a geolocation database: see "Location of destinations".
{ "origin": { "latitude": 40.42, "longitude": -3.70, "label": "lab (Madrid)" },
  "items": [ { "host": "docs.nginx.com", "port": 443, "allowed": 54, "denied": 0,
               "bytesSent": 12000, "bytesReceived": 930000, "agents": ["sre-agent"],
               "lastSeen": "2026-12-01T10:02:00Z",
               "geo": { "latitude": 37.7749, "longitude": -122.4194, "country": "US", "city": "San Francisco" } },
             { "host": "pastebin.com", "port": 443, "allowed": 0, "denied": 17,
               "bytesSent": 0, "bytesReceived": 0, "agents": ["docs-agent"],
               "lastSeen": "2026-12-01T10:02:00Z" } ] }

// UsageByAgent
{ "items": [ { "namespace": "team-sre", "agent": "sre-agent", "model": "claude-sonnet-5-5",
               "inputTokens": 148200, "outputTokens": 21400, "costEUR": "0.70" } ] }
```

`verdict` is `allowed` or `denied`. `bytes`, `bytesSent`, `bytesReceived`, `geo` and `origin` are optional. An
empty period is an empty list, not an error.

## Decisions

### `GET /api/v1/decisions?namespace=&kind=&decision=&agent=&limit=`

Recent decisions, newest first. `kind` is `tool` (the decision service judged a tool call) or `egress` (the egress
proxy judged a connection); `decision` is `allow`, `deny` or `approval`; `limit` defaults to 100 (maximum 500).

```json
{
  "items": [
    { "id": "01JE...", "time": "2026-12-01T10:02:00Z", "kind": "egress", "decision": "deny",
      "namespace": "team-sre", "agent": "docs-agent", "session": "docs-agent-8fk2",
      "target": "pastebin.com:443", "policyId": "builtin/default-deny",
      "reason": "host-not-allowed", "message": "pastebin.com is not allowed by the agent's policies" },
    { "id": "01JD...", "time": "2026-12-01T10:01:40Z", "kind": "tool", "decision": "approval",
      "namespace": "team-sre", "agent": "sre-agent", "session": "sre-agent-x7k2p",
      "target": "dynatrace-prod/create_maintenance_window",
      "policyId": "sre-dynatrace/short-maintenance-window" }
  ]
}
```

The decisions are read from the audit trail (PostgreSQL): tool calls (`tool.call`), calls held for a person
(`approval.request`, shown as `decision: approval`) and connections (`egress.connect`). `id` is the record's
identifier in the trail. `target` is `<connector>/<tool>` for tools and `<host>:<port>` for egress. `policyId`, `reason` and `message` are
the fields of the same name in the audit events and the egress proxy's log; `session`, `policyId`, `reason` and
`message` are optional.

### `GET /api/v1/decisions/stream?namespace=&kind=&decision=&agent=`

SSE with new decisions as they happen, same filters and same object:

```
event: decision
data: {"id":"01JF...","time":"...","kind":"egress","decision":"deny", ...}
```

## Audit

### `GET /api/v1/audit?namespace=&actor=&action=&decision=&q=&range=&limit=&continue=`

The audit trail, newest first, paged.

| Parameter | Meaning |
|-----------|---------|
| `namespace` | Entries about that namespace |
| `actor` | Substring of the actor's name |
| `action` | Exact action (`tool.call`, `egress.connect`, `approval.approve`, `approval.reject`, `session.create`, ...) |
| `decision` | `allow`, `deny` or `approval` |
| `q` | Free text over actor, action, resource and message |
| `range` | As in queries. Default `24h` |
| `limit` | Page size, default 50, maximum 500 |
| `continue` | Opaque token from the previous page |

```json
{
  "items": [
    { "id": "01JE...", "time": "2026-12-01T10:05:00Z",
      "actor": { "type": "user", "name": "maria@example.com" },
      "action": "approval.approve",
      "resource": { "kind": "ToolApproval", "namespace": "team-sre", "name": "sre-agent-x7k2p-4f9c" },
      "decision": "allow", "policyId": "sre-dynatrace/short-maintenance-window",
      "session": "sre-agent-x7k2p", "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
      "message": "ok for staging" }
  ],
  "continue": "eyJ..."
}
```

`actor.type` is `user`, `agent` or `system`. `resource`, `decision`, `policyId`, `session`, `traceId` and `message`
are optional. `continue` is absent on the last page. `q` also matches the session's name. `traceId` is the trace
of the request that caused the record: every record caused by one message of a user carries the same one
(`docs/api.md`, "Audit trail" and "Telemetry").

Actions in use: `message.send`, `session.cancel` (the BFF); `tool.call`, `connector.access` (an MCP call that is
not a tool call), `approval.request`, `approval.approve`, `approval.reject`, `approval.expire`, `approval.cancel`,
`credential.use`, `model.call` and `model.usage` (the decision service); `egress.connect` (the egress proxy);
`connector.execute` (the platform's own connectors).

## Location of destinations

The map of the Network view is a graph of agents and destinations drawn from `network.flows`
(`views/NetworkGraph.tsx`): it needs no location and is always there. Apart from it, the view can plot the
destinations by longitude and latitude (`views/NetworkMap.tsx`), and `network.destinations` carries two optional
fields for that. **They are only sent when the BFF has been given a geolocation database**; without one the
answer is what it always was and that plot is not shown at all (the consoles never make a location up).

```jsonc
{ "origin": { "latitude": 40.42, "longitude": -3.70, "label": "lab (Madrid)" },
  "items": [ { "host": "docs.nginx.com", "port": 443, "allowed": 54, "denied": 0, "agents": ["sre-agent"],
               "lastSeen": "2026-12-01T10:02:00Z",
               "geo": { "latitude": 37.7749, "longitude": -122.4194, "country": "US", "city": "San Francisco" } } ] }
```

| Field | Type | Notes |
|-------|------|-------|
| `items[].geo` | object, optional | Where the address the connection went to is. Absent when it is not known (below) |
| `items[].geo.latitude`, `.longitude` | number | Degrees, WGS 84, four decimals |
| `items[].geo.country`, `.city` | string, optional | ISO 3166-1 alpha-2 code, and a name in English for the tooltip |
| `origin` | object, optional | `latitude`, `longitude` and an optional `label`: where the cluster's connections leave from. With it the plot draws an arc to each destination; without it, only the points |

**Which address is looked up.** Only the one the data plane itself used, never one the BFF resolves:

- standard provider: the address the egress proxy resolved the host to and dialed first, which its `decision` line
  carries as `destination.address` for allowed connections;
- Cilium provider: the destination address of the flow.

So a destination has **no `geo`** when: the host was refused before anything resolved it (a host outside the
policy, a refused DNS query); the address is not a public one (private ranges, the cluster's own, loopback,
link-local, documentation ranges: never looked up, whatever a database says about them); or the database has no
coordinates for it. The BFF does not resolve names on its own on purpose: a name is chosen by the agent, and
looking it up from the BFF would carry data out through DNS, which is the very channel the egress layer closes.
No address is ever sent to an outside service: the lookup is a read of a local file.

**Configuration** (flags of the BFF; values `bff.geo.*` of the chart):

| Flag | Meaning |
|------|---------|
| `--geo-database=<path>` (`ATALAYA_GEO_DATABASE`) | A database in **MaxMind DB format** (`.mmdb`) with *city* records: `location.latitude`, `location.longitude`, `country.iso_code`, `city.names.en`. Empty: no `geo`. A file that cannot be read is logged and the BFF runs without it |
| `--geo-origin=<lat>,<lon>[,<label>]` (`ATALAYA_GEO_ORIGIN`) | The `origin`. A cluster does not know where it is |

**The database is not shipped, and is never downloaded by the platform**: it is tens of megabytes, it goes stale,
and its licence binds whoever distributes it. Databases that work, with what their licence asks:

| Database | Licence | Notes |
|----------|---------|-------|
| DB-IP *IP to City Lite* (`dbip-city-lite-YYYY-MM.mmdb`) | CC BY 4.0: attribution ("IP Geolocation by DB-IP", with a link) wherever the data is shown | Free download, monthly, no account |
| MaxMind *GeoLite2 City* (`GeoLite2-City.mmdb`) | GeoLite2 End User License Agreement: attribution, and the file must be kept up to date and not redistributed outside its terms | Free; needs a MaxMind account and licence key |
| MaxMind *GeoIP2 City* | Commercial | Same layout, more precise |

A *country* database (`GeoLite2-Country`, `dbip-country-lite`) has no coordinates: with it no destination is
located. Whoever installs one is responsible for the attribution its licence asks for where the map is shown.

**Mounting it.** The file has to be in a volume of the BFF's pod, read-only. It is mapped, not loaded: it adds to
the pod's page cache, not to its heap. With the chart:

```bash
helm upgrade atalaya charts/agent-platform -n atalaya-system --reuse-values \
  --set bff.geo.database.volume.persistentVolumeClaim.claimName=geo-database \
  --set bff.geo.database.file=dbip-city-lite.mmdb \
  --set-string bff.geo.origin='40.42\,-3.70\,lab (Madrid)'
```

Any volume source works (`persistentVolumeClaim`, an `image` volume with the file in an OCI artifact, `hostPath`
in a lab). A ConfigMap does not: the file is far over its size limit. With Kustomize, patch the Deployment
`atalaya-bff`: the volume, its mount (for instance at `/var/lib/atalaya/geo`) and the two arguments.

The reader is the platform's own (`internal/geo`, about 250 lines): the format is public and frozen (MaxMind DB 2.0)
and a lookup is a short walk over a byte slice, which did not justify a new dependency in the binary every console
user reaches. It is tested against databases built by the tests themselves from the specification (every record
size, IPv4 and IPv6 trees, pointers, corrupt files); **its first run against a real database is part of the lab
verification** (`hack/verify-network-view.sh`).

A **base map** (coastlines) in the consoles is separate work: it is an asset of several hundred kilobytes, which
the Headlamp plugin cannot afford inside a ConfigMap (`deploy/lab/headlamp/README.md`). Until then the plot is a
longitude/latitude grid with the points and the arcs.

## Changing this contract

`web/packages/views/src/bff/types.ts` and this page change together, and `mock.ts` follows, so the views' tests keep
describing what the consoles expect. The client's tests (`bff/client.test.ts`) fix the paths and the error mapping.
