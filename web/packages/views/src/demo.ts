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

// Sample objects for the simulated mode and the tests: one team with three
// agents, sessions in every interesting phase, an approval waiting, connectors,
// grants, agent policies with their bindings and a budget. Names follow the examples of docs/api.md.

import { MockKubeClient } from './kube/mock';
import { Condition, JsonSchema, LABEL_SCHEDULE, RESOURCES } from './kube/types';

const ago = (now: number, ms: number) => new Date(now - ms).toISOString();

const condition = (type: string, ok: boolean, now: number, message = ''): Condition => ({
  type,
  status: ok ? 'True' : 'False',
  reason: ok ? 'Reconciled' : 'NotReady',
  message,
  lastTransitionTime: ago(now, 3600e3),
});

const metadata: JsonSchema = { type: 'object' };

/** Schemas in the shape the API server publishes them, trimmed to `spec`. */
const text: JsonSchema = { type: 'string' };
const texts: JsonSchema = { type: 'array', items: text };
const selector: JsonSchema = {
  type: 'object',
  properties: {
    matchLabels: { type: 'object', additionalProperties: text },
    matchExpressions: {
      type: 'array',
      items: { type: 'object', required: ['key', 'operator'], properties: { key: text, operator: text, values: texts } },
    },
  },
};
const secretRef: JsonSchema = {
  type: 'object',
  required: ['path'],
  properties: { store: { type: 'string', enum: ['openbao', 'kubernetes'], default: 'openbao' }, path: text, key: text },
};
const injection: JsonSchema = {
  type: 'object',
  required: ['secretRef'],
  properties: { type: { type: 'string', enum: ['bearer', 'basic', 'header', 'query'], default: 'bearer' }, name: text, secretRef },
};
const kind = (spec: JsonSchema): JsonSchema => ({ type: 'object', properties: { metadata, spec } });

const quantity: JsonSchema = { 'x-kubernetes-int-or-string': true };

/** ToolMatch: the deny and approval rules of grants and agent policies. */
const toolMatch = (withConnector: boolean): JsonSchema => ({
  type: 'array',
  items: {
    type: 'object',
    required: ['name'],
    properties: {
      name: { type: 'string', maxLength: 63, pattern: '^[a-z0-9]([a-z0-9-]*[a-z0-9])?$', description: 'Name of the rule, unique in its object.' },
      ...(withConnector ? { connector: { type: 'string', description: 'Connector the rule is about, by name; "*" is every connector.' } } : {}),
      tools: { ...texts, description: 'Tools by exact name; "*" covers every tool.' },
      when: {
        type: 'array',
        description: 'Conditions on the arguments; all must hold for the rule to match.',
        items: {
          type: 'object',
          required: ['argument', 'operator'],
          properties: {
            argument: text,
            operator: {
              type: 'string',
              enum: ['In', 'NotIn', 'Matches', 'NotMatches', 'HasPrefix', 'LessOrEqual', 'GreaterOrEqual', 'Exists', 'DoesNotExist'],
            },
            values: texts,
          },
        },
      },
      methods: { ...texts, description: 'Methods of an http connector call.' },
      paths: { ...texts, description: "Paths under the connector's base URL." },
    },
  },
});
const hostRules: JsonSchema = {
  type: 'array',
  items: { type: 'object', required: ['hosts'], properties: { hosts: texts, ports: { type: 'array', items: { type: 'integer' } } } },
};

export const DEMO_SCHEMAS: Record<
  | 'sessions'
  | 'agents'
  | 'connectors'
  | 'grants'
  | 'agentPolicies'
  | 'policyBindings'
  | 'budgets'
  | 'modelProviders'
  | 'schedules'
  | 'clusterEgressPolicies',
  JsonSchema
