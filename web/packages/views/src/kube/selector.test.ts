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

import { grantCovers, matchesSelector, onlyAgent } from './selector';
import { Agent, ConnectorGrant } from './types';

const agent = (name: string, labels: Record<string, string>, namespace = 'team-sre'): Agent => ({
  metadata: { name, namespace, labels },
  spec: { image: 'x' },
});

const grant = (subjects: ConnectorGrant['spec']['subjects']): ConnectorGrant => ({
  metadata: { name: 'g' },
  spec: { connector: 'c', subjects },
});

describe('matchesSelector', () => {
  const labels = { role: 'responder', tier: 'ops' };

  it('matches labels and every operator as the API server does', () => {
    expect(matchesSelector({}, labels)).toBe(true);
    expect(matchesSelector({ matchLabels: { role: 'responder' } }, labels)).toBe(true);
    expect(matchesSelector({ matchLabels: { role: 'writer' } }, labels)).toBe(false);
    expect(matchesSelector({ matchExpressions: [{ key: 'tier', operator: 'In', values: ['ops', 'dev'] }] }, labels)).toBe(true);
    expect(matchesSelector({ matchExpressions: [{ key: 'tier', operator: 'In', values: ['dev'] }] }, labels)).toBe(false);
    expect(matchesSelector({ matchExpressions: [{ key: 'tier', operator: 'NotIn', values: ['dev'] }] }, labels)).toBe(true);
    // NotIn matches an object that does not have the key at all.
    expect(matchesSelector({ matchExpressions: [{ key: 'zone', operator: 'NotIn', values: ['eu'] }] }, labels)).toBe(true);
    expect(matchesSelector({ matchExpressions: [{ key: 'role', operator: 'Exists' }] }, labels)).toBe(true);
    expect(matchesSelector({ matchExpressions: [{ key: 'zone', operator: 'Exists' }] }, labels)).toBe(false);
    expect(matchesSelector({ matchExpressions: [{ key: 'zone', operator: 'DoesNotExist' }] }, labels)).toBe(true);
    expect(matchesSelector({ matchExpressions: [{ key: 'role', operator: 'Gt', values: ['1'] }] }, labels)).toBe(false);
    // Labels and expressions are ANDed.
    expect(
      matchesSelector({ matchLabels: { role: 'responder' }, matchExpressions: [{ key: 'tier', operator: 'In', values: ['dev'] }] }, labels)
    ).toBe(false);
  });
});

describe('grantCovers', () => {
  const sre = agent('sre-agent', { app: 'sre-agent' });
  const ns = { team: 'sre', 'kubernetes.io/metadata.name': 'team-sre' };

  it('needs both selectors of a subject, and any subject', () => {
    expect(grantCovers(grant([{ namespaceSelector: { matchLabels: { team: 'sre' } }, agentSelector: { matchLabels: { app: 'sre-agent' } } }]), sre, ns)).toBe(true);
    expect(grantCovers(grant([{ namespaceSelector: { matchLabels: { team: 'docs' } }, agentSelector: { matchLabels: { app: 'sre-agent' } } }]), sre, ns)).toBe(false);
    expect(
      grantCovers(
        grant([{ namespaceSelector: { matchLabels: { team: 'docs' } } }, { agentSelector: { matchLabels: { app: 'sre-agent' } } }]),
        sre,
        ns
      )
    ).toBe(true);
    expect(grantCovers(grant([]), sre, ns)).toBe(false);
  });

  it('treats every agent as carrying agents.tfg.dev/agent=<name>', () => {
    expect(grantCovers(grant([{ agentSelector: onlyAgent('sre-agent') }]), sre, ns)).toBe(true);
    expect(grantCovers(grant([{ agentSelector: onlyAgent('docs-agent') }]), sre, ns)).toBe(false);
  });

  it('cannot tell when the namespace labels are not readable, except for the namespace name', () => {
    expect(grantCovers(grant([{ namespaceSelector: { matchLabels: { team: 'sre' } } }]), sre, undefined)).toBeUndefined();
    expect(grantCovers(grant([{ namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'team-sre' } } }]), sre, undefined)).toBe(true);
    expect(grantCovers(grant([{ namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'other' } } }]), sre, undefined)).toBe(false);
  });
});
