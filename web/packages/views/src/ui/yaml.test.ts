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

import { describe, expect, it } from 'vitest';
import { toYaml } from './yaml';

describe('toYaml', () => {
  it('writes maps, lists and nested objects', () => {
    expect(
      toYaml({
        apiVersion: 'agents.tfg.dev/v1alpha1',
        kind: 'AgentPolicy',
        metadata: { name: 'web', namespace: 'team-sre', labels: {} },
        spec: { allow: [{ hosts: ['example.com', '*.nginx.com'], ports: [443] }], empty: [] },
      })
    ).toBe(
      [
        'apiVersion: agents.tfg.dev/v1alpha1',
        'kind: AgentPolicy',
        'metadata:',
        '  name: web',
        '  namespace: team-sre',
        '  labels: {}',
        'spec:',
        '  allow:',
        '  - hosts:',
        '    - example.com',
        '    - "*.nginx.com"',
        '    ports:',
        '    - 443',
        '  empty: []',
        '',
      ].join('\n')
    );
  });

  it('quotes strings YAML would read as another type', () => {
    expect(toYaml({ a: 'true', b: '5', c: '', d: 'a: b', e: 'no', f: true, g: 5, h: '1.00' })).toBe(
      'a: "true"\nb: "5"\nc: ""\nd: "a: b"\ne: "no"\nf: true\ng: 5\nh: "1.00"\n'
    );
  });
});
