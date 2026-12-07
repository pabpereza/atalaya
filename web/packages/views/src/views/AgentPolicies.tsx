/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Agent policies, in the Policies view: reusable templates of what
// agents may and may not do. Where they may connect (egress allow rules) and
// where never (deny rules, which win over any allow), and which tool calls are
// denied or held for a person. A policy names no agent: PolicyBindings apply it
// (Bindings.tsx). Over every policy sits the platform's ceiling, the
// ClusterEgressPolicies. Access to a connector is never given here, only by a
// ConnectorGrant (Grants.tsx).

import React from 'react';
import { CustomFields, ResourceActions, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride, FormValue } from '../forms/SchemaForm';
import {
  agentsBoundTo,
  bindingsOf,
  ceilingHosts,
  ceilingPorts,
  deniedSites,
  effectiveSites,
  hostCovers,
  hostProblem,
  policiesOf,
} from '../kube/egress';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { matchTools } from '../kube/permissions';
import { Agent, AgentPolicy, ClusterEgressPolicy, Connector, KubeObject, PolicyBinding, RESOURCES, ToolMatch } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Badge,
  Button,
  Chips,
  ConditionBadge,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  Loading,
  Notice,
  Section,
} from '../ui/components';
import { count } from '../ui/format';
import { PolicyBindingDialog } from './Bindings';

const agentKey = (agent: Agent) => `${agent.metadata.namespace}/${agent.metadata.name}`;
const agentPath = (agent: Agent) => `/agents/${agent.metadata.namespace}/${agent.metadata.name}`;
export const agentPoliciesPath = (agent: Agent) => `/policies/${agent.metadata.namespace}/${agent.metadata.name}`;

// --- The editor of the sites ---------------------------------------------------------

type Rule = { hosts?: string[]; ports?: unknown[] };
type Kind = 'allow' | 'deny';

let nextKey = 0;

const WORDS: Record<Kind, { host: string; ports: string; rule: string; group: string }> = {
  allow: { host: 'Host', ports: 'Ports', rule: 'Rule', group: 'Allowed sites' },
  deny: { host: 'Denied host', ports: 'Denied ports', rule: 'Deny rule', group: 'Denied sites' },
};

