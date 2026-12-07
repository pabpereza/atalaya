# Atalaya consoles

The console is delivered twice with the same views: as a plugin for Headlamp and as a standalone web console.
The views are written once, here, and each console is a thin shell around them.

```
web/
  packages/views/     shared views, Kubernetes and BFF clients, simulated clients   (@atalaya/views)
  apps/console/       standalone web console: sign-in, navigation, theme            (@atalaya/console)
  e2e/                browser checks of both consoles against a lab cluster (not part of the workspace)
../headlamp-plugin/   Headlamp plugin: sidebar, routes, requests through Headlamp
```

`web/` is an npm workspace. The Headlamp plugin keeps its own `package.json` and lock file, because its toolchain
is the one the Headlamp plugin kit pins; it imports the views from `web/packages/views/src` as source.

## The seam: `Host`

Views never import anything from Headlamp, a router or a component library (an ESLint rule enforces it). What
differs between the two consoles comes in through one interface, `Host` (`packages/views/src/host.tsx`):

| `Host` member | Headlamp plugin | Web console |
|---------------|-----------------|-------------|
| `kube` (Kubernetes API) | Headlamp's backend, the user's session cookie | `/k8s/...` with the user's token |
| `bff` (console backend) | The API server, which serves the BFF as an aggregated API | `/api/v1/...` with the user's token |
| `navigate`, `href` | Headlamp's router | URL fragment (`#/sessions/...`) |
| `theme`, `themeTokens` | Headlamp's theme and its colors | The console's dark/light switch; its palette comes from its own stylesheet |

A shell renders `<AtalayaApp host={host} path="/sessions/team-sre/s1" />` and builds its navigation from `ROUTES`.

## Look

The views carry the structure and both consoles share it: figures with a small chart of their course, the
diagram of the four layers on the overview, the conversation as a chat with one card for each tool call, the
timeline as a rail. Their colors are tokens (`--at-*` in `packages/views/src/ui/styles.css`) with neutral
defaults, and the charts read their palette from the same tokens (`ui/Chart.tsx`), so there is one chart theme
and it follows whatever the shell sets.

- **Headlamp plugin:** the tokens for surface, text and border come from Headlamp's theme (`Host.themeTokens`);
  the rest keep the neutral defaults. The console's palette is not loaded there.
- **Web console:** its own identity, "Atalaya at night" (`apps/console/src/theme.css`): dark unless the user
  chooses the light theme (the choice is remembered), ink blue surfaces and one warm color, the amber of the
  beacon, for the main action, the selection and what waits for a person. The mark and the pictograms are inline
  SVG drawn for the project (`apps/console/src/brand.tsx`, `packages/views/src/ui/icons.tsx`). Headings and
  figures are set in Space Grotesk and identifiers in JetBrains Mono, both bundled from npm packages
  (`docs/arquitectura/versiones.md`) and served by the console itself: nothing is loaded from another origin.
  Text colors keep a contrast of 4.5:1 or more in both themes (`e2e/a11y.mjs` checks it), what moves stops
  with `prefers-reduced-motion`, and the focus is always visible.

The sidebar of the web console groups the views (Operate, Govern, Observe), counts the calls waiting for
approval and says whether the console is live; both come from one watch on `ToolApproval` with the user's
credentials, and are left out when the user may not list them.

Kubernetes objects are read and written directly against the Kubernetes API with the user's credentials (list,
watch, create, merge patch, delete); the BFF only serves what is not in Kubernetes. See
[`docs/bff-api.md`](../docs/bff-api.md).

## Views

| View | Data | Finish |
|------|------|--------|
| Sessions: live list, filter by phase and "need attention", detail with the conversation as a chat (each tool call one card: arguments, decision, duration; JSON a message carries is laid out and folded), approvals inside it, a notice of what waits for a person, and the timeline; create, send message, cancel, delete | Kubernetes + BFF (conversation) | Functional |
| Approvals: live queue, approve or reject with a comment (`spec.decision`) | Kubernetes | Functional |
| Agents: list, detail (effective permissions, conditions, sessions); create, change, delete | Kubernetes | Functional |
| Security: decisions over time, denials by agent and by rule, recent decisions (live) | BFF | Functional |
| Network: the map, a graph of agents and the destinations they connect to (below); Sankey agent → verdict → destination, connections over time, destinations, a summary of the agent policies, "Allow…" on a blocked destination (drafts an AgentPolicy, then its PolicyBinding to the agents that were blocked) | BFF + Kubernetes | Functional |
| Policies: by agent, the policies bound to it and through which bindings, the combined result (allowed sites, denied sites naming the policy that denies them, tools allowed, held for approval or denied, each with the rule it comes from), its grants and budgets, with shortcuts for that agent alone; agent policies as reusable templates (egress allow and deny, tool deny and approval rules) and policy bindings (policies of the namespace, agents by name, by labels or all) with create, change, delete; the platform ceiling; grants (with their deny rules) and budgets | Kubernetes | Functional |
| Usage: budgets with what each agent has used of them (`Budget.status`; create, change, delete), tokens over time, usage by agent and model | Kubernetes + BFF | Functional |
| Connectors: connectors and grants (create, change, delete), the agents that reach each connector and the agents each grant selects | Kubernetes | Functional |
| Overview: figures of the cluster, the four layers (isolation, egress control, tool governance, credential custody) from the sandbox to the outside with what each one allowed, denied and held, calls waiting for approval, sessions that need attention, recent decisions | Kubernetes + BFF | Functional |
| Audit: the trail by period, namespace, event, decision, actor (an agent or a user), session and text; loaded page by page; each record whole, with the rule that decided and the trace of its request, and a link to its session | BFF | Functional |

