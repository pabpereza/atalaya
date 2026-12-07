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

// Policy bindings, in the Policies view: which agents of a namespace
// the AgentPolicies apply to. A binding names one or more policies and the
// agents: by name, by label selector, or every agent of the namespace ({}).

import React from 'react';
import { CustomFields, ResourceActions, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride, FormValue } from '../forms/SchemaForm';
import { bindingSelects } from '../kube/egress';
import { LiveList, useCanI, useKubeList } from '../kube/hooks';
import { Agent, AgentPolicy, KubeObject, LabelSelector, PolicyBinding, RESOURCES } from '../kube/types';
import { useNamespace } from '../namespace';
import { Badge, Button, ConditionBadge, DataTable, EmptyState, KubeErrorNotice, Link, Loading, Section } from '../ui/components';
import { Choice, scopeText } from './Scope';

const agentKey = (agent: Agent) => `${agent.metadata.namespace}/${agent.metadata.name}`;
const agentPath = (agent: Agent) => `/agents/${agent.metadata.namespace}/${agent.metadata.name}`;

export type BindingMode = 'all' | 'agents' | 'labels';

const emptySelector = (selector: LabelSelector | undefined) =>
  !!selector && Object.keys(selector.matchLabels ?? {}).length === 0 && (selector.matchExpressions ?? []).length === 0;

/** How the form reads a binding: every agent ({} selector), agents by name, or a label selector (and names). */
export function bindingModeOf(spec: Partial<PolicyBinding['spec']> | undefined): BindingMode {
  if (!spec?.agentSelector) return 'agents';
  return emptySelector(spec.agentSelector) ? 'all' : 'labels';
}

/** Who a binding applies to, in words. */
export function bindingScopeText(spec: PolicyBinding['spec']): string {
  const names = spec.agents ?? [];
  const named = names.length > 0 ? `${names.length === 1 ? 'agent' : 'agents'} ${names.join(', ')}` : '';
  if (!spec.agentSelector) return named || 'nobody';
  if (emptySelector(spec.agentSelector)) return 'every agent of the namespace';
  return [named, scopeText(spec.agentSelector)].filter(Boolean).join(' and ');
}

/** The policies a binding may name: the AgentPolicies of the namespace chosen in the form, as checkboxes. */
function PoliciesPicker(props: CustomFields) {
  const { spec, setSpec, namespace, errors, idPrefix } = props;
  const policies = useKubeList<AgentPolicy>(RESOURCES.agentPolicies, namespace || undefined);
  const chosen = ((spec.policies ?? []) as { name?: string }[]).map(p => p.name ?? '').filter(Boolean);
  const names = policies.items.filter(p => p.metadata.namespace === namespace).map(p => p.metadata.name).sort();
  const shown = [...new Set([...names, ...chosen])];
  const toggle = (name: string, on: boolean) =>
    setSpec(state => {
      const current = ((state.policies ?? []) as { name?: string }[]).map(p => p.name ?? '').filter(Boolean);
      const next = on ? [...current, name] : current.filter(item => item !== name);
      return { ...state, policies: next.map(item => ({ name: item })) as FormValue };
    });
  const error = errors.policies;
  return (
    <fieldset className="at-fieldset" aria-describedby={`${idPrefix}-policies-help`}>
      <legend>Policies</legend>
      {policies.state === 'loading' && namespace ? (
        <Loading what="agent policies" />
      ) : shown.length === 0 ? (
        <p className="at-help" style={{ margin: 0 }}>
          {policies.state === 'error'
            ? `Your account cannot list the agent policies of ${namespace || 'this namespace'}.`
            : namespace
              ? `${namespace} has no agent policy yet: create one first.`
              : 'Choose the namespace first.'}
        </p>
      ) : (
        <div className="at-checks">
          {shown.map(name => (
            <label key={name} className="at-check" htmlFor={`${idPrefix}-policy-${name}`}>
              <input
                id={`${idPrefix}-policy-${name}`}
                type="checkbox"
                checked={chosen.includes(name)}
                onChange={event => toggle(name, event.target.checked)}
              />
              <code>{name}</code>
              {!names.includes(name) && policies.state === 'live' && <Badge tone="warning">does not exist</Badge>}
            </label>
          ))}
        </div>
      )}
      <div id={`${idPrefix}-policies-help`}>
        {error && <div className="at-error-text">{error}</div>}
        <div className="at-help">AgentPolicies of the same namespace. What they allow adds up; what any of them denies is denied.</div>
      </div>
    </fieldset>
  );
}

