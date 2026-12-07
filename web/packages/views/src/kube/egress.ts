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

// Egress as the platform computes it. AgentPolicies are reusable
// templates that name no agent; the PolicyBindings of a namespace apply them to
// agents by name or by label. For one agent, the egress proxy decides as
// internal/egress/policy.go does: the ClusterEgressPolicies first (a ceiling no
// policy can lift), then any deny rule of any bound policy, which wins over every
// allow; then the allow rules, which add up. Nothing allowed: no way out.

import { agentLabels, matchesSelector } from './selector';
import { Agent, AgentPolicy, ClusterEgressPolicy, PolicyBinding } from './types';

/** The pattern of HostPattern in the CRD: a DNS name, or "*." and a DNS name for its subdomains. */
export const HOST_PATTERN = /^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/;

/** Port of an allow rule that names none. */
export const DEFAULT_PORT = 443;

/** Why a host cannot go in a policy, in words; undefined if it can. */
export function hostProblem(host: string): string | undefined {
  if (host === '') return 'Write a host name';
  if (host.length > 253) return 'At most 253 characters';
  if (/^[a-z]+:\/\//i.test(host)) return 'Only the host name, without “https://” or a path';
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(host) || host.includes(':')) return 'IP addresses are never allowed: use a host name';
  if (host !== host.toLowerCase()) return 'Lower case only';
  if (host.includes('/')) return 'Only the host name, without a path';
  if (host === '*' || (host.includes('*') && !host.startsWith('*.'))) return 'A wildcard only as “*.” at the start: “*.example.com”';
  if (!HOST_PATTERN.test(host)) return 'Not a valid host name: “api.example.com” or “*.example.com” (single-label names are not valid)';
  return undefined;
}

/**
 * Whether a concrete host matches a pattern, as the egress proxy decides (MatchHost): an exact name,
 * or "*.example.com" for any subdomain of example.com, not example.com itself.
 */
export function matchHost(pattern: string, host: string): boolean {
  const p = pattern.toLowerCase();
  if (p.startsWith('*')) {
    const suffix = p.slice(1);
    return suffix.startsWith('.') && host.length > suffix.length && host.endsWith(suffix);
  }
  return host === p;
}

/**
 * Whether `pattern` covers `host`, which may itself be a pattern: "*.example.com" covers every
 * subdomain (also a narrower wildcard such as "*.eu.example.com"), but not the bare domain.
 */
export function hostCovers(pattern: string, host: string): boolean {
  if (pattern.startsWith('*.')) return host.endsWith(pattern.slice(1));
  return pattern === host;
}

/** How decisions and audit events name an AgentPolicy. */
export const agentPolicyId = (namespace: string | undefined, name: string) => `AgentPolicy/${namespace ?? ''}/${name}`;

/**
 * An AgentPolicy named by a decision or an audit event: "AgentPolicy/<ns>/<name>" (egress, or a policy
 * as a whole) or "AgentPolicy/<ns>/<name>/<rule>" (a tool rule). Undefined for any other id.
 */
export function parseAgentPolicyId(id: string | undefined): { namespace: string; name: string; rule?: string } | undefined {
  const parts = (id ?? '').split('/');
  if (parts[0] !== 'AgentPolicy' || parts.length < 3 || parts.length > 4 || !parts[1] || !parts[2]) return undefined;
  return { namespace: parts[1], name: parts[2], ...(parts[3] ? { rule: parts[3] } : {}) };
}

/** Whether a binding applies to an agent: same namespace, and named in `agents` or matched by `agentSelector`. */
export function bindingSelects(binding: PolicyBinding, agent: Agent): boolean {
  if (binding.metadata.deletionTimestamp || binding.metadata.namespace !== agent.metadata.namespace) return false;
  const name = agent.metadata.name;
  if (name && (binding.spec.agents ?? []).includes(name)) return true;
  return !!binding.spec.agentSelector && matchesSelector(binding.spec.agentSelector, agentLabels(agent));
}

