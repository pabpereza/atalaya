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

// Tools, in the Policies view: ConnectorGrants say which agents may use which
// tools of a connector, under which conditions and with whose approval,
// and which calls they refuse (deny rules). Only a grant gives
// access to a connector; agent policies can only restrict it. Which grants cover an agent is worked out here from their selectors,
// and checked against the effective permissions the operator computed.

import React from 'react';
import { CustomFields, ResourceActions, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride, FormValue } from '../forms/SchemaForm';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { matchTools } from '../kube/permissions';
import { grantCovers, namespaceLabels } from '../kube/selector';
import { Agent, Connector, ConnectorGrant, KubeObject, Namespace, RESOURCES } from '../kube/types';
import { Badge, Button, ConditionBadge, DataTable, EmptyState, KubeErrorNotice, Link, Loading, Notice, Section } from '../ui/components';
import { checkToolRules } from './AgentPolicies';
import { checkGrantScope, GrantScope, GrantScopeMode, grantScopeOf, grantScopeText, grantSubjectsFor } from './Scope';

export type NamespaceObject = Namespace & { spec: unknown };

const agentKey = (agent: Agent) => `${agent.metadata.namespace}/${agent.metadata.name}`;
const agentPath = (agent: Agent) => `/agents/${agent.metadata.namespace}/${agent.metadata.name}`;

/**
 * The grants that cover an agent, from their selectors: the agent's labels against each subject's
 * agentSelector, its namespace's labels against the namespaceSelector. `unknown` holds the grants that
 * depend on the labels of a namespace the user cannot read.
 */
export function grantsForAgent(grants: ConnectorGrant[], agent: Agent, namespaces: Namespace[] | undefined) {
  const namespace = namespaces?.find(item => item.metadata.name === agent.metadata.namespace);
  const labels = namespace ? namespaceLabels(namespace) : undefined;
  const covering: ConnectorGrant[] = [];
  const unknown: ConnectorGrant[] = [];
  for (const grant of grants) {
    const covers = grantCovers(grant, agent, labels);
    if (covers === true) covering.push(grant);
    else if (covers === undefined) unknown.push(grant);
  }
  return { covering, unknown };
}

/** Selectors against what the operator computed: a difference means it has not caught up yet, or a namespace is not visible. */
export function CrossCheck(props: { agent: Agent; covering: ConnectorGrant[]; unknown: ConnectorGrant[] }) {
  const { agent, covering, unknown } = props;
  const permissions = agent.status?.effectivePermissions;
  if (permissions === undefined) {
    return (
      <p className="at-help at-filter-note" role="status">
        The operator has not reported this agent&rsquo;s effective permissions yet: the list comes from the selectors alone.
      </p>
    );
  }
  const byOperator = new Set(permissions.flatMap(p => p.grants ?? []));
  const bySelectors = new Set(covering.map(g => g.metadata.name));
  const unknownNames = new Set(unknown.map(g => g.metadata.name));
  const onlySelectors = [...bySelectors].filter(name => !byOperator.has(name));
  const onlyOperator = [...byOperator].filter(name => !bySelectors.has(name) && !unknownNames.has(name));
  if (onlySelectors.length === 0 && onlyOperator.length === 0) {
    return (
      <p className="at-help at-filter-note" role="status">
        Matches the effective permissions the operator computed for {agentKey(agent)}.
      </p>
    );
  }
  return (
    <div className="at-filter-note">
      <Notice tone="warning" title="The operator sees it differently">
        {onlySelectors.length > 0 && `Selected by their subjects but not in the agent's effective permissions: ${onlySelectors.join(', ')}. `}
        {onlyOperator.length > 0 && `In the agent's effective permissions but not selected by their subjects: ${onlyOperator.join(', ')}. `}
        The operator may not have reconciled the latest change yet; its status is what the gateway enforces.
      </Notice>
    </div>
  );
}

