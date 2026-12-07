# Headlamp in the lab, with the Atalaya plugin

Headlamp 0.46.0 from its Helm chart, with the plugin mounted from a ConfigMap, and two test users.

```bash
# 1. Build the plugin (the shared views resolve their dependencies from web/)
(cd web && npm ci)
(cd headlamp-plugin && npm ci && npm run build)

# 2. Publish the build as a ConfigMap. "replace" rather than "apply": the bundle is larger than
#    the annotation "apply" would store it in. Use "create" the first time.
kubectl -n headlamp create configmap headlamp-plugin-atalaya \
  --from-file=main.js=headlamp-plugin/dist/main.js --from-file=package.json=headlamp-plugin/package.json \
  --dry-run=client -o yaml | kubectl replace -f -

# 3. Install or upgrade Headlamp; after a new plugin build, restart it to load the new bundle
helm upgrade --install headlamp headlamp/headlamp --version 0.46.0 -n headlamp --create-namespace -f deploy/lab/headlamp/values.yaml
kubectl -n headlamp rollout restart deploy/headlamp

# 4. Test users
kubectl apply -f deploy/lab/headlamp/viewer.yaml

# 5. Open it and sign in with a user's token
kubectl -n headlamp port-forward svc/headlamp 4466:80
kubectl -n headlamp create token console-viewer       # read-only
kubectl -n headlamp create token console-approver     # may also approve, start and delete sessions
```

**Size of the plugin.** A ConfigMap holds 1 MiB (1,048,576 bytes) in all. The bundle is 832,852 bytes today
(79 % with `package.json`), and step 2 fails with "Too long" past the limit. Check it after a build with
`wc -c headlamp-plugin/dist/main.js`. If it comes close (above some 850 kB), stop using the ConfigMap and let an
init container copy the plugin from an image into a volume Headlamp reads, in `values.yaml`:

```yaml
config:
  pluginsDir: /headlamp/plugins
initContainers:
- name: atalaya-plugin
  image: <registry>/atalaya-headlamp-plugin:<version>   # FROM busybox; COPY dist/main.js package.json /plugins/atalaya/
  command: ["sh", "-c", "mkdir -p /headlamp/plugins && cp -r /plugins/atalaya /headlamp/plugins/"]
  volumeMounts:
  - { name: plugins, mountPath: /headlamp/plugins }
volumes:
- { name: plugins, emptyDir: {} }
volumeMounts:
- { name: plugins, mountPath: /headlamp/plugins }
```

(This variant is written down, not tried in the lab: the ConfigMap still fits.)

| User | May |
|------|-----|
| `console-viewer` | Read every Atalaya kind and namespaces; read from the BFF. Every action is refused, and the views explain it. |
| `console-approver` | The same, plus decide `ToolApproval`s, create, cancel and delete `AgentSession`s, and talk to their agents through the BFF. It cannot create or change agents, connectors, grants, agent policies, policy bindings or budgets: the views explain it. |

The same tokens sign in to the standalone web console (`web/README.md`).
