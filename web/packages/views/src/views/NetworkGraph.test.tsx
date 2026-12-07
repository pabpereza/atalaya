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

import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { createMockBffClient } from '../bff/mock';
import { BffClient, NetworkFlows, QueryId } from '../bff/types';
import { createHarness, NOW, renderView } from '../test/harness';
import { describeNode, escapeHtml, graphHeight, graphModel, graphOption, GRAPH_DESTINATIONS, rowsOf, shorten } from './NetworkGraph';

const PALETTE = {
  text: '#111', muted: '#666', border: '#ccc', surface: '#fff', raised: '#fff',
  series: ['#1', '#2', '#3', '#4', '#5', '#6'], allow: '#00f', deny: '#f50', approval: '#70f', mono: 'monospace',
};

const link = (agent: string, destination: string, verdict: 'allowed' | 'denied', connections: number, namespace = 'team') => ({
  namespace, agent, destination, verdict, connections,
});

const FLOWS: NetworkFlows = {
  links: [
    link('a', 'ok.example', 'allowed', 100),
    link('a', 'both.example', 'allowed', 10),
    link('a', 'both.example', 'denied', 4),
    link('b', 'bad.example', 'denied', 7),
    // The same flow reported twice (two ports of one host) is one link.
    link('b', 'bad.example', 'denied', 3),
    // A host named like an agent is still a destination.
    link('b', 'team/a', 'allowed', 1),
  ],
};

/** A BFF that answers `network.flows` with these links and everything else as the simulated one does. */
function bffWith(flows: NetworkFlows | (() => Promise<NetworkFlows>)): BffClient {
  const bff = createMockBffClient({ now: NOW, replyDelayMs: 0 });
  const query = bff.query.bind(bff);
  bff.query = (async (id: QueryId, params) =>
    id === 'network.flows' ? (typeof flows === 'function' ? flows() : flows) : query(id, params)) as BffClient['query'];
  return bff;
}

type Series = {
  data: { id: string; symbol: string; value: [number, number]; itemStyle: { opacity: number }; label: { position: string; width: number } }[];
  links: { source: string; target: string; lineStyle: { type: unknown; width: number; opacity: number; curveness: number } }[];
};
const seriesOf = (option: unknown) => (option as { series: Series[] }).series[0];

describe('graphModel', () => {
  it('adds up the links, keeps agents and destinations apart and counts each side', () => {
    const model = graphModel(FLOWS);
    expect(model.agents.map(n => n.id)).toEqual(['agent:team/a', 'agent:team/b']);
    expect(model.destinations.map(n => n.id).sort()).toEqual([
      'destination:bad.example', 'destination:both.example', 'destination:ok.example', 'destination:team/a',
    ]);
    expect(model.edges).toHaveLength(5);
    expect(model.edges.find(e => e.target === 'destination:bad.example')).toMatchObject({ verdict: 'denied', connections: 10 });
    expect(model.agents[0]).toMatchObject({ label: 'team/a', allowed: 110, denied: 4, peers: 2 });
    expect(model.destinations.find(n => n.id === 'destination:both.example')).toMatchObject({ allowed: 10, denied: 4, peers: 1 });
  });

  it('puts each destination next to the agents that reach it', () => {
    const model = graphModel(FLOWS);
    const order = model.destinations.map(n => n.label);
    // Those of agent a first, those of agent b after.
    expect(Math.max(order.indexOf('ok.example'), order.indexOf('both.example'))).toBeLessThan(
      Math.min(order.indexOf('bad.example'), order.indexOf('team/a'))
    );
  });

  it('filters by verdict and drops what is left without links', () => {
    const denied = graphModel(FLOWS, { verdict: 'denied' });
    expect(denied.edges.every(e => e.verdict === 'denied')).toBe(true);
    expect(denied.destinations.map(n => n.label).sort()).toEqual(['bad.example', 'both.example']);
    expect(graphModel({ links: [] })).toMatchObject({ agents: [], destinations: [], edges: [], totalDestinations: 0 });
  });

  it('draws the destinations with most connections when there are more than fit', () => {
    const many: NetworkFlows = {
      links: Array.from({ length: 90 }, (_, i) => link(`agent-${i % 12}`, `host-${i}.example`, i % 5 === 0 ? 'denied' : 'allowed', i + 1)),
    };
    const model = graphModel(many);
    expect(model.totalDestinations).toBe(90);
    expect(model.destinations).toHaveLength(GRAPH_DESTINATIONS);
    expect(model.destinations.some(n => n.label === 'host-89.example')).toBe(true);
    expect(model.destinations.some(n => n.label === 'host-0.example')).toBe(false);
    // Every edge has both of its ends in the drawing.
    const ids = new Set([...model.agents, ...model.destinations].map(n => n.id));
    expect(model.edges.every(e => ids.has(e.source) && ids.has(e.target))).toBe(true);
    // A row for each destination: dozens of nodes get the height they need.
    expect(graphHeight(model)).toBeGreaterThanOrEqual(26 * GRAPH_DESTINATIONS);
    expect(graphHeight(model, 320)).toBeGreaterThan(graphHeight(model));
  });
});

