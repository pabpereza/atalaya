# Screenshots

Taken by the browser checks (`web/e2e`). The `console-*` and `headlamp-*` files are of the lab cluster, at
1440×900: the data is what the platform recorded there (the reference agent, the attack batteries and the
end-to-end test), none of it simulated, and the user is one of the lab's test accounts. The `simulated-*` files
(last section) are of the web console on its simulated clients, with no cluster behind, and say so on screen.
Both consoles render the same views; each one in its own colors.

## Web console (`console-*`)

`node web/e2e/screenshots.mjs`. The console as it opens, in its dark theme ("Atalaya at night"), and one view in
the light theme.

| File | Shows |
|------|-------|
| `console-signin.png` | The sign-in screen, before any token is typed |
| `console-overview.png` | Overview: figures of the cluster, the four layers from the sandbox to the outside with what each one allowed, denied and held, the decisions of the last 24 hours, what waits for approval |
| `console-sessions.png`, `console-sessions-light.png` | Sessions, live, with the filter by phase; the same list in the light theme |
| `console-session-awaiting-approval.png` | A session of the reference agent with a call held for a person: the notice above the conversation, the tool call as a card, the approval request with its actions, the timeline |
| `console-session-dark.png` | The same session after the approval and the answer, at its end |
| `console-approvals.png` | Approvals: the call that waits, and the decided ones |
| `console-agents.png`, `console-connectors.png` | Agents; connectors and grants |
| `console-network.png` | Network: the map as a graph of the agents and the destinations they tried (the attack batteries: blocked links dashed, blocked destinations as diamonds), above the Sankey |
| `console-audit.png` | Audit: the filters and the trail, each record with its event, decision, rule and session |
| `console-security.png`, `console-usage.png` | The other views over the BFF's data and the Kubernetes objects |

## Headlamp plugin (`headlamp-*`)

`SCREENSHOTS=docs/screenshots node flows.mjs` and `node a11y.mjs`, with `CONSOLES=headlamp`. The views take
Headlamp's theme.

| File | Shows |
|------|-------|
| `headlamp-overview.png` | Overview |
| `headlamp-sessions.png` | Sessions, live, with a cancelled session kept in the list |
| `headlamp-session-awaiting-approval.png` | A session of the reference agent: conversation and tool calls as they arrive, the approval request inside the conversation, the timeline |
| `headlamp-session-read-only.png` | The same session for the read-only user: no sending, cancelling, deleting or approving, with the reason |
| `headlamp-session-completed.png`, `headlamp-session-dark.png` | The session after the approval and the answer; the dark theme |
| `headlamp-approvals.png`, `headlamp-agent.png` | Decided approvals; an agent with its effective permissions |
| `headlamp-network.png`, `headlamp-network-dark.png` | Network, with the map as a graph; the dark theme |
| `headlamp-audit.png` | Audit: filters and trail |
| `headlamp-security.png`, `headlamp-usage.png`, `headlamp-connectors.png` | The other views over the BFF's data and the Kubernetes objects |
| `headlamp-network-allow-review.png` | A blocked destination turned into a draft egress policy, shown as YAML before anything is applied |

## Web console on simulated data (`simulated-*`)

`SCREENSHOTS=docs/screenshots WIDTHS=375,768,1440 node web/e2e/responsive.mjs`, against a local build and no
cluster ("Explore with simulated data"): every view carries the "Simulated data" label. They show what the lab
screenshots above do not: the console on a phone and a tablet, the detail of an audit record, and the network
map on a small, tidy set of flows. The name carries the width of the screen.

| File | Shows |
|------|-------|
| `simulated-1440-network.png`, `simulated-768-network.png`, `simulated-375-network.png` | The network map: agents and the destinations they connect to, blocked links dashed; on a phone the names go above the nodes |
| `simulated-1440-audit.png`, `simulated-768-audit.png`, `simulated-375-audit.png` | The audit trail with its filters; under 720 px each record is a card |
| `simulated-1440-audit-record.png`, `simulated-375-audit-record.png` | A record of the trail: the rule that decided, the trace identifier, the link to its session |
| `simulated-375-overview.png`, `simulated-375-session.png` | The overview and a session with a call held for approval, on a phone |
| `simulated-375-navigation.png` | The navigation of a phone, open from its "Menu" button |