/** One rule: hosts that share the same ports. */
function RuleFields(props: {
  id: string;
  kind: Kind;
  index: number;
  total: number;
  rule: Rule;
  errors: Record<string, string>;
  deniedHosts: string[];
  openPorts: number[] | undefined;
  onChange(rule: Rule): void;
  onRemove(): void;
}) {
  const { id, kind, index, rule, errors } = props;
  const words = WORDS[kind];
  const hosts = rule.hosts && rule.hosts.length > 0 ? rule.hosts : [''];
  const [portsText, setPortsText] = React.useState(() => (rule.ports ?? []).join(', '));
  const inputs = React.useRef<(HTMLInputElement | null)[]>([]);
  const added = React.useRef(false);
  React.useEffect(() => {
    // A new row takes the focus, so that typing goes on where the button was pressed.
    if (added.current) inputs.current[hosts.length - 1]?.focus();
    added.current = false;
  }, [hosts.length]);
  const of = props.total > 1 ? ` of ${words.rule.toLowerCase()} ${index + 1}` : '';
  const ports = (rule.ports ?? []).filter((port): port is number => typeof port === 'number');
  const closed = kind === 'allow' && props.openPorts ? ports.filter(port => !props.openPorts!.includes(port)) : [];
  const path = `egress.${kind}.${index}`;
  const portsError = errors[`${path}.ports`];

  return (
    <fieldset className="at-fieldset at-rule">
      <legend>{props.total > 1 ? `${words.rule} ${index + 1}` : words.group}</legend>
      <div className="at-list-item-head">
        <span className="at-help">The hosts of a rule share its ports.</span>
        <Button onClick={props.onRemove}>
          Remove<span className="at-sr-only"> {words.rule.toLowerCase()} {index + 1}</span>
        </Button>
      </div>
      {hosts.map((host, row) => {
        const hostId = `${id}-host-${row}`;
        const error = errors[`${path}.hosts.${row}`];
        const blocked = kind === 'allow' && host ? props.deniedHosts.filter(pattern => hostCovers(pattern, host)) : [];
        return (
          <div className="at-field" key={row}>
            <label htmlFor={hostId} className={row === 0 ? undefined : 'at-sr-only'}>
              {words.host}
              {row === 0 ? '' : ` ${row + 1}`}
              {of}
            </label>
            <div className="at-array-item">
              <input
                id={hostId}
                ref={element => {
                  inputs.current[row] = element;
                }}
                className="at-input at-mono"
                type="text"
                spellCheck={false}
                autoComplete="off"
                placeholder="api.example.com or *.example.com"
                value={host}
                aria-invalid={error ? true : undefined}
                aria-describedby={error || blocked.length > 0 ? `${hostId}-help` : undefined}
                onChange={event => props.onChange({ ...rule, hosts: hosts.map((item, at) => (at === row ? event.target.value.trim() : item)) })}
              />
              <Button
                disabled={hosts.length === 1}
                aria-label={`Remove ${words.host.toLowerCase()} ${row + 1}${of}`}
                onClick={() => {
                  props.onChange({ ...rule, hosts: hosts.filter((_item, at) => at !== row) });
                  inputs.current[Math.max(0, row - 1)]?.focus();
                }}
              >
                Remove
              </Button>
            </div>
            {(error || blocked.length > 0) && (
              <div id={`${hostId}-help`}>
                {error && <div className="at-error-text">{error}</div>}
                {blocked.length > 0 && (
                  <div className="at-help">
                    <Badge tone="warning">Blocked by the platform ceiling</Badge> ({blocked.join(', ')}): no policy can allow it.
                  </div>
                )}
              </div>
            )}
          </div>
        );
      })}
      <div>
        <Button
          onClick={() => {
            added.current = true;
            props.onChange({ ...rule, hosts: [...hosts, ''] });
          }}
        >
          Add {kind === 'deny' ? 'denied ' : ''}host{of ? <span className="at-sr-only">{of}</span> : null}
        </Button>
      </div>
      <div className="at-field">
        <label htmlFor={`${id}-ports`}>
          {words.ports}
          {of ? <span className="at-sr-only">{of}</span> : null}
        </label>
        <input
          id={`${id}-ports`}
          className="at-input"
          type="text"
          inputMode="numeric"
          placeholder={kind === 'allow' ? '443' : 'every port'}
          value={portsText}
          aria-invalid={portsError ? true : undefined}
          aria-describedby={`${id}-ports-help`}
          onChange={event => {
            setPortsText(event.target.value);
            const tokens = event.target.value.split(/[\s,]+/).filter(Boolean);
            // What is not a number is kept as typed, so that the check can say so.
            const values = tokens.map(token => (/^\d+$/.test(token) ? Number(token) : token));
            props.onChange({ ...rule, ports: values.length > 0 ? values : undefined });
          }}
        />
        <div id={`${id}-ports-help`}>
          {portsError && <div className="at-error-text">{portsError}</div>}
          <div className="at-help">Separated by commas. Empty: {kind === 'allow' ? '443' : 'every port'}.</div>
          {closed.length > 0 && (
            <div className="at-help">
              <Badge tone="warning">Closed by the platform ceiling</Badge> {closed.join(', ')}: only{' '}
              {props.openPorts!.join(', ')} can be opened.
            </div>
          )}
        </div>
      </div>
    </fieldset>
  );
}

/** The allow or the deny rules of a policy, row by row. */
function HostRules(props: {
  kind: Kind;
  idPrefix: string;
  rules: Rule[];
  setRules(rules: Rule[]): void;
  errors: Record<string, string>;
  deniedHosts: string[];
  openPorts: number[] | undefined;
}) {
  const { kind, rules } = props;
  const [keys, setKeys] = React.useState<number[]>(() => rules.map(() => nextKey++));
  const words = WORDS[kind];
  return (
    <fieldset className="at-fieldset">
      <legend>{words.group}</legend>
      <p className="at-help" style={{ margin: 0 }}>
        {kind === 'allow'
          ? 'Where the agents may connect. The allowed sites of every policy bound to an agent add up.'
          : 'Where the agents may never connect: a denied site stays denied even if another policy allows it.'}
      </p>
      {rules.map((rule, index) => (
        <RuleFields
          key={keys[index] ?? index}
          id={`${props.idPrefix}-${kind}-${index}`}
          kind={kind}
          index={index}
          total={rules.length}
          rule={rule}
          errors={props.errors}
          deniedHosts={props.deniedHosts}
          openPorts={props.openPorts}
          onChange={next => props.setRules(rules.map((item, at) => (at === index ? next : item)))}
          onRemove={() => {
            props.setRules(rules.filter((_item, at) => at !== index));
            setKeys(keys.filter((_key, at) => at !== index));
          }}
        />
      ))}
      <div>
        <Button
          onClick={() => {
            props.setRules([...rules, { hosts: [''] }]);
            setKeys([...keys, nextKey++]);
          }}
        >
          {rules.length === 0 ? (kind === 'allow' ? 'Allow sites' : 'Deny sites') : `Add a ${words.rule.toLowerCase()} with other ports`}
        </Button>
      </div>
    </fieldset>
  );
}

