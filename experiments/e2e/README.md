# End-to-end session test

`make e2e-session` (`session.sh`) drives whole sessions in the lab, through the BFF as the consoles would, and
checks what the platform says happened. It needs the platform, PostgreSQL, the observability stack and the console
test users (`deploy/lab/README.md`).

What it does: creates an agent that runs the reference agent (scripted), a test MCP server behind a connector with
a grant that needs approval for one tool, and four sessions. As `console-approver` it sends a script to the first;
the agent calls tools (one allowed, one denied, one held for approval), connects out (one host allowed, one not),
tries its own token on another session's route, and asks a question; the test approves the held call, answers, and
the session ends. `sessioncheck/` then verifies:

| | |
|---|---|
| (a) | The events received by Server-Sent Events, in order, by both paths (web console, and API server as a watch); resuming with `after`; the stream through the API server outliving its 60 s request timeout |
| (b) | The audit records: the user's messages, tool calls, credential use, approval request and approval (with who approved), connections; all with the trace of the message |
| (c) | One trace in Tempo joining the message (BFF), the A2A task (agent), the decision on the tool call (decision service, with decision and rule) and the connection (egress proxy, with verdict and rule) |
| (d) | `console-viewer` cannot send, cancel or approve; a user without permission in the namespace reads nothing of it; no token and forged identity headers are `401`; a user cannot forge the task state |
| (e) | Latency from an event to the console, p50 and p95, by both paths (objective O5: p95 < 1 s) |
| | Cancelling through the BFF and with `spec.cancelRequested`; the agent in LLM mode (a tool loop with the test model) |

`KEEP=1` leaves the resources in place; `ISOLATION=container` runs without gVisor; arguments go to `sessioncheck`
(`-hold 10s` shortens the wait that proves the stream outlives the API server's timeout).
