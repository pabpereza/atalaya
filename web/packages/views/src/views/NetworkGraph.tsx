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

// The map of the Network view: who connects where, as a graph. Agents on the
// left, destinations on the right, one link for each agent, destination and
// verdict. It is drawn from `network.flows` alone: nothing here needs to know
// where a destination is.

import React from 'react';
import { NetworkFlows } from '../bff/types';
import { Chart, ChartOption, ChartPick, chartTheme, DEFAULT_WIDTH, Palette, usePalette, withAlpha } from '../ui/Chart';
import { Badge, DataTable, EmptyState, Segmented } from '../ui/components';
import { bytes, count, number } from '../ui/format';

type Verdict = 'allowed' | 'denied';
export type VerdictFilter = 'all' | Verdict;

export interface GraphNode {
  /** Unique among agents and destinations: a host can never collide with an agent's name. */
  id: string;
  kind: 'agent' | 'destination';
  label: string;
  allowed: number;
  denied: number;
  /** How many nodes of the other side it is linked to. */
  peers: number;
}

export interface GraphEdge {
  source: string;
  target: string;
  verdict: Verdict;
  connections: number;
  bytes?: number;
}

export interface GraphModel {
  agents: GraphNode[];
  destinations: GraphNode[];
  edges: GraphEdge[];
  /** Destinations in the data (after the verdict filter), drawn or not. */
  totalDestinations: number;
}

/** How many destinations the graph draws: the ones with most connections. All the links are in the table. */
export const GRAPH_DESTINATIONS = 40;

const agentId = (link: { namespace: string; agent: string }) => `agent:${link.namespace}/${link.agent}`;
const destinationId = (host: string) => `destination:${host}`;

/**
 * The graph of a set of flows: links of the same agent, destination and verdict are added up,
 * only the `limit` destinations with most connections are kept, and both sides are put in an
 * order that keeps the links short (each destination next to the agents that reach it).
 */
export function graphModel(flows: NetworkFlows, options: { verdict?: VerdictFilter; limit?: number } = {}): GraphModel {
  const verdict = options.verdict ?? 'all';
  const limit = options.limit ?? GRAPH_DESTINATIONS;
  const merged = new Map<string, GraphEdge>();
  for (const link of flows.links ?? []) {
    if (verdict !== 'all' && link.verdict !== verdict) continue;
    const source = agentId(link);
    const target = destinationId(link.destination);
    const key = `${source}\n${target}\n${link.verdict}`;
    const edge = merged.get(key);
    if (edge) {
      edge.connections += link.connections;
      if (link.bytes !== undefined) edge.bytes = (edge.bytes ?? 0) + link.bytes;
    } else {
      merged.set(key, { source, target, verdict: link.verdict, connections: link.connections, bytes: link.bytes });
    }
  }
  const all = [...merged.values()];

  const totals = new Map<string, number>();
  for (const edge of all) totals.set(edge.target, (totals.get(edge.target) ?? 0) + edge.connections);
  const kept = new Set(
    [...totals.entries()]
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .slice(0, limit)
      .map(([id]) => id)
  );
  const edges = all.filter(edge => kept.has(edge.target));

  const nodes = new Map<string, GraphNode & { linked: Set<string> }>();
  const node = (id: string, kind: GraphNode['kind']) => {
    let found = nodes.get(id);
    if (!found) {
      found = { id, kind, label: id.slice(id.indexOf(':') + 1), allowed: 0, denied: 0, peers: 0, linked: new Set() };
      nodes.set(id, found);
    }
    return found;
  };
  for (const edge of edges) {
    const source = node(edge.source, 'agent');
    const target = node(edge.target, 'destination');
    for (const end of [source, target]) end[edge.verdict] += edge.connections;
    source.linked.add(edge.target);
    target.linked.add(edge.source);
  }
  const strip = ({ linked, ...rest }: GraphNode & { linked: Set<string> }): GraphNode => ({ ...rest, peers: linked.size });

  const agents = [...nodes.values()].filter(n => n.kind === 'agent').sort((a, b) => a.label.localeCompare(b.label));
  const row = new Map(agents.map((agent, index) => [agent.id, index]));
  // A destination goes at the height of the agents that reach it, weighted by how much each one does.
  const height = (destination: GraphNode) => {
    let sum = 0;
    let weight = 0;
    for (const edge of edges) {
      if (edge.target !== destination.id) continue;
      sum += (row.get(edge.source) ?? 0) * edge.connections;
      weight += edge.connections;
    }
    return weight > 0 ? sum / weight : 0;
  };
  const destinations = [...nodes.values()]
    .filter(n => n.kind === 'destination')
    .map(destination => ({ destination, at: height(destination) }))
    .sort((a, b) => a.at - b.at || a.destination.label.localeCompare(b.destination.label))
    .map(({ destination }) => destination);

  return { agents: agents.map(strip), destinations: destinations.map(strip), edges, totalDestinations: totals.size };
}