/** The bindings that apply to an agent. */
export const bindingsOf = (bindings: PolicyBinding[], agent: Agent) => bindings.filter(binding => bindingSelects(binding, agent));

/** Names of the AgentPolicies the bindings apply to an agent, sorted, without repeats; they may not exist. */
export function boundPolicyNames(bindings: PolicyBinding[], agent: Agent): string[] {
  return [...new Set(bindingsOf(bindings, agent).flatMap(b => (b.spec.policies ?? []).map(p => p.name)))].sort();
}

/** The AgentPolicies bound to an agent, sorted by name. */
export function policiesOf(policies: AgentPolicy[], bindings: PolicyBinding[], agent: Agent): AgentPolicy[] {
  const bound = new Set(boundPolicyNames(bindings, agent));
  return policies
    .filter(p => p.metadata.namespace === agent.metadata.namespace && bound.has(p.metadata.name) && !p.metadata.deletionTimestamp)
    .sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
}

/** The agents, among those given, a policy is bound to through the bindings of its namespace. */
export function agentsBoundTo(policy: AgentPolicy, bindings: PolicyBinding[], agents: Agent[]): Agent[] {
  const naming = bindings.filter(
    b => b.metadata.namespace === policy.metadata.namespace && (b.spec.policies ?? []).some(p => p.name === policy.metadata.name)
  );
  return agents.filter(agent => naming.some(b => bindingSelects(b, agent)));
}

export interface AllowRule {
  /** Name of the AgentPolicy, in the agent's namespace. */
  policy: string;
  hosts: string[];
  ports: number[];
}

export interface DenyRule {
  policy: string;
  hosts: string[];
  /** Empty: every port. */
  ports: number[];
}

export interface Rules {
  allow: AllowRule[];
  deny: DenyRule[];
}

/** The egress rules of the policies bound to an agent (AgentRules). */
export function agentRules(policies: AgentPolicy[], bindings: PolicyBinding[], agent: Agent): Rules {
  const out: Rules = { allow: [], deny: [] };
  for (const policy of policiesOf(policies, bindings, agent)) {
    const egress = policy.spec?.egress;
    for (const rule of egress?.allow ?? []) {
      out.allow.push({ policy: policy.metadata.name, hosts: rule.hosts ?? [], ports: rule.ports?.length ? rule.ports : [DEFAULT_PORT] });
    }
    for (const rule of egress?.deny ?? []) out.deny.push({ policy: policy.metadata.name, hosts: rule.hosts ?? [], ports: rule.ports ?? [] });
  }
  return out;
}

/** Whether a deny rule applies to a port: one without ports denies them all. */
export const denyCovers = (rule: { ports?: number[] }, port: number) => !rule.ports?.length || rule.ports.includes(port);

/** The ports the ceiling lets a policy open: those every ClusterEgressPolicy allows; 80 and 443 when none says. */
export function ceilingPorts(ceilings: ClusterEgressPolicy[]): number[] {
  const sets = ceilings.map(c => c.spec?.allowedPorts).filter((ports): ports is number[] => !!ports && ports.length > 0);
  if (sets.length === 0) return [80, 443];
  return sets.reduce((acc, ports) => acc.filter(port => ports.includes(port))).sort((a, b) => a - b);
}

export const ceilingHosts = (ceilings: ClusterEgressPolicy[]) => [...new Set(ceilings.flatMap(c => c.spec?.deny?.hosts ?? []))];

export interface EgressDecision {
  allowed: boolean;
  reason:
    | 'allowed'
    | 'port-above-ceiling'
    | 'host-denied-by-ceiling'
    | 'host-denied-by-policy'
    | 'port-not-allowed'
    | 'host-not-allowed';
  /** The policy that decided: "AgentPolicy/<ns>/<name>", "ClusterEgressPolicy/<name>" or a builtin rule. */
  rule: string;
}

