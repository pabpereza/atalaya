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

// Policies: where everything an agent is allowed is set and assigned.
// Agent policies are reusable templates (where agents may and may not
// connect, which tool calls are denied or held for approval), applied to agents
// by policy bindings; connector grants give specific agents access to the tools
// of a connector; budgets limit what they spend. Every change is applied to the
// cluster at once, with the user's credentials; the lists are live. The
// agent-centred tab shows what applies to one agent and the combined result,
// with where each piece comes from, and shortcuts to give that agent alone a
// site, a policy, a tool or a budget.

import React from 'react';
import { FormValue } from '../forms/SchemaForm';
import { bindingsOf, boundPolicyNames } from '../kube/egress';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { effectiveTools, ToolEntry } from '../kube/permissions';
import { Agent, AgentPolicy, Budget, ClusterEgressPolicy, ConnectorGrant, PolicyBinding, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Badge,
  Button,
  Chips,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Notice,
  Page,
  Section,
  Segmented,
} from '../ui/components';
import {
  AgentDeniedSitesTable,
  AgentPoliciesPanel,
  AgentPolicyActions,
  AgentPolicyDialog,
  AgentSitesTable,
  allowedHosts,
  boundPoliciesOf,
  Ceiling,
  DeniedHosts,
  PolicyThenBinding,
  ToolRestrictions,
} from './AgentPolicies';
import { BindingsPanel, PolicyBindingDialog } from './Bindings';
import { AgentBudgets, BudgetsPanel } from './Budgets';
import { AgentGrants, grantsForAgent, GrantsPanel, NamespaceObject } from './Grants';

type Tab = 'agent' | 'policies' | 'tools' | 'budgets';

const agentKey = (agent: Agent) => `${agent.metadata.namespace}/${agent.metadata.name}`;

/** Whether a binding is for one agent alone, by name. */
const onlyFor = (binding: PolicyBinding, agent: string) =>
  !binding.spec.agentSelector && (binding.spec.agents ?? []).length === 1 && binding.spec.agents![0] === agent;

/**
 * The policy of an agent alone, if there is one: bound to it, and only through bindings that name that
 * agent alone. The place to add its own sites.
 */
export function ownPolicy(policies: AgentPolicy[], bindings: PolicyBinding[], agent: Agent): AgentPolicy | undefined {
  const name = agent.metadata.name;
  return policies
    .filter(p => p.metadata.namespace === agent.metadata.namespace)
    .sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
    .find(p => {
      const naming = bindings.filter(
        b => b.metadata.namespace === p.metadata.namespace && (b.spec.policies ?? []).some(ref => ref.name === p.metadata.name)
      );
      return naming.length > 0 && naming.every(b => onlyFor(b, name));
    });
}

