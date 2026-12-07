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

// TypeScript shapes of the Atalaya custom resources (agents.tfg.dev/v1alpha1).
// They follow docs/api.md; only the fields the views read are typed.

export interface ObjectMeta {
  name: string;
  namespace?: string;
  uid?: string;
  resourceVersion?: string;
  creationTimestamp?: string;
  deletionTimestamp?: string;
  generateName?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}

export interface KubeObject<Spec = unknown, Status = unknown> {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: Spec;
  status?: Status;
}

export interface KubeList<T> {
  metadata?: { resourceVersion?: string; continue?: string };
  items: T[];
}

export interface Condition {
  type: string;
  status: 'True' | 'False' | 'Unknown';
  reason?: string;
  message?: string;
  lastTransitionTime?: string;
}

export interface LabelSelector {
  matchLabels?: Record<string, string>;
  matchExpressions?: { key: string; operator: string; values?: string[] }[];
}

/** A reference to a secret. The consoles only ever see this reference, never a value. */
export interface SecretRef {
  store?: string;
  path: string;
  key?: string;
}

export interface EffectivePermission {
  connector: string;
  tools?: string[];
  /** Tools some covering rule holds for approval. */
  approvalRequired?: string[];
  /** Tools a deny rule without conditions refuses, whatever the grants allow: names, "*" or "METHOD path". */
  denied?: string[];
  grants?: string[];
}

export type Agent = KubeObject<
  {
    image: string;
    command?: string[];
    adapter?: string;
    model?: { provider: string; name: string };
    requirements?: { isolation?: 'container' | 'userspace-kernel' | 'microvm' };
    warmPool?: { replicas?: number };
  },
  {
    readySandboxes?: number;
    effectivePermissions?: EffectivePermission[];
    /** The AgentPolicies bound to the agent, as the operator computed them. */
    policies?: string[];
    conditions?: Condition[];
  }
>;

export type SessionPhase =
  | 'Pending'
  | 'Working'
  | 'AwaitingInput'
  | 'AwaitingApproval'
  | 'Paused'
  | 'Completed'
  | 'Failed'
  | 'Cancelled';

export type AgentSession = KubeObject<
  {
    agent: string;
    input?: string;
    limits?: { maxDuration?: string };
    /** Asks the operator to end the session; once true it cannot go back (docs/api.md). */
    cancelRequested?: boolean;
  },
  {
    phase?: SessionPhase;
    sandbox?: string;
    startedAt?: string;
    completedAt?: string;
    pendingApprovals?: { name: string; connector?: string; tool?: string; expiresAt?: string }[];
    conditions?: Condition[];
  }
>;

export type ToolApproval = KubeObject<
  {
    session: string;
    agent: string;
    connector: string;
    tool: string;
    /** The call's arguments: a JSON object serialized in a string. */
    arguments?: string;
    rule?: { grant: string; name: string };
    expiresAt?: string;
    decision?: 'Approved' | 'Rejected';
    comment?: string;
  },
  { phase?: 'Pending' | 'Approved' | 'Rejected' | 'Expired'; decidedAt?: string; conditions?: Condition[] }
>;

export interface CredentialInjection {
  type?: string;
  name?: string;
  secretRef?: SecretRef;
}

export type Connector = KubeObject<
  {
    type: 'mcp' | 'ssh' | 'http';
    description?: string;
    mcp?: { url: string; auth?: CredentialInjection };
    ssh?: {
      hosts: string[];
      port?: number;
      user?: string;
      auth?: { secretRef?: SecretRef; principal?: string; ttl?: string };
      commands?: { binary: string }[];
    };
    http?: {
      baseURL: string;
      auth?: CredentialInjection;
      operations?: { name: string; method: string; path: string }[];
    };
  },
  { conditions?: Condition[] }
>;

/**
 * Selects tool calls, to deny them or to hold them for approval: MCP tools (with optional conditions
 * on the arguments) or, for http connectors, methods and paths.
 */
