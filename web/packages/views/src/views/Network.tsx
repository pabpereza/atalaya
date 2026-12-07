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
import { NetworkDestination, NetworkFlows, TimeRange } from '../bff/types';
import { useKubeList } from '../kube/hooks';
import { AgentPolicy, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Chart, chartTheme, ChartOption, largest, timeSeriesOption, usePalette, withAlpha } from '../ui/Chart';
import {
  Badge,
  BffContent,
  Button,
  Chips,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  Loading,
  Notice,
  Page,
  RangeSelect,
  Section,
  StatCard,
} from '../ui/components';
import { age, bytes, count, number, whole } from '../ui/format';
import { PolicyThenBinding } from './AgentPolicies';
import { NetworkGraph } from './NetworkGraph';
import { DestinationsMap, hasLocations } from './NetworkMap';

const IP_LITERAL = /^(\d{1,3}(\.\d{1,3}){3}|\[?[0-9a-fA-F:]*:[0-9a-fA-F:]*\]?)$/;

/**
 * An agent policy that would allow a destination seen blocked, and the agents of its namespace that were
 * blocked (to bind it to): a draft for the forms, never applied by itself.
 */
export function policyDraftFor(destination: NetworkDestination, flows: NetworkFlows | undefined, selected: string) {
  const blocked = (flows?.links ?? []).filter(l => l.destination === destination.host && l.verdict === 'denied');
  const namespaces = new Set(blocked.map(l => l.namespace));
  const name = `allow-${destination.host.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '')}`.slice(0, 63);
  // Only when it is not ambiguous: the namespace chosen in the view, or the only one that was blocked.
  const namespace = selected || (namespaces.size === 1 ? [...namespaces][0] : '');
  return {
    name,
    namespace,
    agents: [...new Set(blocked.filter(l => l.namespace === namespace).map(l => l.agent))].sort(),
    spec: { egress: { allow: [{ hosts: [destination.host], ports: [destination.port] }] } },
  };
}

/** How many flows the Sankey draws: the ones with most connections. All of them are in the table of destinations. */
const SANKEY_FLOWS = 14;

/** Sankey agent -> verdict -> destination: who talks to what, and what was blocked. */
function sankeyOption(flows: NetworkFlows, palette: ReturnType<typeof usePalette>, width: number): ChartOption {
  // The names of the destinations go to the right of the drawing: they get the room there is, and are cut short past it.
  const names = Math.round(Math.min(190, width * 0.4));
  const nodes = new Map<string, { name: string; itemStyle?: { color: string } }>();
  const links: { source: string; target: string; value: number; lineStyle: { color: string; opacity: number } }[] = [];
  const verdicts = {
    allowed: { name: 'Allowed', color: palette.allow },
    denied: { name: 'Blocked', color: palette.deny },
  };
  const drawn = largest(
    flows.links.map(link => ({ ...link, value: link.connections })),
    SANKEY_FLOWS
  ).items;
  for (const link of drawn) {
    const agent = `${link.namespace}/${link.agent}`;
    const verdict = verdicts[link.verdict];
    // Destinations are prefixed so that a host can never collide with an agent's name.
    const destination = `→ ${link.destination}`;
    nodes.set(agent, { name: agent, itemStyle: { color: palette.series[0] } });
    nodes.set(verdict.name, { name: verdict.name, itemStyle: { color: verdict.color } });
    nodes.set(destination, { name: destination, itemStyle: { color: verdict.color } });
    const style = { color: withAlpha(verdict.color, 0.9), opacity: 0.3 };
    links.push({ source: agent, target: verdict.name, value: link.connections, lineStyle: style });
    links.push({ source: verdict.name, target: destination, value: link.connections, lineStyle: style });
  }
  return {
    tooltip: { trigger: 'item', ...chartTheme(palette).tooltip },
    series: [
      {
        type: 'sankey',
        left: 8,
        right: names,
        top: 10,
        bottom: 10,
        nodeGap: 9,
        nodeWidth: 10,
        draggable: false,
        emphasis: { focus: 'adjacency' },
        itemStyle: { borderWidth: 0, borderRadius: 2 },
        lineStyle: { curveness: 0.5 },
        label: { color: palette.text, fontSize: 12, width: names - 14, overflow: 'truncate' },
        data: [...nodes.values()],
        links,
      },
    ],
  };
}

