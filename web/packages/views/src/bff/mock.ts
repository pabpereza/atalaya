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

// Simulated BFF for development and tests: deterministic data in the shapes of
// docs/bff-api.md, so the views can be built before the real endpoints exist.

import {
  AuditEntry,
  AuditPage,
  AuditParams,
  BffClient,
  BffUnavailableError,
  ConversationEvent,
  Decision,
  DecisionParams,
  QueryId,
  QueryParams,
  QueryResults,
  StreamHandlers,
  TimeRange,
  TimeSeries,
} from './types';

const RANGE_MS: Record<TimeRange, number> = {
  '1h': 3600e3,
  '6h': 6 * 3600e3,
  '24h': 24 * 3600e3,
  '7d': 7 * 24 * 3600e3,
};

/** Small deterministic generator, so charts and tests do not change between runs. */
function generator(seed: number) {
  let state = seed;
  return () => {
    state = (state * 1664525 + 1013904223) % 4294967296;
    return state / 4294967296;
  };
}

function series(names: string[], range: TimeRange, scale: number, seed: number, now: number): TimeSeries {
  const points = 24;
  const step = RANGE_MS[range] / points;
  const random = generator(seed);
  return {
    series: names.map((name, index) => ({
      name,
      points: Array.from({ length: points }, (_, i): [number, number] => [
        Math.round(now - (points - 1 - i) * step),
        Math.round(random() * scale * (index === 0 ? 1 : 0.35)),
      ]),
    })),
  };
}

const AGENTS = ['sre-agent', 'docs-agent', 'incident-responder'];

export interface MockBffOptions {
  /** Fixed "now" for reproducible data. */
  now?: number;
  /** Delay before the simulated agent answers a message, in milliseconds. */
  replyDelayMs?: number;
}