type Egress = { allow?: Rule[]; deny?: Rule[] };

function EgressEditor(
  props: CustomFields & { agents: Agent[]; bindings: PolicyBinding[]; ceilings: ClusterEgressPolicy[] | undefined; name?: string }
) {
  const { spec, setSpec, errors, idPrefix, namespace } = props;
  const egress = (spec.egress ?? {}) as Egress;
  const setKind = (kind: Kind) => (rules: Rule[]) =>
    setSpec(current => ({ ...current, egress: { ...((current.egress ?? {}) as Egress), [kind]: rules } as FormValue }));
  const deniedHosts = props.ceilings ? ceilingHosts(props.ceilings) : [];
  const openPorts = props.ceilings ? ceilingPorts(props.ceilings) : undefined;
  const bound =
    props.name && namespace
      ? agentsBoundTo({ metadata: { name: props.name, namespace }, spec: {} }, props.bindings, props.agents)
      : [];
  return (
    <>
      <HostRules
        kind="allow"
        idPrefix={idPrefix}
        rules={Array.isArray(egress.allow) ? egress.allow : []}
        setRules={setKind('allow')}
        errors={errors}
        deniedHosts={deniedHosts}
        openPorts={openPorts}
      />
      <HostRules
        kind="deny"
        idPrefix={idPrefix}
        rules={Array.isArray(egress.deny) ? egress.deny : []}
        setRules={setKind('deny')}
        errors={errors}
        deniedHosts={deniedHosts}
        openPorts={openPorts}
      />
      {props.name && namespace && (
        <div className="at-help" role="status">
          {bound.length > 0
            ? `Bound now to ${count(bound.length, 'agent')} of ${namespace}: ${bound.map(a => a.metadata.name).join(', ')}.`
            : `Bound to no agent of ${namespace} that you can see: a policy binding applies it.`}
        </div>
      )}
    </>
  );
}

/** Checks the sites as the CRD does (HostPattern, Port), on the values as typed. */
export function checkSites(typed: Record<string, FormValue>): Record<string, string> {
  const errors: Record<string, string> = {};
  const egress = (typed.egress ?? {}) as Egress;
  for (const kind of ['allow', 'deny'] as Kind[]) {
    const rules = Array.isArray(egress[kind]) ? (egress[kind] as Rule[]) : [];
    rules.forEach((rule, index) => {
      const path = `egress.${kind}.${index}`;
      const hosts = rule.hosts && rule.hosts.length > 0 ? rule.hosts : [''];
      hosts.forEach((host, row) => {
        const problem =
          host === '' ? (hosts.length === 1 ? 'A rule needs at least one host: write one, or remove the rule' : 'Write a host name, or remove this row') : hostProblem(host);
        if (problem) errors[`${path}.hosts.${row}`] = problem;
      });
      if (new Set(hosts).size !== hosts.length) errors[`${path}.hosts.${hosts.length - 1}`] = 'This host is already in the rule';
      const ports = rule.ports ?? [];
      if (ports.some(port => typeof port !== 'number' || !Number.isInteger(port) || port < 1 || port > 65535)) {
        errors[`${path}.ports`] = 'Ports are numbers from 1 to 65535';
      }
    });
  }
  return errors;
}

/** The CRD's rules for the tool rules of a policy, in words: a connector each, tools or methods and paths, unique names. */
export function checkToolRules(spec: Record<string, FormValue>, withConnector = true, base = 'tools'): Record<string, string> {
  const errors: Record<string, string> = {};
  const tools = (base === 'tools' ? spec.tools ?? {} : spec) as Record<string, FormValue>;
  const lists = base === 'tools' ? ['deny', 'requireApproval'] : ['deny'];
  const seen = new Set<string>();
  for (const list of lists) {
    ((tools[list] ?? []) as ToolMatch[]).forEach((rule, index) => {
      const path = base === 'tools' ? `tools.${list}.${index}` : `${list}.${index}`;
      if (withConnector && !rule.connector) errors[`${path}.connector`] = 'Choose the connector, or “*” for every connector';
      const named = (rule.tools ?? []).length > 0;
      const http = (rule.methods ?? []).length > 0 || (rule.paths ?? []).length > 0;
      if (named === http) errors[`${path}.tools`] = 'Name tools, or HTTP methods and paths, but not both';
      else if (http && ((rule.methods ?? []).length === 0 || (rule.paths ?? []).length === 0)) errors[`${path}.paths`] = 'Methods and paths go together';
      if ((rule.when ?? []).length > 0 && !named) errors[`${path}.when`] = 'Conditions on the arguments only apply to tool rules';
      if (rule.name && seen.has(rule.name)) errors[`${path}.name`] = 'Rule names must be unique';
      if (rule.name) seen.add(rule.name);
    });
  }
  return errors;
}

