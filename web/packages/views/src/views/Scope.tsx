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

// Who a policy, a grant or a budget is for, chosen in words instead of raw
// selectors: every agent of a namespace, only one agent (through the synthetic
// label `agents.tfg.dev/agent=<name>` the backend matches on every Agent), or,
// for the advanced cases, agents with some labels (the generated selector form).

import React from 'react';
import { CustomFields } from '../forms/ResourceDialog';
import { FormValue } from '../forms/SchemaForm';
import { AGENT_LABEL, NAMESPACE_LABEL, onlyAgent } from '../kube/selector';
import { Agent, LabelSelector } from '../kube/types';

export type ScopeMode = 'all' | 'agent' | 'labels';

/** The agent an "only this agent" selector picks, if that is all it says. */
export function selectedAgent(selector: LabelSelector | undefined): string | undefined {
  if (!selector || (selector.matchExpressions ?? []).length > 0) return undefined;
  const keys = Object.keys(selector.matchLabels ?? {});
  return keys.length === 1 && keys[0] === AGENT_LABEL ? selector.matchLabels![AGENT_LABEL] : undefined;
}

/** How the form reads a selector of agents in a namespace. */
export function scopeOf(selector: LabelSelector | undefined): ScopeMode {
  if (!selector || (Object.keys(selector.matchLabels ?? {}).length === 0 && (selector.matchExpressions ?? []).length === 0)) return 'all';
  return selectedAgent(selector) !== undefined ? 'agent' : 'labels';
}

/** Who a selector of agents covers, in words. */
export function scopeText(selector: LabelSelector | undefined): string {
  const mode = scopeOf(selector);
  if (mode === 'all') return 'every agent of the namespace';
  if (mode === 'agent') return `only ${selectedAgent(selector)}`;
  const labels = Object.entries(selector?.matchLabels ?? {}).map(([k, v]) => `${k}=${v}`);
  const expressions = (selector?.matchExpressions ?? []).map(e => `${e.key} ${e.operator} ${(e.values ?? []).join('|')}`.trim());
  return `agents with ${[...labels, ...expressions].join(', ')}`;
}

/** A radio button shown as a card, with an optional line that explains it. */
export function Choice(props: { name: string; value: string; checked: boolean; onChange(): void; help?: string; children: React.ReactNode }) {
  const id = `${props.name}-${props.value}`;
  return (
    <label className="at-choice" htmlFor={id}>
      <input
        type="radio"
        id={id}
        name={props.name}
        checked={props.checked}
        onChange={props.onChange}
        aria-describedby={props.help ? `${id}-help` : undefined}
      />
      <span>
        {props.children}
        {props.help && (
          <span className="at-help" id={`${id}-help`}>
            {props.help}
          </span>
        )}
      </span>
    </label>
  );
}

/**
 * Who a namespaced object (a budget) is for: its `agentSelector`.
 * In "labels" mode the generated selector form below takes over.
 */
