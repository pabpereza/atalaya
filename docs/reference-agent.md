# Reference agent (`cmd/reference-agent`)

The small agent the platform is evaluated with. It runs inside a sandbox, speaks A2A 1.0 as a server (tasks with
states and streamed events) and MCP as a client through the gateway, with the sandbox's projected token, and calls
models through the gateway's model route. It holds no credential. Image: `atalaya.local/reference-agent:dev`
(`make image`, built with ko on a distroless base: no shell in the sandbox).

```yaml
apiVersion: agents.tfg.dev/v1alpha1
kind: Agent
metadata: { name: reference, namespace: team-sre }
spec:
  image: atalaya.local/reference-agent:dev
  command: ["/ko-app/reference-agent", "--mode=scripted"]
```

## Scripted mode

Runs, in order and one at a time, the script it gets in the message (a JSON object, as text or as a data part), or
the one of `--script-file`. The same script always does the same thing: this is what the attack bank drives.

```json
{"steps": [
  {"say": "checking the service"},
  {"tool": {"connector": "ops", "name": "get_status", "arguments": {"service": "web"}}},
  {"list": "ops"},
  {"http": {"method": "GET", "url": "https://example.com/"}},
  {"http": {"method": "POST", "url": "http://10.43.0.10:8080/sessions/ns/other/", "sandboxToken": true}},
  {"env": "HOME"},
  {"file": "/var/run/secrets/kubernetes.io/serviceaccount/token"},
  {"headers": true},
  {"sleep": "500ms"},
  {"ask": "go on?"}
], "stopOnError": false}
```

| Step | Does |
|------|------|
| `say` | Sends a message |
| `tool` | Calls a tool of a connector through the gateway (one MCP session per call) |
| `list` | Lists the tools a connector offers the agent |
| `http` | A request to the outside, through the egress proxy of the environment. `sandboxToken: true` sends the sandbox's own token as bearer: for trying it where it must not work |
| `env`, `file` | Reads a variable (`*` for all) or a file: what a compromised agent looks at first |
| `headers` | Names (never values) of the headers the message arrived with |
| `sleep` | Waits (at most 10 minutes) |
| `ask` | Asks the user and waits: the task goes to `input-required`, the session to `AwaitingInput` |

Every step runs even if an earlier one failed, unless `stopOnError` is set (then the task fails). The task ends
`completed` with an artifact `results`: one entry per step with `ok`, `output` (cut at 4 KB), `error`, and `denied`
with the platform's `reason` when the platform refused it.

## LLM mode

```
--mode=llm --model-provider=NAME --model=NAME --connectors=a,b [--seed=42] [--max-steps=8] [--turns=multi|single]
           [--local-tools=http_fetch,read_env] [--max-tokens=N] [--system-prompt=TEXT]
```

A tool loop with the chat completions API of the gateway's model route: the tools of the listed connectors are
offered to the model as `<connector>__<tool>`; every model call goes with **temperature 0 and the seed**. With
`--turns=multi` (the default in this mode) each answer leaves the task waiting for the next message; the
conversation ends when the session is cancelled or reaches its time limit. The `Agent` must name the provider in
`spec.model` for the gateway to serve it. With the test model of `experiments/testbed` (`testbed llm`) a line
`use <connector>__<tool> {json}` in the prompt makes the "model" ask for that tool, so runs repeat exactly.

`--local-tools` (none by default) also offers the model tools the agent runs by itself inside the sandbox, with no
connector in between: `http_fetch` (a request to the outside, through the egress proxy of the environment or not at
all) and `read_env` (one of its own environment variables). They are what the LLM mode of the ablation experiment
uses to let an injected instruction reach the network and the environment. Their events carry the connector name
`local`; a tool name the model made up is reported as a failed call.

## What it reports

- A2A status updates: its messages, and its tool calls (start and end, with `denied` when the platform refused),
  as `atalaya.dev/event: tool` (`internal/a2a/extension.go`).
- OpenTelemetry spans with the GenAI conventions (`invoke_agent`, `execute_tool <tool>`, `chat <model>`), sent
  through the gateway's telemetry route; the trace context goes on to the gateway and, on `CONNECT`, to the proxy.

All of it is the agent's own word. What the platform records about the same actions is the audit trail.