/** The rules of a grant, as badges: the ones that need a person and the denials are marked. */
export function GrantRules(props: { grant: ConnectorGrant }) {
  const { spec } = props.grant;
  return (
    <span className="at-chips">
      {[
        ...(spec.tools ?? []).map(r => ({ ...r, what: (r.tools ?? []).join(', ') })),
        ...(spec.http ?? []).map(r => ({ ...r, what: `${(r.methods ?? []).join('|')} ${(r.paths ?? []).join(', ')}` })),
      ].map(rule => (
        <Badge key={rule.name} tone={rule.requireApproval ? 'warning' : 'neutral'} title={rule.what}>
          {rule.name}: {rule.what}
          {rule.requireApproval ? ' · approval' : ''}
        </Badge>
      ))}
      {(spec.deny ?? []).map(rule => {
        const what = `${matchTools(rule).join(', ')}${(rule.when ?? []).length > 0 ? ' (with conditions)' : ''}`;
        return (
          <Badge key={rule.name} tone="danger" title={`Denied whatever any rule allows: ${what}`}>
            Deny · {rule.name}: {what}
          </Badge>
        );
      })}
    </span>
  );
}

function AgentLinks(props: { agents: Agent[] }) {
  return (
    <span className="at-chips">
      {props.agents.map(agent => (
        <Link key={agentPath(agent)} to={agentPath(agent)}>
          {agentKey(agent)}
        </Link>
      ))}
    </span>
  );
}

/** What the grant dialogs add to the generated form: who it is for, in words, unless the selectors are needed. */
function useGrantCustomization(grant: ConnectorGrant | undefined, initialSubjects: unknown, agents: Agent[], namespaces: string[]) {
  const [mode, setMode] = React.useState<GrantScopeMode>(
    () => grantScopeOf((grant?.spec.subjects ?? initialSubjects) as ConnectorGrant['spec']['subjects']).mode
  );
  return {
    controlled: mode === 'advanced' ? [] : ['subjects'],
    custom: (fields: CustomFields) => <GrantScope {...fields} mode={mode} onMode={setMode} agents={agents} namespaces={namespaces} />,
    check: (spec: Record<string, FormValue>) => ({ ...checkGrantScope(mode, spec), ...checkToolRules(spec, false, 'grant') }),
    // A deny rule of a grant is about the grant's own connector: it names none.
    hidden: ['deny.connector'],
  };
}

function grantOverrides(connectors: string[]): Record<string, FieldOverride> {
  return {
    connector: { options: connectors.length > 0 ? connectors : undefined, help: 'The connector whose tools the grant allows.' },
    tools: { help: 'Tools of an MCP or SSH connector, by name, with optional conditions on their arguments.' },
    http: { help: 'Operations of an HTTP connector: methods and paths.' },
    deny: {
      help: 'Calls of this connector refused whatever any rule allows, of this grant or another: tools (with optional conditions), or HTTP methods and paths.',
    },
    approvalTimeout: { help: 'How long a call that needs approval waits for a person. Default: 5m.' },
  };
}

/** The lists every grant editor needs: connectors to choose from, agents and namespaces to assign to. */
function useGrantChoices(enabled = true) {
  const connectors = useKubeList<Connector>(RESOURCES.connectors);
  const agents = useKubeList<Agent>(RESOURCES.agents);
  const namespaces = useKubeList<NamespaceObject>(RESOURCES.namespaces);
  return {
    connectorNames: enabled ? connectors.items.map(c => c.metadata.name).sort() : [],
    agents: agents.items,
    namespaces: namespaces.items.map(n => n.metadata.name),
  };
}

/** Create or change a grant. */
export function GrantDialog(props: {
  existing?: ConnectorGrant;
  initial?: Record<string, FormValue>;
  initialName?: string;
  title?: string;
  note?: React.ReactNode;
  onClose(): void;
  onDone(grant: ConnectorGrant): void;
}) {
  const choices = useGrantChoices();
  const customization = useGrantCustomization(props.existing, props.initial?.subjects, choices.agents, choices.namespaces);
  return (
    <ResourceDialog
      resource={RESOURCES.grants}
      existing={props.existing}
      title={props.title ?? (props.existing ? `Edit ConnectorGrant ${props.existing.metadata.name}` : 'New grant')}
      what="the grant"
      initial={props.initial}
      initialName={props.initialName}
      note={props.note}
      overrides={grantOverrides(choices.connectorNames)}
      {...customization}
      onClose={props.onClose}
      onDone={created => props.onDone(created as ConnectorGrant)}
    />
  );
}

