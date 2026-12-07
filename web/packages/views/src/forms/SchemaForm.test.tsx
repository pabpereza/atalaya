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

import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import React from 'react';
import { JsonSchema } from '../kube/types';
import { FormValue, prune, SchemaForm, validate } from './SchemaForm';

const schema: JsonSchema = {
  type: 'object',
  required: ['image'],
  properties: {
    image: { type: 'string', minLength: 1, pattern: '^[a-z0-9./:-]+$', description: 'Image of the agent.' },
    hosts: { type: 'array', items: { type: 'string' }, minItems: 1 },
    ports: { type: 'array', items: { type: 'integer' } },
    enabled: { type: 'boolean' },
    labels: { type: 'object', additionalProperties: { type: 'string' } },
    resources: { type: 'object', 'x-kubernetes-preserve-unknown-fields': true },
    warmPool: { type: 'object', properties: { replicas: { type: 'integer', minimum: 0, maximum: 50 } } },
  },
};

function Form(props: { onValue(value: Record<string, FormValue>): void }) {
  const [value, setValue] = React.useState<Record<string, FormValue>>({});
  return (
    <SchemaForm
      schema={schema}
      value={value}
      idPrefix="t"
      onChange={next => {
        setValue(next);
        props.onValue(next);
      }}
    />
  );
}

describe('SchemaForm', () => {
  it('renders a control per schema type and builds the object', async () => {
    const user = userEvent.setup();
    let value: Record<string, FormValue> = {};
    render(<Form onValue={v => (value = v)} />);

    await user.type(screen.getByRole('textbox', { name: /Image/ }), 'ghcr.io/x:1');
    await user.type(screen.getByRole('textbox', { name: 'Hosts' }), 'a.example.com{Enter}b.example.com');
    await user.type(screen.getByRole('textbox', { name: 'Ports' }), '443{Enter}8443');
    await user.click(screen.getByRole('checkbox', { name: 'Enabled' }));
    await user.type(screen.getByRole('textbox', { name: 'Labels' }), 'team=sre');
    await user.click(screen.getByText('Resources (optional, JSON)'));
    await user.click(screen.getByRole('textbox', { name: 'Resources' }));
    await user.paste('{"limits":{"cpu":"1"}}');

    expect(prune(value)).toEqual({
      image: 'ghcr.io/x:1',
      hosts: ['a.example.com', 'b.example.com'],
      ports: [443, 8443],
      enabled: true,
      labels: { team: 'sre' },
      resources: { limits: { cpu: '1' } },
    });
    expect(screen.getByText('Image of the agent.')).toBeInTheDocument();
  });

  it('validates what the schema states', () => {
    expect(validate(schema, {})).toEqual({ image: 'Required' });
    expect(validate(schema, { image: 'Has Spaces' })).toEqual({ image: 'Must match ^[a-z0-9./:-]+$' });
    expect(validate(schema, { image: 'x', warmPool: { replicas: 51 } })).toEqual({ 'warmPool.replicas': 'Maximum 50' });
    expect(validate(schema, { image: 'x', warmPool: { replicas: 2 } })).toEqual({});
  });

  it('prunes what was left empty', () => {
    expect(prune({ a: '', b: [], c: { d: '' }, e: 0, f: false, g: ['x', ''] })).toEqual({ e: 0, f: false, g: ['x'] });
  });
});