function policyOverrides(connectors: string[]): Record<string, FieldOverride> {
  const options = connectors.length > 0 ? ['*', ...connectors] : undefined;
  return {
    description: { multiline: true, help: 'What the policy is for, for the people who bind it.' },
    tools: { label: 'Tool restrictions', help: 'A policy never gives access to a connector (a grant does): it only denies calls or holds them for approval.' },
    'tools.deny': { help: 'Calls refused whatever any grant allows.' },
    'tools.deny.connector': { options, help: '“*” is every connector.' },
    'tools.requireApproval': { help: 'Calls held until a person approves them, even if the grant does not ask for it.' },
    'tools.requireApproval.connector': { options, help: '“*” is every connector.' },
    'tools.approvalTimeout': { help: 'How long a call this policy holds waits for a person. Default: 5m.' },
  };
}

/** What the policy dialogs add to the generated form: the sites row by row; the tool rules stay generated. */
function useAgentPolicyCustomization(name: string | undefined, agents: Agent[], bindings: PolicyBinding[], ceilings: ClusterEgressPolicy[] | undefined) {
  return {
    controlled: ['egress'],
    custom: (fields: CustomFields) => <EgressEditor {...fields} agents={agents} bindings={bindings} ceilings={ceilings} name={name} />,
    check: (spec: Record<string, FormValue>, _namespace: string, typed: Record<string, FormValue>) => ({
      ...checkSites(typed),
      ...checkToolRules(spec),
    }),
  };
}

function useConnectorNames() {
  const connectors = useKubeList<Connector>(RESOURCES.connectors);
  return connectors.items.map(c => c.metadata.name).sort();
}

/** Create or change an agent policy. */
export function AgentPolicyDialog(props: {
  existing?: AgentPolicy;
  title?: string;
  initial?: Record<string, FormValue>;
  initialName?: string;
  namespace?: string;
  note?: React.ReactNode;
  onClose(): void;
  onDone(policy: AgentPolicy): void;
}) {
  const selected = useNamespace().namespace;
  const namespace = props.existing?.metadata.namespace ?? props.namespace ?? (selected || undefined);
  const agents = useKubeList<Agent>(RESOURCES.agents, namespace);
  const bindings = useKubeList<PolicyBinding>(RESOURCES.policyBindings, namespace);
  const ceilings = useKubeList<ClusterEgressPolicy>(RESOURCES.clusterEgressPolicies);
  const connectors = useConnectorNames();
  const customization = useAgentPolicyCustomization(
    props.existing?.metadata.name,
    agents.items,
    bindings.items,
    ceilings.state === 'error' ? undefined : ceilings.items
  );
  return (
    <ResourceDialog
      resource={RESOURCES.agentPolicies}
      existing={props.existing}
      title={props.title ?? (props.existing ? `Edit AgentPolicy ${props.existing.metadata.name}` : 'New agent policy')}
      what="the agent policy"
      initial={props.initial ?? { egress: { allow: [{ hosts: [''] }] } }}
      initialName={props.initialName}
      namespace={props.namespace}
      note={props.note}
      overrides={policyOverrides(connectors)}
      {...customization}
      onClose={props.onClose}
      onDone={created => props.onDone(created as AgentPolicy)}
    />
  );
}

/** Edit and Delete of a policy in a list, with the same editor as the dialogs. */
export function AgentPolicyActions(props: {
  policy: AgentPolicy;
  agents: Agent[];
  bindings: PolicyBinding[];
  ceilings: ClusterEgressPolicy[] | undefined;
  connectors: string[];
}) {
  const customization = useAgentPolicyCustomization(props.policy.metadata.name, props.agents, props.bindings, props.ceilings);
  return (
    <ResourceActions
      resource={RESOURCES.agentPolicies}
      object={props.policy as KubeObject}
      what="the agent policy"
      overrides={policyOverrides(props.connectors)}
      {...customization}
      consequence="The agents it is bound to lose what only this policy allowed, and what it denied or held for approval is no longer denied or held by it. The bindings that name it are kept, and report it missing."
    />
  );
}