/** The policies bound to an agent, through which bindings, and the shortcuts to bind another or add a site. */
function AgentPolicies(props: {
  agent: Agent;
  policies: LiveList<AgentPolicy>;
  bindings: LiveList<PolicyBinding>;
  ceilings: ClusterEgressPolicy[] | undefined;
  agents: Agent[];
  connectors: string[];
}) {
  const { agent, policies, bindings } = props;
  const namespace = agent.metadata.namespace;
  const name = agent.metadata.name;
  const own = ownPolicy(policies.items, bindings.items, agent);
  const canCreatePolicy = useCanI('create', RESOURCES.agentPolicies, namespace);
  const canPatchPolicy = useCanI('patch', RESOURCES.agentPolicies, namespace);
  const canBind = useCanI('create', RESOURCES.policyBindings, namespace);
  const canAddSite = own ? canPatchPolicy : canCreatePolicy === false || canBind === false ? false : canCreatePolicy;
  const [open, setOpen] = React.useState<'site' | 'bind'>();
  const bound = boundPoliciesOf(agent, policies.items, bindings.items);
  const named = boundPolicyNames(bindings.items, agent);
  const missing = policies.state === 'live' ? named.filter(n => !bound.some(b => b.policy.metadata.name === n)) : [];
  const reported = agent.status?.policies;
  const differs =
    reported !== undefined && policies.state === 'live' && bindings.state === 'live' && [...reported].sort().join(',') !== bound.map(b => b.policy.metadata.name).join(',');
  // Editing the agent's own policy starts with an empty row where the new site goes. Lists are replaced
  // whole by a merge patch, so starting from this copy changes nothing else.
  const extended: AgentPolicy | undefined = own && {
    ...own,
    spec: {
      ...own.spec,
      egress: {
        ...own.spec?.egress,
        allow:
          (own.spec?.egress?.allow ?? []).length > 0
            ? own.spec!.egress!.allow!.map((rule, index) => (index === 0 ? { ...rule, hosts: [...rule.hosts, ''] } : rule))
            : [{ hosts: [''] }],
      },
    },
  };
  const error = (policies.state === 'error' && policies.error) || (bindings.state === 'error' && bindings.error) || undefined;
  return (
    <Section
      title={`Bound policies (${bound.length})`}
      note="The agent policies its bindings apply to it"
      flush
      actions={
        <>
          <Button
            disabled={canBind === false}
            title={canBind === false ? `Your account is not allowed to create policy bindings in ${namespace}` : undefined}
            onClick={() => setOpen('bind')}
          >
            Bind a policy to this agent
          </Button>
          <Button
            disabled={canAddSite === false}
            title={
              canAddSite === false
                ? own
                  ? `Your account is not allowed to change agent policies in ${namespace}`
                  : `Your account is not allowed to create agent policies and policy bindings in ${namespace}`
                : undefined
            }
            onClick={() => setOpen('site')}
          >
            Add a site for this agent only
          </Button>
        </>
      }
    >
      {missing.length > 0 && (
        <div className="at-filter-note">
          <Notice tone="warning" title="A binding names a policy that does not exist">
            {missing.join(', ')}: nothing of it applies until it is created.
          </Notice>
        </div>
      )}
      {differs && (
        <div className="at-filter-note">
          <Notice tone="warning" title="The operator sees it differently">
            The operator reports these policies bound to {name}: {reported!.length > 0 ? reported!.join(', ') : 'none'}. It may not have
            reconciled the latest change yet; its status is what the platform enforces.
          </Notice>
        </div>
      )}
      {error ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={error} action={`list agent policies and policy bindings in ${namespace}`} />
        </div>
      ) : policies.state === 'loading' || bindings.state === 'loading' ? (
        <Loading what="agent policies" />
      ) : (
        <DataTable
          caption={`Policies bound to ${agentKey(agent)}`}
          rows={bound}
          rowKey={b => b.policy.metadata.name}
          empty={<EmptyState title="No bound policies">No binding applies a policy to this agent: it cannot connect anywhere.</EmptyState>}
          columns={[
            { header: 'Policy', cell: b => <code>{b.policy.metadata.name}</code> },
            { header: 'Through', cell: b => <Chips values={b.bindings.map(x => x.metadata.name)} /> },
            { header: 'Allows', cell: b => <Chips values={allowedHosts(b.policy)} empty="no site" /> },
            { header: 'Denies', cell: b => <DeniedHosts policy={b.policy} /> },
            { header: 'Tool restrictions', cell: b => <ToolRestrictions policy={b.policy} /> },
            {
              header: 'Actions',
              cell: b => (
                <AgentPolicyActions policy={b.policy} agents={props.agents} bindings={bindings.items} ceilings={props.ceilings} connectors={props.connectors} />
              ),
            },
          ]}
        />
      )}
      {open === 'bind' && (
        <PolicyBindingDialog
          title={`Bind a policy to ${name}`}
          namespace={namespace}
          initialName={`${name}-policies`.slice(0, 63)}
          initial={{ policies: [] as FormValue, agents: [name] }}
          note={<Notice title="Only this agent">The binding applies the policies you choose to {name} alone.</Notice>}
          onClose={() => setOpen(undefined)}
          onDone={() => setOpen(undefined)}
        />
      )}
      {open === 'site' &&
        (extended ? (
          <AgentPolicyDialog
            existing={extended}
            title={`Add a site for ${name}`}
            note={<Notice title={`Adds to ${own!.metadata.name}`}>The policy bound to {name} alone. Write the new site in the empty row.</Notice>}
            onClose={() => setOpen(undefined)}
            onDone={() => setOpen(undefined)}
          />
        ) : (
          <PolicyThenBinding
            policy={{
              title: `Add a site for ${name}`,
              namespace,
              initialName: `${name}-sites`.slice(0, 63),
              initial: { egress: { allow: [{ hosts: [''] }] } },
              note: (
                <Notice title="A policy for this agent alone">
                  {name} has no policy of its own yet: this one is created, and then bound to it.
                </Notice>
              ),
            }}
            agents={[name]}
            onClose={() => setOpen(undefined)}
          />
        ))}
    </Section>
  );
}

const STATE: Record<ToolEntry['state'], { label: string; tone: 'success' | 'warning' | 'danger' }> = {
  allowed: { label: 'Allowed', tone: 'success' },
  approval: { label: 'Needs approval', tone: 'warning' },
  denied: { label: 'Denied', tone: 'danger' },
};