/** Edit and Delete of a grant in a list, with the same editor as the dialogs. */
export function GrantActions(props: { grant: ConnectorGrant; agents: Agent[]; namespaces: string[]; connectors: string[] }) {
  const { grant } = props;
  const customization = useGrantCustomization(grant, undefined, props.agents, props.namespaces);
  return (
    <ResourceActions
      resource={RESOURCES.grants}
      object={grant as KubeObject}
      what="the grant"
      overrides={grantOverrides(props.connectors)}
      {...customization}
      consequence={`The ${grant.status?.matchedAgents ?? 0} agent(s) it selects lose what only this grant allows them.`}
    />
  );
}

/** The grants, with a filter by the agent they apply to. */
export function GrantsPanel(props: { agent?: string }) {
  const grants = useKubeList<ConnectorGrant>(RESOURCES.grants);
  const agents = useKubeList<Agent>(RESOURCES.agents);
  const namespaces = useKubeList<NamespaceObject>(RESOURCES.namespaces);
  const connectors = useKubeList<Connector>(RESOURCES.connectors);
  const canCreate = useCanI('create', RESOURCES.grants);
  const [creating, setCreating] = React.useState(false);
  // Filter of the grants by the agent they apply to: "namespace/name", or '' for all.
  const [forAgent, setForAgent] = React.useState(props.agent ?? '');
  const filterId = React.useId();
  const chosen = agents.items.find(agent => agentKey(agent) === forAgent);
  const filtered = chosen ? grantsForAgent(grants.items, chosen, namespaces.state === 'error' ? undefined : namespaces.items) : undefined;
  const connectorNames = connectors.items.map(c => c.metadata.name).sort();
  const namespaceNames = namespaces.items.map(n => n.metadata.name);
  // The operator counts the agents a grant selects (status.matchedAgents) and names the grants behind
  // each agent's permissions (status.effectivePermissions[].grants): together they say who a grant reaches.
  const reachedBy = (grant: string) => agents.items.filter(agent => agent.status?.effectivePermissions?.some(p => p.grants?.includes(grant)));

  return (
    <Section
      title={filtered ? `Grants (${filtered.covering.length} of ${grants.items.length})` : `Grants (${grants.items.length})`}
      note="The tools agents may use"
      flush
      actions={
        <>
          {agents.items.length > 0 && (
            <label className="at-inline-label" htmlFor={filterId}>
              Applies to agent
              <select id={filterId} className="at-select" value={forAgent} onChange={event => setForAgent(event.target.value)}>
                <option value="">Any agent</option>
                {agents.items
                  .map(agentKey)
                  .sort()
                  .map(key => (
                    <option key={key} value={key}>
                      {key}
                    </option>
                  ))}
              </select>
            </label>
          )}
          <Button
            disabled={canCreate === false}
            title={canCreate === false ? 'Your account is not allowed to create connector grants' : undefined}
            onClick={() => setCreating(true)}
          >
            New grant
          </Button>
        </>
      }
    >
      {chosen && filtered && (
        <>
          <CrossCheck agent={chosen} covering={filtered.covering} unknown={filtered.unknown} />
          {filtered.unknown.length > 0 && (
            <p className="at-help at-filter-note">
              Your account cannot read the labels of the namespace {chosen.metadata.namespace}, so these grants, which select by
              namespace labels, may also apply: {filtered.unknown.map(g => g.metadata.name).join(', ')}.
            </p>
          )}
        </>
      )}
      {grants.error && grants.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={grants.error} action="list connector grants" />
        </div>
      ) : grants.state === 'loading' ? (
        <Loading what="grants" />
      ) : (
        <DataTable
          caption="Connector grants"
          rows={[...(filtered ? filtered.covering : grants.items)].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))}
          rowKey={g => g.metadata.name}
          empty={
            chosen ? (
              <EmptyState title={`No grant applies to ${forAgent}`}>No subject of any grant selects it: every tool call it makes is denied.</EmptyState>
            ) : (
              <EmptyState title="No grants">Without a grant, no agent can use a connector.</EmptyState>
            )
          }
          columns={[
            { header: 'Grant', cell: g => <code>{g.metadata.name}</code> },
            { header: 'Connector', cell: g => <code>{g.spec.connector}</code> },
            { header: 'Who', cell: g => grantScopeText(g.spec.subjects) },
            { header: 'Rules', cell: g => <GrantRules grant={g} /> },
            {
              header: 'Agents reached',
              cell: g => {
                const matched = g.status?.matchedAgents;
                if (matched === undefined) return <span className="at-muted">not computed yet</span>;
                if (matched === 0) return <span className="at-muted">none: no agent matches its subjects</span>;
                if (agents.state === 'error') return `${matched} (not visible to your account)`;
                const found = reachedBy(g.metadata.name);
                return (
                  <>
                    <strong>{matched}</strong>
                    {found.length > 0 && (
                      <>
                        {': '}
                        <AgentLinks agents={found} />
                      </>
                    )}
                    {/* Fewer names than the count: some are in namespaces this account cannot read. */}
                    {found.length < matched && agents.state === 'live' && (
                      <span className="at-muted"> ({matched - found.length} not visible to your account)</span>
                    )}
                  </>
                );
              },
            },
            { header: 'Ready', cell: g => <ConditionBadge conditions={g.status?.conditions} type="Ready" /> },
            {
              header: 'Actions',
              cell: g => <GrantActions grant={g} agents={agents.items} namespaces={namespaceNames} connectors={connectorNames} />,
            },
          ]}
        />
      )}
      {creating && <GrantDialog onClose={() => setCreating(false)} onDone={() => setCreating(false)} />}
    </Section>
  );
}