/** The node and the ones it is linked to. */
function neighbourhood(model: GraphModel, selected: string | undefined): Set<string> | undefined {
  if (!selected || ![...model.agents, ...model.destinations].some(node => node.id === selected)) return undefined;
  const near = new Set([selected]);
  for (const edge of model.edges) {
    if (edge.source === selected) near.add(edge.target);
    if (edge.target === selected) near.add(edge.source);
  }
  return near;
}

/** The height of each node, in rows from the top (0 to `rows`). */
export function rowsOf(model: GraphModel, rows: number): Map<string, number> {
  const [long, short] =
    model.destinations.length >= model.agents.length ? [model.destinations, model.agents] : [model.agents, model.destinations];
  const heights = new Map(long.map((node, index) => [node.id, index + 0.5]));
  const wanted = short.map((node, index) => {
    const linked = model.edges
      .filter(edge => edge.source === node.id || edge.target === node.id)
      .map(edge => heights.get(edge.source === node.id ? edge.target : edge.source))
      .filter((height): height is number => height !== undefined);
    return { node, index, at: linked.length > 0 ? linked.reduce((sum, height) => sum + height, 0) / linked.length : index + 0.5 };
  });
  // In the order of the model (which the table and the list also follow), a row apart at least: pushed down, then back up from the bottom.
  for (let i = 1; i < wanted.length; i++) wanted[i].at = Math.max(wanted[i].at, wanted[i - 1].at + 1);
  for (let i = wanted.length - 1; i >= 0; i--) {
    const limit = i === wanted.length - 1 ? rows - 0.5 : wanted[i + 1].at - 1;
    wanted[i].at = Math.max(0.5, Math.min(wanted[i].at, limit));
  }
  for (const { node, at } of wanted) heights.set(node.id, at);
  return heights;
}

