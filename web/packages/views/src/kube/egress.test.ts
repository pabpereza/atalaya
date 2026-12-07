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

import {
  agentPolicyId,
  agentRules,
  agentsBoundTo,
  bindingSelects,
  boundPolicyNames,
  ceilingPorts,
  checkDestination,
  deniedSites,
  effectiveSites,
  hostCovers,
  hostProblem,
  matchHost,
  parseAgentPolicyId,
} from './egress';
import { effectiveTools } from './permissions';
import { Agent, AgentPolicy, ClusterEgressPolicy, ConnectorGrant, PolicyBinding } from './types';

// The combination of egress and tool rules, mirrored from internal/egress/policy.go
// (AgentRules, CheckDestination) and internal/policy/permissions.go (EffectivePermissions).

const agent = (name: string, labels: Record<string, string> = {}, namespace = 'team-sre'): Agent => ({
  metadata: { name, namespace, labels },
  spec: { image: 'x' },
});
const policy = (name: string, spec: AgentPolicy['spec'], namespace = 'team-sre'): AgentPolicy => ({ metadata: { name, namespace }, spec });
const binding = (name: string, spec: PolicyBinding['spec'], namespace = 'team-sre'): PolicyBinding => ({ metadata: { name, namespace }, spec });
const ceiling = (spec: ClusterEgressPolicy['spec'], name = 'c'): ClusterEgressPolicy => ({ metadata: { name }, spec });

describe('hosts', () => {
  it('validates host patterns as the CRD does', () => {
    expect(hostProblem('api.example.com')).toBeUndefined();
    expect(hostProblem('*.example.com')).toBeUndefined();
    expect(hostProblem('localhost')).toMatch(/single-label/);
    expect(hostProblem('10.0.0.1')).toMatch(/IP addresses/);
    expect(hostProblem('https://example.com')).toMatch(/without/);
    expect(hostProblem('api.*.example.com')).toMatch(/wildcard/);
    expect(hostProblem('API.example.com')).toMatch(/Lower case/);
    expect(hostProblem('example.123')).toBeDefined();
  });

  it('matches subdomains with a wildcard, not the bare domain', () => {
    expect(matchHost('*.example.com', 'api.example.com')).toBe(true);
    expect(matchHost('*.example.com', 'a.b.example.com')).toBe(true);
    expect(matchHost('*.example.com', 'example.com')).toBe(false);
    expect(matchHost('*.example.com', 'badexample.com')).toBe(false);
    expect(matchHost('example.com', 'example.com')).toBe(true);
    expect(hostCovers('*.example.com', '*.eu.example.com')).toBe(true);
    expect(hostCovers('*.example.com', 'example.com')).toBe(false);
  });

  it('reads AgentPolicy ids of egress and tool decisions', () => {
    expect(agentPolicyId('team-sre', 'docs')).toBe('AgentPolicy/team-sre/docs');
    expect(parseAgentPolicyId('AgentPolicy/team-sre/docs')).toEqual({ namespace: 'team-sre', name: 'docs' });
    expect(parseAgentPolicyId('AgentPolicy/team-sre/guardrails/no-delete')).toEqual({ namespace: 'team-sre', name: 'guardrails', rule: 'no-delete' });
    expect(parseAgentPolicyId('sre-dynatrace/read')).toBeUndefined();
    expect(parseAgentPolicyId('ClusterEgressPolicy/platform')).toBeUndefined();
    expect(parseAgentPolicyId(undefined)).toBeUndefined();
  });
});

describe('bindings', () => {
  const sre = agent('sre-agent', { role: 'responder' });
  it('select agents by name, by label, or all with an empty selector, in their namespace only', () => {
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agents: ['sre-agent'] }), sre)).toBe(true);
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agents: ['other'] }), sre)).toBe(false);
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agentSelector: {} }), sre)).toBe(true);
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agentSelector: { matchLabels: { role: 'responder' } } }), sre)).toBe(true);
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agentSelector: { matchLabels: { 'agents.tfg.dev/agent': 'sre-agent' } } }), sre)).toBe(true);
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }], agentSelector: {} }, 'team-docs'), sre)).toBe(false);
    // Neither names nor a selector: nobody.
    expect(bindingSelects(binding('b', { policies: [{ name: 'p' }] }), sre)).toBe(false);
  });

  it('bind the policies they name, sorted and once', () => {
    const bindings = [
      binding('a', { policies: [{ name: 'web' }, { name: 'base' }], agentSelector: {} }),
      binding('b', { policies: [{ name: 'base' }, { name: 'missing' }], agents: ['sre-agent'] }),
      binding('c', { policies: [{ name: 'other' }], agents: ['docs-agent'] }),
    ];
    expect(boundPolicyNames(bindings, sre)).toEqual(['base', 'missing', 'web']);
    const docs = agent('docs-agent');
    expect(agentsBoundTo(policy('base', {}), bindings, [sre, docs]).map(a => a.metadata.name)).toEqual(['sre-agent', 'docs-agent']);
    expect(agentsBoundTo(policy('other', {}), bindings, [sre, docs]).map(a => a.metadata.name)).toEqual(['docs-agent']);
  });
});