export interface ToolMatch {
  name: string;
  /** Connector the rule is about; "*" is every connector. Required in an AgentPolicy, absent in a grant. */
  connector?: string;
  tools?: string[];
  when?: unknown[];
  methods?: string[];
  paths?: string[];
}

export type ConnectorGrant = KubeObject<
  {
    connector: string;
    subjects?: { namespaceSelector?: LabelSelector; agentSelector?: LabelSelector }[];
    tools?: { name: string; tools?: string[]; requireApproval?: boolean; when?: unknown[] }[];
    http?: { name: string; methods?: string[]; paths?: string[]; requireApproval?: boolean }[];
    /** Refuses the calls it matches, whatever any rule allows. */
    deny?: ToolMatch[];
    approvalTimeout?: string;
  },
  { matchedAgents?: number; conditions?: Condition[] }
>;

export interface EgressRule {
  hosts: string[];
  /** Default: 443. */
  ports?: number[];
}

export interface EgressDenyRule {
  hosts: string[];
  /** Empty: every port. */
  ports?: number[];
}

/**
 * A reusable policy: where the agents it is bound to may and may not connect, and which tool
 * calls are denied or held for approval. It names no agents: a PolicyBinding applies it. It never gives
 * access to a connector; only a ConnectorGrant does.
 */
export type AgentPolicy = KubeObject<
  {
    description?: string;
    egress?: { allow?: EgressRule[]; deny?: EgressDenyRule[] };
    tools?: { deny?: ToolMatch[]; requireApproval?: ToolMatch[]; approvalTimeout?: string };
  },
  { boundAgents?: number; conditions?: Condition[] }
>;

/** Applies AgentPolicies of its namespace to agents: by name, by label selector ({} is every agent), or both. */
export type PolicyBinding = KubeObject<
  { policies: { name: string }[]; agents?: string[]; agentSelector?: LabelSelector },
  { matchedAgents?: number; conditions?: Condition[] }
>;

/** The platform-wide ceiling over every AgentPolicy (cluster-scoped). */
export type ClusterEgressPolicy = KubeObject<
  { deny?: { cidrs?: string[]; hosts?: string[] }; allowedPorts?: number[] },
  { conditions?: Condition[] }
>;

export type Budget = KubeObject<
  {
    agentSelector?: LabelSelector;
    scope?: 'PerAgent' | 'Shared';
    period?: 'Daily' | 'Weekly' | 'Monthly';
    limits?: { tokens?: number; costEUR?: string };
    alertThresholds?: number[];
    onExceeded?: 'Deny' | 'Pause';
  },
  {
    periodStart?: string;
    usage?: { agent?: string; tokens?: number; costEUR?: string; exceeded?: boolean }[];
    conditions?: Condition[];
  }
>;

export type ModelProviderType = 'openai-compatible' | 'openai' | 'anthropic';

export type ModelProvider = KubeObject<
  {
    type: ModelProviderType;
    url?: string;
    /** Only where the key is kept: the value never reaches the API, the consoles or the sandbox. */
    auth?: { secretRef: SecretRef };
    models: { name: string; priceEURPerMTokens?: { input: string | number; output: string | number } }[];
  },
  { conditions?: Condition[] }
>;

/** Label the operator sets on every session a schedule creates, with the schedule's name. */
export const LABEL_SCHEDULE = 'agents.tfg.dev/schedule';

export type AgentSchedule = KubeObject<
  {
    agent: string;
    input: string;
    /** Five-field cron expression, or @hourly, @daily, @weekly, @monthly. */
    schedule: string;
    timeZone?: string;
    suspend?: boolean;
    concurrencyPolicy?: 'Forbid' | 'Allow' | 'Replace';
    limits?: { maxDuration?: string };
    historyLimit?: number;
  },
  {
    lastScheduleTime?: string;
    nextScheduleTime?: string;
    lastSession?: string;
    active?: string[];
    conditions?: Condition[];
  }
>;

export interface Namespace {
  metadata: ObjectMeta;
}