/**
 * What the egress proxy decides on a host and a port, before resolving it (CheckDestination): the
 * ceiling, then any deny rule (it wins over every allow), then the allow rules; nothing allowed is denied.
 * `host` must be a normalised host name; `namespace` is the agent's, to name its policies.
 */
export function checkDestination(host: string, port: number, rules: Rules, ceilings: ClusterEgressPolicy[], namespace?: string): EgressDecision {
  const sorted = [...ceilings].filter(c => !c.metadata.deletionTimestamp).sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
  // The ports: those every ceiling that lists ports allows; the rule is the last one that took a port away.
  let open: number[] | undefined;
  let portsRule = 'builtin/default-ports';
  for (const c of sorted) {
    const listed = c.spec?.allowedPorts ?? [];
    if (listed.length === 0) continue;
    if (!open) {
      open = [...listed];
      portsRule = `ClusterEgressPolicy/${c.metadata.name}`;
    } else if (open.some(p => !listed.includes(p))) {
      open = open.filter(p => listed.includes(p));
      portsRule = `ClusterEgressPolicy/${c.metadata.name}`;
    }
  }
  if (!(open ?? [80, 443]).includes(port)) return { allowed: false, reason: 'port-above-ceiling', rule: portsRule };
  for (const c of sorted) {
    if ((c.spec?.deny?.hosts ?? []).some(pattern => matchHost(pattern, host))) {
      return { allowed: false, reason: 'host-denied-by-ceiling', rule: `ClusterEgressPolicy/${c.metadata.name}` };
    }
  }
  for (const d of rules.deny) {
    if (denyCovers(d, port) && d.hosts.some(pattern => matchHost(pattern, host))) {
      return { allowed: false, reason: 'host-denied-by-policy', rule: agentPolicyId(namespace, d.policy) };
    }
  }
  let hostRule = '';
  for (const r of rules.allow) {
    if (!r.hosts.some(pattern => matchHost(pattern, host))) continue;
    if (r.ports.includes(port)) return { allowed: true, reason: 'allowed', rule: agentPolicyId(namespace, r.policy) };
    if (!hostRule) hostRule = agentPolicyId(namespace, r.policy);
  }
  if (hostRule) return { allowed: false, reason: 'port-not-allowed', rule: hostRule };
  return { allowed: false, reason: 'host-not-allowed', rule: 'builtin/default-deny' };
}

export interface EffectiveSite {
  host: string;
  ports: number[];
  /** Policies that allow it. */
  policies: string[];
  /** Policies whose deny rules cover it on every port it is allowed on: deny wins, so it is denied. */
  deniedBy: string[];
  /** Ports a deny rule closes, with the policy, when it does not close them all. */
  deniedPorts: { policy: string; ports: number[] }[];
  /** Narrower deny rules of the policies under an allowed wildcard: "gist.github.com (policy)". */
  narrowedByPolicy: string[];
  /** Ceiling patterns that block it entirely. */
  blockedBy: string[];
  /** Ceiling patterns that block part of it (a denied subdomain of an allowed wildcard). */
  narrowedBy: string[];
  /** Ports the ceiling does not let any policy open. */
  closedPorts: number[];
  /** The outcome: reachable, reachable only in part, or not at all. */
  state: 'allowed' | 'partly' | 'denied';
}

/**
 * The sites the policies bound to an agent allow, with what their deny rules and the ceiling (when
 * the user may read it) take away. A site allowed by one policy and denied by another is denied.
 */