/** Text placed in a tooltip, which ECharts renders as HTML: host names are chosen by the agents. */
export const escapeHtml = (text: string) =>
  text.replace(/[&<>"']/g, character => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[character] as string));

const VERDICT_LABEL: Record<Verdict, string> = { allowed: 'allowed', denied: 'blocked' };

/** "210 allowed, 17 blocked", leaving out what is zero. */
export function tally(allowed: number, denied: number): string {
  const parts = [allowed > 0 && `${number(allowed)} allowed`, denied > 0 && `${number(denied)} blocked`].filter(Boolean);
  return parts.join(', ') || 'no connections';
}

/** What a node is, in a sentence: for the tooltip, the status line and assistive technology. */
export function describeNode(node: GraphNode): string {
  const peers = node.kind === 'agent' ? count(node.peers, 'destination') : `${count(node.peers, 'agent')}`;
  return node.kind === 'agent'
    ? `Agent ${node.label}: ${peers}, ${tally(node.allowed, node.denied)}`
    : `Destination ${node.label}: reached by ${peers}, ${tally(node.allowed, node.denied)}`;
}

/**
 * A name cut in the middle to fit `characters`: of a host name too long to draw, the end (the
 * domain it belongs to) says more than the middle, and the beginning tells it from its siblings.
 */
export function shorten(text: string, characters: number): string {
  if (text.length <= characters) return text;
  const room = Math.max(4, characters) - 1;
  const head = Math.floor(room * 0.4);
  return `${text.slice(0, head)}…${text.slice(text.length - (room - head))}`;
}

/** Under this width the graph puts each name above its node. */
const NARROW = 520;

/** Height of the graph: a row for each node of the longer side, taller where the names go above the nodes. */
export const graphHeight = (model: GraphModel, width = DEFAULT_WIDTH) =>
  Math.max(220, (width < NARROW ? 38 : 26) * Math.max(model.agents.length, model.destinations.length) + 28);

/**
 * Option of the graph. What was blocked is told apart by more than its color: a blocked link
 * is dashed, a destination that was only ever blocked is a diamond and one with both verdicts
 * a triangle. A link is thicker the more connections it carries (by their square root, so
 * that a link with few of them is still seen next to one with thousands).
 * `width` is the room the chart has, which decides how much of each name fits.
 */
export function graphOption(model: GraphModel, palette: Palette, options: { width: number; selected?: string }): ChartOption {
  const theme = chartTheme(palette);
  const near = neighbourhood(model, options.selected);
  // On a narrow chart the names go above their nodes and the links take the whole width;
  // otherwise the names take the sides, and at least a third of the width stays for the links.
  const narrow = options.width < NARROW;
  const labelWidth = Math.round(narrow ? options.width * 0.46 : Math.max(120, Math.min(230, options.width * 0.31)));
  const rows = Math.max(model.agents.length, model.destinations.length, 1);
  // The longer side takes a row for each node. The shorter one is not spread evenly: each of its
  // nodes goes to the middle of the ones it is linked to, so that its links fan out around it
  // instead of crossing the whole drawing, and keeps at least a row from its neighbours.
  const heights = rowsOf(model, rows);
  const most = Math.max(1, ...model.edges.map(edge => edge.connections));
  const byId = new Map([...model.agents, ...model.destinations].map(node => [node.id, node]));
  const both = new Set<string>();
  const seen = new Set<string>();
  for (const edge of model.edges) {
    const pair = `${edge.source}\n${edge.target}`;
    if (seen.has(pair)) both.add(pair);
    seen.add(pair);
  }
  const dim = (id: string) => near !== undefined && !near.has(id);

  const label = (node: GraphNode) => ({
    show: true,
    position: narrow ? ('top' as const) : node.kind === 'agent' ? ('left' as const) : ('right' as const),
    align: narrow ? (node.kind === 'agent' ? ('left' as const) : ('right' as const)) : undefined,
    // Above the node, starting (or ending) at its edge.
    offset: narrow ? [node.kind === 'agent' ? -6 : 6, 0] : undefined,
    // Cut here, in the middle, to what fits (about 7 px a character); `overflow` below only catches what the estimate missed.
    formatter: shorten(node.label, Math.floor(labelWidth / (node.kind === 'destination' ? 7.4 : 6.6))).replace(/[{}|]/g, ' '),
    color: dim(node.id) ? withAlpha(palette.muted, 0.6) : palette.text,
    fontSize: narrow ? 11.5 : 12,
    fontFamily: node.kind === 'destination' ? palette.mono : undefined,
    fontWeight: node.id === options.selected ? ('bold' as const) : ('normal' as const),
    width: labelWidth,
    overflow: 'truncate' as const,
    distance: narrow ? 5 : 6,
    // Above its node a name lies where links pass: it keeps a ground of its own to stay readable.
    backgroundColor: narrow ? withAlpha(palette.surface, 0.82) : undefined,
    padding: narrow ? [1, 3] : undefined,
    borderRadius: 3,
  });
  const shape = (node: GraphNode) => {
    if (node.kind === 'agent') return { symbol: 'roundRect', color: palette.muted, borderColor: palette.muted };
    if (node.denied > 0 && node.allowed > 0) return { symbol: 'triangle', color: palette.allow, borderColor: palette.deny };
    if (node.denied > 0) return { symbol: 'diamond', color: palette.deny, borderColor: palette.deny };
    return { symbol: 'circle', color: palette.allow, borderColor: palette.allow };
  };
  const point = (node: GraphNode) => {
    const { symbol, color, borderColor } = shape(node);
    return {
      id: node.id,
      name: node.id,
      value: [node.kind === 'agent' ? 0 : 1, heights.get(node.id) ?? 0],
      symbol,
      symbolSize: node.id === options.selected ? 16 : 12,
      itemStyle: { color, borderColor, borderWidth: symbol === 'triangle' ? 2 : 0, opacity: dim(node.id) ? 0.25 : 1 },
      label: label(node),
    };
  };

  return {
    tooltip: {
      trigger: 'item',
      ...theme.tooltip,
      confine: true,
      formatter: (params: unknown) => {
        const item = params as { dataType?: string; data: { id?: string; source?: string; target?: string; verdict?: Verdict; connections?: number } };
        if (item.dataType === 'edge') {
          const source = byId.get(item.data.source ?? '');
          const target = byId.get(item.data.target ?? '');
          if (!source || !target || !item.data.verdict) return '';
          return `${escapeHtml(source.label)} → ${escapeHtml(target.label)}<br/>${number(item.data.connections)} ${VERDICT_LABEL[item.data.verdict]}`;
        }
        const node = byId.get(item.data.id ?? '');
        return node ? escapeHtml(describeNode(node)) : '';
      },
    },
    grid: narrow ? { left: 10, right: 10, top: 10, bottom: 0 } : { left: labelWidth + 16, right: labelWidth + 16, top: 4, bottom: 4 },
    xAxis: { type: 'value', min: 0, max: 1, show: false },
    yAxis: { type: 'value', min: 0, max: rows, inverse: true, show: false },
    series: [
      {
        type: 'graph',
        coordinateSystem: 'cartesian2d',
        // The view states what is selected; hovering adds nothing that would fight with it.
        emphasis: { disabled: true },
        edgeSymbol: ['none', 'arrow'],
        edgeSymbolSize: 6,
        cursor: 'pointer',
        data: [
          ...model.agents.map(point),
          ...model.destinations.map(point),
        ],
        links: model.edges.map(edge => {
          const color = edge.verdict === 'denied' ? palette.deny : palette.allow;
          const off = near !== undefined && !(edge.source === options.selected || edge.target === options.selected);
          // An agent that was both allowed and blocked at one destination has two links: they part ways.
          const curveness = both.has(`${edge.source}\n${edge.target}`) ? (edge.verdict === 'denied' ? -0.16 : 0.16) : 0;
          return {
            source: edge.source,
            target: edge.target,
            verdict: edge.verdict,
            connections: edge.connections,
            lineStyle: {
              color,
              width: 1 + 3.5 * Math.sqrt(edge.connections / most),
              type: edge.verdict === 'denied' ? ([5, 4] as number[]) : ('solid' as const),
              opacity: off ? 0.08 : 0.8,
              curveness,
            },
          };
        }),
      },
    ],
  };
}

/** The legend, as part of the page: it wraps where there is no room and reads the same in both themes. */
function Legend() {
  const line = (dashed: boolean, width: number) => (
    <svg viewBox="0 0 30 10" width="30" height="10" aria-hidden="true" focusable="false">
      <line x1="1" y1="5" x2="29" y2="5" stroke="currentColor" strokeWidth={width} strokeDasharray={dashed ? '5 4' : undefined} />
    </svg>
  );
  const mark = (shape: React.ReactNode) => (
    <svg viewBox="0 0 12 12" width="12" height="12" aria-hidden="true" focusable="false">
      {shape}
    </svg>
  );
  return (
    <ul className="at-graph-legend" aria-label="Legend">
      <li data-verdict="agent">{mark(<rect x="1" y="1" width="10" height="10" rx="2.5" fill="currentColor" />)}Agent</li>
      <li data-verdict="allowed">{mark(<circle cx="6" cy="6" r="5" fill="currentColor" />)}Destination, allowed</li>
      <li data-verdict="denied">{mark(<path d="M6 0.5 11.5 6 6 11.5 0.5 6Z" fill="currentColor" />)}Destination, blocked</li>
      <li data-verdict="mixed">
        {mark(<path d="M6 1.5 11 10.5H1Z" fill="var(--at-allow)" stroke="var(--at-deny)" strokeWidth="1.6" strokeLinejoin="round" />)}
        Destination, both
      </li>
      <li data-verdict="allowed">{line(false, 2)}Allowed</li>
      <li data-verdict="denied">{line(true, 2)}Blocked (dashed)</li>
      <li data-verdict="agent">
        {line(false, 1)}
        {line(false, 4)}
        Fewer to more connections
      </li>
    </ul>
  );
}

/**
 * Agents and the destinations they connect to, as a graph and as a table of the same links.
 * A node is chosen with the list above the graph (or by clicking it): its links stay and the
 * rest fade, and the table shows only its rows. The drawing itself takes no focus; everything
 * it does is done by the controls around it.
 */
export function NetworkGraph(props: { flows: NetworkFlows }) {
  const palette = usePalette();
  const [verdict, setVerdict] = React.useState<VerdictFilter>('all');
  const [view, setView] = React.useState<'graph' | 'table'>('graph');
  const [picked, setPicked] = React.useState('');
  const selectId = React.useId();

  const everything = React.useMemo(() => graphModel(props.flows, { limit: Infinity }), [props.flows]);
  // The graph draws the destinations with most connections; the table lists every link.
  const complete = React.useMemo(() => graphModel(props.flows, { verdict, limit: Infinity }), [props.flows, verdict]);
  const model = React.useMemo(() => graphModel(props.flows, { verdict }), [props.flows, verdict]);
  const nodes = React.useMemo(() => [...model.agents, ...model.destinations], [model]);
  // A node that the filter or a new period took away is no longer selected.
  const selected = nodes.find(node => node.id === picked);
  const option = React.useCallback(
    (width: number) => graphOption(model, palette, { width, selected: selected?.id }),
    [model, palette, selected?.id]
  );
  const onPick = React.useCallback((pick: ChartPick) => {
    if (pick.dataType === 'node' && pick.id) setPicked(previous => (previous === pick.id ? '' : pick.id ?? ''));
  }, []);

  if (everything.edges.length === 0) return <EmptyState title="No connections in this period" />;

  const links = (which: Verdict) => everything.edges.filter(edge => edge.verdict === which).length;
  const labelOf = new Map([...complete.agents, ...complete.destinations].map(node => [node.id, node.label]));
  const rows = complete.edges
    .filter(edge => !selected || edge.source === selected.id || edge.target === selected.id)
    .sort((a, b) => b.connections - a.connections || a.source.localeCompare(b.source) || a.target.localeCompare(b.target));
  const allowed = model.edges.reduce((sum, edge) => sum + (edge.verdict === 'allowed' ? edge.connections : 0), 0);
  const denied = model.edges.reduce((sum, edge) => sum + (edge.verdict === 'denied' ? edge.connections : 0), 0);
  const hidden = model.totalDestinations - model.destinations.length;
  const summary = selected
    ? describeNode(selected)
    : `${count(model.agents.length, 'agent')} and ${count(model.destinations.length, 'destination')}: ${tally(allowed, denied)}`;
  const withBytes = rows.some(edge => edge.bytes !== undefined);

  return (
    <div className="at-graph">
      <div className="at-toolbar at-graph-controls">
        <Segmented<VerdictFilter>
          label="Verdict"
          value={verdict}
          onChange={setVerdict}
          options={[
            { value: 'all', label: 'All', count: everything.edges.length },
            { value: 'allowed', label: 'Allowed', count: links('allowed') },
            { value: 'denied', label: 'Blocked', count: links('denied') },
          ]}
        />
        <label className="at-inline-label" htmlFor={selectId}>
          Highlight
          <select id={selectId} className="at-select" value={selected?.id ?? ''} onChange={event => setPicked(event.target.value)}>
            <option value="">Everything</option>
            <optgroup label="Agents">
              {model.agents.map(node => (
                <option key={node.id} value={node.id}>
                  {node.label}
                </option>
              ))}
            </optgroup>
            <optgroup label="Destinations">
              {[...model.destinations]
                .sort((a, b) => a.label.localeCompare(b.label))
                .map(node => (
                  <option key={node.id} value={node.id}>
                    {node.label}
                  </option>
                ))}
            </optgroup>
          </select>
        </label>
        <Segmented<'graph' | 'table'>
          label="Show as"
          value={view}
          onChange={setView}
          options={[
            { value: 'graph', label: 'Graph' },
            { value: 'table', label: 'Table' },
          ]}
        />
      </div>
      <p className="at-graph-summary" role="status">
        {summary}
        {hidden > 0 && ` · the ${model.destinations.length} destinations with most connections, of ${model.totalDestinations}`}
      </p>
      {model.edges.length === 0 ? (
        <EmptyState title={verdict === 'denied' ? 'Nothing was blocked in this period' : 'Nothing was allowed in this period'} />
      ) : view === 'graph' ? (
        <>
          <Chart
            label={`Graph of ${count(model.agents.length, 'agent')} and the ${count(model.destinations.length, 'destination')} they connect to; ${count(
              model.edges.filter(edge => edge.verdict === 'denied').length,
              'link'
            )} blocked. “Show as table” lists every link.`}
            height={width => graphHeight(model, width)}
            option={option}
            onPick={onPick}
          />
          <Legend />
        </>
      ) : (
        <DataTable
          caption="Connections by agent and destination"
          rows={rows}
          rowKey={edge => `${edge.source} ${edge.target} ${edge.verdict}`}
          empty={<EmptyState title="No connections" />}
          columns={[
            { header: 'Agent', cell: edge => <span className="at-id">{labelOf.get(edge.source)}</span> },
            { header: 'Destination', cell: edge => <code className="at-long">{labelOf.get(edge.target)}</code> },
            {
              header: 'Verdict',
              cell: edge =>
                edge.verdict === 'denied' ? (
                  <Badge tone="danger" dot>
                    Blocked
                  </Badge>
                ) : (
                  <Badge tone="success" dot>
                    Allowed
                  </Badge>
                ),
            },
            { header: 'Connections', numeric: true, cell: edge => number(edge.connections) },
            ...(withBytes ? [{ header: 'Bytes', numeric: true, cell: (edge: GraphEdge) => bytes(edge.bytes) }] : []),
          ]}
        />
      )}
    </div>
  );
}
