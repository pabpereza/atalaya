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

// The tools an agent may use, as the decision service combines its rules,
// mirrored from internal/policy/permissions.go: only a
// ConnectorGrant gives access to a connector; any deny rule without conditions
// (of a grant or of a bound AgentPolicy) refuses a tool whatever allows it; a
// tool needs approval if any covering rule asks for it. Conditions on the
// arguments are not evaluated here: those rules are listed apart.

import { agentPolicyId } from './egress';
import { AgentPolicy, ConnectorGrant, ToolMatch } from './types';

export type ToolState = 'allowed' | 'approval' | 'denied';

export interface ToolEntry {
  /** A tool name, "*", or "METHOD path" for http rules. */
  tool: string;
  state: ToolState;
  /** Grant rules that allow it: "<grant>/<rule>". */
  allowedBy: string[];
  /** Rules that hold it for approval: "<grant>/<rule>" or "AgentPolicy/<ns>/<name>/<rule>". */
  approvalBy: string[];
  /** Deny rules without conditions that refuse it. */
  deniedBy: string[];
}

export interface ConnectorTools {
  connector: string;
  grants: string[];
  tools: ToolEntry[];
  /** Deny and approval rules with conditions on the arguments: they apply to some calls only. */
  conditional: { rule: string; effect: 'deny' | 'approval'; tools: string[] }[];
}

/** The tools a ToolMatch names: tool names, or "METHOD path" for http rules. */
export function matchTools(match: ToolMatch): string[] {
  const out = [...(match.tools ?? [])];
  for (const method of match.methods ?? []) for (const path of match.paths ?? []) out.push(`${method} ${path}`);
  return out;
}

/** Whether a set of tools covers one: by name, or "*" for every tool name (not the "METHOD path" of http rules). */
const covers = (tools: Set<string>, tool: string) => tools.has(tool) || (tools.has('*') && !tool.includes(' '));

const add = (map: Map<string, string[]>, key: string, value: string) => {
  const list = map.get(key) ?? [];
  if (!list.includes(value)) list.push(value);
  map.set(key, list);
};

/**
 * What the grants that cover an agent and the AgentPolicies bound to it add up to, per connector, with
 * the rules each outcome comes from. Policies never add a connector: their rules only apply to the
 * connectors some grant gives.
 */
export function effectiveTools(grants: ConnectorGrant[], policies: AgentPolicy[]): ConnectorTools[] {
  type Rule = { tools: Set<string>; approval: boolean; source: string };
  type Collected = { grants: string[]; rules: Rule[]; denied: Map<string, string[]>; conditional: ConnectorTools['conditional'] };
  const byConnector = new Map<string, Collected>();
  for (const grant of grants) {
    const name = grant.spec.connector;
    const c: Collected = byConnector.get(name) ?? { grants: [], rules: [], denied: new Map(), conditional: [] };
    byConnector.set(name, c);
    c.grants.push(grant.metadata.name);
    for (const r of grant.spec.tools ?? []) {
      c.rules.push({ tools: new Set(r.tools ?? []), approval: !!r.requireApproval, source: `${grant.metadata.name}/${r.name}` });
    }
    for (const r of grant.spec.http ?? []) {
      c.rules.push({ tools: new Set(matchTools(r)), approval: !!r.requireApproval, source: `${grant.metadata.name}/${r.name}` });
    }
    for (const d of grant.spec.deny ?? []) {
      const source = `${grant.metadata.name}/${d.name}`;
      if (d.when?.length) c.conditional.push({ rule: source, effect: 'deny', tools: matchTools(d) });
      else for (const tool of matchTools(d)) add(c.denied, tool, source);
    }
  }
  for (const policy of policies) {
    const tools = policy.spec?.tools;
    if (!tools) continue;
    for (const [name, c] of byConnector) {
      for (const d of tools.deny ?? []) {
        if (d.connector !== '*' && d.connector !== name) continue;
        const source = `${agentPolicyId(policy.metadata.namespace, policy.metadata.name)}/${d.name}`;
        if (d.when?.length) c.conditional.push({ rule: source, effect: 'deny', tools: matchTools(d) });
        else for (const tool of matchTools(d)) add(c.denied, tool, source);
      }
      for (const a of tools.requireApproval ?? []) {
        if (a.connector !== '*' && a.connector !== name) continue;
        const source = `${agentPolicyId(policy.metadata.namespace, policy.metadata.name)}/${a.name}`;
        // An approval rule with conditions holds some calls only; without, every call of its tools.
        if (a.when?.length) c.conditional.push({ rule: source, effect: 'approval', tools: matchTools(a) });
        else c.rules.push({ tools: new Set(matchTools(a)), approval: true, source });
      }
    }
  }
  const out: ConnectorTools[] = [];
  for (const [connector, c] of byConnector) {
    // Only grant rules allow; an approval rule of a policy allows nothing by itself.
    const allowed = new Map<string, string[]>();
    for (const r of c.rules) {
      if (r.source.startsWith('AgentPolicy/')) continue;
      for (const tool of r.tools) add(allowed, tool, r.source);
    }
    const deniedBy = (tool: string) => [...(c.denied.get(tool) ?? []), ...(!tool.includes(' ') && tool !== '*' ? c.denied.get('*') ?? [] : [])];
    const entries: ToolEntry[] = [];
    for (const [tool, allowedBy] of allowed) {
      const denied = deniedBy(tool);
      if (denied.length > 0) {
        entries.push({ tool, state: 'denied', allowedBy, approvalBy: [], deniedBy: denied });
        continue;
      }
      const approvalBy = c.rules.filter(r => r.approval && covers(r.tools, tool)).map(r => r.source);
      entries.push({ tool, state: approvalBy.length > 0 ? 'approval' : 'allowed', allowedBy, approvalBy, deniedBy: [] });
    }
    // Denied tools no rule allows: shown too, as the operator lists them.
    for (const [tool, sources] of c.denied) {
      if (!allowed.has(tool)) entries.push({ tool, state: 'denied', allowedBy: [], approvalBy: [], deniedBy: sources });
    }
    entries.sort((a, b) => a.tool.localeCompare(b.tool));
    out.push({ connector, grants: [...c.grants].sort(), tools: entries, conditional: c.conditional });
  }
  return out.sort((a, b) => a.connector.localeCompare(b.connector));
}