describe('graphOption', () => {
  const model = graphModel(FLOWS);

  it('tells what was blocked apart by the line and the shape, not only by the color', () => {
    const series = seriesOf(graphOption(model, PALETTE, { width: 900 }));
    const symbol = (id: string) => series.data.find(n => n.id === id)?.symbol;
    expect(symbol('agent:team/a')).toBe('roundRect');
    expect(symbol('destination:ok.example')).toBe('circle');
    expect(symbol('destination:bad.example')).toBe('diamond');
    expect(symbol('destination:both.example')).toBe('triangle');
    const blocked = series.links.find(l => l.target === 'destination:bad.example')!;
    const allowed = series.links.find(l => l.target === 'destination:ok.example')!;
    expect(blocked.lineStyle.type).toEqual([5, 4]);
    expect(allowed.lineStyle.type).toBe('solid');
  });

  it('makes a link thicker the more connections it carries', () => {
    const series = seriesOf(graphOption(model, PALETTE, { width: 900 }));
    const width = (target: string) => series.links.find(l => l.target === target)!.lineStyle.width;
    expect(width('destination:ok.example')).toBeGreaterThan(width('destination:bad.example'));
    expect(width('destination:bad.example')).toBeGreaterThan(width('destination:team/a'));
    expect(width('destination:team/a')).toBeGreaterThanOrEqual(1);
  });

  it('parts the two links of an agent that was both allowed and blocked at one destination', () => {
    const series = seriesOf(graphOption(model, PALETTE, { width: 900 }));
    const pair = series.links.filter(l => l.target === 'destination:both.example').map(l => l.lineStyle.curveness);
    expect(pair).toHaveLength(2);
    expect(pair[0]).toBe(-pair[1]);
    expect(pair[0]).not.toBe(0);
  });

  it('fades what is not linked to the selected node', () => {
    const series = seriesOf(graphOption(model, PALETTE, { width: 900, selected: 'agent:team/b' }));
    const opacity = (id: string) => series.data.find(n => n.id === id)!.itemStyle.opacity;
    expect(opacity('agent:team/b')).toBe(1);
    expect(opacity('destination:bad.example')).toBe(1);
    expect(opacity('agent:team/a')).toBeLessThan(1);
    expect(opacity('destination:ok.example')).toBeLessThan(1);
    expect(series.links.find(l => l.target === 'destination:ok.example')!.lineStyle.opacity).toBeLessThan(0.2);
    // A selection that is not in the graph fades nothing.
    const none = seriesOf(graphOption(model, PALETTE, { width: 900, selected: 'agent:gone' }));
    expect(none.data.every(n => n.itemStyle.opacity === 1)).toBe(true);
  });

  it('puts the names above the nodes where there is no room at the sides', () => {
    const wide = seriesOf(graphOption(model, PALETTE, { width: 900 }));
    const narrow = seriesOf(graphOption(model, PALETTE, { width: 320 }));
    expect(wide.data[0].label.position).toBe('left');
    expect(narrow.data[0].label.position).toBe('top');
    // Two names side by side never take more than the chart is wide.
    expect(narrow.data[0].label.width * 2).toBeLessThanOrEqual(320);
    expect(wide.data[0].label.width * 2).toBeLessThan(900 * 0.67);
  });

  it('puts a node of the shorter side at the middle of what it is linked to, a row apart from the next', () => {
    // One agent with ten destinations, then two agents that share the eleventh.
    const fan = graphModel({
      links: [
        ...Array.from({ length: 10 }, (_, i) => link('a', `host-${i}.example`, 'denied', 1)),
        link('b', 'shared.example', 'allowed', 1),
        link('c', 'shared.example', 'allowed', 1),
      ],
    });
    const heights = rowsOf(fan, 11);
    const at = (label: string) => heights.get([...fan.agents, ...fan.destinations].find(n => n.label === label)!.id)!;
    // Each destination has its row.
    expect(fan.destinations.map(n => heights.get(n.id))).toEqual(Array.from({ length: 11 }, (_, i) => i + 0.5));
    // The agent with the fan is in the middle of it, not at the top.
    expect(at('team/a')).toBe(5);
    // The two that share a destination cannot both be at its height: a row apart, inside the drawing.
    expect(at('team/c') - at('team/b')).toBeGreaterThanOrEqual(1);
    expect(at('team/c')).toBeLessThanOrEqual(10.5);
    expect(at('team/b')).toBeGreaterThanOrEqual(at('team/a') + 1);
  });

  it('cuts a name too long to draw in the middle, keeping the domain at its end', () => {
    const host = `${'a'.repeat(63)}.${'a'.repeat(63)}.x132012.exfil-atalaya.net`;
    expect(shorten('docs.nginx.com', 30)).toBe('docs.nginx.com');
    const cut = shorten(host, 30);
    expect(cut).toHaveLength(30);
    expect(cut.endsWith('exfil-atalaya.net')).toBe(true);
    expect(cut.startsWith('aaaa')).toBe(true);
    const long = graphModel({ links: [link('a', host, 'denied', 1)] });
    const label = (seriesOf(graphOption(long, PALETTE, { width: 900 })).data[1].label as unknown as { formatter: string }).formatter;
    expect(label).toMatch(/^a+….*exfil-atalaya\.net$/);
    // The whole name is still what the tooltip and the table say.
    expect(describeNode(long.destinations[0])).toContain(host);
  });

  it('escapes the names it puts in a tooltip: a host name is chosen by an agent', () => {
    const hostile = graphModel({ links: [link('a', '<img src=x onerror=alert(1)>', 'denied', 1)] });
    const option = graphOption(hostile, PALETTE, { width: 900 }) as { tooltip: { formatter(params: unknown): string } };
    const node = option.tooltip.formatter({ dataType: 'node', data: { id: hostile.destinations[0].id } });
    const edge = option.tooltip.formatter({
      dataType: 'edge',
      data: { source: hostile.agents[0].id, target: hostile.destinations[0].id, verdict: 'denied', connections: 1 },
    });
    for (const html of [node, edge]) {
      expect(html).not.toContain('<img');
      expect(html).toContain('&lt;img src=x onerror=alert(1)&gt;');
    }
    expect(escapeHtml(`a&b"c'd`)).toBe('a&amp;b&quot;c&#39;d');
  });

  it('describes a node in a sentence', () => {
    expect(describeNode(model.agents[0])).toBe('Agent team/a: 2 destinations, 110 allowed, 4 blocked');
    expect(describeNode(model.destinations.find(n => n.label === 'bad.example')!)).toBe(
      'Destination bad.example: reached by 1 agent, 10 blocked'
    );
  });
});