describe('checkDestination', () => {
  const sre = agent('sre-agent');
  const bindAll = (...names: string[]) => [binding('all', { policies: names.map(name => ({ name })), agentSelector: {} })];
  const policies = [
    policy('web', { egress: { allow: [{ hosts: ['*.github.com', 'docs.example.com'] }, { hosts: ['api.example.com'], ports: [8443] }] } }),
    policy('guard', { egress: { deny: [{ hosts: ['gist.github.com'] }, { hosts: ['api.example.com'], ports: [8443] }] } }),
    policy('unbound', { egress: { allow: [{ hosts: ['elsewhere.example.com'] }] } }),
  ];
  const rules = agentRules(policies, bindAll('web', 'guard'), sre);
  const decide = (host: string, port: number, ceilings: ClusterEgressPolicy[] = []) => checkDestination(host, port, rules, ceilings, 'team-sre');

  it('collects the rules of the bound policies only, 443 by default', () => {
    expect(rules.allow).toEqual([
      { policy: 'web', hosts: ['*.github.com', 'docs.example.com'], ports: [443] },
      { policy: 'web', hosts: ['api.example.com'], ports: [8443] },
    ]);
    expect(rules.deny).toEqual([
      { policy: 'guard', hosts: ['gist.github.com'], ports: [] },
      { policy: 'guard', hosts: ['api.example.com'], ports: [8443] },
    ]);
  });

  it('allows what an allow rule names, on its ports', () => {
    expect(decide('api.github.com', 443)).toEqual({ allowed: true, reason: 'allowed', rule: 'AgentPolicy/team-sre/web' });
    expect(decide('docs.example.com', 8443, [ceiling({ allowedPorts: [443, 8443] })])).toEqual({
      allowed: false,
      reason: 'port-not-allowed',
      rule: 'AgentPolicy/team-sre/web',
    });
  });

  it('lets a deny rule win over any allow; without ports it denies every port', () => {
    expect(decide('gist.github.com', 443)).toEqual({ allowed: false, reason: 'host-denied-by-policy', rule: 'AgentPolicy/team-sre/guard' });
    expect(decide('gist.github.com', 80).reason).toBe('host-denied-by-policy');
    const open = [ceiling({ allowedPorts: [443, 8443] })];
    expect(decide('api.example.com', 8443, open).reason).toBe('host-denied-by-policy');
  });

  it('denies what nothing allows, and the bare domain of a wildcard', () => {
    expect(decide('github.com', 443)).toEqual({ allowed: false, reason: 'host-not-allowed', rule: 'builtin/default-deny' });
    expect(decide('elsewhere.example.com', 443).reason).toBe('host-not-allowed');
  });

  it('puts the ceiling first', () => {
    expect(decide('api.github.com', 8080)).toEqual({ allowed: false, reason: 'port-above-ceiling', rule: 'builtin/default-ports' });
    expect(decide('api.github.com', 443, [ceiling({ deny: { hosts: ['*.github.com'] } }, 'platform')])).toEqual({
      allowed: false,
      reason: 'host-denied-by-ceiling',
      rule: 'ClusterEgressPolicy/platform',
    });
    expect(decide('api.github.com', 443, [ceiling({ allowedPorts: [80] }, 'tight')]).rule).toBe('ClusterEgressPolicy/tight');
  });

  it('opens 80 and 443 when no ceiling says, and only what all ceilings allow', () => {
    expect(ceilingPorts([])).toEqual([80, 443]);
    expect(ceilingPorts([ceiling({ allowedPorts: [443, 8443, 80] }), ceiling({ allowedPorts: [443, 8443] }), ceiling({})])).toEqual([443, 8443]);
  });
});