> = {
  modelProviders: kind({
    type: 'object',
    required: ['type', 'models'],
    properties: {
      type: { type: 'string', enum: ['openai-compatible', 'openai', 'anthropic'], description: 'ModelProviderType is the API a model provider speaks.' },
      url: {
        type: 'string',
        maxLength: 2048,
        pattern: '^https?://[^\\s]+$',
        description: "URL is the base URL of the provider's API. Optional for hosted providers\nwith a well-known endpoint.",
      },
      auth: {
        type: 'object',
        required: ['secretRef'],
        description: 'Auth is the credential the LLM gateway adds to each call. Omit it for\nproviders that need none (a local model).',
        properties: { secretRef },
      },
      models: {
        type: 'array',
        minItems: 1,
        maxItems: 64,
        description: 'Models available through this provider.',
        items: {
          type: 'object',
          required: ['name'],
          properties: {
            name: { type: 'string', minLength: 1, maxLength: 128, description: 'Name as the provider knows it.' },
            priceEURPerMTokens: {
              type: 'object',
              required: ['input', 'output'],
              description: 'PriceEURPerMTokens is used to turn token usage into cost for budgets.\nWithout it the model counts as free.',
              properties: { input: quantity, output: quantity },
            },
          },
        },
      },
    },
  }),
  clusterEgressPolicies: kind({
    type: 'object',
    properties: {
      deny: { type: 'object', properties: { cidrs: texts, hosts: texts } },
      allowedPorts: { type: 'array', items: { type: 'integer', minimum: 1, maximum: 65535 } },
    },
  }),
  schedules: kind({
    type: 'object',
    required: ['agent', 'input', 'schedule'],
    properties: {
      agent: { type: 'string', minLength: 1, maxLength: 253, description: 'Agent in the same namespace that runs every session.' },
      concurrencyPolicy: {
        type: 'string',
        enum: ['Forbid', 'Allow', 'Replace'],
        default: 'Forbid',
        description: 'ConcurrencyPolicy says what a schedule does when a run is due and the\nprevious one has not finished.',
      },
      historyLimit: {
        type: 'integer',
        minimum: 0,
        maximum: 100,
        default: 5,
        description: 'HistoryLimit is how many finished sessions are kept; older ones are\ndeleted.',
      },
      input: { type: 'string', minLength: 1, maxLength: 16384, description: "Input is the user's prompt: the first message of every session." },
      limits: {
        type: 'object',
        description: 'Limits of every session.',
        properties: { maxDuration: { type: 'string', default: '30m', description: 'MaxDuration ends the session after this long.' } },
      },
      schedule: {
        type: 'string',
        minLength: 1,
        maxLength: 128,
        description: 'Schedule is a five-field cron expression ("0 8 * * 1-5") or one of\n@hourly, @daily, @weekly, @monthly.',
      },
      suspend: { type: 'boolean', description: 'Suspend stops new runs; the active ones go on.' },
      timeZone: { type: 'string', maxLength: 64, description: 'TimeZone of the schedule, an IANA name ("Europe/Madrid"). UTC if empty.' },
    },
  }),
  connectors: kind({
    type: 'object',
    required: ['type'],
    properties: {
      type: { type: 'string', enum: ['mcp', 'ssh', 'http'] },
      description: text,
      mcp: { type: 'object', required: ['url'], properties: { url: text, auth: injection } },
      http: { type: 'object', required: ['baseURL'], properties: { baseURL: text, auth: injection } },
      ssh: {
        type: 'object',
        required: ['hosts', 'user', 'auth'],
        properties: {
          hosts: texts,
          user: text,
          port: { type: 'integer', default: 22 },
          auth: { type: 'object', required: ['secretRef', 'principal'], properties: { secretRef, principal: text, ttl: text } },
        },
      },
    },
  }),
  grants: kind({
    type: 'object',
    required: ['connector', 'subjects'],
    properties: {
      connector: text,
      subjects: { type: 'array', items: { type: 'object', properties: { namespaceSelector: selector, agentSelector: selector } } },
      tools: {
        type: 'array',
        items: { type: 'object', required: ['name', 'tools'], properties: { name: text, tools: texts, requireApproval: { type: 'boolean' } } },
      },
      http: {
        type: 'array',
        items: {
          type: 'object',
          required: ['name', 'methods', 'paths'],
          properties: { name: text, methods: texts, paths: texts, requireApproval: { type: 'boolean' } },
        },
      },
      deny: toolMatch(false),
      approvalTimeout: { type: 'string', default: '5m' },
    },
  }),
  agentPolicies: kind({
    type: 'object',
    properties: {
      description: { type: 'string', maxLength: 1024, description: 'Description tells people what the policy is for.' },
      egress: { type: 'object', properties: { allow: hostRules, deny: hostRules } },
      tools: {
        type: 'object',
        properties: {
          deny: toolMatch(true),
          requireApproval: toolMatch(true),
          approvalTimeout: { type: 'string', default: '5m' },
        },
      },
    },
  }),
  policyBindings: kind({
    type: 'object',
    required: ['policies'],
    properties: {
      policies: { type: 'array', minItems: 1, items: { type: 'object', required: ['name'], properties: { name: text } } },
      agents: texts,
      agentSelector: selector,
    },
  }),
  budgets: kind({
    type: 'object',
    required: ['limits'],
    properties: {
      agentSelector: selector,
      scope: { type: 'string', enum: ['PerAgent', 'Shared'], default: 'PerAgent' },
      period: { type: 'string', enum: ['Daily', 'Weekly', 'Monthly'], default: 'Monthly' },
      limits: { type: 'object', properties: { tokens: { type: 'integer' }, costEUR: { 'x-kubernetes-int-or-string': true } } },
      alertThresholds: { type: 'array', items: { type: 'integer' } },
      onExceeded: { type: 'string', enum: ['Deny', 'Pause'], default: 'Deny' },
    },
  }),
  sessions: {
    type: 'object',
    properties: {
      metadata,
      spec: {
        type: 'object',
        required: ['agent'],
        properties: {
          agent: { type: 'string', minLength: 1, description: 'Agent in the same namespace that runs this session.' },
          input: { type: 'string', description: 'Input is the first message for the agent.' },
          limits: {
            type: 'object',
            description: 'SessionLimits bound a session.',
            properties: {
              maxDuration: { type: 'string', default: '30m', description: 'MaxDuration ends the session after this long.' },
            },
          },
        },
      },
    },
  },
  agents: {
    type: 'object',
    properties: {
      metadata,
      spec: {
        type: 'object',
        required: ['image'],
        properties: {
          image: { type: 'string', minLength: 1, description: 'Image of the agent container.' },
          command: { type: 'array', items: { type: 'string' }, description: 'Command overrides the image entrypoint.' },
          adapter: { type: 'string', enum: ['a2a-native'], default: 'a2a-native', description: 'Adapter that speaks A2A for the agent.' },
          model: {
            type: 'object',
            description: 'Model the agent uses.',
            required: ['provider', 'name'],
            properties: {
              provider: { type: 'string', description: 'ModelProvider that serves the model.' },
              name: { type: 'string', description: 'One of the models of the provider.' },
            },
          },
          requirements: {
            type: 'object',
            description: 'Requirements of the sandbox.',
            properties: {
              isolation: {
                type: 'string',
                enum: ['container', 'userspace-kernel', 'microvm'],
                default: 'userspace-kernel',
                description: 'Isolation level of the sandbox.',
              },
            },
          },
          warmPool: {
            type: 'object',
            description: 'Sandboxes kept ready for fast starts.',
            properties: { replicas: { type: 'integer', minimum: 0, maximum: 50, description: 'Sandboxes kept ready.' } },
          },
        },
      },
    },
  },
};