/** A resource the views can address in the Kubernetes API. */
export interface Resource {
  group: string;
  version: string;
  plural: string;
  kind: string;
  namespaced: boolean;
}

const atalaya = (plural: string, kind: string, namespaced: boolean): Resource => ({
  group: 'agents.tfg.dev',
  version: 'v1alpha1',
  plural,
  kind,
  namespaced,
});

export const RESOURCES = {
  agents: atalaya('agents', 'Agent', true),
  sessions: atalaya('agentsessions', 'AgentSession', true),
  schedules: atalaya('agentschedules', 'AgentSchedule', true),
  approvals: atalaya('toolapprovals', 'ToolApproval', true),
  agentPolicies: atalaya('agentpolicies', 'AgentPolicy', true),
  policyBindings: atalaya('policybindings', 'PolicyBinding', true),
  budgets: atalaya('budgets', 'Budget', true),
  connectors: atalaya('connectors', 'Connector', false),
  grants: atalaya('connectorgrants', 'ConnectorGrant', false),
  modelProviders: atalaya('modelproviders', 'ModelProvider', false),
  clusterEgressPolicies: atalaya('clusteregresspolicies', 'ClusterEgressPolicy', false),
  namespaces: { group: '', version: 'v1', plural: 'namespaces', kind: 'Namespace', namespaced: false },
} satisfies Record<string, Resource>;

/** A JSON schema node as published by the API server's OpenAPI v3 document. */
export interface JsonSchema {
  type?: string;
  description?: string;
  properties?: Record<string, JsonSchema>;
  required?: string[];
  items?: JsonSchema;
  enum?: unknown[];
  default?: unknown;
  format?: string;
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  pattern?: string;
  additionalProperties?: boolean | JsonSchema;
  allOf?: JsonSchema[];
  $ref?: string;
  'x-kubernetes-int-or-string'?: boolean;
  'x-kubernetes-preserve-unknown-fields'?: boolean;
}

export type WatchEventType = 'ADDED' | 'MODIFIED' | 'DELETED';

export interface WatchHandlers<T> {
  onEvent(type: WatchEventType, object: T): void;
  /** The watch ended and cannot be resumed from the last version: list again. */
  onExpired(): void;
  /** The watch failed (network, RBAC). The caller decides whether to retry. */
  onError(error: Error): void;
}

/** Error returned by the Kubernetes API, with its HTTP status. */
export class KubeError extends Error {
  status: number;
  reason?: string;
  constructor(status: number, message: string, reason?: string) {
    super(message);
    this.name = 'KubeError';
    this.status = status;
    this.reason = reason;
  }
}

/**
 * What the views need from Kubernetes. Each shell provides one: over Headlamp's
 * backend in the plugin, over the BFF's proxy in the web console, in memory in tests.
 * Every call runs with the user's own credentials, so RBAC decides what works.
 */
export interface KubeClient {
  list<T>(resource: Resource, namespace?: string): Promise<KubeList<T>>;
  get<T>(resource: Resource, namespace: string | undefined, name: string): Promise<T>;
  create<T>(resource: Resource, namespace: string | undefined, body: unknown): Promise<T>;
  /** JSON merge patch. */
  patch<T>(resource: Resource, namespace: string | undefined, name: string, patch: unknown): Promise<T>;
  remove(resource: Resource, namespace: string | undefined, name: string): Promise<void>;
  /**
   * How many watches may be open at once, when the transport limits it: a browser opens at most six
   * HTTP/1.1 connections to a host, and every watch holds one while it lasts. Unset: no limit.
   */
  maxWatches?: number;
  /** Streams changes after `resourceVersion`; returns a function that stops the watch. */
  watch<T>(
    resource: Resource,
    namespace: string | undefined,
    resourceVersion: string | undefined,
    handlers: WatchHandlers<T>
  ): () => void;
  /** OpenAPI schema of the kind, as served by the API server. */
  schema(resource: Resource): Promise<JsonSchema>;
  /** SelfSubjectAccessReview: may the user do this? */
  canI(verb: string, resource: Resource, namespace?: string): Promise<boolean>;
}