export function AgentScope(
  props: CustomFields & { mode: ScopeMode; onMode(mode: ScopeMode): void; agents: Agent[]; field?: string; what: string }
) {
  const { spec, setSpec, idPrefix, namespace, mode, errors } = props;
  const field = props.field ?? 'agentSelector';
  const selector = spec[field] as LabelSelector | undefined;
  const names = props.agents.filter(agent => agent.metadata.namespace === namespace).map(agent => agent.metadata.name).sort();
  const current = selectedAgent(selector) ?? '';
  const name = `${idPrefix}-scope`;
  const setSelector = (value: LabelSelector | undefined) => setSpec(state => ({ ...state, [field]: value as FormValue }));
  const choose = (next: ScopeMode) => {
    props.onMode(next);
    if (next === 'all') setSelector(undefined);
    if (next === 'agent') setSelector(onlyAgent(current || names[0] || ''));
  };
  const agentId = `${idPrefix}-scope-target`;
  const error = errors[field] ?? errors[`${field}.matchLabels`];
  return (
    <fieldset className="at-fieldset">
      <legend>Who it applies to</legend>
      <div className="at-choices">
        <Choice name={name} value="all" checked={mode === 'all'} onChange={() => choose('all')}>
          <strong>Every agent of the namespace</strong>
        </Choice>
        <Choice name={name} value="agent" checked={mode === 'agent'} onChange={() => choose('agent')}>
          <strong>Only this agent</strong>
        </Choice>
        <Choice name={name} value="labels" checked={mode === 'labels'} onChange={() => choose('labels')}>
          <strong>Agents with these labels</strong>
          <span className="at-help">Advanced: a label selector, below.</span>
        </Choice>
      </div>
      {mode === 'agent' && (
        <div className="at-field">
          <label htmlFor={agentId}>Agent</label>
          {names.length > 0 ? (
            <select
              id={agentId}
              className="at-select"
              value={current}
              aria-invalid={error ? true : undefined}
              aria-describedby={`${agentId}-help`}
              onChange={event => setSelector(onlyAgent(event.target.value))}
            >
              {!names.includes(current) && <option value={current}>{current || 'Select…'}</option>}
              {names.map(item => (
                <option key={item} value={item}>
                  {item}
                </option>
              ))}
            </select>
          ) : (
            <input
              id={agentId}
              className="at-input"
              value={current}
              aria-invalid={error ? true : undefined}
              aria-describedby={`${agentId}-help`}
              onChange={event => setSelector(onlyAgent(event.target.value.trim()))}
            />
          )}
          <div id={`${agentId}-help`}>
            {error && <div className="at-error-text">{error}</div>}
            <div className="at-help">
              {props.what} applies to this agent alone, by its name (<code>{AGENT_LABEL}</code>, a label every agent is
              matched by without carrying it).
            </div>
          </div>
        </div>
      )}
    </fieldset>
  );
}

/** Checks of an `AgentScope`: "only this agent" needs the agent. */
export function checkAgentScope(mode: ScopeMode, spec: Record<string, FormValue>, field = 'agentSelector'): Record<string, string> {
  if (mode === 'agent' && !selectedAgent(spec[field] as LabelSelector | undefined)) return { [field]: 'Choose the agent' };
  return {};
}

// --- Grants: cluster-scoped, so the namespace is part of the choice -----------------------

export type GrantScopeMode = 'namespace' | 'agent' | 'advanced';

type Subject = { namespaceSelector?: LabelSelector; agentSelector?: LabelSelector };

const namespaceOnly = (namespace: string): LabelSelector => ({ matchLabels: { [NAMESPACE_LABEL]: namespace } });

function namespaceOf(selector: LabelSelector | undefined): string | undefined {
  if (!selector || (selector.matchExpressions ?? []).length > 0) return undefined;
  const keys = Object.keys(selector.matchLabels ?? {});
  return keys.length === 1 && keys[0] === NAMESPACE_LABEL ? selector.matchLabels![NAMESPACE_LABEL] : undefined;
}

/** How the form reads a grant's subjects: one namespace, one agent, or anything else (advanced). */
export function grantScopeOf(subjects: Subject[] | undefined): { mode: GrantScopeMode; namespace?: string; agent?: string } {
  if (!subjects || subjects.length !== 1) return { mode: subjects && subjects.length > 1 ? 'advanced' : 'namespace' };
  const namespace = namespaceOf(subjects[0].namespaceSelector);
  if (!namespace) return { mode: 'advanced' };
  if (!subjects[0].agentSelector) return { mode: 'namespace', namespace };
  const agent = selectedAgent(subjects[0].agentSelector);
  return agent !== undefined ? { mode: 'agent', namespace, agent } : { mode: 'advanced' };
}

export const grantSubjectsFor = (namespace: string, agent?: string): Subject[] => [
  { namespaceSelector: namespaceOnly(namespace), ...(agent ? { agentSelector: onlyAgent(agent) } : {}) },
];

/** Who a grant's subjects cover, in words. */
export function grantScopeText(subjects: Subject[] | undefined): string {
  const scope = grantScopeOf(subjects);
  if (scope.mode === 'namespace' && scope.namespace) return `every agent of ${scope.namespace}`;
  if (scope.mode === 'agent') return `only ${scope.namespace}/${scope.agent}`;
  const text = (selector: LabelSelector | undefined) => {
    if (!selector) return '*';
    const labels = Object.entries(selector.matchLabels ?? {}).map(([k, v]) => `${k}=${v}`);
    const expressions = (selector.matchExpressions ?? []).map(e => `${e.key} ${e.operator} ${(e.values ?? []).join('|')}`.trim());
    return [...labels, ...expressions].join(', ') || '*';
  };
  return (subjects ?? []).map(s => `namespaces: ${text(s.namespaceSelector)} · agents: ${text(s.agentSelector)}`).join('; ') || 'nobody';
}

