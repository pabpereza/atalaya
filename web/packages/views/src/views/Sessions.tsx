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
import { ResourceDialog } from '../forms/ResourceDialog';
import { useHost } from '../host';
import { useKubeList } from '../kube/hooks';
import { Agent, AgentSession, RESOURCES, SessionPhase } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Button,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Page,
  PhaseBadge,
  Section,
  Segmented,
} from '../ui/components';
import { age, count } from '../ui/format';

/** Phases in which a session waits for a person or has gone wrong. */
export const ATTENTION_PHASES: SessionPhase[] = ['AwaitingInput', 'AwaitingApproval', 'Paused', 'Failed'];

export const needsAttention = (session: AgentSession) =>
  ATTENTION_PHASES.includes(session.status?.phase as SessionPhase);

export const sessionPath = (session: AgentSession) =>
  `/sessions/${session.metadata.namespace}/${session.metadata.name}`;

const newestFirst = (a: AgentSession, b: AgentSession) =>
  (b.metadata.creationTimestamp ?? '').localeCompare(a.metadata.creationTimestamp ?? '');

export function SessionsTable(props: {
  sessions: AgentSession[];
  showAgent?: boolean;
  /** For a narrow place: without the sandbox, which the session's own page has. */
  brief?: boolean;
  empty: React.ReactNode;
}) {
  return (
    <DataTable
      caption="Sessions"
      rows={[...props.sessions].sort(newestFirst)}
      rowKey={s => `${s.metadata.namespace}/${s.metadata.name}`}
      empty={props.empty}
      columns={[
        {
          header: 'Session',
          cell: s => (
            <Link to={sessionPath(s)} className="at-id">
              {s.metadata.name}
            </Link>
          ),
        },
        { header: 'Namespace', cell: s => <span className="at-nowrap">{s.metadata.namespace}</span> },
        ...(props.showAgent === false
          ? []
          : [
              {
                header: 'Agent',
                cell: (s: AgentSession) => <Link to={`/agents/${s.metadata.namespace}/${s.spec.agent}`}>{s.spec.agent}</Link>,
              },
            ]),
        { header: 'Phase', cell: s => <PhaseBadge phase={s.status?.phase} /> },
        {
          header: 'Waiting for',
          cell: s => {
            // The operator mirrors the undecided approvals in the session's status.
            const pending = s.status?.pendingApprovals ?? [];
            if (pending.length > 0) {
              const tools = [...new Set(pending.map(p => p.tool).filter(Boolean))].join(', ');
              return <strong>{`${pending.length} approval${pending.length > 1 ? 's' : ''}${tools ? `: ${tools}` : ''}`}</strong>;
            }
            if (s.status?.phase === 'AwaitingApproval') return <strong>Approval</strong>;
            if (s.status?.phase === 'AwaitingInput') return <strong>Your answer</strong>;
            return <span className="at-muted">—</span>;
          },
        },
        ...(props.brief
          ? []
          : [{ header: 'Sandbox', cell: (s: AgentSession) => (s.status?.sandbox ? <span className="at-id">{s.status.sandbox}</span> : '—') }]),
        { header: 'Age', numeric: true, cell: s => age(s.metadata.creationTimestamp) },
      ]}
    />
  );
}

export function NewSessionDialog(props: { agent?: string; namespace?: string; onClose(): void }) {
  const host = useHost();
  const selected = useNamespace().namespace;
  const agents = useKubeList<Agent>(RESOURCES.agents, props.namespace ?? (selected || undefined));
  return (
    <ResourceDialog
      resource={RESOURCES.sessions}
      // Cancelling is an action on a running session, not something to create one with.
      hidden={['cancelRequested']}
      title="New session"
      what="the session"
      initial={props.agent ? { agent: props.agent } : undefined}
      namespace={props.namespace}
      overrides={namespace => {
        // The schema only says "a string": offer the agents of the chosen namespace when the user may list them.
        const names = agents.items.filter(agent => agent.metadata.namespace === namespace).map(agent => agent.metadata.name);
        return {
          agent: {
            options: names.length > 0 ? names.sort() : undefined,
            help: 'Agent that runs the session. It must be in the same namespace.',
          },
          input: { multiline: true, label: 'First message', placeholder: 'What should the agent do?' },
        };
      }}
      generateName={spec => `${String(spec.agent ?? 'session')}-`}
      onClose={props.onClose}
      onDone={created => host.navigate(`/sessions/${created.metadata.namespace}/${created.metadata.name}`)}
    />
  );
}

