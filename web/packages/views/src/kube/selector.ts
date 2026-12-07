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

// Kubernetes label selectors, evaluated in the browser with the same rules as
// the API server (metav1.LabelSelectorAsSelector), to say which grants cover an
// agent before, or besides, what the operator reports. Agents are
// matched as if they carried `agents.tfg.dev/agent=<name>`, as the backend does.

import { Agent, ConnectorGrant, LabelSelector, Namespace } from './types';

/**
 * Label every Agent is treated as carrying, with its own name, without it being on the object: the
 * gateway, the egress proxy and the decision service match it, so "only this agent" is a selector.
 */
export const AGENT_LABEL = 'agents.tfg.dev/agent';

/** Label the API server sets on every namespace, with its name. */
export const NAMESPACE_LABEL = 'kubernetes.io/metadata.name';

/** The labels a selector sees on an agent: its own, plus the synthetic `agents.tfg.dev/agent=<name>`. */
export function agentLabels(agent: Agent): Record<string, string> {
  return { ...(agent.metadata.labels ?? {}), [AGENT_LABEL]: agent.metadata.name };
}

/** The selector that picks one agent of a namespace. */
export const onlyAgent = (name: string): LabelSelector => ({ matchLabels: { [AGENT_LABEL]: name } });

/** Whether `labels` satisfy the selector. An empty selector matches everything. */
export function matchesSelector(selector: LabelSelector, labels: Record<string, string>): boolean {
  for (const [key, value] of Object.entries(selector.matchLabels ?? {})) {
    if (labels[key] !== value) return false;
  }
  for (const expression of selector.matchExpressions ?? []) {
    const has = Object.prototype.hasOwnProperty.call(labels, expression.key);
    const values = expression.values ?? [];
    switch (expression.operator) {
      case 'In':
        if (!has || !values.includes(labels[expression.key])) return false;
        break;
      case 'NotIn':
        // As in Kubernetes: an object without the key is not in the set.
        if (has && values.includes(labels[expression.key])) return false;
        break;
      case 'Exists':
        if (!has) return false;
        break;
      case 'DoesNotExist':
        if (has) return false;
        break;
      default:
        // The API server rejects other operators; a selector it would not accept selects nothing.
        return false;
    }
  }
  return true;
}

/**
 * The labels a namespace selector sees: the namespace's own, plus the
 * `kubernetes.io/metadata.name` label the API server sets on every namespace.
 */
export function namespaceLabels(namespace: Namespace): Record<string, string> {
  return { ...(namespace.metadata.labels ?? {}), [NAMESPACE_LABEL]: namespace.metadata.name };
}

/** Whether a selector looks at nothing but the namespace's name label. */
function onlyNameLabel(selector: LabelSelector): boolean {
  const keys = [...Object.keys(selector.matchLabels ?? {}), ...(selector.matchExpressions ?? []).map(e => e.key)];
  return keys.length > 0 && keys.every(key => key === NAMESPACE_LABEL);
}

/**
 * Whether a grant covers an agent: it does if any subject matches, and a
 * subject matches when both of its selectors do (an omitted one matches all).
 * `undefined` when it depends on the labels of a namespace the user cannot read.
 */
export function grantCovers(grant: ConnectorGrant, agent: Agent, nsLabels: Record<string, string> | undefined): boolean | undefined {
  const labels = agentLabels(agent);
  let unknown = false;
  for (const subject of grant.spec.subjects ?? []) {
    if (subject.agentSelector && !matchesSelector(subject.agentSelector, labels)) continue;
    if (!subject.namespaceSelector) return true;
    // The namespace's name label is known without reading the namespace.
    const known = nsLabels ?? { [NAMESPACE_LABEL]: agent.metadata.namespace ?? '' };
    if (!nsLabels && !onlyNameLabel(subject.namespaceSelector)) {
      unknown = true;
      continue;
    }
    if (matchesSelector(subject.namespaceSelector, known)) return true;
  }
  return unknown ? undefined : false;
}
