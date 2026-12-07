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
import { useBff } from '../bff/hooks';
import { TimeRange } from '../bff/types';
import { useKubeList } from '../kube/hooks';
import { Agent, Budget, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Chart, timeSeriesOption, usePalette } from '../ui/Chart';
import {
  Badge,
  BffContent,
  Button,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  Loading,
  Page,
  RangeSelect,
  Section,
  StatCard,
} from '../ui/components';
import { dateTime, euros, number } from '../ui/format';
import { BudgetActions, BudgetDialog } from './Budgets';

function Meter(props: { used: number; limit: number; label: string }) {
  const ratio = props.limit > 0 ? props.used / props.limit : 0;
  const percent = Math.round(ratio * 100);
  return (
    <div
      className="at-meter"
      data-tone={ratio >= 1 ? 'danger' : ratio >= 0.8 ? 'warning' : undefined}
      role="meter"
      aria-label={props.label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.min(percent, 100)}
      aria-valuetext={`${percent}%`}
      title={`${percent}%`}
    >
      <span style={{ width: `${Math.min(percent, 100)}%` }} />
    </div>
  );
}

interface BudgetRow {
  key: string;
  budget: Budget;
  agent?: string;
  tokens?: number;
  costEUR?: string;
  exceeded?: boolean;
}

export function UsageView() {
  const { namespace } = useNamespace();
  const palette = usePalette();
  const [range, setRange] = React.useState<TimeRange>('24h');
  const [creating, setCreating] = React.useState(false);
  const params = { namespace: namespace || undefined, range };
  const budgets = useKubeList<Budget>(RESOURCES.budgets, namespace || undefined);
  const agents = useKubeList<Agent>(RESOURCES.agents, namespace || undefined);
  const usage = useBff(bff => bff.query('usage.by-agent', params), [namespace, range]);
  const series = useBff(bff => bff.query('usage.tokens.timeseries', params), [namespace, range]);

  // One row per agent the budget reports usage for; a budget nobody has spent from still shows.
  const rows: BudgetRow[] = budgets.items.flatMap(budget => {
    const id = `${budget.metadata.namespace}/${budget.metadata.name}`;
    const used = budget.status?.usage ?? [];
    if (used.length === 0) return [{ key: id, budget }];
    return used.map(u => ({ key: `${id}/${u.agent ?? ''}`, budget, ...u }));
  });

  return (
    <Page
      title="Usage"
      description="Tokens and cost of the model calls, against the budgets that limit them."
      namespaced
      actions={<RangeSelect value={range} onChange={setRange} />}
    >
      {usage.data && usage.data.items.length > 0 && (
        <div className="at-stats">
          <StatCard
            label="Tokens"
            value={number(usage.data.items.reduce((sum, u) => sum + u.inputTokens + u.outputTokens, 0))}
            hint={`${number(usage.data.items.reduce((sum, u) => sum + u.inputTokens, 0))} in · ${number(usage.data.items.reduce((sum, u) => sum + u.outputTokens, 0))} out`}
            tone="info"
          />
          <StatCard label="Cost" value={euros(usage.data.items.reduce((sum, u) => sum + (Number(u.costEUR) || 0), 0))} hint="of the model calls in the period" />
          <StatCard label="Agents calling models" value={new Set(usage.data.items.map(u => `${u.namespace}/${u.agent}`)).size} />
          {budgets.state === 'live' && (
            <StatCard
              label="Budgets exceeded"
              value={`${budgets.items.filter(b => b.status?.usage?.some(u => u.exceeded)).length} / ${budgets.items.length}`}
              tone={budgets.items.some(b => b.status?.usage?.some(u => u.exceeded)) ? 'danger' : undefined}
            />
          )}
        </div>
      )}

      <Section title="Budgets" flush actions={<Button onClick={() => setCreating(true)}>New budget</Button>}>
        {budgets.error && budgets.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={budgets.error} action={`list budgets in ${namespace || 'all namespaces'}`} />
          </div>
        ) : budgets.state === 'loading' ? (
          <Loading what="budgets" />
        ) : (
          <DataTable
            caption="Budgets"
            rows={rows}
            rowKey={r => r.key}
            empty={<EmptyState title="No budgets">Without a Budget, model usage is not limited.</EmptyState>}
            columns={[
              { header: 'Budget', cell: r => <span className="at-id">{`${r.budget.metadata.namespace}/${r.budget.metadata.name}`}</span> },
              { header: 'Agent', cell: r => r.agent ?? (r.budget.spec.scope === 'Shared' ? 'shared' : '—') },
              { header: 'Period', cell: r => r.budget.spec.period ?? 'Monthly' },
              {
                header: 'Tokens',
                cell: r => {
                  const limit = r.budget.spec.limits?.tokens;
                  if (limit === undefined) return number(r.tokens);
                  return (
                    <>
                      {number(r.tokens ?? 0)} / {number(limit)}
                      <Meter used={r.tokens ?? 0} limit={limit} label="Tokens used of the budget" />
                    </>
                  );
                },
              },
              {
                header: 'Cost',
                cell: r => {
                  const limit = r.budget.spec.limits?.costEUR;
                  if (limit === undefined) return euros(r.costEUR);
                  return (
                    <>
                      {euros(r.costEUR ?? 0)} / {euros(limit)}
                      <Meter used={Number(r.costEUR ?? 0)} limit={Number(limit)} label="Cost of the budget spent" />
                    </>
                  );
                },
              },
              {
                header: 'State',
                cell: r =>
                  r.exceeded ? (
                    <Badge tone="danger" dot>
                      Exceeded: {r.budget.spec.onExceeded === 'Pause' ? 'sessions paused' : 'calls denied'}
                    </Badge>
                  ) : (
                    <Badge tone="success" dot>
                      Within budget
                    </Badge>
                  ),
              },
              { header: 'Period start', cell: r => dateTime(r.budget.status?.periodStart) },
              {
                header: 'Actions',
                cell: r => (
                  <BudgetActions budget={r.budget} agents={agents.items} />
                ),
              },
            ]}
          />
        )}
      </Section>

      <Section title="Tokens over time">
        <BffContent result={series} what="usage data">
          {data => <Chart label="Tokens used over time, by agent" height={240} option={timeSeriesOption(data, palette, 'line', range)} />}
        </BffContent>
      </Section>

      <Section title="Usage by agent and model" flush>
        <BffContent result={usage} what="usage data">
          {data => (
            <DataTable
              caption="Usage by agent and model"
              rows={data.items}
              rowKey={u => `${u.namespace}/${u.agent}/${u.model}`}
              empty={<EmptyState title="No model calls in this period" />}
              columns={[
                { header: 'Agent', cell: u => <Link to={`/agents/${u.namespace}/${u.agent}`}>{u.agent}</Link> },
                { header: 'Namespace', cell: u => u.namespace },
                { header: 'Model', cell: u => <span className="at-id">{u.model}</span> },
                { header: 'Input tokens', numeric: true, cell: u => number(u.inputTokens) },
                { header: 'Output tokens', numeric: true, cell: u => number(u.outputTokens) },
                { header: 'Cost', numeric: true, cell: u => euros(u.costEUR) },
              ]}
            />
          )}
        </BffContent>
      </Section>
      {creating && (
        <BudgetDialog onClose={() => setCreating(false)} onDone={() => setCreating(false)} />
      )}
    </Page>
  );
}
