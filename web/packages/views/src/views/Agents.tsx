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

import React from 'react';
import { DeleteDialog, ResourceDialog, Spec } from '../forms/ResourceDialog';
import { FieldOverride } from '../forms/SchemaForm';
import { useHost } from '../host';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { Agent, AgentSession, ModelProvider, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Badge,
  Button,
  Chips,
  ConditionBadge,
  Conditions,
  DataTable,
  EmptyState,
  KeyValues,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Page,
  Section,
} from '../ui/components';
import { age, count } from '../ui/format';
import { AgentSchedules } from './Schedules';
import { NewSessionDialog, SessionsTable } from './Sessions';
import { AgentAllowedSites } from './AgentPolicies';

const ISOLATION: Record<string, string> = {
  container: 'Container',
  'userspace-kernel': 'User-space kernel',
  microvm: 'MicroVM',
};

const isolation = (agent: Agent) => {
  const level = agent.spec.requirements?.isolation ?? 'userspace-kernel';
  return ISOLATION[level] ?? level;
};

/** The image an agent runs when the form leaves it empty: the reference agent of this repository. */
export const DEFAULT_AGENT_IMAGE = 'atalaya.local/reference-agent:dev';

const completeAgent = (spec: Spec): Spec => (spec.image ? spec : { image: DEFAULT_AGENT_IMAGE, ...spec });

/**
 * The model is chosen among the providers already configured and, once one is chosen, among its models.
 * Without permission to list providers (or before they arrive) both stay free text fields.
 */
function agentOverrides(providers: LiveList<ModelProvider>) {
  return (_namespace: string, spec: Spec): Record<string, FieldOverride> => {
    const listed = providers.state === 'live' || providers.items.length > 0;
    const chosen = (spec.model as { provider?: string } | undefined)?.provider;
    const provider = providers.items.find(item => item.metadata.name === chosen);
    return {
      image: {
        optional: true,
        placeholder: DEFAULT_AGENT_IMAGE,
        help: `Left empty, the agent runs the reference agent (${DEFAULT_AGENT_IMAGE}).`,
      },
      command: { help: 'Entrypoint of the agent container, one argument per line. Optional.' },
      model: { open: true },
      'model.provider': listed
        ? { options: providers.items.map(item => item.metadata.name).sort(), help: 'One of the model providers configured in the platform.' }
        : {},
      'model.name': provider
        ? { label: 'Model', options: provider.spec.models.map(model => model.name) }
        : listed
          ? { label: 'Model', options: [], help: 'Choose a provider first.' }
          : { label: 'Model' },
    };
  };
}

/** A model must be one its provider offers: changing the provider leaves the old choice behind. */
function checkAgent(providers: LiveList<ModelProvider>) {
  return (spec: Spec): Record<string, string> => {
    const model = spec.model as { provider?: string; name?: string } | undefined;
    if (!model?.provider || !model.name) return {};
    const provider = providers.items.find(item => item.metadata.name === model.provider);
    if (!provider || provider.spec.models.some(item => item.name === model.name)) return {};
    return { 'model.name': `Not a model of ${model.provider}` };
  };
}