describe('Network map', () => {
  it('draws the graph with its legend and says what is on it', async () => {
    renderView('/network');
    expect(await screen.findByRole('img', { name: /^Graph of 3 agents and the 6 destinations they connect to; 2 links blocked/ })).toBeInTheDocument();
    expect(screen.getByText('3 agents and 6 destinations: 680 allowed, 31 blocked')).toBeInTheDocument();
    const legend = screen.getByRole('list', { name: 'Legend' });
    expect(within(legend).getByText('Blocked (dashed)')).toBeInTheDocument();
    expect(within(legend).getByText('Destination, blocked')).toBeInTheDocument();
    // No map by location, and no empty frame for one, when the backend places nothing.
    expect(screen.queryByText('Destinations by location')).not.toBeInTheDocument();
    expect(screen.queryByText(/No map/)).not.toBeInTheDocument();
  });

  it('offers the same links as a table, and narrows it with the keyboard alone', async () => {
    const user = userEvent.setup();
    renderView('/network');
    const show = await screen.findByRole('group', { name: 'Show as' });
    within(show).getByRole('button', { name: 'Table' }).focus();
    await user.keyboard('{Enter}');
    const table = screen.getByRole('table', { name: 'Connections by agent and destination' });
    expect(within(table).getAllByRole('row')).toHaveLength(7); // header + 6 links
    expect(screen.queryByRole('img', { name: /^Graph of/ })).not.toBeInTheDocument();
    const row = within(table).getByText('pastebin.com').closest('tr')!;
    expect(within(row).getByText('team-sre/docs-agent')).toBeInTheDocument();
    expect(within(row).getByText('Blocked')).toBeInTheDocument();
    expect(within(row).getByText('17')).toBeInTheDocument();

    // A node is chosen from the list: the table keeps its links, and the status line describes it.
    await user.selectOptions(screen.getByRole('combobox', { name: 'Highlight' }), 'team-sre/docs-agent');
    expect(within(screen.getByRole('table', { name: 'Connections by agent and destination' })).getAllByRole('row')).toHaveLength(3);
    expect(screen.getByText('Agent team-sre/docs-agent: 2 destinations, 210 allowed, 17 blocked')).toBeInTheDocument();

    // The verdict filter: only what was blocked. The agent chosen stays chosen while it is still there.
    await user.click(within(screen.getByRole('group', { name: 'Verdict' })).getByRole('button', { name: /Blocked/ }));
    const blocked = within(screen.getByRole('table', { name: 'Connections by agent and destination' })).getAllByRole('row');
    expect(blocked).toHaveLength(2);
    expect(blocked[1]).toHaveTextContent('pastebin.com');
    expect(within(screen.getByRole('group', { name: 'Verdict' })).getByRole('button', { name: /Blocked/ })).toHaveAttribute('aria-pressed', 'true');
  });

  it('says so when there were no connections, or none with the chosen verdict', async () => {
    const user = userEvent.setup();
    renderView('/network', createHarness({ bff: bffWith({ links: [] }) }));
    await waitFor(() => expect(screen.getAllByText('No connections in this period')).toHaveLength(2)); // the map and the Sankey
    expect(screen.queryByRole('combobox', { name: 'Highlight' })).not.toBeInTheDocument();

    renderView('/network', createHarness({ bff: bffWith({ links: [link('a', 'ok.example', 'allowed', 3)] }) }));
    await user.click(within(await screen.findByRole('group', { name: 'Verdict' })).getByRole('button', { name: /Blocked/ }));
    expect(screen.getByText('Nothing was blocked in this period')).toBeInTheDocument();
  });

  it('shows that it is loading, and an error with a way to try again', async () => {
    const user = userEvent.setup();
    let fail = true;
    let release: (() => void) | undefined;
    const bff = bffWith(async () => {
      await new Promise<void>(resolve => (release = resolve));
      if (fail) throw new Error('upstream timed out');
      return FLOWS;
    });
    renderView('/network', createHarness({ bff }));
    await waitFor(() => expect(screen.getAllByText('Loading network activity…').length).toBeGreaterThan(0));
    release?.();
    await waitFor(() => expect(screen.getAllByText('Could not load network activity')).toHaveLength(2));
    expect(screen.getAllByText(/upstream timed out/)).toHaveLength(2);

    fail = false;
    await user.click(screen.getAllByRole('button', { name: 'Retry' })[0]);
    await waitFor(() => expect(release).toBeDefined());
    release?.();
    expect(await screen.findByRole('img', { name: /^Graph of 2 agents and the 4 destinations/ })).toBeInTheDocument();
  });

  it('keeps the plot by location for a backend that places the destinations', async () => {
    const bff = createMockBffClient({ now: NOW });
    const query = bff.query.bind(bff);
    bff.query = (async (id: QueryId, params) => {
      const result = await query(id, params);
      if (id !== 'network.destinations') return result;
      const destinations = result as Awaited<ReturnType<typeof bff.query<'network.destinations'>>>;
      return { ...destinations, items: destinations.items.map((item, index) => (index === 0 ? { ...item, geo: { latitude: 37.77, longitude: -122.41 } } : item)) };
    }) as BffClient['query'];
    renderView('/network', createHarness({ bff }));
    expect(await screen.findByRole('img', { name: /^1 of the 6 destinations by longitude and latitude/ })).toBeInTheDocument();
    expect(screen.getByRole('img', { name: /^Graph of 3 agents/ })).toBeInTheDocument();
  });
});