/**
 * A policy, then its binding: creating a policy applies it to nobody, so once it exists the binding
 * dialog opens, filled in with it and the agents it is meant for. Each step is reviewed and confirmed.
 */
export function PolicyThenBinding(props: {
  policy: {
    title: string;
    initial?: Record<string, FormValue>;
    initialName?: string;
    namespace?: string;
    note?: React.ReactNode;
  };
  /** The agents to bind it to, in the namespace first offered; undefined: every agent of the namespace; empty: the user chooses. */
  agents?: string[];
  bindingName?(policy: AgentPolicy): string;
  onClose(): void;
}) {
  const [created, setCreated] = React.useState<AgentPolicy>();
  if (!created) {
    return (
      <AgentPolicyDialog
        title={props.policy.title}
        initial={props.policy.initial}
        initialName={props.policy.initialName}
        namespace={props.policy.namespace}
        note={props.policy.note}
        onClose={props.onClose}
        onDone={setCreated}
      />
    );
  }
  // Names only make sense in the namespace they were offered for.
  const agents = !props.policy.namespace || created.metadata.namespace === props.policy.namespace ? props.agents : [];
  return (
    <PolicyBindingDialog
      title={`Bind ${created.metadata.name}`}
      namespace={created.metadata.namespace}
      initialName={props.bindingName?.(created) ?? created.metadata.name}
      initial={{
        policies: [{ name: created.metadata.name }] as FormValue,
        ...(agents === undefined ? { agentSelector: {} } : { agents: agents as FormValue }),
      }}
      note={
        <Notice title={`${created.metadata.name} was created`}>
          A policy applies to no agent until a binding names it.{' '}
          {agents === undefined
            ? 'This binding applies it to every agent of the namespace.'
            : agents.length > 0
              ? `This binding applies it to ${agents.join(', ')}.`
              : 'Choose the agents this binding applies it to.'}{' '}
          Nothing is created until you confirm.
        </Notice>
      }
      onClose={props.onClose}
      onDone={props.onClose}
    />
  );
}

// --- Summaries -----------------------------------------------------------------------

const toolMatchText = (rule: ToolMatch) =>
  `${rule.connector ? `${rule.connector}: ` : ''}${matchTools(rule).join(', ')}${(rule.when ?? []).length > 0 ? ' (with conditions)' : ''}`;

/** The tool rules of a policy: denials and approvals, as badges. */
export function ToolRestrictions(props: { policy: AgentPolicy }) {
  const tools = props.policy.spec?.tools;
  const rules = [
    ...(tools?.deny ?? []).map(rule => ({ rule, deny: true })),
    ...(tools?.requireApproval ?? []).map(rule => ({ rule, deny: false })),
  ];
  if (rules.length === 0) return <span className="at-muted">none</span>;
  return (
    <span className="at-chips">
      {rules.map(({ rule, deny }) => (
        <Badge key={rule.name} tone={deny ? 'danger' : 'warning'} title={toolMatchText(rule)}>
          {deny ? 'Deny' : 'Approval'} · {rule.name}: {toolMatchText(rule)}
        </Badge>
      ))}
    </span>
  );
}

const allowedHosts = (policy: AgentPolicy) => [...new Set((policy.spec?.egress?.allow ?? []).flatMap(rule => rule.hosts ?? []))];
const deniedHostsOf = (policy: AgentPolicy) => [...new Set((policy.spec?.egress?.deny ?? []).flatMap(rule => rule.hosts ?? []))];

/** The denied hosts of a policy, marked as such. */
export function DeniedHosts(props: { policy: AgentPolicy }) {
  const hosts = deniedHostsOf(props.policy);
  if (hosts.length === 0) return <span className="at-muted">none</span>;
  return (
    <span className="at-chips">
      {hosts.map(host => (
        <Badge key={host} tone="danger">
          {host}
        </Badge>
      ))}
    </span>
  );
}

export { allowedHosts };

// --- The list of policies ------------------------------------------------------------

