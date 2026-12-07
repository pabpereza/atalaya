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

// The BFF contract as the views use it. docs/bff-api.md is the reference;
// this file and that page change together.

/** One entry of a session's conversation. */
export type ConversationEvent =
  | {
      id: string;
      time: string;
      type: 'message';
      role: 'user' | 'agent';
      text: string;
    }
  | {
      id: string;
      time: string;
      type: 'tool';
      connector: string;
      tool: string;
      /** Arguments as a JSON object in a string, as in ToolApproval. Secrets are never included. */
      arguments?: string;
      status: 'started' | 'succeeded' | 'failed' | 'denied' | 'awaiting-approval';
      /** Name of the ToolApproval when the call waits for one. */
      approval?: string;
      durationMs?: number;
      /** Rule that allowed or denied the call, as `<grant>/<rule>`. */
      policyId?: string;
      message?: string;
    }
  | {
      id: string;
      time: string;
      type: 'status';
      phase: string;
      message?: string;
    };

export type TimeRange = '1h' | '6h' | '24h' | '7d';

export interface QueryParams {
  namespace?: string;
  agent?: string;
  range?: TimeRange;
}

export interface TimeSeries {
  /** Series, each with points as [unix milliseconds, value]. */
  series: { name: string; points: [number, number][] }[];
}

export interface Breakdown {
  items: { key: string; value: number }[];
}

export interface NetworkFlows {
  links: {
    namespace: string;
    agent: string;
    destination: string;
    verdict: 'allowed' | 'denied';
    connections: number;
    bytes?: number;
  }[];
}

/**
 * Where a host is, for the map of the Network view (docs/bff-api.md, "Location of
 * destinations"). The BFF sends it only when it runs with a geolocation database, and only
 * for the address the data plane used; the views draw the map only when the backend sends
 * it and never make a location up.
 */
export interface GeoPoint {
  latitude: number;
  longitude: number;
  /** ISO 3166-1 alpha-2. */
  country?: string;
  city?: string;
}

export interface NetworkDestination {
  host: string;
  port: number;
  allowed: number;
  denied: number;
  bytesSent?: number;
  bytesReceived?: number;
  agents: string[];
  lastSeen: string;
  /** Optional: see GeoPoint. Absent when the BFF has no geolocation database. */
  geo?: GeoPoint;
}

export interface NetworkDestinations {
  items: NetworkDestination[];
  /** Optional: where the cluster's connections leave from (the BFF's --geo-origin); the arcs of the map start here. */
  origin?: GeoPoint & { label?: string };
}

export interface UsageByAgent {
  items: {
    namespace: string;
    agent: string;
    model: string;
    inputTokens: number;
    outputTokens: number;
    costEUR: string;
  }[];
}

/** The predefined queries. The browser names one; it never sends PromQL or LogQL. */
export interface QueryResults {
  'security.decisions.timeseries': TimeSeries;
  'security.denials.by-agent': Breakdown;
  'security.denials.by-rule': Breakdown;
  'network.connections.timeseries': TimeSeries;
  'network.flows': NetworkFlows;
  'network.destinations': NetworkDestinations;
  'usage.tokens.timeseries': TimeSeries;
  'usage.by-agent': UsageByAgent;
}

export type QueryId = keyof QueryResults;

export interface Decision {
  id: string;
  time: string;
  /** `tool`: a tool call judged by the decision service. `egress`: a connection judged by the egress proxy. */
  kind: 'tool' | 'egress';
  decision: 'allow' | 'deny' | 'approval';
  namespace: string;
  agent: string;
  session?: string;
  /** `connector/tool` for tools, `host:port` for egress. */
  target: string;
  /** `<grant>/<rule>`, `AgentPolicy/<ns>/<name>` (egress), `AgentPolicy/<ns>/<name>/<rule>` (tools), `ClusterEgressPolicy/<name>` or `builtin/...`. */
  policyId?: string;
  reason?: string;
  message?: string;
}

export interface DecisionParams {
  namespace?: string;
  kind?: 'tool' | 'egress';
  decision?: 'allow' | 'deny' | 'approval';
  agent?: string;
  limit?: number;
}

export interface AuditEntry {
  id: string;
  time: string;
  actor: { type: 'user' | 'agent' | 'system'; name: string };
  action: string;
  resource?: { kind: string; namespace?: string; name: string };
  decision?: 'allow' | 'deny' | 'approval';
  policyId?: string;
  session?: string;
  traceId?: string;
  message?: string;
}

export interface AuditParams {
  namespace?: string;
  actor?: string;
  action?: string;
  decision?: 'allow' | 'deny' | 'approval';
  /** Free text over actor, action, resource and message. */
  q?: string;
  range?: TimeRange;
  limit?: number;
  continue?: string;
}

export interface AuditPage {
  items: AuditEntry[];
  /** Present when there are more entries; send it back to get the next page. */
  continue?: string;
}

export interface StreamHandlers<T> {
  onEvent(event: T): void;
  onError(error: Error): void;
}

/**
 * The BFF answered that it does not serve this (yet), or it cannot be reached.
 * Views show an empty state for it instead of an error.
 */
export class BffUnavailableError extends Error {
  status?: number;
  constructor(message: string, status?: number) {
    super(message);
    this.name = 'BffUnavailableError';
    this.status = status;
  }
}

/** The BFF refused the request: 401 or 403. */
export class BffForbiddenError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = 'BffForbiddenError';
    this.status = status;
  }
}

/** What the views need that is not in Kubernetes. */
export interface BffClient {
  conversation(namespace: string, session: string): Promise<ConversationEvent[]>;
  /** Streams conversation events after the event `after`; returns a function that closes the stream. */
  streamConversation(
    namespace: string,
    session: string,
    after: string | undefined,
    handlers: StreamHandlers<ConversationEvent>
  ): () => void;
  sendMessage(namespace: string, session: string, text: string): Promise<void>;
  cancelSession(namespace: string, session: string): Promise<void>;
  query<Q extends QueryId>(id: Q, params?: QueryParams): Promise<QueryResults[Q]>;
  decisions(params?: DecisionParams): Promise<Decision[]>;
  streamDecisions(params: DecisionParams | undefined, handlers: StreamHandlers<Decision>): () => void;
  audit(params?: AuditParams): Promise<AuditPage>;
}