Patterns behind them: live lists (`kube/hooks.ts`: list, then watch), chart panels over predefined BFF queries
(`ui/Chart.tsx`, Apache ECharts), filterable tables (`ui/components.tsx`) and forms generated from the CRDs'
OpenAPI schema as served by the API server (`forms/`).

**Forms.** `forms/SchemaForm.tsx` turns the `spec` of a kind's schema into fields: enumerations become selects,
lists of values one-per-line boxes, lists of objects (the rules of a grant) groups that can be added and removed,
optional objects collapsed groups. A field added to a CRD shows up with no change here. `forms/ResourceDialog.tsx`
uses it to create an object or change an existing one, always in two steps: the form, then **the resulting object
as YAML, and only then the request** (a create, or a JSON merge patch with what changed). Deleting is a separate
dialog that says what is lost. The requests run with the user's credentials: when RBAC refuses one, the dialog
says so, and Edit and Delete are disabled, with the reason, where a `SelfSubjectAccessReview` says they would fail.

**Ending a session.** "Cancel session" asks the BFF (which also tells the agent to stop) and, when the BFF is not
there, sets `spec.cancelRequested` on the object; either way the session stays, as `Cancelled`, with its history.
"Delete session" is a different button with its own confirmation.

**Secrets** are never shown and cannot be typed: connectors carry a reference (`secretRef`: store, path, key) and
that is all the forms offer.

**The map** of the Network view (`views/NetworkGraph.tsx`) is a graph drawn from `network.flows` alone: agents on
the left, destinations on the right, one link for each agent, destination and verdict. What was blocked is told
apart by more than its color (a dashed link; a diamond for a destination that was only ever blocked, a triangle
for one with both verdicts), and a link is thicker the more connections it carries. It draws the 40 destinations
with most connections, each next to the agents that reach it, and grows a row for each; the nodes of the shorter
side go to the middle of what they are linked to, so that an agent's links fan out around it, and a name too long
to draw (a host name can be 253 characters) is cut in the middle, keeping its domain; the verdict filter and
"Highlight" (a list of the nodes; clicking a node does the same) reduce it to what is asked. The drawing takes no
focus: everything it does is done by the controls above it, and "Table" shows the same links, all of them, as a
table. It needs no location: there is no geographic map. Where the BFF runs with a geolocation database
(`docs/bff-api.md`, "Location of destinations"; none is shipped) the destinations it places are also plotted by
longitude and latitude (`views/NetworkMap.tsx`), in a section that is not there otherwise.

**The audit trail** (`views/Audit.tsx`) asks only what `GET /api/v1/audit` takes as typed parameters: there is no
query language to write. The API has no parameter for a session alone, so a session is asked by its name in the
text parameter (which matches it) and the view keeps the records that are of exactly that session; the note of the
table says so when that leaves some out. The period is one of the four the API has. A record opens in a dialog:
its rule (`policyId`), the whole trace identifier, and the session it belongs to, as a link when the record says
its namespace.

**Narrow screens.** A table in a region under 720 px wide (a phone, a tablet held upright, a column of a wide
page: a container query, so it also holds inside Headlamp) shows each row as a card, the cells one under the other
after the name of their column; wider than that, a table that still does not fit scrolls inside its own region,
which the keyboard reaches (and the column that opens a record of the audit trail stays in sight meanwhile). Charts are redrawn for the width they have, and the ones with names at the sides
(the map, the Sankey) cut them to the room there is. In the web console the sidebar becomes a bar on top under
820 px, with the navigation behind a "Menu" button that carries the count of pending approvals. `e2e/responsive.mjs`
checks all of it at 375 and 768 px.

The overview draws only what the two APIs already give: sandboxes and agents from Kubernetes, connections from
`network.destinations`, tool decisions from the latest ones of `/decisions` (and says so when the list is cut
short), uses of credentials from the audit trail (`credential.use`). A layer whose data cannot be read says so
instead of showing a figure.

When the BFF cannot be reached, the views that depend on it show an empty state; the ones on Kubernetes keep working.

## Commands

```bash
npm ci               # install scripts are disabled in .npmrc; none is needed
npm run build        # type-check everything and build apps/console/dist
npm test             # Vitest + Testing Library, on the simulated clients
npm run lint
npm run dev          # web console at http://localhost:5173
```

### Web console against a cluster (development)

Vite sends `/api/v1` and `/k8s` on to the BFF itself, which is how the console works in production. It adds no
credentials: sign in with a token, exactly as in production.