/** The agent policies of the namespaces in sight: what each allows and denies, and who it is bound to. */
export function AgentPoliciesPanel(props: {
  policies: LiveList<AgentPolicy>;
  bindings: LiveList<PolicyBinding>;
  agents: LiveList<Agent>;
  ceilings: LiveList<ClusterEgressPolicy>;
  scope: string;
}) {
  const { policies, bindings, agents, ceilings } = props;
  const canCreate = useCanI('create', RESOURCES.agentPolicies, props.scope || undefined);
  const canBind = useCanI('create', RESOURCES.policyBindings, props.scope || undefined);
  const connectors = useConnectorNames();
  const [creating, setCreating] = React.useState(false);
  const [binding, setBinding] = React.useState<AgentPolicy>();
  const visibleCeilings = ceilings.state === 'error' ? undefined : ceilings.items;
  const rows = [...policies.items].sort((a, b) =>
    `${a.metadata.namespace}/${a.metadata.name}`.localeCompare(`${b.metadata.namespace}/${b.metadata.name}`)
  );
  return (
    <>
      <Section
        title={`Agent policies (${policies.items.length})`}
        note="Reusable: what the agents they are bound to may reach, may never reach, and which tool calls are denied or held"
        flush
        actions={
          <Button
            disabled={canCreate === false}
            title={canCreate === false ? `Your account is not allowed to create agent policies${props.scope ? ` in ${props.scope}` : ''}` : undefined}
            onClick={() => setCreating(true)}
          >
            New agent policy
          </Button>
        }
      >
        {policies.error && policies.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={policies.error} action={`list agent policies in ${props.scope || 'all namespaces'}`} />
          </div>
        ) : policies.state === 'loading' ? (
          <Loading what="agent policies" />
        ) : (
          <DataTable
            caption="Agent policies"
            rows={rows}
            rowKey={p => `${p.metadata.namespace}/${p.metadata.name}`}
            empty={<EmptyState title="No agent policies">Without a policy bound to it, an agent cannot connect anywhere.</EmptyState>}
            columns={[
              {
                header: 'Policy',
                cell: p => (
                  <span className="at-when">
                    <code>{p.metadata.name}</code>
                    {p.spec?.description && <span className="at-cell-sub">{p.spec.description}</span>}
                  </span>
                ),
              },
              { header: 'Namespace', cell: p => <span className="at-nowrap">{p.metadata.namespace}</span> },
              { header: 'Allows', cell: p => <Chips values={allowedHosts(p)} empty="no site" /> },
              { header: 'Denies', cell: p => <DeniedHosts policy={p} /> },
              { header: 'Tool restrictions', cell: p => <ToolRestrictions policy={p} /> },
              {
                header: 'Bound to',
                cell: p => {
                  const bound = agentsBoundTo(p, bindings.items, agents.items);
                  const reported = p.status?.boundAgents;
                  return (
                    <span className="at-when">
                      <span className="at-chips">
                        {agents.state === 'error' || bindings.state === 'error' ? (
                          <span className="at-muted">{reported !== undefined ? count(reported, 'agent') : 'not visible to your account'}</span>
                        ) : bound.length === 0 ? (
                          <span className="at-muted">no agent</span>
                        ) : (
                          bound.map(agent => (
                            <Link key={agentKey(agent)} to={agentPath(agent)}>
                              {agent.metadata.name}
                            </Link>
                          ))
                        )}
                      </span>
                      {reported !== undefined && <span className="at-cell-sub">{count(reported, 'agent')} per the operator</span>}
                    </span>
                  );
                },
              },
              { header: 'Accepted', cell: p => <ConditionBadge conditions={p.status?.conditions} type="Accepted" /> },
              {
                header: 'Actions',
                cell: p => (
                  <span className="at-row-actions">
                    <Button
                      disabled={canBind === false}
                      title={canBind === false ? `Your account is not allowed to create policy bindings in ${p.metadata.namespace}` : undefined}
                      aria-label={`Bind ${p.metadata.name}`}
                      onClick={() => setBinding(p)}
                    >
                      Bind
                    </Button>
                    <AgentPolicyActions policy={p} agents={agents.items} bindings={bindings.items} ceilings={visibleCeilings} connectors={connectors} />
                  </span>
                ),
              },
            ]}
          />
        )}
      </Section>
      {creating && (
        <PolicyThenBinding policy={{ title: 'New agent policy', namespace: props.scope || undefined }} agents={[]} onClose={() => setCreating(false)} />
      )}
      {binding && (
        <PolicyBindingDialog
          title={`Bind ${binding.metadata.name}`}
          namespace={binding.metadata.namespace}
          initialName={binding.metadata.name}
          initial={{ policies: [{ name: binding.metadata.name }] as FormValue, agentSelector: {} }}
          onClose={() => setBinding(undefined)}
          onDone={() => setBinding(undefined)}
        />
      )}
    </>
  );
}