/** Which agents a binding applies to. In "labels" mode the generated selector form below takes over. */
function AgentsPicker(props: CustomFields & { mode: BindingMode; onMode(mode: BindingMode): void }) {
  const { spec, setSpec, namespace, errors, idPrefix, mode } = props;
  const agents = useKubeList<Agent>(RESOURCES.agents, namespace || undefined);
  const chosen = (spec.agents ?? []) as string[];
  const names = agents.items.filter(a => a.metadata.namespace === namespace).map(a => a.metadata.name).sort();
  const shown = [...new Set([...names, ...chosen.filter(Boolean)])];
  const name = `${idPrefix}-binding-scope`;
  const choose = (next: BindingMode) => {
    props.onMode(next);
    setSpec(state => {
      const copy = { ...state };
      if (next === 'all') {
        copy.agentSelector = {};
        delete copy.agents;
      }
      if (next === 'agents') delete copy.agentSelector;
      if (next === 'labels' && emptySelector(copy.agentSelector as LabelSelector | undefined)) delete copy.agentSelector;
      return copy;
    });
  };
  const toggle = (agent: string, on: boolean) =>
    setSpec(state => {
      const current = ((state.agents ?? []) as string[]).filter(Boolean);
      const next = on ? [...current, agent] : current.filter(item => item !== agent);
      return { ...state, agents: next as FormValue };
    });
  const error = errors.agents ?? errors.agentSelector;
  return (
    <fieldset className="at-fieldset">
      <legend>Agents it applies to</legend>
      <div className="at-choices">
        <Choice name={name} value="all" checked={mode === 'all'} onChange={() => choose('all')}>
          <strong>Every agent of the namespace</strong>
          <span className="at-help">Also the ones created later.</span>
        </Choice>
        <Choice name={name} value="agents" checked={mode === 'agents'} onChange={() => choose('agents')}>
          <strong>These agents</strong>
          <span className="at-help">By name.</span>
        </Choice>
        <Choice name={name} value="labels" checked={mode === 'labels'} onChange={() => choose('labels')}>
          <strong>Agents with these labels</strong>
          <span className="at-help">Advanced: a label selector, below; names can be added too.</span>
        </Choice>
      </div>
      {mode !== 'all' && (
        <div className="at-field" role="group" aria-labelledby={`${idPrefix}-agents-label`} aria-describedby={`${idPrefix}-agents-help`}>
          <span id={`${idPrefix}-agents-label`} className="at-field-label">
            {mode === 'labels' ? 'And these agents (optional)' : 'Agents'}
          </span>
          {shown.length === 0 ? (
            <p className="at-help" style={{ margin: 0 }}>
              {agents.state === 'error' ? `Your account cannot list the agents of ${namespace}.` : `No agent in ${namespace || 'this namespace'} yet.`}
            </p>
          ) : (
            <div className="at-checks">
              {shown.map(agent => (
                <label key={agent} className="at-check" htmlFor={`${idPrefix}-agent-${agent}`}>
                  <input
                    id={`${idPrefix}-agent-${agent}`}
                    type="checkbox"
                    checked={chosen.includes(agent)}
                    onChange={event => toggle(agent, event.target.checked)}
                  />
                  {agent}
                </label>
              ))}
            </div>
          )}
          <div id={`${idPrefix}-agents-help`}>
            {error && <div className="at-error-text">{error}</div>}
          </div>
        </div>
      )}
    </fieldset>
  );
}