/** The tools an agent may use, combined: what grants allow, minus any denial, with approvals where any rule asks. */
function AgentTools(props: { agent: Agent; grants: LiveList<ConnectorGrant>; namespaces: LiveList<NamespaceObject>; policies: AgentPolicy[] }) {
  const { agent, grants, namespaces } = props;
  const covering = grantsForAgent(grants.items, agent, namespaces.state === 'error' ? undefined : namespaces.items).covering;
  const connectors = effectiveTools(covering, props.policies);
  const rows = connectors.flatMap(c => c.tools.map(entry => ({ connector: c.connector, ...entry })));
  const conditional = connectors.flatMap(c => c.conditional.map(rule => ({ connector: c.connector, ...rule })));
  return (
    <Section title="Tools, combined" note="What the grants allow, minus what any deny rule refuses; held for approval if any rule asks" flush>
      {grants.error && grants.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={grants.error} action="list connector grants" />
        </div>
      ) : grants.state === 'loading' ? (
        <Loading what="grants" />
      ) : (
        <>
          <DataTable
            caption={`Tools of ${agentKey(agent)}`}
            rows={rows}
            rowKey={r => `${r.connector} ${r.tool}`}
            empty={<EmptyState title="No tools">No grant gives this agent a connector: every tool call it makes is denied.</EmptyState>}
            columns={[
              { header: 'Connector', cell: r => <code>{r.connector}</code> },
              { header: 'Tool', cell: r => <code className="at-long">{r.tool}</code> },
              { header: 'Result', cell: r => <Badge tone={STATE[r.state].tone}>{STATE[r.state].label}</Badge> },
              {
                header: 'Where it comes from',
                cell: r => (
                  <span className="at-when">
                    {r.allowedBy.length > 0 && <span>allowed by {r.allowedBy.join(', ')}</span>}
                    {r.approvalBy.length > 0 && <span className="at-cell-sub">approval asked by {r.approvalBy.join(', ')}</span>}
                    {r.deniedBy.length > 0 && <span className="at-cell-sub">denied by {r.deniedBy.join(', ')}</span>}
                  </span>
                ),
              },
            ]}
          />
          {conditional.length > 0 && (
            <p className="at-help at-filter-note">
              Rules with conditions on the arguments apply to some calls only:{' '}
              {conditional
                .map(c => `${c.rule} ${c.effect === 'deny' ? 'denies' : 'holds for approval'} ${c.tools.join(', ')} on ${c.connector}`)
                .join('; ')}
              .
            </p>
          )}
        </>
      )}
    </Section>
  );
}

/** Everything that applies to one agent: policies, sites, tools and budgets, each with where it comes from. */
function AgentPanel(props: { agents: Agent[]; agentsError?: Error; initial?: string; scope: string }) {
  const [forAgent, setForAgent] = React.useState(props.initial ?? '');
  const chosen = props.agents.find(agent => agentKey(agent) === forAgent);
  // The same lists as the other tabs (one watch each, shared): what applies to the agent is picked from them.
  const policies = useKubeList<AgentPolicy>(RESOURCES.agentPolicies, props.scope || undefined);
  const bindings = useKubeList<PolicyBinding>(RESOURCES.policyBindings, props.scope || undefined);
  const ceilings = useKubeList<ClusterEgressPolicy>(RESOURCES.clusterEgressPolicies);
  const grants = useKubeList<ConnectorGrant>(RESOURCES.grants);
  const namespaces = useKubeList<NamespaceObject>(RESOURCES.namespaces);
  const budgets = useKubeList<Budget>(RESOURCES.budgets, props.scope || undefined);
  const connectors = useKubeList<{ metadata: { name: string }; spec: unknown }>(RESOURCES.connectors);
  const visibleCeilings = ceilings.state === 'error' ? undefined : ceilings.items;
  const id = React.useId();
  const bound = chosen ? boundPoliciesOf(chosen, policies.items, bindings.items).map(b => b.policy) : [];
  const egressError = (policies.state === 'error' && policies.error) || (bindings.state === 'error' && bindings.error) || undefined;
  return (
    <>
      <Section title="Agent">
        <div className="at-toolbar">
          <label className="at-inline-label" htmlFor={id}>
            Agent
            <select id={id} className="at-select" value={forAgent} onChange={event => setForAgent(event.target.value)}>
              <option value="">Choose an agent…</option>
              {forAgent && !chosen && <option value={forAgent}>{forAgent}</option>}
              {props.agents
                .map(agentKey)
                .sort()
                .map(key => (
                  <option key={key} value={key}>
                    {key}
                  </option>
                ))}
            </select>
          </label>
          {chosen && <Link to={`/agents/${chosen.metadata.namespace}/${chosen.metadata.name}`}>Open the agent</Link>}
        </div>
        <p className="at-help" style={{ margin: '8px 0 0' }}>
          {props.agentsError
            ? 'Your account cannot list the agents here.'
            : chosen
              ? `Everything below applies to it now${bindingsOf(bindings.items, chosen).length > 0 ? `, through ${bindingsOf(bindings.items, chosen).length === 1 ? 'one binding' : `${bindingsOf(bindings.items, chosen).length} bindings`}` : ''}. A denial in any policy or grant wins over every allow. Changes are applied to the cluster as soon as you confirm them.`
              : 'Choose an agent to see the policies bound to it, the sites it may reach, the tools it may use and the budgets that limit it, and to give it more.'}
        </p>
      </Section>
      {chosen && (
        <>
          <AgentPolicies
            agent={chosen}
            policies={policies}
            bindings={bindings}
            ceilings={visibleCeilings}
            agents={props.agents}
            connectors={connectors.items.map(c => c.metadata.name).sort()}
          />
          <Section title="Allowed sites" note="What its policies allow, minus what any of them denies, under the platform ceiling" flush>
            {egressError ? (
              <div style={{ padding: 14 }}>
                <KubeErrorNotice error={egressError} action={`list agent policies and policy bindings in ${chosen.metadata.namespace}`} />
              </div>
            ) : policies.state === 'loading' || bindings.state === 'loading' ? (
              <Loading what="agent policies" />
            ) : (
              <AgentSitesTable agent={chosen} policies={policies.items} bindings={bindings.items} ceilings={visibleCeilings} />
            )}
          </Section>
          {!egressError && policies.state !== 'loading' && bindings.state !== 'loading' && (
            <Section title="Denied sites" note="A denial wins over any allow of any policy" flush>
              <AgentDeniedSitesTable agent={chosen} policies={policies.items} bindings={bindings.items} />
            </Section>
          )}
          <AgentTools agent={chosen} grants={grants} namespaces={namespaces} policies={bound} />
          <AgentGrants agent={chosen} grants={grants} namespaces={namespaces} />
          <AgentBudgets agent={chosen} budgets={budgets} agents={props.agents} />
        </>
      )}
    </>
  );
}