/** The phases of a session, gathered by what they mean to who looks at the list. */
const PHASE_GROUPS = {
  all: { label: 'All', phases: undefined },
  active: { label: 'Active', phases: ['Pending', 'Working'] },
  waiting: { label: 'Waiting', phases: ['AwaitingInput', 'AwaitingApproval', 'Paused'] },
  completed: { label: 'Completed', phases: ['Completed'] },
  failed: { label: 'Failed', phases: ['Failed'] },
  cancelled: { label: 'Cancelled', phases: ['Cancelled'] },
} satisfies Record<string, { label: string; phases: SessionPhase[] | undefined }>;

type PhaseGroup = keyof typeof PHASE_GROUPS;

const inGroup = (session: AgentSession, group: PhaseGroup) => {
  const phases: SessionPhase[] | undefined = PHASE_GROUPS[group].phases;
  return !phases || phases.includes(session.status?.phase ?? 'Pending');
};

export function SessionsView() {
  const { namespace } = useNamespace();
  const sessions = useKubeList<AgentSession>(RESOURCES.sessions, namespace || undefined);
  const [onlyAttention, setOnlyAttention] = React.useState(false);
  const [group, setGroup] = React.useState<PhaseGroup>('all');
  const [text, setText] = React.useState('');
  const [creating, setCreating] = React.useState(false);

  const attention = sessions.items.filter(needsAttention).length;
  const query = text.trim().toLowerCase();
  const shown = sessions.items
    .filter(session => !onlyAttention || needsAttention(session))
    .filter(session => inGroup(session, group))
    .filter(
      session =>
        !query ||
        session.metadata.name.toLowerCase().includes(query) ||
        session.spec.agent.toLowerCase().includes(query) ||
        (session.status?.phase ?? '').toLowerCase().includes(query)
    );

  return (
    <Page
      title="Sessions"
      description="Working sessions of the agents, each in its own sandbox. The list updates as they change."
      badge={<LiveIndicator state={sessions.state} />}
      namespaced
      actions={
        <Button variant="primary" onClick={() => setCreating(true)}>
          New session
        </Button>
      }
    >
      {sessions.error && sessions.state === 'error' ? (
        <KubeErrorNotice error={sessions.error} action={`list sessions in ${namespace || 'all namespaces'}`} />
      ) : (
        <Section
          title={`${shown.length} of ${count(sessions.items.length, 'session')}`}
          flush
          actions={
            <div className="at-toolbar">
              <Segmented<PhaseGroup>
                label="Filter by phase"
                value={group}
                onChange={setGroup}
                options={(Object.keys(PHASE_GROUPS) as PhaseGroup[]).map(key => ({
                  value: key,
                  label: PHASE_GROUPS[key].label,
                  count: sessions.items.filter(session => inGroup(session, key)).length,
                }))}
              />
              <label className="at-check">
                <input type="checkbox" checked={onlyAttention} onChange={event => setOnlyAttention(event.target.checked)} />
                Need attention ({attention})
              </label>
              <label>
                Filter
                <input
                  className="at-input"
                  type="search"
                  value={text}
                  placeholder="name, agent or phase"
                  onChange={event => setText(event.target.value)}
                />
              </label>
            </div>
          }
        >
          {sessions.state === 'loading' ? (
            <Loading what="sessions" />
          ) : (
            <SessionsTable
              sessions={shown}
              empty={
                sessions.items.length === 0 ? (
                  <EmptyState title="No sessions">Start one with “New session”.</EmptyState>
                ) : (
                  <EmptyState title="No session matches the filter" />
                )
              }
            />
          )}
        </Section>
      )}
      {creating && <NewSessionDialog onClose={() => setCreating(false)} />}
    </Page>
  );
}