/** Checks of a binding on top of the schema's: the CRD's own rules, in words. */
export function checkBinding(mode: BindingMode, spec: Record<string, FormValue>): Record<string, string> {
  const errors: Record<string, string> = {};
  if (((spec.policies ?? []) as unknown[]).length === 0) errors.policies = 'Choose at least one policy';
  const agents = ((spec.agents ?? []) as string[]).filter(Boolean);
  if (mode === 'agents' && agents.length === 0) errors.agents = 'Choose at least one agent';
  if (mode === 'labels' && emptySelector((spec.agentSelector ?? {}) as LabelSelector) && agents.length === 0) {
    errors.agentSelector = 'Add a label, or choose “Every agent of the namespace”';
  }
  return errors;
}

const BINDING_OVERRIDES: Record<string, FieldOverride> = {
  agentSelector: { open: true, label: 'Agent selector', help: 'Agents of the namespace the binding applies to, by label.' },
};

function useBindingCustomization(binding: PolicyBinding | undefined, initial: Record<string, FormValue> | undefined) {
  const [mode, setMode] = React.useState<BindingMode>(() =>
    bindingModeOf((binding?.spec ?? initial) as Partial<PolicyBinding['spec']> | undefined)
  );
  const complete = React.useCallback(
    (spec: Record<string, FormValue>) => {
      // "Every agent" is the empty selector, which pruning the form would drop.
      if (mode === 'all') {
        const copy: Record<string, FormValue> = { ...spec, agentSelector: {} };
        delete copy.agents;
        return copy;
      }
      return spec;
    },
    [mode]
  );
  return {
    controlled: mode === 'labels' ? ['policies', 'agents'] : ['policies', 'agents', 'agentSelector'],
    custom: (fields: CustomFields) => (
      <>
        <PoliciesPicker {...fields} />
        <AgentsPicker {...fields} mode={mode} onMode={setMode} />
      </>
    ),
    check: (spec: Record<string, FormValue>) => checkBinding(mode, spec),
    complete,
  };
}

/** Create or change a policy binding. */
export function PolicyBindingDialog(props: {
  existing?: PolicyBinding;
  initial?: Record<string, FormValue>;
  initialName?: string;
  namespace?: string;
  title?: string;
  note?: React.ReactNode;
  onClose(): void;
  onDone(binding: PolicyBinding): void;
}) {
  const selected = useNamespace().namespace;
  const initial = props.initial ?? { agentSelector: {} };
  const customization = useBindingCustomization(props.existing, initial);
  return (
    <ResourceDialog
      resource={RESOURCES.policyBindings}
      existing={props.existing}
      title={props.title ?? (props.existing ? `Edit PolicyBinding ${props.existing.metadata.name}` : 'New policy binding')}
      what="the policy binding"
      initial={initial}
      initialName={props.initialName}
      namespace={props.existing?.metadata.namespace ?? props.namespace ?? (selected || undefined)}
      note={props.note}
      overrides={BINDING_OVERRIDES}
      {...customization}
      onClose={props.onClose}
      onDone={created => props.onDone(created as PolicyBinding)}
    />
  );
}

/** Edit and Delete of a binding in a list. */
export function BindingActions(props: { binding: PolicyBinding }) {
  const customization = useBindingCustomization(props.binding, undefined);
  return (
    <ResourceActions
      resource={RESOURCES.policyBindings}
      object={props.binding as KubeObject}
      what="the policy binding"
      overrides={BINDING_OVERRIDES}
      {...customization}
      consequence="Its policies stop applying to the agents it selects, unless another binding applies them too."
    />
  );
}

/** The agents of the binding's namespace it selects, among those the user can see. */
export const agentsOfBinding = (binding: PolicyBinding, agents: Agent[]) => agents.filter(agent => bindingSelects(binding, agent));