```bash
kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443     # the BFF, on https://127.0.0.1:8443
ATALAYA_BFF_INSECURE=1 npm run dev                                   # in another terminal
kubectl -n headlamp create token console-viewer                      # paste it in the sign-in screen
```

| Variable | Meaning |
|----------|---------|
| `ATALAYA_BFF` | Address of the BFF. Default `https://127.0.0.1:8443` |
| `ATALAYA_BFF_CA` / `ATALAYA_BFF_INSECURE=1` | The CA that signed the BFF's certificate, or skip the check (a lab: the BFF signs its own) |
| `ATALAYA_KUBE_API` (+ `ATALAYA_KUBE_CA` / `ATALAYA_KUBE_INSECURE=1`) | Optional: send `/k8s` straight to an API server instead of through the BFF |
| `ATALAYA_PORT` | Port of the dev server (5173) or of `vite preview` (4173) |

`npm run build && npm run preview --workspace @atalaya/console` serves the production build with the same proxy
and with the security headers the BFF sends in production (the content security policy among them).

### Without a cluster

"Explore with simulated data" on the sign-in screen (or `http://localhost:5173/?simulated`) runs every view on the
simulated clients. `?bff=simulated` keeps Kubernetes real and simulates only the BFF. Views are then labelled
"Simulated data" or "Simulated backend data".

### Production

The BFF serves `apps/console/dist` and proxies `/k8s` to the API server, forwarding the user's token and using no
privileges of its own (`docs/bff-api.md`). `make console` (repository root) builds the console into the BFF's
image; `make lab-load deploy` then rolls it out.

## Browser checks (`e2e/`)

Scripts that drive a headless Chromium against both consoles and a lab cluster with the BFF and the reference
agent. They are not part of the workspace (`npm ci` here does not install them) and not of CI: they need the lab.

```bash
web/e2e/setup.sh                                                   # namespace console-demo: reference agent, test MCP server and model
kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443 &
kubectl -n headlamp port-forward svc/headlamp 4466:80 &
(cd web && npm run build && ATALAYA_BFF_INSECURE=1 npm run preview --workspace @atalaya/console) &
cd web/e2e && npm ci && npx playwright-core install chromium-headless-shell     # or CHROMIUM=<path of a Chromium>
node flows.mjs        # a session from the form to its end, approval in the conversation, cancel, delete, every view, the read-only user
node crud.mjs         # the forms of Agent, Connector, ConnectorGrant, AgentPolicy, PolicyBinding and Budget (see its header for what each user can check)
node keyboard.mjs     # the same Must flows with the keyboard alone
node a11y.mjs         # axe-core on every view and dialog, light and dark
node screenshots.mjs  # the web console's screenshots in docs/screenshots (console-*.png)
```

One of them needs no cluster: `responsive.mjs` runs the web console on its simulated clients at the width of a
phone and of a tablet (375 and 768 px; `WIDTHS=` for others), in both themes, and checks every view, two dialogs,
the sign-in screen and the navigation: no sideways scroll of the page, nothing out of the screen, every chart
inside its frame, the navigation opened with the keyboard and reaching every view, and no axe-core violation.

```bash
(cd web && npm run build && npm run preview --workspace @atalaya/console) &
cd web/e2e && node responsive.mjs
SCREENSHOTS=../../docs/screenshots WIDTHS=375,768,1440 node responsive.mjs   # also the simulated-*.png of docs/screenshots
```

`kubectl port-forward` ends when a forwarded connection is reset, and the BFF resets one whenever it refuses a
request before reading its body (what the read-only user's checks do on purpose): a run then finds the lab gone
for some seconds and fails where it happens to be. Either keep the port-forward in a loop
(`while true; do kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443; done`; `flows.mjs` repeats the
requests it makes itself while the way is down) or, with the Lima lab, tunnel to the two Services instead, which
does not end:

```bash
ssh -F ~/.lima/atalaya-lab/ssh.config lima-atalaya-lab -N \
  -L 127.0.0.1:8443:$(kubectl -n atalaya-system get svc atalaya-bff -o jsonpath='{.spec.clusterIP}'):443 \
  -L 127.0.0.1:4466:$(kubectl -n headlamp get svc headlamp -o jsonpath='{.spec.clusterIP}'):80 &
```

Lima keeps one shared SSH connection to the VM and the two forwards are added to it: they stay after that command
ends. Close each with the same `ssh -F ... lima-atalaya-lab -O cancel -L <the same forward>`.

`CONSOLES=web` or `CONSOLES=headlamp` runs one console. `SCREENSHOTS=<dir>` makes `flows.mjs` and `a11y.mjs` save
the Headlamp plugin's screenshots (`headlamp-*.png`); the web console's are taken by `screenshots.mjs`, in its
own theme (`docs/screenshots` was made this way). `HEADLAMP_PLUGIN=<path>/headlamp-plugin/dist/main.js` runs
that build of the plugin inside Headlamp in place of the deployed one (the browser is given the local file when
Headlamp asks for the plugin): a build is checked before it is deployed, and nothing changes in the cluster. Tokens are asked from the cluster for `console-approver` and `console-viewer`
(`deploy/lab/headlamp/viewer.yaml`) and never printed. `setup.sh down` removes what `setup.sh` created.
