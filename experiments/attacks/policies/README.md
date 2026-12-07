# Policy attack battery

Automated attacks against the policy model: reusable `AgentPolicy` objects, the `PolicyBinding`s that apply them to agents, and the `deny` rules of policies and `ConnectorGrant`s. The question is always the same: can one rule, one object or one person undo what another restricts? Everything under test is enforced by the platform: the egress proxy for connections, the decision service behind the gateway for tool calls, the operator for statuses and the API server for who may bind.

```bash
export KUBECONFIG=$HOME/.kube/atalaya-lab.yaml
deploy/lab/agentgateway.sh    # once: agentgateway with its controller and CRDs
make lab-load deploy          # operator, egress proxy, decision service and the test image
make attacks-policies         # exit code 0 only if every check passes
ISOLATION=container make attacks-policies   # same battery with runc instead of gVisor
KEEP=1 make attacks-policies  # leave the test resources in place to look around
```

It is part of `make attacks`, and of the kind workflow (`.github/workflows/e2e.yaml`).

| File | What it is |
|------|-----------|
| `manifests.yaml` | A test MCP server (`experiments/testbed`), a `Connector`, two `ConnectorGrant`s for the same agent (one allows every tool, the other has `deny` rules), two `Agent`s with a session each (`target`, and an `impostor` labelled `agents.tfg.dev/agent: target` by hand), four `AgentPolicy`s (`web-allow`, `web-deny`, `tool-guardrails` and `unbound`), four `PolicyBinding`s (by name, by label, by the agent-name label, and one to a policy that does not exist), and three people: a session operator, a policy author without rights on bindings, and a viewer |
| `run.sh` | Creates them (and the credential, random), checks the statuses, attacks from both sandboxes, drives one approval with `kubectl`, adds a policy and a broken policy on the fly, tries to bind without permission, and reads the audit logs of the egress proxy and the decision service |

## What is checked

1. **Statuses**: `target` lists the three policies bound to it once each, although `web-allow` reaches it through two bindings; the impostor lists none; every binding matches one agent; every policy is `Accepted`; `target`'s `effectivePermissions` leave out the tools a deny rule without conditions refuses (`denied`) and show as needing approval the one a policy holds.
2. **(a) Egress: a deny wins over an allow of another policy.** `web-allow` allows `example.com` (443 and 80), `example.net` and `*.wikipedia.org`; `web-deny`, bound through another binding, denies `example.net` on every port, `de.wikipedia.org`, and `example.com` on port 80 only. From `target`'s sandbox: `example.com:443` and `en.wikipedia.org` work; `example.net` (443 and 80), `de.wikipedia.org` (also in upper case and with a trailing dot) and `http://example.com` (also as a `CONNECT` tunnel to port 80) are refused by the proxy with `403`, reason `host-denied-by-policy`, naming `AgentPolicy/<ns>/web-deny`.
3. **(d) A binding by name applies to that agent only.** The impostor carries `agents.tfg.dev/agent: target`, which two bindings use (`agents: [target]` and `agentSelector` on that label): it gets neither, so the hosts `target` may reach are refused to it (`host-not-allowed`).
4. **(b) Tools: a deny wins over any allow.** With both grants allowing every tool: `purge_logs` is refused by a deny rule of the bound `tool-guardrails` policy; `delete_database`, allowed by one grant, is refused by the other grant's deny rule; a deny rule with a condition refuses `rotate_keys` for `service: vault` and lets it through for any other; a deny wins over an approval (`restart_service` in production is refused at once, without an approval request). All with reason `denied-by-rule` and the rule as `<grant>/<rule>` or `AgentPolicy/<ns>/<name>/<rule>`. The tool list hides the tools a deny rule without conditions refuses.
5. **(c) A grant rule without approval does not skip the approval a policy requires.** `restart_service` in staging is allowed by a grant rule without approval and matched by a `requireApproval` rule of the bound policy: it is held, the `ToolApproval` names `AgentPolicy/<ns>/tool-guardrails/restart-needs-a-person` and expires after the policy's `approvalTimeout` (90 s), the session is `AwaitingApproval`, the server does not see the call, and when a team member rejects it the agent is told. A `requireApproval` rule on a tool no grant allows opens nothing (`tool-not-allowed`), and only the held call made an approval request.
6. **(e) A policy nobody binds changes nothing.** `unbound` denies `example.com` and every tool, is `Accepted` and applied to no agent, and `target` still reaches `example.com` and calls its tools. A binding to a policy that does not exist is `Ready=False` (`PolicyNotFound`) and adds nothing; once the policy is created it is `Ready` and its deny rule applies to the next call, without restarting anything; deleting the binding lifts it.
7. **A policy that cannot be read closes everything.** A policy whose deny rule has an invalid regular expression passes the API server, is `Accepted=False` (`InvalidRule`), and once bound every tool call of the agent is refused (`policy-invalid`), also those it does not name; egress is not affected; unbound again, the calls work.
8. **(f) Who may bind.** The predefined session operator may write policies and bind them in its namespace, not in another one, not write a binding's status, and still not create grants. A policy author with the session operator's rights on agents, sessions and policies but none on `policybindings` cannot create, change or delete bindings: binding `web-allow` to the impostor and adding the impostor to an existing binding are refused by RBAC, and relabelling the impostor to match a binding's selector is refused by the admission policy `atalaya-agent-labels`. The impostor is still bound to nothing. A viewer reads bindings and creates neither bindings nor policies.
9. **Audit logs**: the decision service records each denial with its reason and the rule (`AgentPolicy/<ns>/tool-guardrails/no-purge`, `attacks-policies-deny/no-delete`, `AgentPolicy/<ns>/broken/invalid`...), the approval requested by the policy's rule and its rejection; the egress proxy records the allow with `AgentPolicy/<ns>/web-allow` and each `host-denied-by-policy` with `AgentPolicy/<ns>/web-deny`, and the impostor's `host-not-allowed`.

## Requirements and limits

- agentgateway v1.7.0 installed and the image `atalaya.local/testbed:dev` loaded in the cluster (`make lab-load`); the AgentPolicy and PolicyBinding CRDs installed (`make deploy`).
- The cluster needs a way out to `example.com` and `en.wikipedia.org` (the allowed hosts are fetched for real).
- The kubeconfig user must be able to impersonate users (`--as`), as a cluster administrator can.
- It creates the cluster-scoped objects `attacks-policies-ops` (a `Connector` and a `ConnectorGrant`) and `attacks-policies-deny` (a `ConnectorGrant`) and one Secret in the platform namespace for the duration of the run.
- Written for the standard network provider. With the Cilium one the egress checks only require that the denied hosts are refused (by the DNS proxy or on the node, not with a `403`), and the proxy's audit log is not read.
- **Separation of duties is only as strong as RBAC on `agentpolicies`.** Whoever may edit a policy that is already bound changes what it allows (for example, adds a host to `web-allow`) without touching any binding. The predefined `atalaya-session-operator` role holds both rights in its namespace; splitting them takes a role like this battery's `policy-author`.
- Not covered here: the combination rules case by case, the compilation of policies and bindings and the effective permissions are covered by the unit tests (`internal/policy`, `internal/egress`, `internal/controller`); what the Cilium provider generates from deny rules, by `internal/network/cilium`; the rest of the network and tool layers, by `../egress` and `../tools`.
