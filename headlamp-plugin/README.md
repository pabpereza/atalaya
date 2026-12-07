# Atalaya plugin for Headlamp

The Atalaya console inside [Headlamp](https://headlamp.dev): sessions, approvals, agents, security, network,
usage, connectors and audit. Headlamp provides sign-in and the generic Kubernetes views; this plugin adds the
Atalaya views under an "Atalaya" entry in the sidebar.

The views themselves are not here. They live in [`../web/packages/views`](../web/packages/views) and are shared
with the standalone web console (`../web/apps/console`); this plugin is a thin shell that mounts them
(`src/index.tsx`) and tells them how to reach the cluster through Headlamp (`src/host.ts`).

## Build

The shared views resolve their own dependencies (ECharts) from the `web/` workspace, so install that first:

```bash
(cd ../web && npm ci)
npm ci
npm run build        # dist/main.js
npm test && npm run lint && npm run tsc
```

Built with `@kinvolk/headlamp-plugin` 0.14.0 for Headlamp 0.46.0 (see `docs/arquitectura/versiones.md`).
Install scripts are disabled in `.npmrc`; the build does not need them.

## Install in a cluster

See [`deploy/lab/headlamp`](../deploy/lab/headlamp): the plugin is mounted into Headlamp from a ConfigMap.

## What it needs from the cluster

- The user's own RBAC decides what each view shows and which actions work. `deploy/lab/headlamp/viewer.yaml`
  has a read-only user and an approver as examples.
- Data that is not in Kubernetes (conversation, metrics, network activity, audit) comes from the BFF, which the
  API server serves as the aggregated API `console.atalaya.dev/v1alpha1`: the plugin asks Headlamp's
  backend for `/clusters/<cluster>/apis/console.atalaya.dev/v1alpha1/...`, and the two event streams as watches
  (`src/host.ts`). The user needs RBAC on that group (`docs/bff-api.md`); the predefined roles and the lab's test
  users have it. Views show an empty state for what cannot be reached.

Nothing is simulated in the plugin. To see the views without a cluster, use the web console's simulated mode
(`../web/README.md`).

## Size

`dist/main.js` is about 790 kB (260 kB gzipped), most of it Apache ECharts, already reduced to the chart types
the views use. Headlamp loads a plugin as one file, so the charts cannot be split into a chunk loaded on demand.
The lab mounts the file from a ConfigMap, which holds 1 MiB: see `deploy/lab/headlamp/README.md` for what to do
when it no longer fits.
