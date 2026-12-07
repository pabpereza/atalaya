# P1: tool-call decisions on arguments, with human approval, through agentgateway

Proof of concept for the decision service and human approvals. A minimal policy decision point (PDP) implements agentgateway's ExtMcp gRPC service, evaluates every `tools/call` with an embedded OPA policy that reads the tool **arguments**, and can **hold** a call until a person approves it.

```
client ──MCP──▶ agentgateway :3000 ──ExtMcp (gRPC h2c)──▶ pdp :9001  (OPA embedded, approvals on :9002)
                     │
                     └──MCP (streamable HTTP)──▶ mcpserver :3005  (get_status, purge_logs, restart_service)
```

## Components

| Path | What it is |
|------|-----------|
| `proto/ext_mcp.proto` | ExtMcp protocol, copied from agentgateway v1.7.0 (Apache 2.0) |
| `extmcp/` | Go code generated from it (`protoc-gen-go` v1.36.10, `protoc-gen-go-grpc` v1.5.1) |
| `cmd/mcpserver` | Upstream MCP server; its tools only echo their arguments |
| `cmd/pdp` | Policy decision point |
| `policy/policy.rego` | Policy: `get_status` allowed; `purge_logs` allowed only if `days >= 7`; `restart_service` needs approval; anything else denied |
| `cmd/client` | Stands in for the agent: calls one tool through the gateway and prints the result and the elapsed time |
| `agentgateway.yaml` | Gateway config with default timeouts |
| `agentgateway-long.yaml` | Same, with `policies.http.requestTimeout: 10m` on the remote processor |

## Run it

```bash
go build -o bin/ ./cmd/...
bin/mcpserver &
bin/pdp -auto-approve-after 300s &        # or without the flag, and approve with curl
agentgateway -f agentgateway-long.yaml &  # agentgateway v1.7.0
bin/client -tool purge_logs -args '{"service":"nginx","days":1}'
bin/client -tool restart_service -args '{"service":"nginx"}'
curl -XPOST localhost:9002/approve/<id>   # or /reject/<id>
```

## Results (10/11/2026, agentgateway 1.7.0 on macOS arm64)

| Test | Result |
|------|--------|
| T1 Allowed call | Passes; the PDP receives method, target, tool, **arguments** and request headers, including `Authorization` |
| T2 Denied by argument (`purge_logs`, `days: 1`) | `isError: true`, "denied by rule purge-too-recent"; the upstream never sees the call |
| T2b Allowed by argument (`days: 30`) | Passes and reaches the upstream |
| T3 Hold with **default** timeouts | **Cut after 10 s**: the gateway cancels the ExtMcp call and the client gets "guardrail check failed" (fail closed) |
| T4 Hold of 5 min with `requestTimeout: 10m` | **Passes**: the call waits 5 min 0.004 s, is approved and reaches the upstream; neither the gateway nor the Go MCP client cuts it |
| T5 Manual rejection | `isError: true`, "rejected by a person"; the upstream never sees the call |
| T6 Manual approval | Passes after the approval and reaches the upstream |
| Policy evaluation time | 0.1 to 0.9 ms per call (embedded OPA) |

## Findings

- **Arguments are available** to an ExtMcp processor as raw JSON (`mcp_request`), so per-argument policies are possible without patching agentgateway.
- **The ExtMcp callout has a 10 s default deadline**, although the docs say there is none. It is configurable per processor with `policies.http.requestTimeout`.
- **Denials are clean for the agent:** a `tools/call` denial comes back as a tool result with `isError: true` and the reason, not as a protocol error, so the agent can read why.
- **The `Authorization` header reaches the PDP**, which is what P2 needs to identify the session from the pod's token.
- Not tested here: how long real agent clients (for example Claude Code or Codex) wait for a tool result before giving up. That decides whether approvals can stay blocking or need a non-blocking fallback.