// --- The ceiling ---------------------------------------------------------------------

const CEILING_OVERRIDES: Record<string, FieldOverride> = {
  'deny.hosts': { help: 'Hosts no agent policy can allow, one per line. “*.example.com” covers its subdomains.' },
  'deny.cidrs': { help: 'Networks no connection may end in, one per line (CIDR). Loopback, link-local, private and cluster ranges are always denied.' },
  allowedPorts: { help: 'The only ports an agent policy can open, one per line. When no ceiling sets them: 80 and 443.' },
  deny: { open: true },
};

export function Ceiling(props: { ceilings: LiveList<ClusterEgressPolicy> }) {
  const { ceilings } = props;
  const canCreate = useCanI('create', RESOURCES.clusterEgressPolicies);
  const [creating, setCreating] = React.useState(false);
  const ports = ceilingPorts(ceilings.items);
  return (
    <Section
      title="Platform ceiling"
      note="ClusterEgressPolicies: what no agent policy can allow"
      flush
      actions={
        <Button
          disabled={canCreate === false}
          title={canCreate === false ? 'Only platform administrators can change the ceiling' : undefined}
          onClick={() => setCreating(true)}
        >
          New ceiling
        </Button>
      }
    >
      {ceilings.error && ceilings.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={ceilings.error} action="read the platform ceiling (cluster egress policies)" />
        </div>
      ) : ceilings.state === 'loading' ? (
        <Loading what="the platform ceiling" />
      ) : (
        <>
          <p className="at-help at-filter-note">
            Always blocked, whatever the policies say: IP addresses, loopback, link-local (cloud metadata included), private
            and cluster ranges. Ports that can be opened: {ports.join(', ')}
            {ceilings.items.every(c => !c.spec?.allowedPorts?.length) ? ' (the default)' : ''}.
          </p>
          <DataTable
            caption="Cluster egress policies"
            rows={[...ceilings.items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))}
            rowKey={c => c.metadata.name}
            empty={<EmptyState title="No cluster egress policy">Only the ranges that are always denied, and ports 80 and 443.</EmptyState>}
            columns={[
              { header: 'Ceiling', cell: c => <code>{c.metadata.name}</code> },
              { header: 'Blocked hosts', cell: c => <Chips values={c.spec?.deny?.hosts} empty="none" /> },
              { header: 'Blocked networks', cell: c => <Chips values={c.spec?.deny?.cidrs} empty="none" /> },
              { header: 'Ports that can be opened', cell: c => (c.spec?.allowedPorts?.length ? c.spec.allowedPorts.join(', ') : 'not limited here') },
              { header: 'Accepted', cell: c => <ConditionBadge conditions={c.status?.conditions} type="Accepted" /> },
              {
                header: 'Actions',
                cell: c => (
                  <ResourceActions
                    resource={RESOURCES.clusterEgressPolicies}
                    object={c as KubeObject}
                    what="the cluster egress policy"
                    overrides={CEILING_OVERRIDES}
                    consequence="What it blocks can be allowed again by the agent policies of the namespaces."
                  />
                ),
              },
            ]}
          />
        </>
      )}
      {creating && (
        <ResourceDialog
          resource={RESOURCES.clusterEgressPolicies}
          title="New cluster egress policy"
          what="the cluster egress policy"
          overrides={CEILING_OVERRIDES}
          onClose={() => setCreating(false)}
          onDone={() => setCreating(false)}
        />
      )}
    </Section>
  );
}

// --- What an agent may reach ---------------------------------------------------------