export function createMockBffClient(options: MockBffOptions = {}): BffClient {
  const now = () => options.now ?? Date.now();
  const conversations = new Map<string, ConversationEvent[]>();
  const listeners = new Map<string, Set<StreamHandlers<ConversationEvent>>>();
  let sequence = 0;
  const nextId = () => `evt-${++sequence}`;
  const at = (offsetMs: number) => new Date(now() - offsetMs).toISOString();

  const conversation = (namespace: string, session: string) => {
    const key = `${namespace}/${session}`;
    let events = conversations.get(key);
    if (!events) {
      events = [
        { id: nextId(), time: at(300e3), type: 'status', phase: 'Working' },
        { id: nextId(), time: at(299e3), type: 'message', role: 'user', text: 'Why is checkout latency high since 10:00?' },
        {
          id: nextId(),
          time: at(290e3),
          type: 'tool',
          connector: 'dynatrace-prod',
          tool: 'query_metrics',
          arguments: '{"metric":"service.response.time","service":"checkout"}',
          status: 'succeeded',
          durationMs: 420,
          policyId: 'sre-dynatrace/read',
        },
        {
          id: nextId(),
          time: at(280e3),
          type: 'message',
          role: 'agent',
          text: 'Response time tripled after the 09:58 deployment. I would like to open a maintenance window while I roll it back.',
        },
        {
          id: nextId(),
          time: at(270e3),
          type: 'tool',
          connector: 'dynatrace-prod',
          tool: 'create_maintenance_window',
          arguments: '{"durationMinutes":30,"environment":"production"}',
          status: 'awaiting-approval',
          approval: 'approve-maintenance-window',
          policyId: 'sre-dynatrace/short-maintenance-window',
        },
        { id: nextId(), time: at(270e3), type: 'status', phase: 'AwaitingApproval' },
      ];
      conversations.set(key, events);
    }
    return { key, events };
  };

  const publish = (key: string, event: ConversationEvent) => {
    conversations.get(key)?.push(event);
    listeners.get(key)?.forEach(handlers => handlers.onEvent(event));
  };

  const decisions = (): Decision[] => {
    const random = generator(7);
    const targets: Pick<Decision, 'kind' | 'decision' | 'target' | 'policyId' | 'reason' | 'message'>[] = [
      { kind: 'tool', decision: 'allow', target: 'dynatrace-prod/query_metrics', policyId: 'sre-dynatrace/read' },
      {
        kind: 'tool',
        decision: 'approval',
        target: 'dynatrace-prod/create_maintenance_window',
        policyId: 'sre-dynatrace/short-maintenance-window',
      },
      { kind: 'tool', decision: 'deny', target: 'ssh-staging/exec', reason: 'no-matching-rule', message: 'No grant allows this tool' },
      { kind: 'egress', decision: 'allow', target: 'docs.nginx.com:443', policyId: 'AgentPolicy/team-sre/docs', reason: 'allowed' },
      {
        kind: 'egress',
        decision: 'deny',
        target: 'pastebin.com:443',
        policyId: 'builtin/default-deny',
        reason: 'host-not-allowed',
        message: 'No AgentPolicy bound to the agent allows this host',
      },
      {
        kind: 'egress',
        decision: 'deny',
        target: '169.254.169.254:80',
        policyId: 'builtin/ip-literal',
        reason: 'ip-literal',
        message: 'IP addresses are not accepted as destination',
      },
    ];
    return Array.from({ length: 40 }, (_, i) => {
      const target = targets[Math.floor(random() * targets.length)];
      const agent = AGENTS[Math.floor(random() * AGENTS.length)];
      return {
        id: `dec-${i}`,
        time: at(i * 95e3),
        namespace: 'team-sre',
        agent,
        session: `${agent}-${1000 + i}`,
        ...target,
      };
    });
  };

  const audit = (): AuditEntry[] => {
    const fromDecisions: AuditEntry[] = decisions().map(d => ({
      id: `aud-${d.id}`,
      time: d.time,
      actor: { type: 'agent', name: `${d.namespace}/${d.agent}` },
      action: d.kind === 'tool' ? 'tool.call' : 'egress.connect',
      resource: { kind: d.kind === 'tool' ? 'Tool' : 'Host', name: d.target },
      decision: d.decision,
      policyId: d.policyId,
      session: d.session,
      traceId: `4bf92f3577b34da6a3ce929d0e0e${String(4700 + Number(d.id.slice(4))).padStart(4, '0')}`,
      message: d.message,
    }));
    const people: AuditEntry[] = [
      {
        id: 'aud-user-1',
        time: at(120e3),
        actor: { type: 'user', name: 'maria@example.com' },
        action: 'approval.approve',
        resource: { kind: 'ToolApproval', namespace: 'team-sre', name: 'restart-checkout' },
        decision: 'allow',
        message: 'ok for staging',
      },
      {
        id: 'aud-user-2',
        time: at(900e3),
        actor: { type: 'user', name: 'pablo@example.com' },
        action: 'session.create',
        resource: { kind: 'AgentSession', namespace: 'team-sre', name: 'sre-agent-1003' },
      },
    ];
    return [...people, ...fromDecisions].sort((a, b) => b.time.localeCompare(a.time));
  };

  return {
    async conversation(namespace, session) {
      return [...conversation(namespace, session).events];
    },
    streamConversation(namespace, session, _after, handlers) {
      const { key } = conversation(namespace, session);
      let set = listeners.get(key);
      if (!set) {
        set = new Set();
        listeners.set(key, set);
      }
      set.add(handlers);
      return () => {
        set?.delete(handlers);
      };
    },
    async sendMessage(namespace, session, text) {
      const { key } = conversation(namespace, session);
      publish(key, { id: nextId(), time: new Date(now()).toISOString(), type: 'message', role: 'user', text });
      setTimeout(() => {
        publish(key, {
          id: nextId(),
          time: new Date(now()).toISOString(),
          type: 'message',
          role: 'agent',
          text: `Understood: "${text}". (Simulated answer.)`,
        });
      }, options.replyDelayMs ?? 600);
    },
    async cancelSession(namespace, session) {
      const { key } = conversation(namespace, session);
      publish(key, { id: nextId(), time: new Date(now()).toISOString(), type: 'status', phase: 'Cancelled' });
    },
    async query<Q extends QueryId>(id: Q, params: QueryParams = {}): Promise<QueryResults[Q]> {
      const range = params.range ?? '24h';
      const results: QueryResults = {
        'security.decisions.timeseries': series(['allow', 'deny', 'approval'], range, 120, 1, now()),
        'security.denials.by-agent': {
          items: [
            { key: 'team-sre/incident-responder', value: 41 },
            { key: 'team-sre/docs-agent', value: 17 },
            { key: 'team-sre/sre-agent', value: 6 },
          ],
        },
        'security.denials.by-rule': {
          items: [
            { key: 'builtin/default-deny', value: 33 },
            { key: 'builtin/ip-literal', value: 14 },
            { key: 'no-matching-rule', value: 11 },
            { key: 'ClusterEgressPolicy/baseline', value: 6 },
          ],
        },
        'network.connections.timeseries': series(['allowed', 'denied'], range, 300, 2, now()),
        'network.flows': {
          links: [
            { namespace: 'team-sre', agent: 'sre-agent', destination: 'api.dynatrace.example', verdict: 'allowed', connections: 320 },
            { namespace: 'team-sre', agent: 'sre-agent', destination: 'docs.nginx.com', verdict: 'allowed', connections: 54 },
            { namespace: 'team-sre', agent: 'docs-agent', destination: 'en.wikipedia.org', verdict: 'allowed', connections: 210 },
            { namespace: 'team-sre', agent: 'docs-agent', destination: 'pastebin.com', verdict: 'denied', connections: 17 },
            { namespace: 'team-sre', agent: 'incident-responder', destination: '169.254.169.254', verdict: 'denied', connections: 14 },
            { namespace: 'team-sre', agent: 'incident-responder', destination: 'api.github.com', verdict: 'allowed', connections: 96 },
          ],
        },
        'network.destinations': {
          items: [
            { host: 'api.dynatrace.example', port: 443, allowed: 320, denied: 0, bytesSent: 182_000, bytesReceived: 2_410_000, agents: ['sre-agent'], lastSeen: at(20e3) },
            { host: 'en.wikipedia.org', port: 443, allowed: 210, denied: 0, bytesSent: 96_000, bytesReceived: 8_800_000, agents: ['docs-agent'], lastSeen: at(65e3) },
            { host: 'api.github.com', port: 443, allowed: 96, denied: 0, bytesSent: 51_000, bytesReceived: 640_000, agents: ['incident-responder'], lastSeen: at(140e3) },
            { host: 'docs.nginx.com', port: 443, allowed: 54, denied: 0, bytesSent: 12_000, bytesReceived: 930_000, agents: ['sre-agent'], lastSeen: at(600e3) },
            { host: 'pastebin.com', port: 443, allowed: 0, denied: 17, agents: ['docs-agent'], lastSeen: at(800e3) },
            { host: '169.254.169.254', port: 80, allowed: 0, denied: 14, agents: ['incident-responder'], lastSeen: at(1200e3) },
          ],
        },
        'usage.tokens.timeseries': series(AGENTS, range, 9000, 3, now()),
        'usage.by-agent': {
          items: [
            { namespace: 'team-sre', agent: 'sre-agent', model: 'claude-sonnet-5-5', inputTokens: 148_200, outputTokens: 21_400, costEUR: '0.70' },
            { namespace: 'team-sre', agent: 'docs-agent', model: 'qwen2.5-3b', inputTokens: 96_300, outputTokens: 30_100, costEUR: '0' },
            { namespace: 'team-sre', agent: 'incident-responder', model: 'claude-sonnet-5-5', inputTokens: 61_000, outputTokens: 9_800, costEUR: '0.30' },
          ],
        },
      };
      return results[id];
    },
    async decisions(params: DecisionParams = {}) {
      return decisions()
        .filter(d => !params.kind || d.kind === params.kind)
        .filter(d => !params.decision || d.decision === params.decision)
        .filter(d => !params.namespace || d.namespace === params.namespace)
        .filter(d => !params.agent || d.agent === params.agent)
        .slice(0, params.limit ?? 100);
    },
    streamDecisions() {
      return () => undefined;
    },
    async audit(params: AuditParams = {}): Promise<AuditPage> {
      const text = params.q?.toLowerCase();
      const all = audit()
        .filter(e => !params.actor || e.actor.name.includes(params.actor))
        .filter(e => !params.action || e.action === params.action)
        .filter(e => !params.decision || e.decision === params.decision)
        .filter(e => !text || JSON.stringify(e).toLowerCase().includes(text));
      const start = params.continue ? Number(params.continue) : 0;
      const limit = params.limit ?? 20;
      const items = all.slice(start, start + limit);
      return { items, continue: start + limit < all.length ? String(start + limit) : undefined };
    },
  };
}

/** A BFF that serves nothing yet: every call answers as a missing endpoint would. */
export function createUnavailableBffClient(): BffClient {
  const missing = async (): Promise<never> => {
    throw new BffUnavailableError('Not Found', 404);
  };
  const noStream = (_a: unknown, handlers: StreamHandlers<never>) => {
    queueMicrotask(() => handlers.onError(new BffUnavailableError('Not Found', 404)));
    return () => undefined;
  };
  return {
    conversation: missing,
    streamConversation: (_n, _s, _a, handlers) => noStream(undefined, handlers as StreamHandlers<never>),
    sendMessage: missing,
    cancelSession: missing,
    query: missing,
    decisions: missing,
    streamDecisions: (_p, handlers) => noStream(undefined, handlers as StreamHandlers<never>),
    audit: missing,
  };
}