export function AgentsView() {
  const host = useHost();
  const { namespace } = useNamespace();
  const agents = useKubeList<Agent>(RESOURCES.agents, namespace || undefined);
  const providers = useKubeList<ModelProvider>(RESOURCES.modelProviders);
  const [creating, setCreating] = React.useState(false);

  return (
    <Page
      title="Agents"
      description="Agent definitions: image, isolation level and what each one is allowed to use."
      badge={<LiveIndicator state={agents.state} />}
      namespaced
      actions={
        <Button variant="primary" onClick={() => setCreating(true)}>
          New agent
        </Button>
      }
    >
      {agents.error && agents.state === 'error' ? (
        <KubeErrorNotice error={agents.error} action={`list agents in ${namespace || 'all namespaces'}`} />
      ) : (
        <Section title={count(agents.items.length, 'agent')} flush>
          {agents.state === 'loading' ? (
            <Loading what="agents" />
          ) : (
            <DataTable
              caption="Agents"
              rows={[...agents.items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))}
              rowKey={a => `${a.metadata.namespace}/${a.metadata.name}`}
              empty={<EmptyState title="No agents">Define one with “New agent”.</EmptyState>}
              columns={[
                {
                  header: 'Agent',
                  cell: a => <Link to={`/agents/${a.metadata.namespace}/${a.metadata.name}`}>{a.metadata.name}</Link>,
                },
                { header: 'Namespace', cell: a => a.metadata.namespace },
                { header: 'Isolation', cell: isolation },
                { header: 'Model', cell: a => (a.spec.model ? `${a.spec.model.provider}/${a.spec.model.name}` : '—') },
                { header: 'Ready', cell: a => <ConditionBadge conditions={a.status?.conditions} type="Ready" /> },
                {
                  header: 'Egress enforced',
                  cell: a => <ConditionBadge conditions={a.status?.conditions} type="EgressEnforced" />,
                },
                {
                  header: 'Warm sandboxes',
                  numeric: true,
                  cell: a => `${a.status?.readySandboxes ?? 0} / ${a.spec.warmPool?.replicas ?? 0}`,
                },
                { header: 'Connectors', numeric: true, cell: a => a.status?.effectivePermissions?.length ?? 0 },
                { header: 'Age', cell: a => age(a.metadata.creationTimestamp) },
              ]}
            />
          )}
        </Section>
      )}
      {creating && (
        <ResourceDialog
          resource={RESOURCES.agents}
          title="New agent"
          what="the agent"
          labels
          overrides={agentOverrides(providers)}
          check={checkAgent(providers)}
          complete={completeAgent}
          onClose={() => setCreating(false)}
          onDone={created => host.navigate(`/agents/${created.metadata.namespace}/${created.metadata.name}`)}
        />
      )}
    </Page>
  );
}

