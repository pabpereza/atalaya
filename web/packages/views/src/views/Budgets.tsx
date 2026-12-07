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

// Budgets, in the Policies view (and the Usage view, which shows what they
// counted): how much the selected agents of a namespace may spend on models per
// period. The same editor serves both views.

import React from 'react';
import { CustomFields, ResourceActions, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride, FormValue } from '../forms/SchemaForm';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { agentLabels, matchesSelector, onlyAgent } from '../kube/selector';
import { Agent, Budget, LabelSelector, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Badge, Button, DataTable, EmptyState, KubeErrorNotice, Loading, Notice, Section } from '../ui/components';
import { euros, number } from '../ui/format';
import { AgentScope, checkAgentScope, ScopeMode, scopeOf, scopeText } from './Scope';

export const BUDGET_OVERRIDES: Record<string, FieldOverride> = {
  'limits.costEUR': { label: 'Cost (EUR)', placeholder: '5.00' },
  'limits.tokens': { help: 'Input plus output tokens in the period.' },
  alertThresholds: { help: 'Percentages of the limits to alert at, one per line.' },
  agentSelector: { open: true, label: 'Agent selector', help: 'Agents of the namespace the budget applies to, by label.' },
};

/** Whether a budget limits an agent: same namespace, and its selector (omitted: every agent) matches. */
export const budgetSelects = (budget: Budget, agent: Agent) =>
  budget.metadata.namespace === agent.metadata.namespace &&
  (!budget.spec.agentSelector || matchesSelector(budget.spec.agentSelector, agentLabels(agent)));

const PER: Record<string, string> = { Daily: 'day', Weekly: 'week', Monthly: 'month' };

const limitsText = (budget: Budget) =>
  [
    budget.spec.limits?.tokens !== undefined ? `${number(budget.spec.limits.tokens)} tokens` : undefined,
    budget.spec.limits?.costEUR !== undefined ? euros(budget.spec.limits.costEUR) : undefined,
  ]
    .filter(Boolean)
    .join(' · ') || '—';

function useBudgetCustomization(budget: Budget | undefined, initialSelector: LabelSelector | undefined, agents: Agent[]) {
  const [mode, setMode] = React.useState<ScopeMode>(() => scopeOf(budget ? budget.spec.agentSelector : initialSelector));
  return {
    controlled: mode === 'labels' ? [] : ['agentSelector'],
    custom: (fields: CustomFields) => <AgentScope {...fields} mode={mode} onMode={setMode} agents={agents} what="The budget" />,
    check: (spec: Record<string, FormValue>) => checkAgentScope(mode, spec),
  };
}

/** Create or change a budget. */
export function BudgetDialog(props: {
  existing?: Budget;
  initial?: Record<string, FormValue>;
  initialName?: string;
  namespace?: string;
  title?: string;
  note?: React.ReactNode;
  onClose(): void;
  onDone(budget: Budget): void;
}) {
  const selected = useNamespace().namespace;
  const agents = useKubeList<Agent>(RESOURCES.agents, props.existing?.metadata.namespace ?? props.namespace ?? (selected || undefined));
  const customization = useBudgetCustomization(props.existing, props.initial?.agentSelector as LabelSelector | undefined, agents.items);
  return (
    <ResourceDialog
      resource={RESOURCES.budgets}
      existing={props.existing}
      title={props.title ?? (props.existing ? `Edit Budget ${props.existing.metadata.name}` : 'New budget')}
      what="the budget"
      initial={props.initial}
      initialName={props.initialName}
      namespace={props.namespace}
      note={props.note}
      overrides={BUDGET_OVERRIDES}
      {...customization}
      onClose={props.onClose}
      onDone={created => props.onDone(created as Budget)}
    />
  );
}

/** Edit and Delete of a budget in a list. */
export function BudgetActions(props: { budget: Budget; agents: Agent[] }) {
  const customization = useBudgetCustomization(props.budget, undefined, props.agents);
  return (
    <ResourceActions
      resource={RESOURCES.budgets}
      object={props.budget}
      what="the budget"
      overrides={BUDGET_OVERRIDES}
      {...customization}
      consequence="The agents it selects are no longer limited by it, and what it counted this period is lost."
    />
  );
}