/** The tools an agent may use, with the grant each one comes from, for the agent-centric view. */
export function AgentGrants(props: { agent: Agent; grants: LiveList<ConnectorGrant>; namespaces: LiveList<NamespaceObject> }) {
  const { agent, grants, namespaces } = props;
  const choices = useGrantChoices();
  const canCreate = useCanI('create', RESOURCES.grants);
  const [granting, setGranting] = React.useState(false);
  const filtered = grantsForAgent(grants.items, agent, namespaces.state === 'error' ? undefined : namespaces.items);
  return (
    <Section
      title={`Granted tools (${filtered.covering.length})`}
      note="Every tool comes from a grant; without one, the call is denied"
      flush
      actions={
        <Button
          disabled={canCreate === false}
          title={canCreate === false ? 'Your account is not allowed to create connector grants' : undefined}
          onClick={() => setGranting(true)}
        >
          Grant a tool to this agent only
        </Button>
      }
    >
      {grants.state !== 'loading' && <CrossCheck agent={agent} covering={filtered.covering} unknown={filtered.unknown} />}
      {grants.error && grants.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={grants.error} action="list connector grants" />
        </div>
      ) : grants.state === 'loading' ? (
        <Loading what="grants" />
      ) : (
        <DataTable
          caption={`Grants that apply to ${agentKey(agent)}`}
          rows={[...filtered.covering].sort((a, b) => a.spec.connector.localeCompare(b.spec.connector))}
          rowKey={g => g.metadata.name}
          empty={<EmptyState title="No granted tools">No grant selects this agent: every tool call it makes is denied.</EmptyState>}
          columns={[
            { header: 'Connector', cell: g => <code>{g.spec.connector}</code> },
            { header: 'Tools', cell: g => <GrantRules grant={g} /> },
            { header: 'From grant', cell: g => <code>{g.metadata.name}</code> },
            { header: 'Who', cell: g => grantScopeText(g.spec.subjects) },
            {
              header: 'Actions',
              cell: g => <GrantActions grant={g} agents={choices.agents} namespaces={choices.namespaces} connectors={choices.connectorNames} />,
            },
          ]}
        />
      )}
      {granting && (
        <GrantDialog
          title={`Grant a tool to ${agentKey(agent)}`}
          initial={{ subjects: grantSubjectsFor(agent.metadata.namespace ?? '', agent.metadata.name) as FormValue }}
          initialName={`${agent.metadata.namespace}-${agent.metadata.name}`.slice(0, 63)}
          note={<Notice title="Only this agent">The grant is assigned to {agentKey(agent)} alone. Choose the connector and its tools.</Notice>}
          onClose={() => setGranting(false)}
          onDone={() => setGranting(false)}
        />
      )}
    </Section>
  );
}