/**
 * The Policies view. With `agent` ("namespace/name") it opens on that agent,
 * in its namespace (the path the agent's page links to).
 */
export function PoliciesView(props: { agent?: string }) {
  const selected = useNamespace().namespace;
  const scope = props.agent ? props.agent.split('/')[0] : selected;
  const [tab, setTab] = React.useState<Tab>('agent');
  const agents = useKubeList<Agent>(RESOURCES.agents, scope || undefined);
  const policies = useKubeList<AgentPolicy>(RESOURCES.agentPolicies, scope || undefined);
  const bindings = useKubeList<PolicyBinding>(RESOURCES.policyBindings, scope || undefined);
  const ceilings = useKubeList<ClusterEgressPolicy>(RESOURCES.clusterEgressPolicies);
  const budgets = useKubeList<Budget>(RESOURCES.budgets, scope || undefined);

  return (
    <Page
      title="Policies"
      breadcrumb={props.agent ? <Link to="/policies">Policies</Link> : undefined}
      description={
        <>
          What agents are allowed, and who it applies to. Agent policies are reusable: the sites agents may and may not reach and
          the tool calls that are denied or held for approval, applied to agents by bindings. Grants give agents the tools of a
          connector; budgets limit what they spend. Anything not allowed is denied, and a denial wins over any allow. Changes
          apply at once. Blocked connections are on the <Link to="/network">Network</Link> view, where a denial can become a rule.
        </>
      }
      badge={<LiveIndicator state={agents.state === 'error' ? policies.state : agents.state} />}
      namespaced={!props.agent}
      actions={
        <Segmented<Tab>
          label="Policies to show"
          value={tab}
          onChange={setTab}
          options={[
            { value: 'agent', label: 'By agent' },
            { value: 'policies', label: 'Agent policies', count: policies.state === 'live' ? policies.items.length : undefined },
            { value: 'tools', label: 'Tools' },
            { value: 'budgets', label: 'Budgets', count: budgets.state === 'live' ? budgets.items.length : undefined },
          ]}
        />
      }
    >
      {tab === 'agent' &&
        (agents.state === 'loading' ? (
          <Loading what="agents" />
        ) : (
          <AgentPanel
            agents={agents.items}
            agentsError={agents.state === 'error' ? agents.error : undefined}
            initial={props.agent}
            scope={scope}
          />
        ))}
      {tab === 'policies' && (
        <>
          <AgentPoliciesPanel policies={policies} bindings={bindings} agents={agents} ceilings={ceilings} scope={scope} />
          <BindingsPanel bindings={bindings} policies={policies} agents={agents} scope={scope} />
          <Ceiling ceilings={ceilings} />
        </>
      )}
      {tab === 'tools' && <GrantsPanel />}
      {tab === 'budgets' && <BudgetsPanel budgets={budgets} agents={agents} scope={scope} />}
    </Page>
  );
}