function AgentLinks(props: { agents: Agent[] }) {
  return (
    <span className="at-chips">
      {props.agents.map(agent => (
        <Link key={agentKey(agent)} to={agentPath(agent)}>
          {agent.metadata.name}
        </Link>
      ))}
    </span>
  );
}

/** The bindings of the namespaces in sight: which policies, which agents. */
export function BindingsPanel(props: {
  bindings: LiveList<PolicyBinding>;
  policies: LiveList<AgentPolicy>;
  agents: LiveList<Agent>;
  scope: string;
}) {
  const { bindings, policies, agents } = props;
  const canCreate = useCanI('create', RESOURCES.policyBindings, props.scope || undefined);
  const [creating, setCreating] = React.useState(false);
  const rows = [...bindings.items].sort((a, b) =>
    `${a.metadata.namespace}/${a.metadata.name}`.localeCompare(`${b.metadata.namespace}/${b.metadata.name}`)
  );
  const exists = (binding: PolicyBinding, name: string) =>
    policies.items.some(p => p.metadata.namespace === binding.metadata.namespace && p.metadata.name === name);
  return (
    <Section
      title={`Policy bindings (${bindings.items.length})`}
      note="Which agents each policy applies to"
      flush
      actions={
        <Button
          disabled={canCreate === false}
          title={canCreate === false ? `Your account is not allowed to create policy bindings${props.scope ? ` in ${props.scope}` : ''}` : undefined}
          onClick={() => setCreating(true)}
        >
          New binding
        </Button>
      }
    >
      {bindings.error && bindings.state === 'error' ? (
        <div style={{ padding: 14 }}>
          <KubeErrorNotice error={bindings.error} action={`list policy bindings in ${props.scope || 'all namespaces'}`} />
        </div>
      ) : bindings.state === 'loading' ? (
        <Loading what="policy bindings" />
      ) : (
        <DataTable
          caption="Policy bindings"
          rows={rows}
          rowKey={b => `${b.metadata.namespace}/${b.metadata.name}`}
          empty={<EmptyState title="No policy bindings">A policy applies to no agent until a binding names it.</EmptyState>}
          columns={[
            { header: 'Binding', cell: b => <code>{b.metadata.name}</code> },
            { header: 'Namespace', cell: b => <span className="at-nowrap">{b.metadata.namespace}</span> },
            {
              header: 'Policies',
              cell: b => (
                <span className="at-chips">
                  {(b.spec.policies ?? []).map(p =>
                    policies.state === 'live' && !exists(b, p.name) ? (
                      <Badge key={p.name} tone="danger" title="No AgentPolicy of this name in the namespace">
                        {p.name}: not found
                      </Badge>
                    ) : (
                      <span className="at-chip" key={p.name}>
                        {p.name}
                      </span>
                    )
                  )}
                </span>
              ),
            },
            {
              header: 'Applies to',
              cell: b => {
                const selected = agentsOfBinding(b, agents.items);
                return (
                  <span className="at-when">
                    <span className="at-chips">
                      {agents.state === 'error' ? (
                        <span className="at-muted">agents not visible to your account</span>
                      ) : selected.length === 0 ? (
                        <span className="at-muted">no agent</span>
                      ) : (
                        <AgentLinks agents={selected} />
                      )}
                    </span>
                    <span className="at-cell-sub">{bindingScopeText(b.spec)}</span>
                  </span>
                );
              },
            },
            { header: 'Ready', cell: b => <ConditionBadge conditions={b.status?.conditions} type="Ready" /> },
            { header: 'Actions', cell: b => <BindingActions binding={b} /> },
          ]}
        />
      )}
      {creating && <PolicyBindingDialog namespace={props.scope || undefined} onClose={() => setCreating(false)} onDone={() => setCreating(false)} />}
    </Section>
  );
}
