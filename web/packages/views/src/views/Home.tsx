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
import { BffResult } from '../bff/hooks';
import { Decision, TimeSeries } from '../bff/types';
import { useKubeList } from '../kube/hooks';
import { Agent, AgentSession, Connector, RESOURCES, ToolApproval } from '../kube/types';
import { useNamespace } from '../namespace';
import { Chart, timeSeriesOption, usePalette } from '../ui/Chart';
import { BffContent, EmptyState, KubeErrorNotice, Link, Page, Section, StatCard } from '../ui/components';
import { age, clock, count, whole } from '../ui/format';
import { BlockIcon, CheckIcon, EgressIcon, GlobeIcon, HoldIcon, KeyIcon, SandboxIcon, ToolIcon } from '../ui/icons';
import { approvalPhase } from './Approvals';
import { needsAttention, SessionsTable } from './Sessions';

const ACTIVE = ['Pending', 'Working', 'AwaitingInput', 'AwaitingApproval', 'Paused'];

const DAY_MS = 24 * 3600 * 1000;

/** How many of the latest tool decisions and credential uses the overview asks the backend for. */
const SAMPLE = 200;

const ISOLATION: Record<string, string> = {
  container: 'container',
  'userspace-kernel': 'user-space kernel',
  microvm: 'microVM',
};

const sum = (series: TimeSeries | undefined, name: string): number | undefined => {
  const found = series?.series.find(s => s.name === name);
  return found ? found.points.reduce((total, [, value]) => total + value, 0) : undefined;
};

/** One series per interval, oldest first: what a sparkline draws. */
const course = (series: TimeSeries | undefined, ...names: string[]): number[] | undefined => {
  const found = (series?.series ?? []).filter(s => names.includes(s.name));
  if (found.length === 0) return undefined;
  const totals = new Map<number, number>();
  for (const s of found) for (const [time, value] of s.points) totals.set(time, (totals.get(time) ?? 0) + value);
  return [...totals.entries()].sort((a, b) => a[0] - b[0]).map(([, value]) => value);
};

type Verdict = 'allow' | 'deny' | 'hold';

const VERDICT: Record<Verdict, { label: string; icon: React.ReactNode }> = {
  allow: { label: 'allowed', icon: <CheckIcon size={12} /> },
  deny: { label: 'denied', icon: <BlockIcon size={12} /> },
  hold: { label: 'held', icon: <HoldIcon size={12} /> },
};

/** The counts of a layer, and their shares of the total as one bar. Only the counts that are known are drawn. */
function Verdicts(props: { counts: Partial<Record<Verdict, number>>; labels?: Partial<Record<Verdict, string>> }) {
  const known = (Object.keys(VERDICT) as Verdict[]).filter(verdict => props.counts[verdict] !== undefined);
  const total = known.reduce((all, verdict) => all + (props.counts[verdict] ?? 0), 0);
  return (
    <>
      <dl className="at-counts">
        {known.map(verdict => (
          <div className="at-count" data-verdict={verdict} key={verdict}>
            <dt>
              {VERDICT[verdict].icon}
              {props.labels?.[verdict] ?? VERDICT[verdict].label}
            </dt>
            <dd>{whole(props.counts[verdict])}</dd>
          </div>
        ))}
      </dl>
      {total > 0 && (
        <div className="at-share" aria-hidden="true">
          {known
            .filter(verdict => (props.counts[verdict] ?? 0) > 0)
            .map(verdict => (
              <span key={verdict} data-verdict={verdict} style={{ flexGrow: props.counts[verdict] }} />
            ))}
        </div>
      )}
    </>
  );
}

function Figure(props: { value: React.ReactNode; label: string }) {
  return (
    <div className="at-count">
      <dt>{props.label}</dt>
      <dd>{props.value}</dd>
    </div>
  );
}

function Layer(props: { step: string; title: string; note: string; icon: React.ReactNode; to: string; children: React.ReactNode }) {
  const id = React.useId();
  return (
    <article className="at-layer" aria-labelledby={id}>
      <div className="at-layer-head">
        <span className="at-layer-icon">{props.icon}</span>
        <span className="at-layer-step">{props.step}</span>
        <h3 id={id}>
          <Link to={props.to}>{props.title}</Link>
        </h3>
      </div>
      <p className="at-layer-note">{props.note}</p>
      <div className="at-layer-figures">{props.children}</div>
    </article>
  );
}