export function seedDemoCluster(kube: MockKubeClient, now = Date.now()): void {
  kube.setSchema(RESOURCES.sessions, DEMO_SCHEMAS.sessions);
  kube.setSchema(RESOURCES.agents, DEMO_SCHEMAS.agents);
  kube.setSchema(RESOURCES.connectors, DEMO_SCHEMAS.connectors);
  kube.setSchema(RESOURCES.grants, DEMO_SCHEMAS.grants);
  kube.setSchema(RESOURCES.agentPolicies, DEMO_SCHEMAS.agentPolicies);
  kube.setSchema(RESOURCES.policyBindings, DEMO_SCHEMAS.policyBindings);
  kube.setSchema(RESOURCES.budgets, DEMO_SCHEMAS.budgets);
  kube.setSchema(RESOURCES.modelProviders, DEMO_SCHEMAS.modelProviders);
  kube.setSchema(RESOURCES.schedules, DEMO_SCHEMAS.schedules);
  kube.setSchema(RESOURCES.clusterEgressPolicies, DEMO_SCHEMAS.clusterEgressPolicies);

  // Grants select namespaces by these labels.
  kube.put(RESOURCES.namespaces, { metadata: { name: 'team-sre', labels: { team: 'sre' } }, spec: {} });
  kube.put(RESOURCES.namespaces, { metadata: { name: 'team-docs', labels: { team: 'docs' } }, spec: {} });

  const AGENTS: Record<string, { labels: Record<string, string>; model: object; command?: string[] }> = {
    'sre-agent': {
      labels: { role: 'responder', app: 'sre-agent' },
      model: { provider: 'anthropic', name: 'claude-sonnet-5-5' },
      command: ['/agent', '--system-prompt=You are the SRE on call. Find the cause of an incident with the metrics and logs you can read; propose, never apply, risky changes.'],
    },
    'incident-responder': {
      labels: { role: 'responder', app: 'incident-responder' },
      model: { provider: 'anthropic', name: 'claude-sonnet-5-5' },
    },
    'docs-agent': { labels: { role: 'responder' }, model: { provider: 'local-ollama', name: 'llama3.2' } },
  };
  const agent = (name: string, isolation: string, ready: boolean, permissions: unknown[], policies: string[]) =>
    kube.put(RESOURCES.agents, {
      metadata: { name, namespace: 'team-sre', labels: AGENTS[name].labels, creationTimestamp: ago(now, 5 * 86400e3) },
      spec: {
        image: `ghcr.io/example/${name}:1`,
        ...(AGENTS[name].command ? { command: AGENTS[name].command } : {}),
        adapter: 'a2a-native',
        model: AGENTS[name].model,
        requirements: { isolation },
        warmPool: { replicas: 2 },
      },
      status: {
        readySandboxes: ready ? 2 : 0,
        effectivePermissions: permissions,
        policies,
        conditions: [
          condition('Ready', ready, now, ready ? '' : 'Waiting for the sandbox template'),
          condition('EgressEnforced', true, now),
        ],
      },
    });
  agent('sre-agent', 'userspace-kernel', true, [
    {
      connector: 'dynatrace-prod',
      tools: ['query_metrics', 'get_problems', 'create_maintenance_window'],
      approvalRequired: ['create_maintenance_window'],
      denied: ['close_problem'],
      grants: ['sre-dynatrace'],
    },
    { connector: 'ssh-staging', tools: ['exec'], approvalRequired: ['exec'], grants: ['sre-ssh'] },
  ], ['docs', 'guardrails']);
  agent(
    'incident-responder',
    'microvm',
    true,
    [{ connector: 'github-api', tools: ['GET /repos/my-org/**'], grants: ['sre-github'] }],
    ['docs', 'guardrails', 'incident-sites']
  );
  agent('docs-agent', 'container', false, [], ['docs', 'guardrails']);

  const session = (name: string, agentName: string, phase: string, minutes: number, extra: object = {}, labels?: Record<string, string>) =>
    kube.put(RESOURCES.sessions, {
      metadata: { name, namespace: 'team-sre', creationTimestamp: ago(now, minutes * 60e3), ...(labels ? { labels } : {}) },
      spec: { agent: agentName, input: 'Why is checkout latency high since 10:00?', limits: { maxDuration: '30m' } },
      status: {
        phase,
        sandbox: `${agentName}-${name.slice(-5)}`,
        startedAt: ago(now, minutes * 60e3 - 2000),
        conditions: [condition('Ready', true, now)],
        ...extra,
      },
    });
  session('sre-agent-x7k2p', 'sre-agent', 'AwaitingApproval', 5, {
    pendingApprovals: [{ name: 'approve-maintenance-window', connector: 'dynatrace-prod', tool: 'create_maintenance_window' }],
  });
  session('sre-agent-b81fd', 'sre-agent', 'Working', 2);
  session('incident-responder-q2m4z', 'incident-responder', 'AwaitingInput', 12);
  // The run of a schedule (below): the operator labels the sessions it creates with the schedule's name.
  session('sre-agent-m3n9a', 'sre-agent', 'Completed', 90, { completedAt: ago(now, 70 * 60e3) }, { [LABEL_SCHEDULE]: 'checkout-morning-report' });
  session('incident-responder-f00d1', 'incident-responder', 'Failed', 240, { completedAt: ago(now, 239 * 60e3) });

  kube.put(RESOURCES.approvals, {
    metadata: { name: 'approve-maintenance-window', namespace: 'team-sre', creationTimestamp: ago(now, 270e3) },
    spec: {
      session: 'sre-agent-x7k2p',
      agent: 'sre-agent',
      connector: 'dynatrace-prod',
      tool: 'create_maintenance_window',
      arguments: '{"durationMinutes":30,"environment":"production"}',
      rule: { grant: 'sre-dynatrace', name: 'short-maintenance-window' },
      expiresAt: new Date(now + 4 * 60e3).toISOString(),
    },
    status: { phase: 'Pending' },
  });
  kube.put(RESOURCES.approvals, {
    metadata: { name: 'restart-checkout', namespace: 'team-sre', creationTimestamp: ago(now, 3600e3) },
    spec: {
      session: 'sre-agent-m3n9a',
      agent: 'sre-agent',
      connector: 'ssh-staging',
      tool: 'exec',
      arguments: '{"binary":"systemctl","args":["restart","checkout.service"]}',
      rule: { grant: 'sre-ssh', name: 'restart-services' },
      expiresAt: ago(now, 3300e3),
      decision: 'Approved',
      comment: 'ok for staging',
    },
    status: { phase: 'Approved', decidedAt: ago(now, 3500e3) },
  });

  const ready = { conditions: [condition('Ready', true, now)] };
  kube.put(RESOURCES.connectors, {
    metadata: { name: 'dynatrace-prod' },
    spec: {
      type: 'mcp',
      description: 'Dynatrace production tenant',
      mcp: {
        url: 'https://mcp.dynatrace.example/mcp',
        auth: { type: 'header', name: 'Api-Token', secretRef: { store: 'openbao', path: 'platform/connectors/dynatrace', key: 'token' } },
      },
    },
    status: ready,
  });
  kube.put(RESOURCES.connectors, {
    metadata: { name: 'ssh-staging' },
    spec: {
      type: 'ssh',
      description: 'Staging web servers',
      ssh: { hosts: ['web-01.staging', 'web-02.staging'], user: 'agent', auth: { secretRef: { path: 'ssh/sign/agent' }, principal: 'agent-readonly' } },
    },
    status: ready,
  });
  kube.put(RESOURCES.connectors, {
    metadata: { name: 'github-api' },
    spec: {
      type: 'http',
      description: 'GitHub REST API',
      http: { baseURL: 'https://api.github.com', auth: { type: 'bearer', secretRef: { path: 'platform/connectors/github-api', key: 'token' } } },
    },
    status: ready,
  });

  // Each grant selects the agents its rules are for: the same ones whose effective permissions name it.
  const sreAgent = [{ namespaceSelector: { matchLabels: { team: 'sre' } }, agentSelector: { matchLabels: { app: 'sre-agent' } } }];
  kube.put(RESOURCES.grants, {
    metadata: { name: 'sre-dynatrace' },
    spec: {
      connector: 'dynatrace-prod',
      subjects: sreAgent,
      tools: [
        { name: 'read', tools: ['query_metrics', 'get_problems'] },
        { name: 'short-maintenance-window', tools: ['create_maintenance_window'], requireApproval: true },
      ],
    },
    status: { matchedAgents: 1, ...ready },
  });
  kube.put(RESOURCES.grants, {
    metadata: { name: 'sre-github' },
    spec: {
      connector: 'github-api',
      subjects: [
        {
          namespaceSelector: { matchExpressions: [{ key: 'team', operator: 'In', values: ['sre', 'platform'] }] },
          agentSelector: { matchExpressions: [{ key: 'app', operator: 'In', values: ['incident-responder'] }] },
        },
      ],
      http: [{ name: 'read-org-repos', methods: ['GET'], paths: ['/repos/my-org/**'] }],
    },
    status: { matchedAgents: 1, ...ready },
  });
  kube.put(RESOURCES.grants, {
    metadata: { name: 'sre-ssh' },
    spec: {
      connector: 'ssh-staging',
      subjects: [{ agentSelector: { matchLabels: { app: 'sre-agent' } } }],
      tools: [{ name: 'restart-services', tools: ['exec'], requireApproval: true }],
    },
    status: { matchedAgents: 1, ...ready },
  });

  kube.put(RESOURCES.modelProviders, {
    metadata: { name: 'anthropic', creationTimestamp: ago(now, 20 * 86400e3) },
    spec: {
      type: 'anthropic',
      auth: { secretRef: { store: 'kubernetes', path: 'anthropic-api-key', key: 'apiKey' } },
      models: [
        { name: 'claude-sonnet-5-5', priceEURPerMTokens: { input: '2.8', output: '14' } },
        { name: 'claude-haiku-5', priceEURPerMTokens: { input: '0.9', output: '4.5' } },
      ],
    },
    status: { conditions: [condition('Ready', true, now, 'served by the gateway at /models/anthropic')] },
  });
  kube.put(RESOURCES.modelProviders, {
    metadata: { name: 'local-ollama', creationTimestamp: ago(now, 6 * 86400e3) },
    spec: {
      type: 'openai-compatible',
      url: 'http://ollama.models.svc.cluster.local:11434/v1',
      models: [{ name: 'llama3.2' }, { name: 'qwen2.5-coder:7b' }],
    },
    status: { conditions: [condition('Ready', true, now, 'served by the gateway at /models/local-ollama')] },
  });

  kube.put(RESOURCES.schedules, {
    metadata: { name: 'checkout-morning-report', namespace: 'team-sre', creationTimestamp: ago(now, 3 * 86400e3) },
    spec: {
      agent: 'sre-agent',
      input: 'Summarise the checkout errors and latency of the last 24 hours and flag anything unusual.',
      schedule: '0 8 * * 1-5',
      timeZone: 'Europe/Madrid',
      concurrencyPolicy: 'Forbid',
      historyLimit: 5,
    },
    status: {
      lastScheduleTime: ago(now, 90 * 60e3),
      nextScheduleTime: new Date(now + 22.5 * 3600e3).toISOString(),
      lastSession: 'sre-agent-m3n9a',
      conditions: [condition('Ready', true, now)],
    },
  });
  kube.put(RESOURCES.schedules, {
    metadata: { name: 'weekly-dependency-review', namespace: 'team-sre', creationTimestamp: ago(now, 86400e3) },
    spec: {
      agent: 'incident-responder',
      input: 'List the open security advisories of our repositories.',
      schedule: '30 9 * * 1',
      timeZone: 'UTC',
      suspend: true,
    },
    status: {
      conditions: [
        {
          type: 'Ready',
          status: 'False',
          reason: 'Suspended',
          message: 'The schedule is suspended: no new runs start',
          lastTransitionTime: ago(now, 3600e3),
        },
      ],
    },
  });

  // Agent policies are reusable; the bindings say which agents they apply to.
  kube.put(RESOURCES.agentPolicies, {
    metadata: { name: 'docs', namespace: 'team-sre' },
    spec: {
      description: 'Documentation sites the responders read',
      egress: { allow: [{ hosts: ['docs.nginx.com', '*.wikipedia.org'], ports: [443] }] },
    },
    status: { boundAgents: 3, conditions: [condition('Accepted', true, now)] },
  });
  kube.put(RESOURCES.agentPolicies, {
    metadata: { name: 'guardrails', namespace: 'team-sre' },
    spec: {
      description: 'What no agent of the team may do',
      egress: { deny: [{ hosts: ['gist.github.com'] }] },
      tools: {
        deny: [{ name: 'no-problem-closing', connector: 'dynatrace-prod', tools: ['close_problem'] }],
        requireApproval: [{ name: 'shell-needs-a-person', connector: 'ssh-staging', tools: ['exec'] }],
      },
    },
    status: { boundAgents: 3, conditions: [condition('Accepted', true, now)] },
  });
  kube.put(RESOURCES.agentPolicies, {
    metadata: { name: 'incident-sites', namespace: 'team-sre' },
    spec: { egress: { allow: [{ hosts: ['api.github.com', 'gist.github.com'] }] } },
    status: { boundAgents: 1, conditions: [condition('Accepted', true, now)] },
  });
  kube.put(RESOURCES.policyBindings, {
    metadata: { name: 'responders', namespace: 'team-sre' },
    spec: { policies: [{ name: 'docs' }], agentSelector: { matchLabels: { role: 'responder' } } },
    status: { matchedAgents: 3, conditions: [condition('Ready', true, now)] },
  });
  kube.put(RESOURCES.policyBindings, {
    metadata: { name: 'team-guardrails', namespace: 'team-sre' },
    spec: { policies: [{ name: 'guardrails' }], agentSelector: {} },
    status: { matchedAgents: 3, conditions: [condition('Ready', true, now)] },
  });
  kube.put(RESOURCES.policyBindings, {
    metadata: { name: 'incident-responder', namespace: 'team-sre' },
    spec: { policies: [{ name: 'incident-sites' }], agents: ['incident-responder'] },
    status: { matchedAgents: 1, conditions: [condition('Ready', true, now)] },
  });

  kube.put(RESOURCES.clusterEgressPolicies, {
    metadata: { name: 'platform' },
    spec: { deny: { hosts: ['pastebin.com', '*.ngrok.io'], cidrs: ['203.0.113.0/24'] }, allowedPorts: [80, 443] },
    status: { conditions: [condition('Accepted', true, now)] },
  });

  kube.put(RESOURCES.budgets, {
    metadata: { name: 'team-monthly', namespace: 'team-sre' },
    spec: { scope: 'PerAgent', period: 'Monthly', limits: { tokens: 200000, costEUR: '5' }, onExceeded: 'Deny' },
    status: {
      periodStart: ago(now, 10 * 86400e3),
      usage: [
        { agent: 'sre-agent', tokens: 169600, costEUR: '0.70', exceeded: false },
        { agent: 'incident-responder', tokens: 70800, costEUR: '0.30', exceeded: false },
        { agent: 'docs-agent', tokens: 214000, costEUR: '0', exceeded: true },
      ],
    },
  });
}
