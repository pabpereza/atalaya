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
import { BffForbiddenError, BffUnavailableError, Decision, TimeRange } from '../bff/types';
import { useHost } from '../host';
import { useNamespace } from '../namespace';
import { barsHeight, breakdownOption, Chart, largest, timeSeriesOption, usePalette } from '../ui/Chart';
import { Badge, BffContent, DataTable, EmptyState, Link, Page, RangeSelect, Section, StatCard, Tone } from '../ui/components';
import { dateTime, whole } from '../ui/format';

const DECISION: Record<Decision['decision'], { label: string; tone: Tone }> = {
  allow: { label: 'Allowed', tone: 'success' },
  deny: { label: 'Denied', tone: 'danger' },
  approval: { label: 'Approval required', tone: 'warning' },
};

export function DecisionBadge(props: { decision: Decision['decision'] | undefined }) {
  if (!props.decision) return <span className="at-muted">—</span>;
  const { label, tone } = DECISION[props.decision] ?? { label: props.decision, tone: 'neutral' as Tone };
  return (
    <Badge tone={tone} dot>
      {label}
    </Badge>
  );
}

const total = (points: [number, number][]) => points.reduce((sum, [, value]) => sum + value, 0);

export function SecurityView() {
  const { namespace } = useNamespace();
  const palette = usePalette();
  const [range, setRange] = React.useState<TimeRange>('24h');
  const [kind, setKind] = React.useState<'' | 'tool' | 'egress'>('');
  const [decision, setDecision] = React.useState<'' | Decision['decision']>('deny');
  const params = { namespace: namespace || undefined, range };

  const series = useBff(bff => bff.query('security.decisions.timeseries', params), [namespace, range]);
  const byAgent = useBff(bff => bff.query('security.denials.by-agent', params), [namespace, range]);
  const byRule = useBff(bff => bff.query('security.denials.by-rule', params), [namespace, range]);
  const decisions = useBff(
    bff => bff.decisions({ namespace: namespace || undefined, kind: kind || undefined, decision: decision || undefined, limit: 100 }),
    [namespace, kind, decision]
  );

  // New decisions arrive over the BFF's event stream and go on top of the list.
  const { bff } = useHost();
  const [fresh, setFresh] = React.useState<Decision[]>([]);
  React.useEffect(() => {
    setFresh([]);
    let stopped = false;
    let close: (() => void) | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const follow = () => {
      close = bff.streamDecisions(
        { namespace: namespace || undefined, kind: kind || undefined, decision: decision || undefined },
        {
          onEvent: event => !stopped && setFresh(previous => [event, ...previous].slice(0, 100)),
          // Without a stream the table still shows the last query. A stream that drops (proxies and the API
          // server close long requests) is opened again; one the user may not read is not.
          onError: failure => {
            if (stopped || failure instanceof BffForbiddenError || failure instanceof BffUnavailableError) return;
            timer = setTimeout(follow, 5000);
          },
        }
      );
    };
    follow();
    return () => {
      stopped = true;
      close?.();
      if (timer) clearTimeout(timer);
    };
  }, [bff, namespace, kind, decision]);

  const count = (name: string) => {
    const found = series.data?.series.find(s => s.name === name);
    return found ? whole(total(found.points)) : '—';
  };
  const course = (name: string) => series.data?.series.find(s => s.name === name)?.points.map(([, value]) => value);
  const TOP = 8;

  return (
    <Page
      title="Security"
      description="What the policies decided: tool calls judged by the decision service and connections judged by the egress proxy."
      namespaced
      actions={<RangeSelect value={range} onChange={setRange} />}
    >
      <div className="at-stats">
        <StatCard label="Allowed" value={count('allow')} tone="success" hint="tool calls and connections" spark={course('allow')} />
        <StatCard label="Denied" value={count('deny')} tone="danger" hint="blocked by a policy" spark={course('deny')} />
        <StatCard label="Sent to approval" value={count('approval')} tone="warning" hint="held for a person" spark={course('approval')} />
      </div>

      <Section title="Decisions over time">
        <BffContent result={series} what="policy decisions">
          {data => <Chart label="Policy decisions over time, by outcome" option={timeSeriesOption(data, palette, 'bar', range)} />}
        </BffContent>
      </Section>

      <div className="at-grid">
        {(
          [
            ['Denials by agent', byAgent, 'denials by agent', 'agents'],
            ['Denials by rule', byRule, 'denials by rule', 'rules'],
          ] as const
        ).map(([title, result, what, things]) => {
          // The ones that deny the most; the table below has every decision.
          const top = result.data ? largest(result.data.items, TOP) : undefined;
          return (
            <Section key={title} title={title} note={top && top.total > TOP ? `The ${TOP} with most, of ${top.total} ${things}` : undefined}>
              <BffContent result={result} what={what}>
                {data =>
                  data.items.length === 0 ? (
                    <EmptyState title="No denials in this period" />
                  ) : (
                    <Chart label={title} height={barsHeight(Math.min(data.items.length, TOP))} option={breakdownOption(largest(data.items, TOP).items, palette)} />
                  )
                }
              </BffContent>
            </Section>
          );
        })}
      </div>

      <Section
        title="Recent decisions"
        flush
        actions={
          <div className="at-toolbar">
            <label>
              Kind
              <select className="at-select" value={kind} onChange={event => setKind(event.target.value as typeof kind)}>
                <option value="">Tools and egress</option>
                <option value="tool">Tool calls</option>
                <option value="egress">Egress</option>
              </select>
            </label>
            <label>
              Outcome
              <select
                className="at-select"
                value={decision}
                onChange={event => setDecision(event.target.value as typeof decision)}
              >
                <option value="">Any</option>
                <option value="deny">Denied</option>
                <option value="approval">Approval required</option>
                <option value="allow">Allowed</option>
              </select>
            </label>
          </div>
        }
      >
        <BffContent result={decisions} what="recent decisions">
          {data => (
            <DataTable
              caption="Recent decisions"
              rows={[...fresh.filter(f => !data.some(d => d.id === f.id)), ...data]}
              rowKey={d => d.id}
              empty={<EmptyState title="No decision matches the filter" />}
              columns={[
                { header: 'Time', cell: d => <span className="at-id">{dateTime(d.time)}</span> },
                { header: 'Kind', cell: d => (d.kind === 'tool' ? 'Tool call' : 'Egress') },
                { header: 'Outcome', cell: d => <DecisionBadge decision={d.decision} /> },
                { header: 'Agent', cell: d => <Link to={`/agents/${d.namespace}/${d.agent}`}>{d.agent}</Link> },
                { header: 'Target', cell: d => <code className="at-nowrap">{d.target}</code> },
                { header: 'Rule', cell: d => (d.policyId ? <code>{d.policyId}</code> : '—') },
                { header: 'Reason', cell: d => d.message ?? d.reason ?? '—' },
                {
                  header: 'Session',
                  cell: d => (d.session ? <Link to={`/sessions/${d.namespace}/${d.session}`}>{d.session}</Link> : '—'),
                },
              ]}
            />
          )}
        </BffContent>
      </Section>
    </Page>
  );
}