export function NetworkView() {
  const { namespace } = useNamespace();
  const palette = usePalette();
  const [range, setRange] = React.useState<TimeRange>('24h');
  const params = { namespace: namespace || undefined, range };
  const flows = useBff(bff => bff.query('network.flows', params), [namespace, range]);
  const series = useBff(bff => bff.query('network.connections.timeseries', params), [namespace, range]);
  const destinations = useBff(bff => bff.query('network.destinations', params), [namespace, range]);
  const policies = useKubeList<AgentPolicy>(RESOURCES.agentPolicies, namespace || undefined);
  const [allowing, setAllowing] = React.useState<NetworkDestination>();
  const draft = allowing ? policyDraftFor(allowing, flows.data, namespace) : undefined;

  return (
    <Page
      title="Network"
      description="Where the agents connect. Everything the agent policies bound to an agent do not allow, or deny, is blocked."
      namespaced
      actions={<RangeSelect value={range} onChange={setRange} />}
    >
      {destinations.data && (
        <div className="at-stats">
          <StatCard
            label="Allowed connections"
            value={whole(destinations.data.items.reduce((sum, d) => sum + d.allowed, 0))}
            tone="success"
            spark={series.data?.series.find(s => s.name === 'allowed')?.points.map(([, value]) => value)}
          />
          <StatCard
            label="Blocked connections"
            value={whole(destinations.data.items.reduce((sum, d) => sum + d.denied, 0))}
            tone="danger"
            spark={series.data?.series.find(s => s.name === 'denied')?.points.map(([, value]) => value)}
          />
          <StatCard
            label="Destinations"
            value={destinations.data.items.length}
            hint={`${destinations.data.items.filter(d => d.denied > 0 && d.allowed === 0).length} only ever blocked`}
          />
          {policies.state !== 'error' && policies.state !== 'loading' && <StatCard label="Agent policies" value={policies.items.length} />}
        </div>
      )}

      <Section title="Network map" note="Agents and the destinations they connect to">
        <BffContent result={flows} what="network activity">
          {data => <NetworkGraph flows={data} />}
        </BffContent>
      </Section>

      <Section
        title="Agent → verdict → destination"
        note={flows.data && flows.data.links.length > SANKEY_FLOWS ? `The ${SANKEY_FLOWS} flows with most connections, of ${flows.data.links.length}` : undefined}
      >
        <BffContent result={flows} what="network activity">
          {data =>
            data.links.length === 0 ? (
              <EmptyState title="No connections in this period" />
            ) : (
              <Chart
                label="Connections from each agent to each destination, allowed and blocked"
                height={Math.min(460, Math.max(260, 30 * Math.min(data.links.length, SANKEY_FLOWS) + 60))}
                option={width => sankeyOption(data, palette, width)}
              />
            )
          }
        </BffContent>
      </Section>

      <Section title="Connections over time">
        <BffContent result={series} what="network activity">
          {data => <Chart label="Allowed and blocked connections over time" height={220} option={timeSeriesOption(data, palette, 'bar', range)} />}
        </BffContent>
      </Section>

      {/* Only where the backend runs with a geolocation database: without one there is nothing to place, and no empty frame. */}
      {destinations.data && hasLocations(destinations.data) && (
        <Section title="Destinations by location" note="As located by the console backend">
          <DestinationsMap data={destinations.data} />
        </Section>
      )}

      <Section title="Destinations" flush>
        <BffContent result={destinations} what="destinations">
          {data => (
            <DataTable
              caption="Destinations"
              rows={data.items}
              rowKey={d => `${d.host}:${d.port}`}
              empty={<EmptyState title="No destinations in this period" />}
              columns={[
                {
                  header: 'Destination',
                  // A host name can be as long as a name may be (an attempt to carry data out in it): it wraps, the columns stay.
                  cell: d => <code className="at-long">{`${d.host}:${d.port}`}</code>,
                },
                {
                  header: 'Verdict',
                  cell: d =>
                    d.denied > 0 && d.allowed > 0 ? (
                      <Badge tone="warning" dot>
                        Mixed
                      </Badge>
                    ) : d.denied > 0 ? (
                      <Badge tone="danger" dot>
                        Blocked
                      </Badge>
                    ) : (
                      <Badge tone="success" dot>
                        Allowed
                      </Badge>
                    ),
                },
                { header: 'Allowed', numeric: true, cell: d => number(d.allowed) },
                { header: 'Blocked', numeric: true, cell: d => number(d.denied) },
                { header: 'Sent', numeric: true, cell: d => bytes(d.bytesSent) },
                { header: 'Received', numeric: true, cell: d => bytes(d.bytesReceived) },
                { header: 'Agents', cell: d => <Chips values={d.agents} /> },
                { header: 'Last seen', cell: d => <span className="at-nowrap">{`${age(d.lastSeen)} ago`}</span> },
                {
                  header: 'Actions',
                  cell: d => {
                    if (d.denied === 0) return <span className="at-muted">—</span>;
                    const literal = IP_LITERAL.test(d.host);
                    return (
                      <Button
                        disabled={literal}
                        title={
                          literal
                            ? 'Connections to an IP address are always blocked: no agent policy can allow them'
                            : 'Prepares an agent policy for this host, and its binding; nothing is applied until you confirm it'
                        }
                        aria-label={`Allow ${d.host}:${d.port} with an agent policy`}
                        onClick={() => setAllowing(d)}
                      >
                        Allow…
                      </Button>
                    );
                  },
                },
              ]}
            />
          )}
        </BffContent>
      </Section>

      <Section
        title="Agent policies"
        footer={<Link to="/policies">Manage the agent policies in Policies</Link>}
      >
        {policies.error && policies.state === 'error' ? (
          <KubeErrorNotice error={policies.error} action={`list agent policies in ${namespace || 'all namespaces'}`} />
        ) : policies.state === 'loading' ? (
          <Loading what="agent policies" />
        ) : (
          <p className="at-help" style={{ margin: 0 }}>
            {policies.items.length === 0
              ? 'No agent policy: the agents cannot connect anywhere.'
              : `${count(policies.items.length, 'agent policy').replace('policys', 'policies')} allow${policies.items.length === 1 ? 's' : ''} ${count(
                  new Set(policies.items.flatMap(p => (p.spec?.egress?.allow ?? []).flatMap(rule => rule.hosts))).size,
                  'site'
                )} and den${policies.items.length === 1 ? 'ies' : 'y'} ${count(
                  new Set(policies.items.flatMap(p => (p.spec?.egress?.deny ?? []).flatMap(rule => rule.hosts))).size,
                  'site'
                )}${namespace ? ` in ${namespace}` : ''}, for the agents they are bound to. Everything else is blocked.`}
          </p>
        )}
      </Section>

      {allowing && draft && (
        <PolicyThenBinding
          policy={{
            title: `Allow ${allowing.host}:${allowing.port}`,
            initial: draft.spec,
            initialName: draft.name,
            namespace: draft.namespace,
            note: (
              <Notice title="Prepared from a blocked destination">
                {`${allowing.denied} connection${allowing.denied === 1 ? ' was' : 's were'} blocked to ${allowing.host}:${allowing.port} (agents: ${allowing.agents.join(', ') || 'unknown'}). `}
                This form is filled in with a rule that would allow it; once created, you choose the agents to bind it to.
                Check the namespace; nothing is created until you review the YAML and confirm. The cluster-wide ceiling,
                and any policy of an agent that denies this host, still apply on top.
              </Notice>
            ),
          }}
          agents={draft.agents}
          onClose={() => setAllowing(undefined)}
        />
      )}
    </Page>
  );
}