/** The sites the policies bound to an agent allow, with what their denials and the ceiling take away. */
export function AgentSitesTable(props: {
  agent: Agent;
  policies: AgentPolicy[];
  bindings: PolicyBinding[];
  ceilings: ClusterEgressPolicy[] | undefined;
}) {
  const sites = effectiveSites(props.agent, props.policies, props.bindings, props.ceilings);
  return (
    <DataTable
      caption={`Sites ${agentKey(props.agent)} may reach`}
      rows={sites}
      rowKey={site => site.host}
      empty={
        <EmptyState title="No allowed sites">
          No policy bound to this agent allows a site: it cannot connect anywhere.
        </EmptyState>
      }
      columns={[
        { header: 'Site', cell: site => <code className="at-long">{site.host}</code> },
        { header: 'Ports', cell: site => site.ports.join(', ') },
        { header: 'Allowed by', cell: site => <Chips values={site.policies} /> },
        {
          header: 'Result',
          cell: site => {
            if (site.deniedBy.length > 0) {
              return (
                <Badge tone="danger" title="A deny rule wins over every allow">
                  Denied by {site.deniedBy.join(', ')}
                </Badge>
              );
            }
            if (props.ceilings && site.blockedBy.length > 0) {
              return (
                <Badge tone="danger" title={`Denied by the ceiling: ${site.blockedBy.join(', ')}`}>
                  Blocked by the ceiling: {site.blockedBy.join(', ')}
                </Badge>
              );
            }
            const notes = [
              ...site.narrowedByPolicy.map(text => `except ${text}`),
              ...site.deniedPorts.map(d => `port ${d.ports.join(', ')} denied by ${d.policy}`),
              ...site.narrowedBy.map(pattern => `except ${pattern} (ceiling)`),
              ...(site.closedPorts.length > 0 ? [`port ${site.closedPorts.join(', ')} closed by the ceiling`] : []),
            ];
            if (site.state === 'denied') return <Badge tone="danger">Denied: {notes.join('; ')}</Badge>;
            if (notes.length > 0) return <Badge tone="warning">Partly: {notes.join('; ')}</Badge>;
            return (
              <>
                <Badge tone="success">Allowed</Badge>
                {!props.ceilings && <span className="at-cell-sub">the platform ceiling is not visible to your account</span>}
              </>
            );
          },
        },
      ]}
    />
  );
}

/** The sites the policies bound to an agent deny, and the allows each denial wins over. */
export function AgentDeniedSitesTable(props: { agent: Agent; policies: AgentPolicy[]; bindings: PolicyBinding[] }) {
  const sites = deniedSites(props.agent, props.policies, props.bindings);
  return (
    <DataTable
      caption={`Sites denied to ${agentKey(props.agent)}`}
      rows={sites}
      rowKey={site => `${site.host} ${site.ports.join(',')}`}
      empty={<EmptyState title="No denied sites">No policy bound to this agent denies a site. Anything not allowed is still blocked.</EmptyState>}
      columns={[
        { header: 'Site', cell: site => <code className="at-long">{site.host}</code> },
        { header: 'Ports', cell: site => (site.ports.length > 0 ? site.ports.join(', ') : 'every port') },
        { header: 'Denied by', cell: site => <Chips values={site.policies} /> },
        {
          header: 'Wins over',
          cell: site =>
            site.overrides.length === 0 ? (
              <span className="at-muted">no allow</span>
            ) : (
              site.overrides.map(o => `${o.host} (${o.policies.join(', ')})`).join('; ')
            ),
        },
      ]}
    />
  );
}

/** The sites an agent may reach, for its page. */
export function AgentAllowedSites(props: { agent: Agent }) {
  const { agent } = props;
  const policies = useKubeList<AgentPolicy>(RESOURCES.agentPolicies, agent.metadata.namespace);
  const bindings = useKubeList<PolicyBinding>(RESOURCES.policyBindings, agent.metadata.namespace);
  const ceilings = useKubeList<ClusterEgressPolicy>(RESOURCES.clusterEgressPolicies);
  const error = (policies.state === 'error' && policies.error) || (bindings.state === 'error' && bindings.error) || undefined;
  return (
    <Section
      title="Allowed sites"
      note="What the policies bound to it allow, minus what any of them denies, under the platform ceiling"
      flush
      footer={<Link to={agentPoliciesPath(agent)}>Manage the policies of {agent.metadata.name}</Link>}
    >
      {error ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={error} action={`list agent policies and policy bindings in ${agent.metadata.namespace}`} />
        </div>
      ) : policies.state === 'loading' || bindings.state === 'loading' ? (
        <Loading what="agent policies" />
      ) : (
        <AgentSitesTable
          agent={agent}
          policies={policies.items}
          bindings={bindings.items}
          ceilings={ceilings.state === 'error' ? undefined : ceilings.items}
        />
      )}
    </Section>
  );
}

/** The policies bound to an agent, with the bindings that bind them. */
export function boundPoliciesOf(agent: Agent, policies: AgentPolicy[], bindings: PolicyBinding[]) {
  const through = bindingsOf(bindings, agent);
  return policiesOf(policies, bindings, agent).map(policy => ({
    policy,
    bindings: through.filter(b => (b.spec.policies ?? []).some(p => p.name === policy.metadata.name)),
  }));
}