export function AgentDetailView(props: { namespace: string; name: string }) {
  const { namespace, name } = props;
  const agents = useKubeList<Agent>(RESOURCES.agents, namespace);
  const sessions = useKubeList<AgentSession>(RESOURCES.sessions, namespace);
  const providers = useKubeList<ModelProvider>(RESOURCES.modelProviders);
  const host = useHost();
  const canEdit = useCanI('patch', RESOURCES.agents, namespace);
  const canDelete = useCanI('delete', RESOURCES.agents, namespace);
  const [starting, setStarting] = React.useState(false);
  const [open, setOpen] = React.useState<'edit' | 'delete'>();
  const agent = agents.items.find(a => a.metadata.name === name);
  const breadcrumb = (
    <>
      <Link to="/agents">Agents</Link> / {namespace}
    </>
  );

  if (agents.error && agents.state === 'error') {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        <KubeErrorNotice error={agents.error} action={`read agents in ${namespace}`} />
      </Page>
    );
  }
  if (!agent) {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        {agents.state === 'loading' ? (
          <Loading what="the agent" />
        ) : (
          <EmptyState title="Agent not found">
            There is no agent “{name}” in {namespace}.
          </EmptyState>
        )}
      </Page>
    );
  }

  const permissions = agent.status?.effectivePermissions ?? [];
  const own = sessions.items.filter(s => s.spec.agent === name);

  return (
    <Page
      title={name}
      breadcrumb={breadcrumb}
      badge={<LiveIndicator state={agents.state} />}
      actions={
        <>
          <Button variant="primary" onClick={() => setStarting(true)}>
            New session
          </Button>
          <Button
            disabled={canEdit === false}
            title={canEdit === false ? `Your account is not allowed to change agents in ${namespace}` : undefined}
            onClick={() => setOpen('edit')}
          >
            Edit agent
          </Button>
          <Button
            variant="danger"
            disabled={canDelete === false}
            title={canDelete === false ? `Your account is not allowed to delete agents in ${namespace}` : undefined}
            onClick={() => setOpen('delete')}
          >
            Delete agent
          </Button>
        </>
      }
    >
      <div className="at-grid">
        <Section title="Definition">
          <KeyValues
            items={[
              ['Image', <code key="i">{agent.spec.image}</code>],
              ['Command', agent.spec.command ? <code key="c">{agent.spec.command.join(' ')}</code> : undefined],
              ['Adapter', agent.spec.adapter],
              ['Model', agent.spec.model ? `${agent.spec.model.provider}/${agent.spec.model.name}` : undefined],
              ['Isolation', isolation(agent)],
              ['Warm sandboxes', `${agent.status?.readySandboxes ?? 0} ready of ${agent.spec.warmPool?.replicas ?? 0}`],
              ['Labels', <Chips key="l" values={Object.entries(agent.metadata.labels ?? {}).map(([k, v]) => `${k}=${v}`)} />],
              ['Created', `${age(agent.metadata.creationTimestamp)} ago`],
            ]}
          />
        </Section>
        <Section title="Conditions" flush>
          <Conditions conditions={agent.status?.conditions} />
        </Section>
      </div>

      <Section
        title="Effective permissions"
        flush
        footer={<Link to={`/policies/${namespace}/${name}`}>See and change everything this agent is allowed in Policies</Link>}
      >
        <DataTable
          caption="Effective permissions"
          rows={permissions}
          rowKey={p => p.connector}
          empty={
            <EmptyState title="No connector reachable">
              No ConnectorGrant selects this agent, or the operator has not computed its permissions yet. Without a
              grant, every tool call is denied.
            </EmptyState>
          }
          columns={[
            { header: 'Connector', cell: p => <code>{p.connector}</code> },
            { header: 'Allowed tools', cell: p => <Chips values={p.tools} empty="none" /> },
            {
              header: 'Need approval',
              cell: p =>
                p.approvalRequired && p.approvalRequired.length > 0 ? (
                  <span className="at-chips">
                    {p.approvalRequired.map(tool => (
                      <Badge key={tool} tone="warning">
                        {tool}
                      </Badge>
                    ))}
                  </span>
                ) : (
                  <span className="at-muted">none</span>
                ),
            },
            {
              header: 'Denied',
              cell: p =>
                p.denied && p.denied.length > 0 ? (
                  <span className="at-chips">
                    {p.denied.map(tool => (
                      <Badge key={tool} tone="danger">
                        {tool}
                      </Badge>
                    ))}
                  </span>
                ) : (
                  <span className="at-muted">none</span>
                ),
            },
            { header: 'Granted by', cell: p => <Chips values={p.grants} /> },
          ]}
        />
        {agent.status?.policies !== undefined && (
          <p className="at-help at-filter-note">
            Agent policies bound to it: {agent.status.policies.length > 0 ? agent.status.policies.join(', ') : 'none'}. A denial in any of
            them, or in a grant, wins over every allow.
          </p>
        )}
      </Section>

      <Section title={`Sessions (${own.length})`} flush>
        {sessions.error && sessions.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={sessions.error} action={`list sessions in ${namespace}`} />
          </div>
        ) : (
          <SessionsTable
            sessions={own}
            showAgent={false}
            empty={<EmptyState title="This agent has no sessions" />}
          />
        )}
      </Section>
      <AgentSchedules namespace={namespace} agent={name} />

      <AgentAllowedSites agent={agent} />
      {starting && <NewSessionDialog agent={name} namespace={namespace} onClose={() => setStarting(false)} />}
      {open === 'edit' && (
        <ResourceDialog
          resource={RESOURCES.agents}
          existing={agent}
          title={`Edit agent ${name}`}
          what="the agent"
          labels
          overrides={agentOverrides(providers)}
          check={checkAgent(providers)}
          complete={completeAgent}
          onClose={() => setOpen(undefined)}
          onDone={() => setOpen(undefined)}
        />
      )}
      {open === 'delete' && (
        <DeleteDialog
          resource={RESOURCES.agents}
          object={agent}
          consequence={`Its warm sandboxes are removed and no new session can start with it. It has ${count(own.length, 'session')}.`}
          onClose={() => setOpen(undefined)}
          onDeleted={() => host.navigate('/agents')}
        />
      )}
    </Page>
  );
}