/** Says why a layer has no figures, in a line: the backend does not serve them, or the user may not read them. */
function unknown<T>(result: BffResult<T>): React.ReactNode {
  if (result.loading) return <span className="at-layer-unknown">Loading…</span>;
  if (result.forbidden) return <span className="at-layer-unknown">Your account cannot read this.</span>;
  return <span className="at-layer-unknown">No figures: the console backend does not serve them here.</span>;
}

const Flow = () => (
  <svg className="at-flow" viewBox="0 0 34 16" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
    <path d="M2 8h24" />
    <path d="M24 3.5L29.5 8 24 12.5" />
  </svg>
);

const DECISION_TONE = { allow: 'success', deny: 'danger', approval: 'warning' } as const;
const DECISION_WORD = { allow: 'allowed', deny: 'denied', approval: 'held for approval' } as const;
const DECISION_ICON = { allow: <CheckIcon />, deny: <BlockIcon />, approval: <HoldIcon /> } as const;

export function HomeView() {
  const { namespace } = useNamespace();
  const palette = usePalette();
  const scope = namespace || undefined;
  const agents = useKubeList<Agent>(RESOURCES.agents, scope);
  const sessions = useKubeList<AgentSession>(RESOURCES.sessions, scope);
  const approvals = useKubeList<ToolApproval>(RESOURCES.approvals, scope);
  const connectors = useKubeList<Connector>(RESOURCES.connectors);
  const decisions = useBff(bff => bff.query('security.decisions.timeseries', { namespace: scope, range: '24h' }), [scope]);
  const destinations = useBff(bff => bff.query('network.destinations', { namespace: scope, range: '24h' }), [scope]);
  const toolDecisions = useBff(bff => bff.decisions({ namespace: scope, kind: 'tool', limit: SAMPLE }), [scope]);
  const recent = useBff(bff => bff.decisions({ namespace: scope, limit: 7 }), [scope]);
  const credentialUses = useBff(bff => bff.audit({ namespace: scope, action: 'credential.use', range: '24h', limit: SAMPLE }), [scope]);

  const now = Date.now();
  const known = <T,>(list: { state: string; items: T[] }, value: (items: T[]) => number) =>
    list.state === 'error' ? '—' : list.state === 'loading' ? '…' : value(list.items);
  const ready = agents.items.filter(a => a.status?.conditions?.some(c => c.type === 'Ready' && c.status === 'True')).length;
  const active = sessions.items.filter(s => ACTIVE.includes(s.status?.phase ?? 'Pending'));
  const attention = sessions.items.filter(needsAttention);
  const pending = approvals.items.filter(a => approvalPhase(a, now) === 'Pending');
  const denied = [agents, sessions, approvals].find(list => list.state === 'error');

  // Sessions started in each of the last 24 hours, from their creation times.
  const started = Array.from({ length: 24 }, () => 0);
  for (const session of sessions.items) {
    const hours = Math.floor((now - new Date(session.metadata.creationTimestamp ?? 0).getTime()) / 3600000);
    if (hours >= 0 && hours < 24) started[23 - hours]++;
  }
  const startedToday = started.reduce((a, b) => a + b, 0);

  // Layer 1: the isolation each agent asks for.
  const isolation = new Map<string, number>();
  for (const agent of agents.items) {
    const level = agent.spec.requirements?.isolation ?? 'userspace-kernel';
    isolation.set(level, (isolation.get(level) ?? 0) + 1);
  }

  // Layer 3: the latest tool decisions of the last 24 hours. The backend gives a list, not a count:
  // when the list is cut short, the figures say that they are of the latest ones only.
  const toolsDay = (toolDecisions.data ?? []).filter(d => now - new Date(d.time).getTime() <= DAY_MS);
  const toolsCut = toolDecisions.data !== undefined && toolDecisions.data.length >= SAMPLE && toolsDay.length === toolDecisions.data.length;
  const tools = (decision: Decision['decision']) => toolsDay.filter(d => d.decision === decision).length;

  // Layer 4: connectors whose credential is a reference to a secret store, and the times the gateway used one.
  const withSecret = connectors.items.filter(c => c.spec.mcp?.auth?.secretRef || c.spec.http?.auth?.secretRef || c.spec.ssh?.auth?.secretRef).length;
  const uses = credentialUses.data;

  const reached = destinations.data?.items.filter(d => d.allowed > 0).length;
  const blocked = destinations.data?.items.filter(d => d.denied > 0 && d.allowed === 0).length;

  return (
    <Page title="Overview" description="The agents platform at a glance: what runs, what waits for a person and what the four layers of protection decided." namespaced>
      {denied?.error && <KubeErrorNotice error={denied.error} action="read part of this overview" />}
      <div className="at-stats">
        <StatCard
          label="Agents ready"
          value={known(agents, items => items.length) === '—' ? '—' : `${ready} / ${agents.items.length}`}
          to="/agents"
        />
        <StatCard
          label="Active sessions"
          value={known(sessions, () => active.length)}
          hint={sessions.state === 'error' || sessions.state === 'loading' ? undefined : `${startedToday} started in 24 h`}
          spark={startedToday > 0 ? started : undefined}
          tone="info"
          to="/sessions"
        />
        <StatCard
          label="Need attention"
          value={known(sessions, () => attention.length)}
          tone={attention.length > 0 ? 'warning' : undefined}
          to="/sessions"
        />
        <StatCard
          label="Pending approvals"
          value={known(approvals, () => pending.length)}
          tone={pending.length > 0 ? 'warning' : undefined}
          to="/approvals"
        />
        {decisions.data && (
          <>
            <StatCard
              label="Decisions, 24 h"
              value={whole((sum(decisions.data, 'allow') ?? 0) + (sum(decisions.data, 'deny') ?? 0) + (sum(decisions.data, 'approval') ?? 0))}
              spark={course(decisions.data, 'allow', 'deny', 'approval')}
              tone="success"
              to="/security"
            />
            <StatCard label="Denied, 24 h" value={whole(sum(decisions.data, 'deny'))} spark={course(decisions.data, 'deny')} tone="danger" to="/security" />
          </>
        )}
      </div>

      <Section title="Four layers between an agent and the outside" note="Last 24 hours">
        <div className="at-layers">
          <div className="at-zone" data-zone="sandbox">
            <span className="at-zone-label">Sandbox</span>
            <Layer step="Layer 1" title="Isolation" note="Each session runs alone in a sandbox of its own." icon={<SandboxIcon size={18} />} to="/sessions">
              <dl className="at-counts">
                <Figure value={known(sessions, () => active.length)} label="sandboxes running" />
                <Figure value={known(agents, items => items.length)} label={agents.items.length === 1 ? 'agent' : 'agents'} />
              </dl>
              {isolation.size > 0 && (
                <span className="at-layer-unknown">
                  {[...isolation.entries()].map(([level, amount]) => `${amount} ${ISOLATION[level] ?? level}`).join(' · ')}
                </span>
              )}
            </Layer>
          </div>
          <Flow />
          <div className="at-zone" data-zone="platform">
            <span className="at-zone-label">Platform</span>
            <Layer step="Layer 2" title="Egress control" note="Connections leave through a proxy that allows named hosts only." icon={<EgressIcon size={18} />} to="/network">
              {destinations.data ? (
                <Verdicts
                  counts={{
                    allow: destinations.data.items.reduce((total, d) => total + d.allowed, 0),
                    deny: destinations.data.items.reduce((total, d) => total + d.denied, 0),
                  }}
                  labels={{ deny: 'blocked' }}
                />
              ) : (
                unknown(destinations)
              )}
            </Layer>
            <Layer step="Layer 3" title="Tool governance" note="Every tool call is judged against the grants; some wait for a person." icon={<ToolIcon size={18} />} to="/security">
              {toolDecisions.data ? (
                <>
                  <Verdicts counts={{ allow: tools('allow'), deny: tools('deny'), hold: tools('approval') }} />
                  {toolsCut && <span className="at-layer-unknown">Of the latest {SAMPLE} calls.</span>}
                </>
              ) : (
                unknown(toolDecisions)
              )}
            </Layer>
            <Layer step="Layer 4" title="Credential custody" note="Secrets stay in the platform: the gateway adds them to allowed calls." icon={<KeyIcon size={18} />} to="/connectors">
              {connectors.state === 'error' && !uses ? (
                unknown(credentialUses)
              ) : (
                <dl className="at-counts">
                  {connectors.state !== 'error' && <Figure value={known(connectors, () => withSecret)} label="secret references" />}
                  {uses && <Figure value={`${uses.items.length}${uses.continue ? '+' : ''}`} label="uses by the gateway" />}
                </dl>
              )}
            </Layer>
          </div>
          <Flow />
          <div className="at-zone" data-zone="outside">
            <span className="at-zone-label">Outside</span>
            <Layer step="Reached" title="Destinations" note="Where the connections went, and where they could not." icon={<GlobeIcon size={18} />} to="/network">
              {destinations.data ? (
                <dl className="at-counts">
                  <div className="at-count" data-verdict="allow">
                    <dt>
                      <CheckIcon size={12} />
                      reached
                    </dt>
                    <dd>{reached}</dd>
                  </div>
                  <div className="at-count" data-verdict="deny">
                    <dt>
                      <BlockIcon size={12} />
                      blocked
                    </dt>
                    <dd>{blocked}</dd>
                  </div>
                </dl>
              ) : (
                unknown(destinations)
              )}
            </Layer>
          </div>
        </div>
      </Section>

      <div className="at-split">
        <Section title="Policy decisions, last 24 hours">
          <BffContent result={decisions} what="policy decisions">
            {data => <Chart label="Policy decisions in the last 24 hours" height={236} option={timeSeriesOption(data, palette, 'bar', '24h')} />}
          </BffContent>
        </Section>
        <Section
          title="Waiting for approval"
          note={approvals.state === 'error' ? undefined : count(pending.length, 'call')}
          flush
          footer={<Link to="/approvals">All approvals</Link>}
        >
          {approvals.state === 'error' ? (
            <EmptyState title="Your account cannot list approvals here" />
          ) : pending.length === 0 ? (
            <EmptyState title="No call is held">A call a policy holds for a person appears here.</EmptyState>
          ) : (
            <ul className="at-feed" aria-label="Calls waiting for approval">
              {pending.slice(0, 5).map(approval => (
                <li key={`${approval.metadata.namespace}/${approval.metadata.name}`} data-tone="warning">
                  <span className="at-feed-mark">
                    <HoldIcon />
                  </span>
                  <span className="at-feed-main">
                    <Link to={`/sessions/${approval.metadata.namespace}/${approval.spec.session}`} className="at-id">
                      {approval.spec.tool}
                    </Link>{' '}
                    on {approval.spec.connector}
                  </span>
                  <span className="at-feed-time">{age(approval.metadata.creationTimestamp, now)} ago</span>
                  <span className="at-feed-sub">
                    {approval.spec.agent} · session {approval.spec.session}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </Section>
      </div>

      <div className="at-split">
        <Section title="Sessions that need attention" flush>
          <SessionsTable sessions={attention} brief empty={<EmptyState title="No session is waiting for a person" />} />
        </Section>
        {recent.data && recent.data.length > 0 && (
          <Section title="Recent activity" flush footer={<Link to="/security">All decisions</Link>}>
            <ul className="at-feed" aria-label="Latest policy decisions">
              {recent.data.map(decision => (
                <li key={decision.id} data-tone={DECISION_TONE[decision.decision]}>
                  <span className="at-feed-mark">{DECISION_ICON[decision.decision]}</span>
                  <span className="at-feed-main">
                    <span className="at-id">{decision.target}</span> {DECISION_WORD[decision.decision] ?? decision.decision}
                  </span>
                  <span className="at-feed-time">{clock(decision.time)}</span>
                  <span className="at-feed-sub">
                    {decision.namespace}/{decision.agent}
                    {decision.message ? ` · ${decision.message}` : ''}
                  </span>
                </li>
              ))}
            </ul>
          </Section>
        )}
      </div>
    </Page>
  );
}