/** The budgets of the namespaces in sight: who each limits, and how much. */
export function BudgetsPanel(props: { budgets: LiveList<Budget>; agents: LiveList<Agent>; scope: string }) {
  const { budgets, agents } = props;
  const canCreate = useCanI('create', RESOURCES.budgets, props.scope || undefined);
  const [creating, setCreating] = React.useState(false);
  return (
    <Section
      title={`Budgets (${budgets.items.length})`}
      note="What agents may spend on models; the Usage view shows what they spent"
      flush
      actions={
        <Button
          disabled={canCreate === false}
          title={canCreate === false ? `Your account is not allowed to create budgets${props.scope ? ` in ${props.scope}` : ''}` : undefined}
          onClick={() => setCreating(true)}
        >
          New budget
        </Button>
      }
    >
      {budgets.error && budgets.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={budgets.error} action={`list budgets in ${props.scope || 'all namespaces'}`} />
        </div>
      ) : budgets.state === 'loading' ? (
        <Loading what="budgets" />
      ) : (
        <DataTable
          caption="Budgets"
          rows={[...budgets.items].sort((a, b) => `${a.metadata.namespace}/${a.metadata.name}`.localeCompare(`${b.metadata.namespace}/${b.metadata.name}`))}
          rowKey={b => `${b.metadata.namespace}/${b.metadata.name}`}
          empty={<EmptyState title="No budgets">Without a Budget, model usage is not limited.</EmptyState>}
          columns={[
            { header: 'Budget', cell: b => <code>{b.metadata.name}</code> },
            { header: 'Namespace', cell: b => <span className="at-nowrap">{b.metadata.namespace}</span> },
            { header: 'Who', cell: b => scopeText(b.spec.agentSelector) },
            { header: 'Limits', cell: limitsText },
            { header: 'Period', cell: b => b.spec.period ?? 'Monthly' },
            { header: 'Shared', cell: b => (b.spec.scope === 'Shared' ? 'Shared by all' : 'Per agent') },
            { header: 'When exceeded', cell: b => (b.spec.onExceeded === 'Pause' ? 'Pause sessions' : 'Deny calls') },
            { header: 'Actions', cell: b => <BudgetActions budget={b} agents={agents.items} /> },
          ]}
        />
      )}
      {creating && <BudgetDialog namespace={props.scope || undefined} onClose={() => setCreating(false)} onDone={() => setCreating(false)} />}
    </Section>
  );
}

/** The budgets that limit an agent, with what it spent of each, for the agent-centric view. */
export function AgentBudgets(props: { agent: Agent; budgets: LiveList<Budget>; agents: Agent[] }) {
  const { agent, budgets } = props;
  const canCreate = useCanI('create', RESOURCES.budgets, agent.metadata.namespace);
  const [adding, setAdding] = React.useState(false);
  const own = budgets.items.filter(b => budgetSelects(b, agent));
  return (
    <Section
      title={`Budgets (${own.length})`}
      note="Model spending limits that apply to it"
      flush
      actions={
        <Button
          disabled={canCreate === false}
          title={canCreate === false ? `Your account is not allowed to create budgets in ${agent.metadata.namespace}` : undefined}
          onClick={() => setAdding(true)}
        >
          Add a budget for this agent only
        </Button>
      }
    >
      {budgets.error && budgets.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={budgets.error} action={`list budgets in ${agent.metadata.namespace}`} />
        </div>
      ) : budgets.state === 'loading' ? (
        <Loading what="budgets" />
      ) : (
        <DataTable
          caption={`Budgets that limit ${agent.metadata.name}`}
          rows={own}
          rowKey={b => b.metadata.name}
          empty={<EmptyState title="No budget limits it">Its model usage is not limited.</EmptyState>}
          columns={[
            { header: 'From budget', cell: b => <code>{b.metadata.name}</code> },
            { header: 'Who', cell: b => scopeText(b.spec.agentSelector) },
            { header: 'Limits', cell: b => `${limitsText(b)} per ${PER[b.spec.period ?? 'Monthly']}` },
            {
              header: 'Spent',
              cell: b => {
                const used = b.status?.usage?.find(u => u.agent === agent.metadata.name);
                if (!used) return <span className="at-muted">nothing counted yet</span>;
                return (
                  <>
                    {number(used.tokens)} tokens · {euros(used.costEUR)}{' '}
                    {used.exceeded && <Badge tone="danger">Exceeded</Badge>}
                  </>
                );
              },
            },
            { header: 'Actions', cell: b => <BudgetActions budget={b} agents={props.agents} /> },
          ]}
        />
      )}
      {adding && (
        <BudgetDialog
          title={`Budget for ${agent.metadata.name}`}
          namespace={agent.metadata.namespace}
          initial={{ agentSelector: onlyAgent(agent.metadata.name) as FormValue }}
          initialName={`${agent.metadata.name}-budget`}
          note={<Notice title="Only this agent">The budget limits {agent.metadata.name} alone. Set its limits.</Notice>}
          onClose={() => setAdding(false)}
          onDone={() => setAdding(false)}
        />
      )}
    </Section>
  );
}