describe('effectiveSites and deniedSites', () => {
  const sre = agent('sre-agent', { role: 'responder' });
  const policies = [
    policy('all', { egress: { allow: [{ hosts: ['docs.example.com'] }] } }),
    policy('own', { egress: { allow: [{ hosts: ['*.github.com', 'docs.example.com', 'api.example.com'], ports: [443, 8443] }] } }),
    policy('paste', { egress: { allow: [{ hosts: ['pastebin.com'] }] } }),
    policy('guard', { egress: { deny: [{ hosts: ['docs.example.com'] }, { hosts: ['gist.github.com'] }, { hosts: ['api.example.com'], ports: [8443] }] } }),
    policy('other-agent', { egress: { allow: [{ hosts: ['wiki.example.com'] }] } }),
  ];
  const bindings = [
    binding('everyone', { policies: [{ name: 'all' }, { name: 'guard' }], agentSelector: {} }),
    binding('mine', { policies: [{ name: 'own' }], agents: ['sre-agent'] }),
    binding('responders', { policies: [{ name: 'paste' }], agentSelector: { matchLabels: { role: 'responder' } } }),
    binding('theirs', { policies: [{ name: 'other-agent' }], agents: ['docs-agent'] }),
  ];

  it('shows a host allowed by one policy and denied by another as denied, naming who denies it', () => {
    const sites = effectiveSites(sre, policies, bindings, [ceiling({ deny: { hosts: ['pastebin.com'] }, allowedPorts: [443, 80] })]);
    expect(sites.map(s => s.host)).toEqual(['*.github.com', 'api.example.com', 'docs.example.com', 'pastebin.com']);
    const [github, api, docs, paste] = sites;
    expect(docs).toMatchObject({ ports: [443, 8443], policies: ['all', 'own'], deniedBy: ['guard'], state: 'denied' });
    expect(github).toMatchObject({ narrowedByPolicy: ['gist.github.com (guard)'], closedPorts: [8443], state: 'partly' });
    expect(api).toMatchObject({ deniedBy: [], deniedPorts: [{ policy: 'guard', ports: [8443] }], state: 'partly' });
    expect(paste).toMatchObject({ blockedBy: ['pastebin.com'], state: 'denied' });
  });

  it('lists the denials with the allows they win over', () => {
    expect(deniedSites(sre, policies, bindings)).toEqual([
      { host: 'api.example.com', ports: [8443], policies: ['guard'], overrides: [{ host: 'api.example.com', policies: ['own'] }] },
      { host: 'docs.example.com', ports: [], policies: ['guard'], overrides: [{ host: 'docs.example.com', policies: ['all', 'own'] }] },
      { host: 'gist.github.com', ports: [], policies: ['guard'], overrides: [{ host: '*.github.com', policies: ['own'] }] },
    ]);
  });
});

describe('effectiveTools', () => {
  const grant = (name: string, spec: Partial<ConnectorGrant['spec']>): ConnectorGrant => ({
    metadata: { name },
    spec: { connector: 'dynatrace', subjects: [{}], ...spec },
  });

  it('allows what grants allow, refuses any unconditional deny, and asks for approval if any rule does', () => {
    const grants = [
      grant('read', { tools: [{ name: 'read', tools: ['query', 'problems', 'close'] }] }),
      grant('write', { tools: [{ name: 'window', tools: ['window'], requireApproval: true }], deny: [{ name: 'no-drop', tools: ['drop'] }] }),
      grant('gh', { connector: 'github', http: [{ name: 'get', methods: ['GET'], paths: ['/repos/**'] }] }),
    ];
    const policies = [
      policy('guard', {
        tools: {
          deny: [
            { name: 'no-close', connector: 'dynatrace', tools: ['close'] },
            { name: 'maybe', connector: '*', tools: ['query'], when: [{ argument: 'env', operator: 'In', values: ['prod'] }] },
          ],
          requireApproval: [
            { name: 'problems', connector: '*', tools: ['problems'] },
            { name: 'not-granted', connector: 'ssh', tools: ['exec'] },
          ],
        },
      }),
    ];
    const [dynatrace, github] = effectiveTools(grants, policies);
    expect(dynatrace.grants).toEqual(['read', 'write']);
    const byTool = Object.fromEntries(dynatrace.tools.map(t => [t.tool, t]));
    expect(byTool.query).toMatchObject({ state: 'allowed', allowedBy: ['read/read'] });
    expect(byTool.problems).toMatchObject({ state: 'approval', approvalBy: ['AgentPolicy/team-sre/guard/problems'] });
    expect(byTool.window).toMatchObject({ state: 'approval', approvalBy: ['write/window'] });
    // Allowed by a grant, denied by a policy: denied.
    expect(byTool.close).toMatchObject({ state: 'denied', allowedBy: ['read/read'], deniedBy: ['AgentPolicy/team-sre/guard/no-close'] });
    // Denied and allowed by nobody: listed too, as the operator does.
    expect(byTool.drop).toMatchObject({ state: 'denied', allowedBy: [], deniedBy: ['write/no-drop'] });
    expect(dynatrace.conditional).toEqual([{ rule: 'AgentPolicy/team-sre/guard/maybe', effect: 'deny', tools: ['query'] }]);
    expect(github.tools).toEqual([{ tool: 'GET /repos/**', state: 'allowed', allowedBy: ['gh/get'], approvalBy: [], deniedBy: [] }]);
  });

  it('lets "*" cover every tool name but not the HTTP rules, and never adds a connector', () => {
    const grants = [grant('gh', { connector: 'github', tools: [{ name: 'all', tools: ['search'] }], http: [{ name: 'get', methods: ['GET'], paths: ['/x'] }] })];
    const policies = [policy('guard', { tools: { deny: [{ name: 'nothing', connector: 'github', tools: ['*'] }], requireApproval: [{ name: 'x', connector: 'jira', tools: ['*'] }] } })];
    const result = effectiveTools(grants, policies);
    expect(result.map(c => c.connector)).toEqual(['github']);
    const states = Object.fromEntries(result[0].tools.map(t => [t.tool, t.state]));
    expect(states).toEqual({ '*': 'denied', 'GET /x': 'allowed', search: 'denied' });
  });
});