/** Who a grant is for: every agent of a namespace, one agent, or selectors (the generated form takes over). */
export function GrantScope(
  props: CustomFields & { mode: GrantScopeMode; onMode(mode: GrantScopeMode): void; agents: Agent[]; namespaces: string[] }
) {
  const { spec, setSpec, idPrefix, mode, errors } = props;
  const scope = grantScopeOf(spec.subjects as Subject[] | undefined);
  const name = `${idPrefix}-scope`;
  const setSubjects = (subjects: Subject[] | undefined) => setSpec(state => ({ ...state, subjects: subjects as FormValue }));
  const agentKeys = props.agents.map(a => `${a.metadata.namespace}/${a.metadata.name}`).sort();
  const namespaces = [...new Set([...props.namespaces, ...props.agents.map(a => a.metadata.namespace ?? '')])].filter(Boolean).sort();
  const choose = (next: GrantScopeMode) => {
    props.onMode(next);
    if (next === 'namespace') setSubjects(grantSubjectsFor(scope.namespace ?? namespaces[0] ?? ''));
    if (next === 'agent') {
      const [ns, agent] = (scope.agent ? `${scope.namespace}/${scope.agent}` : agentKeys[0] ?? '/').split('/');
      setSubjects(grantSubjectsFor(ns, agent));
    }
  };
  const error = errors.subjects;
  const selectId = `${idPrefix}-scope-target`;
  const current = mode === 'agent' ? (scope.agent ? `${scope.namespace}/${scope.agent}` : '') : scope.namespace ?? '';
  const options = mode === 'agent' ? agentKeys : namespaces;
  return (
    <fieldset className="at-fieldset">
      <legend>Who it applies to</legend>
      <div className="at-choices">
        <Choice name={name} value="namespace" checked={mode === 'namespace'} onChange={() => choose('namespace')}>
          <strong>Every agent of a namespace</strong>
        </Choice>
        <Choice name={name} value="agent" checked={mode === 'agent'} onChange={() => choose('agent')}>
          <strong>Only this agent</strong>
        </Choice>
        <Choice name={name} value="advanced" checked={mode === 'advanced'} onChange={() => choose('advanced')}>
          <strong>Agents with these labels</strong>
          <span className="at-help">Advanced: namespace and agent selectors, below.</span>
        </Choice>
      </div>
      {mode !== 'advanced' && (
        <div className="at-field">
          <label htmlFor={selectId}>{mode === 'agent' ? 'Agent' : 'Namespace'}</label>
          {options.length > 0 ? (
            <select
              id={selectId}
              className="at-select"
              value={current}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? `${selectId}-error` : undefined}
              onChange={event => {
                const [ns, agent] = event.target.value.split('/');
                setSubjects(grantSubjectsFor(ns, mode === 'agent' ? agent : undefined));
              }}
            >
              {!options.includes(current) && <option value={current}>{current || 'Select…'}</option>}
              {options.map(item => (
                <option key={item} value={item}>
                  {item}
                </option>
              ))}
            </select>
          ) : (
            <input
              id={selectId}
              className="at-input"
              value={current}
              placeholder={mode === 'agent' ? 'namespace/agent' : 'namespace'}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? `${selectId}-error` : undefined}
              onChange={event => {
                const [ns, agent] = event.target.value.trim().split('/');
                setSubjects(grantSubjectsFor(ns ?? '', mode === 'agent' ? agent : undefined));
              }}
            />
          )}
          {error && (
            <div className="at-error-text" id={`${selectId}-error`}>
              {error}
            </div>
          )}
        </div>
      )}
    </fieldset>
  );
}

/** Checks of a `GrantScope`. */
export function checkGrantScope(mode: GrantScopeMode, spec: Record<string, FormValue>): Record<string, string> {
  if (mode === 'advanced') return {};
  const scope = grantScopeOf(spec.subjects as Subject[] | undefined);
  if (!scope.namespace) return { subjects: mode === 'agent' ? 'Choose the agent' : 'Choose the namespace' };
  if (mode === 'agent' && !scope.agent) return { subjects: 'Choose the agent' };
  return {};
}