export function effectiveSites(
  agent: Agent,
  policies: AgentPolicy[],
  bindings: PolicyBinding[],
  ceilings: ClusterEgressPolicy[] | undefined
): EffectiveSite[] {
  const rules = agentRules(policies, bindings, agent);
  const sites = new Map<string, EffectiveSite>();
  for (const rule of rules.allow) {
    for (const host of rule.hosts) {
      const site = sites.get(host) ?? {
        host,
        ports: [],
        policies: [],
        deniedBy: [],
        deniedPorts: [],
        narrowedByPolicy: [],
        blockedBy: [],
        narrowedBy: [],
        closedPorts: [],
        state: 'allowed' as const,
      };
      for (const port of rule.ports) if (!site.ports.includes(port)) site.ports.push(port);
      if (!site.policies.includes(rule.policy)) site.policies.push(rule.policy);
      sites.set(host, site);
    }
  }
  const denied = ceilings ? ceilingHosts(ceilings) : [];
  const open = ceilings ? ceilingPorts(ceilings) : undefined;
  for (const site of sites.values()) {
    site.ports.sort((a, b) => a - b);
    for (const d of rules.deny) {
      for (const pattern of d.hosts) {
        if (hostCovers(pattern, site.host)) {
          const ports = site.ports.filter(port => denyCovers(d, port));
          if (ports.length === site.ports.length) {
            if (!site.deniedBy.includes(d.policy)) site.deniedBy.push(d.policy);
          } else if (ports.length > 0) {
            site.deniedPorts.push({ policy: d.policy, ports });
          }
        } else if (hostCovers(site.host, pattern)) {
          const text = `${pattern} (${d.policy})`;
          if (!site.narrowedByPolicy.includes(text)) site.narrowedByPolicy.push(text);
        }
      }
    }
    site.blockedBy = denied.filter(pattern => hostCovers(pattern, site.host));
    site.narrowedBy = denied.filter(pattern => !site.blockedBy.includes(pattern) && hostCovers(site.host, pattern));
    site.closedPorts = open ? site.ports.filter(port => !open.includes(port)) : [];
    const portsLeft = site.ports.filter(
      port => !site.closedPorts.includes(port) && !site.deniedPorts.some(d => d.ports.includes(port))
    );
    if (site.deniedBy.length > 0 || site.blockedBy.length > 0 || portsLeft.length === 0) site.state = 'denied';
    else if (portsLeft.length < site.ports.length || site.narrowedBy.length > 0 || site.narrowedByPolicy.length > 0) site.state = 'partly';
  }
  return [...sites.values()].sort((a, b) => a.host.localeCompare(b.host));
}

export interface DeniedSite {
  host: string;
  /** Empty: every port. */
  ports: number[];
  /** Policies whose deny rules name it. */
  policies: string[];
  /** Allowed sites (with the policies that allow them) this denial overrides, in whole or in part. */
  overrides: { host: string; policies: string[] }[];
}

/** The deny rules of the policies bound to an agent, with the allows they win over. */
export function deniedSites(agent: Agent, policies: AgentPolicy[], bindings: PolicyBinding[]): DeniedSite[] {
  const rules = agentRules(policies, bindings, agent);
  const out = new Map<string, DeniedSite>();
  for (const d of rules.deny) {
    for (const host of d.hosts) {
      const key = `${host} ${[...d.ports].sort((a, b) => a - b).join(',')}`;
      const site = out.get(key) ?? { host, ports: [...d.ports].sort((a, b) => a - b), policies: [], overrides: [] };
      if (!site.policies.includes(d.policy)) site.policies.push(d.policy);
      out.set(key, site);
    }
  }
  for (const site of out.values()) {
    for (const a of rules.allow) {
      if (!a.ports.some(port => denyCovers(site, port))) continue;
      for (const host of a.hosts) {
        if (!hostCovers(site.host, host) && !hostCovers(host, site.host)) continue;
        const entry = site.overrides.find(o => o.host === host);
        if (entry) {
          if (!entry.policies.includes(a.policy)) entry.policies.push(a.policy);
        } else site.overrides.push({ host, policies: [a.policy] });
      }
    }
  }
  return [...out.values()].sort((a, b) => a.host.localeCompare(b.host));
}
